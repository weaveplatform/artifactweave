package releases_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/releases"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	promotionRoute = "/lifecycle/api/v2/promotion"
	wireTime       = "2006-01-02T15:04:05.000Z"
	// The captured texts of the refusals a promotion can leave a record of.
	disabledAt = ", can't be overwritten due to overwrite strategy: DISABLED"
	latestAt   = ", can't be overwritten due to overwrite strategy: LATEST"
)

// sub runs f as a sub-test in which the world's helpers fail that
// sub-test.
func (w *world) sub(name string, f func()) {
	w.t.Helper()
	outer := w.t
	outer.Run(name, func(t *testing.T) {
		w.t = t
		defer func() { w.t = outer }()
		f()
	})
}

// staged creates a local repository through the repository API, as a user
// does, in the project when one is given and in the environments given.
func (w *world) staged(key, packageType, project string, environments ...string) {
	w.t.Helper()
	body := map[string]any{"rclass": "local", "packageType": packageType, "environments": environments}
	if project != "" {
		body["projectKey"] = project
	}
	b, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	w.must(w.send(http.MethodPut, "/artifactory/api/repositories/"+key, "admin", string(b)), http.StatusOK)
}

// stages gives the world the global stage QA beside DEV and PROD, the
// global lifecycle DEV, QA and then PROD as its release stage, and the
// generic repositories dev-local and dev-two at DEV, qa-local at QA and
// prod-local at PROD, all through the APIs a user has.
func (w *world) stages() *world {
	w.t.Helper()
	w.must(w.send(http.MethodPost, "/access/api/v2/stages", "admin", `{"name":"QA"}`), http.StatusCreated)
	w.must(w.send(http.MethodPatch, "/access/api/v2/lifecycle", "admin", `{"promote_stages":["DEV","QA"],"release_stage":"PROD"}`),
		http.StatusOK)
	w.staged("dev-local", "generic", "", "DEV")
	w.staged("dev-two", "generic", "", "DEV")
	w.staged("qa-local", "generic", "", "QA")
	w.staged("prod-local", "generic", "", "PROD")
	return w
}

// version creates name/version from the files at paths as the
// administrator, to its end.
func (w *world) version(name, version string, paths ...string) model.VersionKey {
	w.t.Helper()
	k := global(name, version)
	w.created("the create of "+k.String(), w.create("admin", "async=false", fromArtifacts(name, version, named(paths...)...)),
		http.StatusCreated, k)
	return k
}

// promote sends a promotion of k as user. query is the query string
// without "?".
func (w *world) promote(user string, k model.VersionKey, query, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := promotionRoute + "/records/" + k.Name + "/" + k.Version
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodPost, path, user, body, headers...)
}

// texts is list as a JSON list of strings, never null.
func texts(list ...string) []any {
	out := make([]any, 0, len(list))
	for _, s := range list {
		out = append(out, s)
	}
	return out
}

// promotion fails unless rec is status with the members of the captured
// body of a promotion and a creation time in both forms that agree. It
// returns the body and the creation time in milliseconds.
func (w *world) promotion(step string, rec *httptest.ResponseRecorder, status int) (map[string]any, int64) {
	w.t.Helper()
	doc := w.decoded(step, rec, status)
	want := []string{
		"artifact_additional_properties", "created", "created_millis", "environment", "excluded_repository_keys",
		"included_repository_keys", "release_bundle_name", "release_bundle_version", "repository_key", "source_environment", "stage",
	}
	got := make([]string, 0, len(doc))
	for name := range doc {
		got = append(got, name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		w.t.Fatalf("%s: the body has the members %q, want %q", step, got, want)
	}
	at, err := time.Parse(wireTime, w.moment(step, doc["created"]))
	millis, isNumber := doc["created_millis"].(float64)
	if err != nil || !isNumber || at.UnixMilli() != int64(millis) {
		w.t.Fatalf("%s: created %v and created_millis %v disagree", step, doc["created"], doc["created_millis"])
	}
	return doc, int64(millis)
}

// promoted fails unless rec is status with the captured body of a
// promotion of k to stage from the stage source into the repositories
// included, with nothing excluded and no property added. It returns the
// creation time in milliseconds.
func (w *world) promoted(step string, rec *httptest.ResponseRecorder, status int, k model.VersionKey, stage, source string, included ...string) int64 {
	w.t.Helper()
	doc, millis := w.promotion(step, rec, status)
	delete(doc, "created")
	delete(doc, "created_millis")
	want := map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version,
		"environment": stage, "stage": stage, "included_repository_keys": texts(included...),
		"excluded_repository_keys": texts(), "artifact_additional_properties": []any{}, "source_environment": source,
	}
	if !reflect.DeepEqual(doc, want) {
		w.t.Fatalf("%s: the body is %v, want %v", step, doc, want)
	}
	return millis
}

// drainPromotions runs the promotion work that is due, to its end.
func (w *world) drainPromotions() {
	w.t.Helper()
	for range 100 {
		n, err := w.queue.RunDue(w.t.Context(), lifecycle.PromoteKind)
		if err != nil {
			w.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	w.t.Fatal("the promotion work did not end")
}

// scoped is the query that names the project of k's storing repository,
// "" for the global one.
func scoped(k model.VersionKey) string {
	if project, ok := strings.CutSuffix(k.Repository, "-"+storing); ok {
		return "project=" + project
	}
	return ""
}

// records is the promotions of k, newest first, with their messages, as
// the administrator reads them.
func (w *world) records(k model.VersionKey) []map[string]any {
	w.t.Helper()
	path := promotionRoute + "/records/" + k.Name + "/" + k.Version + "?include=messages"
	if q := scoped(k); q != "" {
		path += "&" + q
	}
	return entries(w.t, "the promotions of "+k.String(), w.object("the promotions of "+k.String(), w.get("admin", path)), "promotions")
}

// statuses is the status of each promotion of k, newest first.
func (w *world) statuses(k model.VersionKey) []string { return column(w.records(k), "status") }

// messageOf is the one message of a promotion entry, "" when it has none.
func messageOf(entry map[string]any) string {
	list, _ := entry["messages"].([]any)
	if len(list) != 1 {
		return ""
	}
	first, _ := list[0].(map[string]any)
	text, _ := first["text"].(string)
	return text
}

// promotionStatus reads the status of the promotion of k created at millis
// as the administrator.
func (w *world) promotionStatus(k model.VersionKey, millis int64) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.get("admin", promotionRoute+"/statuses/"+k.Name+"/"+k.Version+"/"+strconv.FormatInt(millis, 10))
}

// wantPromotion fails unless the promotion of k created at millis has
// status.
func (w *world) wantPromotion(step string, k model.VersionKey, millis int64, status string) {
	w.t.Helper()
	if got := w.object(step, w.promotionStatus(k, millis))["status"]; got != status {
		w.t.Fatalf("%s: the promotion is %v, want %s", step, got, status)
	}
}

// placed is the target path of every file the promotion of k created at
// millis lists, in the order of the answer.
func (w *world) placed(k model.VersionKey, millis int64) []string {
	w.t.Helper()
	step := "the files of the promotion of " + k.String()
	doc := w.object(step, w.get("admin", promotionRoute+"/records/"+k.Name+"/"+k.Version+"/"+strconv.FormatInt(millis, 10)))
	return column(entries(w.t, step, doc, "artifacts"), "path")
}

// open reads one of the two reads that name no bundle as user, and
// returns its entries as "<name>/<version>" and its offset.
func (w *world) open(step, user, path string) (versions []string, offset int) {
	w.t.Helper()
	doc := w.object(step, w.get(user, promotionRoute+"/"+path))
	versions = []string{}
	for _, e := range entries(w.t, step, doc, "promotions") {
		versions = append(versions, fmt.Sprint(e["release_bundle_name"], "/", e["release_bundle_version"]))
	}
	at, isNumber := doc["offset"].(float64)
	if !isNumber || len(doc) != 2 {
		w.t.Fatalf("%s: the answer is %v, want promotions and offset alone", step, doc)
	}
	return versions, int(at)
}

// wantOpen fails unless the read of path as user lists exactly versions
// and answers offset.
func (w *world) wantOpen(step, user, path string, offset int, versions ...string) {
	w.t.Helper()
	got, at := w.open(step, user, path)
	if !slices.Equal(got, versions) && (len(got) != 0 || len(versions) != 0) || at != offset {
		w.t.Fatalf("%s: %q with offset %d, want %q with offset %d", step, got, at, versions, offset)
	}
}

// wantTree fails unless the repository holds exactly the files given, as
// path and content in pairs.
func (w *world) wantTree(step, repository string, files ...string) {
	w.t.Helper()
	want := []string{}
	for i := 0; i+1 < len(files); i += 2 {
		want = append(want, files[i]+" "+sum(files[i+1]))
	}
	slices.Sort(want)
	if got := w.tree(repository); !slices.Equal(got, want) {
		w.t.Fatalf("%s: %s holds %q, want %q", step, repository, got, want)
	}
}

// properties is the properties of the file at "<repository>/<path>".
func (w *world) properties(repository, path string) map[string][]string {
	w.t.Helper()
	props, err := w.artifacts.BundleItems.Properties(w.t.Context(), repository, path)
	if err != nil {
		w.t.Fatal(err)
	}
	return props
}

// setProperty sets one property of the file at p, "<repository>/<path>",
// as the administrator.
func (w *world) setProperty(p, name, value string) {
	w.t.Helper()
	w.must(w.send(http.MethodPut, "/artifactory/api/storage/"+p+"?properties="+name+"="+value, "admin", ""), http.StatusNoContent)
}

// current is the stage and the release status of k in the list of its
// name, the stage "" when it has none.
func (w *world) current(k model.VersionKey) (stage, releaseStatus string) {
	w.t.Helper()
	step := "the versions of " + k.Name
	for _, e := range entries(w.t, step, w.versionsOf(step, "admin", k.Name, ""), "release_bundles") {
		if e["release_bundle_version"] == k.Version {
			stage, _ = e["current_stage"].(string)
			releaseStatus, _ = e["release_status"].(string)
			return stage, releaseStatus
		}
	}
	w.t.Fatalf("%s: %s is not listed", step, k)
	return "", ""
}

// rowsOf is the file rows of the promotion of k created at millis, as
// stored.
func (w *world) rowsOf(k model.VersionKey, millis int64) []model.PromotedFile {
	w.t.Helper()
	rows, _, err := w.rel.Promotions().Files(w.t.Context(), k, time.UnixMilli(millis).UTC(), port.Window{Limit: 1000})
	if err != nil {
		w.t.Fatal(err)
	}
	return rows
}

// faultyItems is the module's BundleItems with a Put a test can fail. It
// counts the puts that succeeded, by "<repository>/<path>".
type faultyItems struct {
	artifactsapi.BundleItems
	mu   sync.Mutex
	fail func(artifactsapi.BundlePut) error
	puts map[string]int
}

func (f *faultyItems) arm(fail func(artifactsapi.BundlePut) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fail
}

func (f *faultyItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	f.mu.Lock()
	fail := f.fail
	f.mu.Unlock()
	if fail != nil {
		if err := fail(p); err != nil {
			return err
		}
	}
	if err := f.BundleItems.Put(ctx, p); err != nil {
		return err //nolint:wrapcheck // a test double
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts[p.Repository+"/"+p.Path]++
	return nil
}

// faulty is a world whose module stores files through items.
func faulty(t *testing.T, st harness.Store) (*world, *faultyItems) {
	t.Helper()
	items := &faultyItems{puts: map[string]int{}}
	w := newWorld(t, st, func(d *releases.Deps) {
		items.BundleItems = d.BundleItems
		d.BundleItems = items
	})
	return w.stages(), items
}

// TestAccPromoteAnswers: a promotion that waits answers 201 and one that
// does not 200, both with the captured body, and each file is then at
// <target>/<path> in every repository of the stage with the properties the
// version recorded and the ones the request adds, an added key taking the
// added values. The body takes stage or environment, and stage wins.
func TestAccPromoteAnswers(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		w.setProperty("libs-local/app/a.txt", "build.name", "ci")
		w.setProperty("libs-local/app/a.txt", "team", "core")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")

		doc, first := w.promotion("a promotion that waits", w.promote("admin", k, "async=false",
			`{"stage":"DEV","excluded_repository_keys":["no-target"],"artifact_additional_properties":[`+
				`{"key":"team","values":["release"]},{"key":"promoted","values":["yes","twice"]}]}`), http.StatusCreated)
		delete(doc, "created")
		delete(doc, "created_millis")
		want := map[string]any{
			"repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"environment": "DEV", "stage": "DEV", "included_repository_keys": texts("dev-local", "dev-two"),
			"excluded_repository_keys": texts("no-target"), "source_environment": "",
			"artifact_additional_properties": []any{
				map[string]any{"key": "team", "values": texts("release")},
				map[string]any{"key": "promoted", "values": texts("yes", "twice")},
			},
		}
		if !reflect.DeepEqual(doc, want) {
			t.Fatalf("the body is %v, want %v", doc, want)
		}
		// The answer keeps the order the values were sent in; a stored
		// property keeps its values sorted.
		for _, target := range []string{"dev-local", "dev-two"} {
			w.wantTree("after the promotion that waits", target, "app/a.txt", "a", "app/b.txt", "b")
			props := map[string][]string{"build.name": {"ci"}, "team": {"release"}, "promoted": {"twice", "yes"}}
			if got := w.properties(target, "app/a.txt"); !reflect.DeepEqual(got, props) {
				t.Fatalf("%s/app/a.txt has the properties %v, want %v", target, got, props)
			}
			if got := w.properties(target, "app/b.txt"); !reflect.DeepEqual(got, map[string][]string{
				"team": {"release"}, "promoted": {"twice", "yes"},
			}) {
				t.Fatalf("%s/app/b.txt has the properties %v", target, got)
			}
		}
		w.wantPromotion("the promotion that waited", k, first, "COMPLETED")
		w.wantTree("the source", "libs-local", "app/a.txt", "a", "app/b.txt", "b")

		// Without async=false the answer comes before the work.
		second := w.promoted("a promotion that does not wait", w.promote("admin", k, "", `{"stage":"QA"}`), http.StatusOK,
			k, "QA", "DEV", "qa-local")
		w.wantPromotion("before its work", k, second, "STARTED")
		w.wantTree("before its work", "qa-local")
		if stage, _ := w.current(k); stage != "DEV" {
			t.Fatalf("before its work the version is at %q", stage)
		}
		w.drainPromotions()
		w.wantPromotion("after its work", k, second, "COMPLETED")
		w.wantTree("after its work", "qa-local", "app/a.txt", "a", "app/b.txt", "b")
		if got := w.properties("qa-local", "app/a.txt"); !reflect.DeepEqual(got, map[string][]string{"build.name": {"ci"}, "team": {"core"}}) {
			t.Fatalf("qa-local/app/a.txt has the properties %v", got)
		}
		if stage, _ := w.current(k); stage != "QA" {
			t.Fatalf("after its work the version is at %q", stage)
		}
		w.promoted("async=true", w.promote("admin", k, "async=true", `{"stage":"QA"}`), http.StatusOK, k, "QA", "QA", "qa-local")
		w.drainPromotions()

		// environment is the older name of stage.
		w.promoted("environment alone", w.promote("admin", k, "async=false", `{"environment":"PROD"}`), http.StatusCreated,
			k, "PROD", "QA", "prod-local")
		w.promoted("stage and environment", w.promote("admin", k, "async=false", `{"stage":"QA","environment":"DEV"}`),
			http.StatusCreated, k, "QA", "PROD", "qa-local")
		if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED", "COMPLETED", "COMPLETED", "COMPLETED", "COMPLETED"}) {
			t.Fatalf("the promotions are %q", got)
		}
	})
}

// TestAccPromoteRefusals: each captured refusal of a promotion answers its
// status and text and places no file. An unknown overwrite strategy, other
// content at a target and a missing right on a target path leave a FAILED
// record with the refusal as its message; the others leave none.
func TestAccPromoteRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		// UAT is in the lifecycle and has a repository of another type
		// only; DEV has one too, beside its generic ones.
		w.must(w.send(http.MethodPost, "/access/api/v2/stages", "admin", `{"name":"UAT"}`), http.StatusCreated)
		w.must(w.send(http.MethodPost, "/access/api/v2/stages", "admin", `{"name":"EMPTY"}`), http.StatusCreated)
		w.must(w.send(http.MethodPatch, "/access/api/v2/lifecycle", "admin",
			`{"promote_stages":["DEV","QA","UAT","EMPTY"],"release_stage":"PROD"}`), http.StatusOK)
		w.staged("uat-npm", "npm", "", "UAT")
		w.staged("dev-npm", "npm", "", "DEV")
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		failed := w.failed("bad", "1.0.0", 1)
		creating := global("slow", "1.0.0")
		w.created("a create that does not wait", w.create("admin", "", fromArtifacts("slow", "1.0.0", named("libs-local/app/a.txt")...)),
			http.StatusOK, creating)
		for _, name := range []string{"bare", "writer", "keeper"} {
			w.user(name)
			w.grant(name+"-bundles", accessapi.ResourceReleaseBundle, storing, "**", name, accessapi.ActionRead|accessapi.ActionExecute)
		}
		w.grant("writer-targets", accessapi.ResourceArtifact, "dev-local", "**", "writer", accessapi.ActionWrite)
		// keeper may place a file in qa-local and replace none there.
		w.grant("keeper-targets", accessapi.ResourceArtifact, "qa-local", "**", "keeper", accessapi.ActionWrite|accessapi.ActionAnnotate)

		targets := []string{"dev-local", "dev-two", "dev-npm", "qa-local", "prod-local", "uat-npm"}
		untouched := func(step string) {
			t.Helper()
			for _, target := range targets {
				w.wantTree(step, target)
			}
		}
		const badStrategy = "Invalid promotion overwrite strategy type was provided: "
		for _, row := range []struct {
			name, user  string
			version     model.VersionKey
			query, body string
			headers     []string
			status      int
			text        string
		}{
			{name: "a body that is not JSON", body: `{`, status: 400, text: "An error has occurred while attempting to parse the sent JSON"},
			{
				name: "an operation that is none", query: "operation=rename", body: `{"stage":"DEV"}`, status: 400,
				text: "Invalid promotion operation type: rename",
			},
			{
				name: "an authorization type that is none", body: `{"stage":"DEV","promotion_authorization_type":"other"}`, status: 400,
				text: "Bad request: [`Supported value for 'promotionAuthorizationType' are: {undefined, app_trust_authorized_promotion}`]",
			},
			{
				name: "an AppTrust promotion", body: `{"stage":"DEV","promotion_authorization_type":"app_trust_authorized_promotion"}`,
				status: 400, text: "AppTrust authorized promotions are not supported yet (planned for P25)",
			},
			{
				name: "a FAILED version", version: failed, body: `{"stage":"DEV"}`, status: 400,
				text: "Invalid Release Bundle status: FAILED for promotion",
			},
			{
				name: "a version still being created", version: creating, body: `{"stage":"DEV"}`, status: 400,
				text: "Invalid Release Bundle status: STARTED for promotion",
			},
			{
				name: "a key included and excluded", body: `{"stage":"DEV","included_repository_keys":["dev-local"],"excluded_repository_keys":["dev-local"]}`,
				status: 400, text: "Invalid included repository key: dev-local; not assigned to stage: DEV",
			},
			{
				name: "patterns that leave no file", body: `{"stage":"DEV","excluded_source_paths":["**"]}`, status: 400,
				text: "Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded",
			},
			{
				name: "a stage outside the lifecycle", body: `{"stage":"NOPE"}`, status: 400,
				text: "Stage: NOPE is not a part of project: default lifecycle",
			},
			{
				name: "a stage in another letter case", body: `{"stage":"dev"}`, status: 400,
				text: "Stage: dev is not a part of project: default lifecycle",
			},
			{name: "no stage", body: `{}`, status: 400, text: "Parameter stage must be provided"},
			{
				name: "a repository not assigned to the stage", body: `{"stage":"DEV","included_repository_keys":["qa-local"]}`, status: 400,
				text: "Invalid included repository key: qa-local; not assigned to stage: DEV",
			},
			{
				name: "an unknown version", version: global("app", "9.9.9"), body: `{"stage":"DEV"}`, status: 404,
				text: "Record not found, repository: release-bundles-v2, name: app, version: 9.9.9",
			},
			{
				name: "a stage with repositories of another type only", body: `{"stage":"UAT"}`, status: 400,
				text: "Invalid target stage: UAT; no repositories assigned",
			},
			{
				name: "a stage without a repository", body: `{"stage":"EMPTY"}`, status: 400,
				text: "Invalid target stage: EMPTY; no repositories assigned",
			},
			{
				name: "only a repository of another type named", body: `{"stage":"DEV","included_repository_keys":["dev-npm"]}`, status: 400,
				text: "Invalid target stage: DEV; no repositories assigned",
			},
			{
				name: "an unknown key pair", body: `{"stage":"DEV"}`, headers: []string{"X-JFrog-Signing-Key-Name", "nope"}, status: 404,
				text: "Key-pair nope not found",
			},
		} {
			w.sub(row.name, func() {
				version, user := row.version, row.user
				if version == (model.VersionKey{}) {
					version = k
				}
				if user == "" {
					user = "admin"
				}
				for _, mode := range []string{"async=false", ""} {
					query := strings.Trim(mode+"&"+row.query, "&")
					w.refused(row.name+" with "+mode, w.promote(user, version, query, row.body, row.headers...), row.status, row.text)
				}
				if got := w.statuses(version); len(got) != 0 {
					w.t.Fatalf("the refusal left the promotions %q", got)
				}
				untouched(row.name)
			})
		}
		w.drainPromotions()
		untouched("after the work of the refusals")

		// These leave a FAILED record with the text. The strategy is
		// refused in both modes; the others are found at the request, which
		// answers them to a caller who waits and 200 to one who does not.
		w.put("qa-local/app/a.txt", "other")
		at := "dev-local/app/a.txt"
		count := 0
		for _, row := range []struct {
			name, user, body string
			status           int
			text             string
			both             bool
		}{
			{
				name: "an overwrite strategy that is none", user: "admin", body: `{"stage":"DEV","overwrite_strategy":"sometimes"}`,
				status: 400, text: badStrategy + "sometimes", both: true,
			},
			{
				name: "other content at a target", user: "admin", body: `{"stage":"QA"}`, status: 409,
				text: "Target artifact already exists, path: qa-local/app/a.txt" + disabledAt,
			},
			{
				name: "no right to write a target path", user: "bare", body: `{"stage":"DEV"}`, status: 403,
				text: "No permission to write an artifact in path: " + at,
			},
			{
				name: "no right to annotate a target path", user: "writer", body: `{"stage":"DEV"}`, status: 403,
				text: "Promotion blocked: user 'writer' lacks ANNOTATE permission on '" + at +
					"'. Existing artifact properties would be cleared. Grant ANNOTATE permission or use an account with sufficient privileges.",
			},
			{
				name: "no right to delete the content to replace", user: "keeper", body: `{"stage":"QA","overwrite_strategy":"all"}`,
				status: 403, text: "No permission to overwrite an artifact in path: qa-local/app/a.txt",
			},
		} {
			w.sub(row.name, func() {
				w.refused(row.name+", waiting", w.promote(row.user, k, "async=false", row.body), row.status, row.text)
				count++
				if row.both {
					w.refused(row.name+", not waiting", w.promote(row.user, k, "", row.body), row.status, row.text)
				} else {
					w.promotion(row.name+", not waiting", w.promote(row.user, k, "", row.body), http.StatusOK)
				}
				count++
				w.drainPromotions()
				records := w.records(k)
				if len(records) != count {
					w.t.Fatalf("%d promotions are recorded, want %d", len(records), count)
				}
				for _, e := range records[:2] {
					if e["status"] != "FAILED" || messageOf(e) != row.text || e["created_by"] != row.user {
						w.t.Fatalf("the record is %v, want FAILED by %s with %q", e, row.user, row.text)
					}
				}
				for _, target := range targets {
					if target != "qa-local" {
						w.wantTree(row.name, target)
					}
				}
				w.wantTree(row.name, "qa-local", "app/a.txt", "other")
				if stage, _ := w.current(k); stage != "" {
					w.t.Fatalf("the version is at %q", stage)
				}
			})
		}
	})
}

// TestAccPromoteTargets: by default a file goes to every repository of the
// stage that has its package type and the bundle's project scope, to the
// included ones when some are named and to none of the excluded. The
// source path patterns select the files, an exclusion winning. A bundle of
// a project goes to the project's repositories only and a global one only
// to repositories of no project.
func TestAccPromoteTargets(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		const tarball = "lib/-/lib-1.0.0.tgz"
		w := packageWorld(t, st).stages()
		w.staged("dev-npm", "npm", "", "DEV")
		w.project("alpha")
		w.must(w.send(http.MethodPatch, "/access/api/v2/lifecycle?project_key=alpha", "admin", `{"promote_stages":["DEV"]}`), http.StatusOK)
		w.staged("alpha-dev-local", "generic", "alpha", "DEV")
		for _, p := range []string{"app/a.txt", "inc/f.txt", "exc/f.txt", "p/keep.txt", "p/skip.txt", "q/other.txt", "proj/f.txt"} {
			w.put("libs-local/"+p, p)
		}
		npmSum := ""
		for _, line := range w.tree("npm-local") {
			if path, sha, _ := strings.Cut(line, " "); path == tarball {
				npmSum = sha
			}
		}
		if npmSum == "" {
			t.Fatalf("npm-local holds %q", w.tree("npm-local"))
		}

		// Two package types: each file goes to the repositories of its own.
		mixed := w.version("mixed", "1.0.0", "libs-local/app/a.txt", "npm-local/"+tarball)
		w.promoted("two package types", w.promote("admin", mixed, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			mixed, "DEV", "", "dev-local", "dev-npm", "dev-two")
		w.wantTree("two package types", "dev-local", "app/a.txt", "app/a.txt")
		w.wantTree("two package types", "dev-two", "app/a.txt", "app/a.txt")
		if got := w.tree("dev-npm"); !slices.Contains(got, tarball+" "+npmSum) || slices.Contains(got, "app/a.txt "+sum("app/a.txt")) {
			t.Fatalf("dev-npm holds %q", got)
		}
		w.wantTree("two package types", "alpha-dev-local")

		// Named repositories.
		included := w.version("inc", "1.0.0", "libs-local/inc/f.txt")
		w.promoted("an included repository", w.promote("admin", included, "async=false",
			`{"stage":"DEV","included_repository_keys":["dev-two"]}`), http.StatusCreated, included, "DEV", "", "dev-two")
		w.wantTree("an included repository", "dev-local", "app/a.txt", "app/a.txt")
		w.wantTree("an included repository", "dev-two", "app/a.txt", "app/a.txt", "inc/f.txt", "inc/f.txt")
		excluded := w.version("exc", "1.0.0", "libs-local/exc/f.txt")
		doc, _ := w.promotion("an excluded repository", w.promote("admin", excluded, "async=false",
			`{"stage":"DEV","excluded_repository_keys":["dev-two","qa-local"]}`), http.StatusCreated)
		if !reflect.DeepEqual(doc["included_repository_keys"], texts("dev-local")) ||
			!reflect.DeepEqual(doc["excluded_repository_keys"], texts("dev-two", "qa-local")) {
			t.Fatalf("an excluded repository: the body is %v", doc)
		}
		w.wantTree("an excluded repository", "dev-local", "app/a.txt", "app/a.txt", "exc/f.txt", "exc/f.txt")
		w.wantTree("an excluded repository", "dev-two", "app/a.txt", "app/a.txt", "inc/f.txt", "inc/f.txt")

		// The source path patterns are matched without the repository.
		paths := w.version("paths", "1.0.0", "libs-local/p/keep.txt", "libs-local/p/skip.txt", "libs-local/q/other.txt")
		w.promoted("source path patterns", w.promote("admin", paths, "async=false",
			`{"stage":"QA","included_source_paths":["p/**"],"excluded_source_paths":["**/skip.txt"]}`), http.StatusCreated,
			paths, "QA", "", "qa-local")
		w.wantTree("source path patterns", "qa-local", "p/keep.txt", "p/keep.txt")
		w.refused("a pattern with the repository", w.promote("admin", paths, "async=false",
			`{"stage":"QA","included_source_paths":["libs-local/p/**"]}`), http.StatusBadRequest,
			"Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded")
		w.promoted("an exclusion alone", w.promote("admin", paths, "async=false",
			`{"stage":"PROD","excluded_source_paths":["p/*"]}`), http.StatusCreated, paths, "PROD", "QA", "prod-local")
		w.wantTree("an exclusion alone", "prod-local", "q/other.txt", "q/other.txt")

		// A bundle of a project and its repositories.
		inProject := model.VersionKey{Repository: "alpha-" + storing, Name: "papp", Version: "1.0.0"}
		w.created("a create in a project", w.create("admin", "project=alpha&async=false",
			fromArtifacts("papp", "1.0.0", named("libs-local/proj/f.txt")...)), http.StatusCreated, inProject)
		w.refused("a repository of no project for a project's bundle", w.promote("admin", inProject, "project=alpha&async=false",
			`{"stage":"DEV","included_repository_keys":["dev-local"]}`), http.StatusBadRequest,
			"Invalid included repository key: dev-local; not assigned to stage: DEV")
		w.promoted("a project's bundle", w.promote("admin", inProject, "project=alpha&async=false", `{"stage":"DEV"}`),
			http.StatusCreated, inProject, "DEV", "", "alpha-dev-local")
		w.wantTree("a project's bundle", "alpha-dev-local", "proj/f.txt", "proj/f.txt")
		w.wantTree("a project's bundle", "dev-local", "app/a.txt", "app/a.txt", "exc/f.txt", "exc/f.txt")
		w.refused("a project's stage the project's lifecycle lacks", w.promote("admin", inProject, "project=alpha&async=false",
			`{"stage":"QA"}`), http.StatusBadRequest, "Stage: QA is not a part of project: alpha lifecycle")
		w.refused("a project's repository for a global bundle", w.promote("admin", included, "async=false",
			`{"stage":"DEV","included_repository_keys":["alpha-dev-local"]}`), http.StatusBadRequest,
			"Invalid included repository key: alpha-dev-local; not assigned to stage: DEV")

		// Only repositories of another package type.
		w.must(w.send(http.MethodPost, "/access/api/v2/stages", "admin", `{"name":"UAT"}`), http.StatusCreated)
		w.must(w.send(http.MethodPatch, "/access/api/v2/lifecycle", "admin",
			`{"promote_stages":["DEV","QA","UAT"],"release_stage":"PROD"}`), http.StatusOK)
		w.staged("uat-npm", "npm", "", "UAT")
		w.refused("a stage of another package type", w.promote("admin", included, "async=false", `{"stage":"UAT"}`),
			http.StatusBadRequest, "Invalid target stage: UAT; no repositories assigned")
		w.wantTree("a stage of another package type", "uat-npm")
	})
}

// TestAccPromoteStagesAndReleaseStatus: the order of the stages is not
// enforced. A version goes straight to the release stage and back to an
// earlier one, a repeat adds a record, each answer names the stage the
// version came from, and the version is RELEASED exactly while its stage
// is the release stage.
func TestAccPromoteStagesAndReleaseStatus(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		if stage, release := w.current(k); stage != "" || release != "PRE_RELEASE" {
			t.Fatalf("before any promotion the version is at %q, %s", stage, release)
		}
		source := ""
		for n, step := range []struct{ stage, release, target string }{
			{"PROD", "RELEASED", "prod-local"},
			{"DEV", "PRE_RELEASE", "dev-local"},
			{"DEV", "PRE_RELEASE", "dev-local"},
			{"QA", "PRE_RELEASE", "qa-local"},
			{"PROD", "RELEASED", "prod-local"},
			{"PROD", "RELEASED", "prod-local"},
		} {
			name := fmt.Sprintf("promotion %d, to %s", n+1, step.stage)
			included := []string{step.target}
			if step.stage == "DEV" {
				included = []string{"dev-local", "dev-two"}
			}
			w.promoted(name, w.promote("admin", k, "async=false", `{"stage":"`+step.stage+`"}`), http.StatusCreated,
				k, step.stage, source, included...)
			if stage, release := w.current(k); stage != step.stage || release != step.release {
				t.Fatalf("%s: the version is at %q, %s", name, stage, release)
			}
			if got := len(w.records(k)); got != n+1 {
				t.Fatalf("%s: %d promotions are recorded", name, got)
			}
			source = step.stage
		}
		if got := column(w.records(k), "source_environment"); !slices.Equal(got, []string{"PROD", "QA", "DEV", "DEV", "PROD", ""}) {
			t.Fatalf("the source stages are %q", got)
		}
	})
}

// TestAccPromoteConcurrent: two promotions of one version at the same time
// both complete.
func TestAccPromoteConcurrent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		stages := []string{"DEV", "QA"}
		answers := make([]*httptest.ResponseRecorder, len(stages))
		var wg sync.WaitGroup
		for i, stage := range stages {
			wg.Go(func() { answers[i] = w.promote("admin", k, "async=false", `{"stage":"`+stage+`"}`) })
		}
		wg.Wait()
		for i, stage := range stages {
			w.promotion("the promotion to "+stage, answers[i], http.StatusCreated)
		}
		if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED", "COMPLETED"}) {
			t.Fatalf("the promotions are %q", got)
		}
		w.wantTree("after both", "dev-local", "app/a.txt", "a")
		w.wantTree("after both", "dev-two", "app/a.txt", "a")
		w.wantTree("after both", "qa-local", "app/a.txt", "a")
	})
}

// TestAccPromoteOverwriteStrategies: content a target already holds is
// accepted under every strategy when it is the version's, recorded as not
// placed, and its properties are replaced. Other content is refused with
// the captured 409 when the strategy is absent, disabled or latest, and
// replaced under all, also when another version's promotion placed it:
// the file then says who replaced it, and the earlier promotion still
// lists the path.
func TestAccPromoteOverwriteStrategies(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		first := w.version("app", "1.0.0", "libs-local/app/a.txt")
		exists := "Target artifact already exists, path: "

		// The same content at the target, put there by nobody's promotion.
		w.put("dev-local/app/a.txt", "a")
		for _, strategy := range []string{"", "disabled", "latest", "all"} {
			name := "the same content, strategy " + strategy
			body := `{"stage":"DEV","included_repository_keys":["dev-local"]}`
			if strategy != "" {
				body = member(body, "overwrite_strategy", `"`+strategy+`"`)
			}
			w.setProperty("dev-local/app/a.txt", "earlier", "yes")
			_, millis := w.promotion(name, w.promote("admin", first, "async=false", body), http.StatusCreated)
			if got := w.properties("dev-local", "app/a.txt"); len(got) != 0 {
				t.Fatalf("%s: the file keeps the properties %v", name, got)
			}
			if got := w.placed(first, millis); !slices.Equal(got, []string{"dev-local/app/a.txt"}) {
				t.Fatalf("%s: the promotion lists %q", name, got)
			}
			if rows := w.rowsOf(first, millis); len(rows) != 1 || rows[0].Placed {
				t.Fatalf("%s: the rows are %+v, want one that is not placed", name, rows)
			}
			w.wantTree(name, "dev-local", "app/a.txt", "a")
		}

		// Other content at the target.
		w.put("qa-local/app/a.txt", "other")
		for strategy, text := range map[string]string{
			"":         exists + "qa-local/app/a.txt" + disabledAt,
			"disabled": exists + "qa-local/app/a.txt" + disabledAt,
			"latest":   exists + "qa-local/app/a.txt" + latestAt,
		} {
			body := `{"stage":"QA"}`
			if strategy != "" {
				body = member(body, "overwrite_strategy", `"`+strategy+`"`)
			}
			w.refused("other content, strategy "+strategy, w.promote("admin", first, "async=false", body), http.StatusConflict, text)
			w.wantTree("other content, strategy "+strategy, "qa-local", "app/a.txt", "other")
		}
		w.promoted("other content, strategy all", w.promote("admin", first, "async=false", `{"stage":"QA","overwrite_strategy":"all"}`),
			http.StatusCreated, first, "QA", "DEV", "qa-local")
		w.wantTree("other content, strategy all", "qa-local", "app/a.txt", "a")
		if got := w.properties("qa-local", "app/a.txt"); !reflect.DeepEqual(got, map[string][]string{
			model.OverwrittenByProperty: {"default/app:1.0.0"},
		}) {
			t.Fatalf("the replaced file has the properties %v", got)
		}

		// A file another version's promotion placed.
		earlier := w.promoted("the first version at PROD", w.promote("admin", first, "async=false", `{"stage":"PROD"}`),
			http.StatusCreated, first, "PROD", "QA", "prod-local")
		w.put("libs-local/app/a.txt", "a2")
		second := w.version("app", "2.0.0", "libs-local/app/a.txt")
		w.refused("another version's file, no strategy", w.promote("admin", second, "async=false", `{"stage":"PROD"}`),
			http.StatusConflict, exists+"prod-local/app/a.txt"+disabledAt)
		w.refused("another version's file, latest", w.promote("admin", second, "async=false", `{"stage":"PROD","overwrite_strategy":"latest"}`),
			http.StatusConflict, exists+"prod-local/app/a.txt"+latestAt)
		w.wantTree("another version's file, refused", "prod-local", "app/a.txt", "a")
		w.clock = w.clock.Add(time.Minute)
		later := w.promoted("another version's file, all", w.promote("admin", second, "async=false",
			`{"stage":"PROD","overwrite_strategy":"all"}`), http.StatusCreated, second, "PROD", "", "prod-local")
		w.wantTree("another version's file, all", "prod-local", "app/a.txt", "a2")
		if got := w.properties("prod-local", "app/a.txt"); !reflect.DeepEqual(got, map[string][]string{
			model.OverwrittenByProperty: {"default/app:2.0.0"},
		}) {
			t.Fatalf("the replaced file has the properties %v", got)
		}
		for name, c := range map[string]struct {
			k      model.VersionKey
			millis int64
			sha    string
		}{"the earlier promotion": {first, earlier, sum("a")}, "the later promotion": {second, later, sum("a2")}} {
			step := "the files of " + name
			doc := w.object(step, w.get("admin", promotionRoute+"/records/"+c.k.Name+"/"+c.k.Version+"/"+strconv.FormatInt(c.millis, 10)))
			files := entries(t, step, doc, "artifacts")
			if len(files) != 1 || files[0]["path"] != "prod-local/app/a.txt" || files[0]["checksum"] != c.sha ||
				files[0]["package_type"] != "generic" {
				t.Fatalf("%s: %v", step, files)
			}
			w.wantPromotion(name, c.k, c.millis, "COMPLETED")
		}
		w.wantOpen("the promotions at the path", "admin", "prod-local/app/a.txt", 2, "app/2.0.0", "app/1.0.0")
	})
}

// TestAccPromoteMove: operation=move places the files in the new stage's
// repositories and removes the ones the version's previous promotion
// placed. A file that promotion did not place, or that another live
// promotion lists, stays, and so do the source repository's files. The
// earlier record stays, MOVED, and lists no file.
func TestAccPromoteMove(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		// dev-local holds b before any promotion, and another version's
		// promotion lists a in both repositories of DEV.
		w.put("dev-local/app/b.txt", "b")
		other := w.version("other", "1.0.0", "libs-local/app/a.txt")
		held := w.promoted("the other version", w.promote("admin", other, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			other, "DEV", "", "dev-local", "dev-two")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		copied := w.promoted("the copy", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		if got := w.placed(k, copied); !slices.Equal(got, []string{
			"dev-local/app/a.txt", "dev-local/app/b.txt", "dev-two/app/a.txt", "dev-two/app/b.txt",
		}) {
			t.Fatalf("the copy lists %q", got)
		}
		w.wantTree("after the copy", "dev-two", "app/a.txt", "a", "app/b.txt", "b")

		moved := w.promoted("the move", w.promote("admin", k, "async=false&operation=move", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "DEV", "qa-local")
		w.wantTree("the new stage", "qa-local", "app/a.txt", "a", "app/b.txt", "b")
		w.wantTree("a file nobody's promotion placed and one another promotion lists", "dev-local", "app/a.txt", "a", "app/b.txt", "b")
		w.wantTree("the file only the earlier promotion placed is gone", "dev-two", "app/a.txt", "a")
		w.wantTree("the source", "libs-local", "app/a.txt", "a", "app/b.txt", "b")

		w.wantPromotion("the earlier promotion", k, copied, "MOVED")
		w.wantPromotion("the move", k, moved, "COMPLETED")
		if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED", "MOVED"}) {
			t.Fatalf("the promotions are %q", got)
		}
		if got := w.placed(k, copied); len(got) != 0 {
			t.Fatalf("the earlier promotion still lists %q", got)
		}
		if got := w.placed(k, moved); !slices.Equal(got, []string{"qa-local/app/a.txt", "qa-local/app/b.txt"}) {
			t.Fatalf("the move lists %q", got)
		}
		w.wantOpen("the moved path", "admin", "dev-two/app/b.txt", 0)
		w.wantOpen("a path the other promotion lists", "admin", "dev-two/app/a.txt", 1, "other/1.0.0")
		w.wantOpen("the versions at DEV", "admin", "release-bundles-by-environment/DEV", 1, "other/1.0.0")
		w.wantOpen("the versions at QA", "admin", "release-bundles-by-environment/QA", 1, "app/1.0.0")
		w.wantPromotion("the other version's promotion", other, held, "COMPLETED")

		// A move of a version without an earlier promotion is a copy.
		fresh := w.version("fresh", "1.0.0", "libs-local/app/b.txt")
		w.promoted("a move without an earlier promotion", w.promote("admin", fresh, "async=false&operation=move", `{"stage":"PROD"}`),
			http.StatusCreated, fresh, "PROD", "", "prod-local")
		w.wantTree("a move without an earlier promotion", "prod-local", "app/b.txt", "b")
		w.wantTree("the source", "libs-local", "app/a.txt", "a", "app/b.txt", "b")
	})
}

// TestAccPromotionReads: the two lists answer the captured entry and page,
// filter and order as stated, the detail read lists the target paths of a
// promotion and none for a failed one, the status read answers the status
// with a failed promotion's message, and the two reads that name no bundle
// answer an object with the entries and the next offset. No read carries
// the scan status. An unknown creation time answers the 404 of its route
// and one that is no number 404 "Not Found".
func TestAccPromotionReads(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		next := w.version("app", "2.0.0", "libs-local/app/a.txt")
		const badStrategy = "Invalid promotion overwrite strategy type was provided: never"
		var created []int64
		for _, stage := range []string{"DEV", "QA", "PROD", "DEV", "QA"} {
			_, millis := w.promotion("a promotion to "+stage, w.promote("admin", k, "async=false", `{"stage":"`+stage+`"}`), http.StatusCreated)
			created = append(created, millis)
		}
		w.refused("a promotion that fails", w.promote("admin", k, "async=false", `{"stage":"DEV","overwrite_strategy":"never"}`),
			http.StatusBadRequest, badStrategy)
		w.clock = w.clock.Add(time.Minute)
		_, other := w.promotion("a promotion of the next version", w.promote("admin", next, "async=false", `{"stage":"DEV"}`), http.StatusCreated)
		records := promotionRoute + "/records/app"
		list := func(step, path string) (map[string]any, []map[string]any) {
			t.Helper()
			rec := w.get("admin", path)
			if strings.Contains(rec.Body.String(), "xray_retrieval_status") {
				t.Fatalf("%s carries the scan status: %s", step, rec.Body)
			}
			doc := w.object(step, rec)
			return doc, entries(t, step, doc, "promotions")
		}
		window := func(step string, doc map[string]any, total, limit, offset int) {
			t.Helper()
			want := map[string]any{"total": float64(total), "limit": float64(limit), "offset": float64(offset)}
			for name, value := range want {
				if doc[name] != value {
					t.Fatalf("%s: %s is %v, want %v", step, name, doc[name], value)
				}
			}
			if len(doc) != 4 {
				t.Fatalf("%s: the answer is %v", step, doc)
			}
		}

		// The list of a version, newest first.
		doc, all := list("the promotions of a version", records+"/1.0.0")
		window("the promotions of a version", doc, 6, 1000, 0)
		if got := column(all, "stage"); !slices.Equal(got, []string{"DEV", "QA", "DEV", "PROD", "QA", "DEV"}) {
			t.Fatalf("the stages are %q", got)
		}
		if got := column(all, "status"); !slices.Equal(got, []string{"FAILED", "COMPLETED", "COMPLETED", "COMPLETED", "COMPLETED", "COMPLETED"}) {
			t.Fatalf("the statuses are %q", got)
		}
		newest := all[1]
		at := time.UnixMilli(created[4]).UTC().Format(wireTime)
		if want := map[string]any{
			"status": "COMPLETED", "repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"environment": "QA", "stage": "QA", "source_environment": "DEV", "service_id": instanceID, "created_by": "admin",
			"created": at, "created_millis": float64(created[4]),
		}; !reflect.DeepEqual(newest, want) {
			t.Fatalf("an entry is %v, want %v", newest, want)
		}
		if _, withMessages := all[0]["messages"]; withMessages {
			t.Fatalf("an entry carries messages nobody asked for: %v", all[0])
		}
		_, withMessages := list("with the messages", records+"/1.0.0?include=messages")
		if messageOf(withMessages[0]) != badStrategy || messageOf(withMessages[1]) != "" {
			t.Fatalf("the messages are %v and %v", withMessages[0]["messages"], withMessages[1]["messages"])
		}

		// Pages, filters and orders.
		doc, page := list("the first page", records+"/1.0.0?limit=2")
		window("the first page", doc, 6, 2, 0)
		if got := column(page, "stage"); !slices.Equal(got, []string{"DEV", "QA"}) {
			t.Fatalf("the first page is %q", got)
		}
		doc, page = list("the last page", records+"/1.0.0?limit=4&offset=4")
		window("the last page", doc, 6, 4, 4)
		if got := column(page, "stage"); !slices.Equal(got, []string{"QA", "DEV"}) {
			t.Fatalf("the last page is %q", got)
		}
		doc, page = list("a filter", records+"/1.0.0?filter_by=PR*")
		window("a filter", doc, 1, 1000, 0)
		if got := column(page, "stage"); !slices.Equal(got, []string{"PROD"}) {
			t.Fatalf("the filter keeps %q", got)
		}
		_, page = list("a filter in another letter case", records+"/1.0.0?filter_by=pr")
		if len(page) != 0 {
			t.Fatalf("a filter in another letter case keeps %v", page)
		}
		_, page = list("by stage", records+"/1.0.0?order_by=stage&order_asc=true")
		if got := column(page, "stage"); !slices.Equal(got, []string{"DEV", "DEV", "DEV", "PROD", "QA", "QA"}) {
			t.Fatalf("by stage: %q", got)
		}
		_, page = list("oldest first", records+"/1.0.0?order_by=created_millis&order_asc=true&limit=1")
		if len(page) != 1 || page[0]["created_millis"] != float64(created[0]) {
			t.Fatalf("oldest first: %v", page)
		}
		const orders = "Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage"
		w.refused("an order that is none", w.get("admin", records+"/1.0.0?order_by=size"), http.StatusBadRequest,
			"Bad request: [`"+orders+"}`]")
		w.refused("the version as the order of a version's list", w.get("admin", records+"/1.0.0?order_by=release_bundle_version"),
			http.StatusBadRequest, "Bad request: [`"+orders+"}`]")
		w.refused("an order that is none, by name", w.get("admin", records+"?order_by=size"), http.StatusBadRequest,
			"Bad request: [`"+orders+", release_bundle_version}`]")

		// The list of a name holds every version's.
		doc, page = list("the promotions of a name", records+"?order_by=release_bundle_version&order_asc=true")
		window("the promotions of a name", doc, 7, 1000, 0)
		if got := column(page, "release_bundle_version"); !slices.Equal(got, []string{"1.0.0", "1.0.0", "1.0.0", "1.0.0", "1.0.0", "1.0.0", "2.0.0"}) {
			t.Fatalf("the promotions of a name: %q", got)
		}
		doc, page = list("the newest of a name", records+"?limit=1")
		window("the newest of a name", doc, 7, 1, 0)
		if len(page) != 1 || page[0]["created_millis"] != float64(other) || page[0]["release_bundle_version"] != "2.0.0" {
			t.Fatalf("the newest of a name: %v", page)
		}
		doc, page = list("an unknown name", promotionRoute+"/records/nothing")
		window("an unknown name", doc, 0, 1000, 0)
		if len(page) != 0 {
			t.Fatalf("an unknown name: %v", page)
		}
		doc, page = list("a version without a promotion", promotionRoute+"/records/app/9.9.9")
		window("a version without a promotion", doc, 0, 1000, 0)
		if len(page) != 0 {
			t.Fatalf("a version without a promotion: %v", page)
		}

		// One promotion: its files and its status.
		one := func(route string, k model.VersionKey, created string) string {
			return promotionRoute + "/" + route + "/" + k.Name + "/" + k.Version + "/" + created
		}
		failedAt := strconv.FormatInt(int64(all[0]["created_millis"].(float64)), 10)
		step := "the files of a promotion"
		rec := w.get("admin", one("records", k, strconv.FormatInt(created[0], 10)))
		if strings.Contains(rec.Body.String(), "xray_retrieval_status") {
			t.Fatalf("%s carries the scan status: %s", step, rec.Body)
		}
		details := w.object(step, rec)
		files := entries(t, step, details, "artifacts")
		delete(details, "artifacts")
		if want := map[string]any{
			"environment": "DEV", "stage": "DEV", "created_by": "admin",
			"created": time.UnixMilli(created[0]).UTC().Format(wireTime), "created_millis": float64(created[0]),
		}; !reflect.DeepEqual(details, want) {
			t.Fatalf("%s: %v, want %v", step, details, want)
		}
		wantFiles := []map[string]any{
			{"path": "dev-local/app/a.txt", "checksum": sum("a"), "package_type": "generic"},
			{"path": "dev-local/app/b.txt", "checksum": sum("b"), "package_type": "generic"},
			{"path": "dev-two/app/a.txt", "checksum": sum("a"), "package_type": "generic"},
			{"path": "dev-two/app/b.txt", "checksum": sum("b"), "package_type": "generic"},
		}
		if !reflect.DeepEqual(files, wantFiles) {
			t.Fatalf("%s: %v, want %v", step, files, wantFiles)
		}
		failedFiles := w.object("the files of a failed promotion", w.get("admin", one("records", k, failedAt)))
		if got := entries(t, "the files of a failed promotion", failedFiles, "artifacts"); len(got) != 0 {
			t.Fatalf("a failed promotion lists %v", got)
		}
		if got := strings.TrimSpace(w.must(w.get("admin", one("statuses", k, strconv.FormatInt(created[0], 10))), http.StatusOK).Body.String()); got != `{"status":"COMPLETED"}` {
			t.Fatalf("the status of a promotion is %s", got)
		}
		failedStatus := w.object("the status of a failed promotion", w.get("admin", one("statuses", k, failedAt)))
		if want := map[string]any{"status": "FAILED", "messages": []any{map[string]any{"text": badStrategy}}}; !reflect.DeepEqual(failedStatus, want) {
			t.Fatalf("the status of a failed promotion is %v, want %v", failedStatus, want)
		}
		unknown := global("app", "9.9.9")
		w.refused("the files of an unknown promotion", w.get("admin", one("records", k, "1")), http.StatusNotFound,
			"Promotion record not found, repository: release-bundles-v2, name: app, version: 1.0.0, created: 1")
		w.refused("the files of a promotion of an unknown version", w.get("admin", one("records", unknown, "1")), http.StatusNotFound,
			"Promotion record not found, repository: release-bundles-v2, name: app, version: 9.9.9, created: 1")
		w.refused("the status of an unknown promotion", w.get("admin", one("statuses", k, "1")), http.StatusNotFound,
			"No audit record was found")
		w.refused("the status of a promotion of an unknown version", w.get("admin", one("statuses", unknown, "1")), http.StatusNotFound,
			"Record not found, repository: release-bundles-v2, name: app, version: 9.9.9")
		for _, route := range []string{"records", "statuses"} {
			for _, created := range []string{"soon", "1.5", "12x"} {
				w.refused("a creation time that is no number, "+route, w.get("admin", one(route, k, created)), http.StatusNotFound, "Not Found")
			}
		}

		// The versions at a stage and the promotions at a path.
		step = "the versions at a stage"
		rec = w.get("admin", promotionRoute+"/release-bundles-by-environment/DEV")
		if strings.Contains(rec.Body.String(), "xray_retrieval_status") {
			t.Fatalf("%s carries the scan status: %s", step, rec.Body)
		}
		atStage := entries(t, step, w.object(step, rec), "promotions")
		if want := []map[string]any{{
			"repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "2.0.0",
			"environment": "DEV", "stage": "DEV", "created": time.UnixMilli(other).UTC().Format(wireTime),
			"created_millis": float64(other), "created_by": "admin", "project_key": "default",
		}}; !reflect.DeepEqual(atStage, want) {
			t.Fatalf("%s: %v, want %v", step, atStage, want)
		}
		w.wantOpen("the versions at QA", "admin", "release-bundles-by-environment/QA", 1, "app/1.0.0")
		w.wantOpen("the versions at QA, past them", "admin", "release-bundles-by-environment/QA?offset=3", 3)
		w.wantOpen("the versions at a stage nothing is at", "admin", "release-bundles-by-environment/PROD", 0)
		w.wantOpen("the versions at an unknown stage", "admin", "release-bundles-by-environment/NOPE", 0)
		w.wantOpen("the versions at a stage in another letter case", "admin", "release-bundles-by-environment/qa", 0)
		const positive = "Bad request: [`limit must be a positive number`]"
		w.refused("a limit of 0 at a stage", w.get("admin", promotionRoute+"/release-bundles-by-environment/QA?limit=0"),
			http.StatusBadRequest, positive)
		w.refused("a limit of 0 at a path", w.get("admin", promotionRoute+"/dev-local/app/a.txt?limit=0"), http.StatusBadRequest, positive)

		step = "the promotions at a path"
		rec = w.get("admin", promotionRoute+"/dev-local/app/b.txt?limit=1")
		if strings.Contains(rec.Body.String(), "xray_retrieval_status") {
			t.Fatalf("%s carries the scan status: %s", step, rec.Body)
		}
		atPath := entries(t, step, w.object(step, rec), "promotions")
		if want := []map[string]any{{
			"repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"environment": "DEV", "stage": "DEV", "created": time.UnixMilli(created[3]).UTC().Format(wireTime),
			"created_millis": float64(created[3]), "created_by": "admin", "project_key": "default",
		}}; !reflect.DeepEqual(atPath, want) {
			t.Fatalf("%s: %v, want %v", step, atPath, want)
		}
		w.wantOpen("every promotion at a path", "admin", "dev-local/app/a.txt", 3, "app/2.0.0", "app/1.0.0", "app/1.0.0")
		w.wantOpen("the second page at a path", "admin", "dev-local/app/a.txt?offset=2&limit=5", 3, "app/1.0.0")
		w.wantOpen("an escaped path", "admin", "dev-local%2Fapp%2Fa.txt?limit=1", 1, "app/2.0.0")
		w.wantOpen("an unknown path", "admin", "dev-local/app/nothing.txt", 0)
		w.wantOpen("a folder", "admin", "dev-local/app", 0)
		w.wantOpen("a repository", "admin", "dev-local", 0)
		w.wantOpen("the source path", "admin", "libs-local/app/a.txt", 0)
	})
}

// TestAccPromotePermissions: a promotion needs Read and distribute on the
// bundle, write and annotate on every target path and delete on a target
// path whose content it replaces; Create on the bundle is not enough.
// Without one the answer is 403 and nothing is placed. A caller without
// Read gets the same 403 for a version that exists and one that does not,
// on the promotion and on the four reads that name a bundle, also while a
// caller with Read asks for the same. The two reads
// that name none refuse no signed-in caller: they list, and page over, the
// bundles the caller may read.
func TestAccPromotePermissions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		other := w.version("other", "1.0.0", "libs-local/app/a.txt")
		missing := global("app", "9.9.9")
		bundle := func(name, include string, actions accessapi.Actions) {
			w.grant(name+"-bundles-"+strings.Trim(include, "/*"), accessapi.ResourceReleaseBundle, storing, include, name, actions)
		}
		target := func(name, repository string, actions accessapi.Actions) {
			w.grant(name+"-on-"+repository, accessapi.ResourceArtifact, repository, "**", name, actions)
		}
		const (
			read       = accessapi.ActionRead
			write      = accessapi.ActionWrite
			annotate   = accessapi.ActionAnnotate
			remove     = accessapi.ActionDelete
			distribute = accessapi.ActionExecute
		)
		for _, name := range []string{"stranger", "creator", "half", "loose", "careful", "promoter"} {
			w.user(name)
		}
		// stranger holds every right on the targets and none on bundles.
		for _, repository := range []string{"dev-local", "dev-two", "qa-local", "prod-local"} {
			target("stranger", repository, read|write|annotate|remove)
		}
		// creator may read and create bundles, and not distribute them.
		bundle("creator", "**", read|write|annotate|remove)
		target("creator", "dev-local", read|write|annotate|remove)
		target("creator", "dev-two", read|write|annotate|remove)
		// half may promote, and write one of the two repositories of DEV.
		bundle("half", "app/**", read|distribute)
		target("half", "dev-local", write|annotate)
		// loose may write both and annotate one.
		bundle("loose", "**", read|distribute)
		target("loose", "dev-local", write|annotate)
		target("loose", "dev-two", write)
		// careful may write and annotate qa-local, and replace nothing.
		bundle("careful", "**", read|distribute)
		target("careful", "qa-local", write|annotate)
		// promoter holds what a promotion needs, and delete on qa-local.
		bundle("promoter", "**", read|distribute)
		target("promoter", "dev-local", write|annotate)
		target("promoter", "dev-two", write|annotate)
		target("promoter", "qa-local", write|annotate|remove)

		nothing := func(step string, promotions int) {
			t.Helper()
			for _, repository := range []string{"dev-local", "dev-two", "qa-local"} {
				w.wantTree(step, repository)
			}
			if got := len(w.records(k)); got != promotions {
				t.Fatalf("%s: %d promotions are recorded, want %d", step, got, promotions)
			}
		}
		const (
			noRead       = "No permission to read a Release Bundle in path: release-bundles-v2/app"
			noDistribute = "No permission to distribute a Release Bundle in path: release-bundles-v2/app"
		)
		// together sends, for the callers without and with Read at the same
		// time, one request for the version that exists and then one for
		// the version that does not: the answers by caller, in that order.
		// What one caller may see must not reach the other's answer.
		together := func(send func(user string, version model.VersionKey) *httptest.ResponseRecorder) map[string][]*httptest.ResponseRecorder {
			var stranger, creator []*httptest.ResponseRecorder
			var wg sync.WaitGroup
			for user, answers := range map[string]*[]*httptest.ResponseRecorder{"stranger": &stranger, "creator": &creator} {
				wg.Go(func() { *answers = append(*answers, send(user, k), send(user, missing)) })
			}
			wg.Wait()
			return map[string][]*httptest.ResponseRecorder{"stranger": stranger, "creator": creator}
		}
		versions := []string{"a version that exists", "a version that does not"}
		for _, mode := range []string{"async=false", ""} {
			answers := together(func(user string, version model.VersionKey) *httptest.ResponseRecorder {
				return w.promote(user, version, mode, `{"stage":"DEV"}`)
			})
			unknown := together(func(user string, version model.VersionKey) *httptest.ResponseRecorder {
				return w.promote(user, version, mode, `{"stage":"NOPE"}`, "X-JFrog-Signing-Key-Name", "nope")
			})
			for i, name := range versions {
				w.refused("no Read, "+name, answers["stranger"][i], http.StatusForbidden, noRead)
				w.refused("no distribute, "+name, answers["creator"][i], http.StatusForbidden, noDistribute)
				w.refused("no Read, an unknown stage and key pair, "+name, unknown["stranger"][i], http.StatusForbidden, noRead)
				w.refused("no distribute, an unknown stage and key pair, "+name, unknown["creator"][i], http.StatusForbidden, noDistribute)
			}
		}
		if rec := w.promote("", k, "async=false", `{"stage":"DEV"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("a promotion without credentials: %d %s", rec.Code, rec.Body)
		}
		nothing("after the refusals on the bundle", 0)

		// The four reads that name a bundle.
		_, done := w.promotion("the administrator's promotion", w.promote("admin", k, "async=false", `{"stage":"PROD"}`), http.StatusCreated)
		millis := strconv.FormatInt(done, 10)
		for _, route := range []string{
			"/records/app", "/records/app/%s", "/records/app/%s/" + millis, "/statuses/app/%s/" + millis,
			"/records/app/%s/soon", "/statuses/app/%s/soon",
		} {
			at := func(version model.VersionKey) string {
				if strings.Contains(route, "%s") {
					return promotionRoute + fmt.Sprintf(route, version.Version)
				}
				return promotionRoute + route
			}
			answers := together(func(user string, version model.VersionKey) *httptest.ResponseRecorder {
				return w.get(user, at(version))
			})
			for i, version := range []model.VersionKey{k, missing} {
				if rec := answers["stranger"][i]; rec.Code != http.StatusForbidden {
					t.Fatalf("GET %s without Read: %d %s", at(version), rec.Code, rec.Body)
				}
				if rec := answers["creator"][i]; rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
					t.Fatalf("GET %s with Read: %d %s", at(version), rec.Code, rec.Body)
				}
				if rec := w.get("", at(version)); rec.Code != http.StatusUnauthorized {
					t.Fatalf("GET %s without credentials: %d %s", at(version), rec.Code, rec.Body)
				}
			}
			if exists, not := message(t, answers["stranger"][0]), message(t, answers["stranger"][1]); exists != not {
				t.Fatalf("GET %s without Read tells a version that exists from one that does not: %q and %q", route, exists, not)
			}
		}

		// The rights on the target paths.
		w.refused("no write on one target", w.promote("half", k, "async=false", `{"stage":"DEV"}`), http.StatusForbidden,
			"No permission to write an artifact in path: dev-two/app/a.txt")
		nothing("no write on one target", 2)
		w.refused("no annotate on one target", w.promote("loose", k, "async=false", `{"stage":"DEV"}`), http.StatusForbidden,
			"Promotion blocked: user 'loose' lacks ANNOTATE permission on 'dev-two/app/a.txt'. Existing artifact properties would be cleared. "+
				"Grant ANNOTATE permission or use an account with sufficient privileges.")
		nothing("no annotate on one target", 3)
		w.promoted("write and annotate on the one target named", w.promote("half", k, "async=false",
			`{"stage":"DEV","included_repository_keys":["dev-local"]}`), http.StatusCreated, k, "DEV", "PROD", "dev-local")
		w.wantTree("write and annotate on the one target named", "dev-local", "app/a.txt", "a")
		w.wantTree("write and annotate on the one target named", "dev-two")

		w.put("qa-local/app/a.txt", "other")
		w.refused("no delete on content to replace", w.promote("careful", k, "async=false", `{"stage":"QA","overwrite_strategy":"all"}`),
			http.StatusForbidden, "No permission to overwrite an artifact in path: qa-local/app/a.txt")
		w.wantTree("no delete on content to replace", "qa-local", "app/a.txt", "other")
		w.refused("no delete, and a strategy that keeps the content", w.promote("careful", k, "async=false", `{"stage":"QA"}`),
			http.StatusConflict, "Target artifact already exists, path: qa-local/app/a.txt"+disabledAt)
		w.promoted("delete on content to replace", w.promote("promoter", k, "async=false", `{"stage":"QA","overwrite_strategy":"all"}`),
			http.StatusCreated, k, "QA", "DEV", "qa-local")
		w.wantTree("delete on content to replace", "qa-local", "app/a.txt", "a")
		w.promoted("every right", w.promote("promoter", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "QA", "dev-local", "dev-two")
		w.wantTree("every right", "dev-two", "app/a.txt", "a")
		// The same content is there: nothing is replaced, so delete is not
		// asked.
		w.promoted("the same content without delete", w.promote("careful", k, "async=false", `{"stage":"QA","overwrite_strategy":"all"}`),
			http.StatusCreated, k, "QA", "DEV", "qa-local")

		// The two reads that name no bundle: half may read app alone.
		w.promoted("the other version", w.promote("admin", other, "async=false", `{"stage":"QA"}`), http.StatusCreated,
			other, "QA", "", "qa-local")
		for _, path := range []string{"release-bundles-by-environment/QA", "qa-local/app/a.txt"} {
			if got, _ := w.open("the administrator at "+path, "admin", path); !slices.Contains(got, "app/1.0.0") || !slices.Contains(got, "other/1.0.0") {
				t.Fatalf("the administrator at %s: %q", path, got)
			}
			got, offset := w.open("one of two bundles at "+path, "half", path)
			if len(got) == 0 || offset != len(got) || slices.ContainsFunc(got, func(v string) bool { return v != "app/1.0.0" }) {
				t.Fatalf("one of two bundles at %s: %q with offset %d", path, got, offset)
			}
			w.wantOpen("one of two bundles, past them, at "+path, "half", path+"?offset="+strconv.Itoa(len(got)), len(got))
			w.wantOpen("one of two bundles, the first entry, at "+path, "half", path+"?limit=1", 1, "app/1.0.0")
			w.wantOpen("neither bundle at "+path, "stranger", path, 0)
			if rec := w.get("", promotionRoute+"/"+path); rec.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s without credentials: %d %s", path, rec.Code, rec.Body)
			}
		}
		w.wantOpen("one of two bundles at a stage", "half", "release-bundles-by-environment/QA", 1, "app/1.0.0")
		w.wantOpen("one of two bundles at a stage, from 1", "half", "release-bundles-by-environment/QA?offset=1", 1)
	})
}

// many is the paths of n files in libs-local, each holding its own path.
func (w *world) many(n int) []string {
	w.t.Helper()
	paths := make([]string, 0, n)
	for i := range n {
		p := fmt.Sprintf("many/f-%03d.txt", i)
		w.put("libs-local/"+p, p)
		paths = append(paths, "libs-local/"+p)
	}
	return paths
}

// TestAccPromoteFailureAndResume: a promotion's work that is interrupted
// after its first batch completes on its next run without placing a file
// twice, and a failure during placement leaves a FAILED record with a
// message, none of the promotion's files and the version at the stage it
// had.
func TestAccPromoteFailureAndResume(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w, items := faulty(t, st)
		// Three files more than one batch.
		const count = lifecycle.DefaultBatch + 3
		paths := w.many(count)
		k := w.version("big", "1.0.0", paths...)
		all := make([]string, 0, 2*count)
		for _, p := range paths {
			p = strings.TrimPrefix(p, "libs-local/")
			all = append(all, p, p)
		}
		// after fails the puts into repository once limit of them are in,
		// with err.
		after := func(repository string, limit int, err error) func(artifactsapi.BundlePut) error {
			seen := 0
			return func(p artifactsapi.BundlePut) error {
				if p.Repository != repository {
					return nil
				}
				if seen++; seen > limit {
					return err
				}
				return nil
			}
		}

		// The fault is the first put of the second batch, so no put that
		// succeeded is rolled back and the count of puts is the count of
		// files placed.
		items.arm(after("prod-local", lifecycle.DefaultBatch, errors.New("the store is away")))
		millis := w.promoted("a promotion whose work is interrupted", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK,
			k, "PROD", "", "prod-local")
		if n, err := w.queue.RunDue(t.Context(), lifecycle.PromoteKind); err != nil || n != 1 {
			t.Fatalf("the first run: %d runs, %v", n, err)
		}
		w.wantPromotion("after the interrupted run", k, millis, "STARTED")
		if got := len(w.tree("prod-local")); got != lifecycle.DefaultBatch {
			t.Fatalf("after the interrupted run prod-local holds %d files, want %d", got, lifecycle.DefaultBatch)
		}
		if stage, _ := w.current(k); stage != "" {
			t.Fatalf("after the interrupted run the version is at %q", stage)
		}
		items.arm(nil)
		if err := w.queue.EnqueueNow(t.Context(), lifecycle.PromoteKind, lifecycle.Key(k, time.UnixMilli(millis).UTC()), nil); err != nil {
			t.Fatal(err)
		}
		w.drainPromotions()
		w.wantPromotion("after the second run", k, millis, "COMPLETED")
		w.wantTree("after the second run", "prod-local", all...)
		if got := len(w.placed(k, millis)); got != count {
			t.Fatalf("the promotion lists %d files, want %d", got, count)
		}
		for _, p := range paths {
			at := "prod-local/" + strings.TrimPrefix(p, "libs-local/")
			if items.puts[at] != 1 {
				t.Fatalf("%s was put %d times", at, items.puts[at])
			}
		}
		if stage, release := w.current(k); stage != "PROD" || release != "RELEASED" {
			t.Fatalf("after the second run the version is at %q, %s", stage, release)
		}

		// A failure no retry clears, in the second batch, of a request
		// that waits and of one that does not.
		for _, mode := range []string{"async=false", ""} {
			items.arm(after("qa-local", lifecycle.DefaultBatch+1, fmt.Errorf("the content of the file: %w", artifactsapi.ErrNoContent)))
			rec := w.promote("admin", k, mode, `{"stage":"QA"}`)
			if mode == "" {
				w.promoted("a promotion that fails, not waiting", rec, http.StatusOK, k, "QA", "PROD", "qa-local")
				w.drainPromotions()
			} else if rec.Code != http.StatusConflict {
				t.Fatalf("a promotion that fails, waiting: %d %s", rec.Code, rec.Body)
			}
			items.arm(nil)
			newest := w.records(k)[0]
			text := messageOf(newest)
			if newest["status"] != "FAILED" || !strings.Contains(text, "qa-local/many/f-") || !strings.Contains(text, artifactsapi.ErrNoContent.Error()) {
				t.Fatalf("the failed promotion is %v", newest)
			}
			if mode != "" && message(t, rec) != text {
				t.Fatalf("the answer is %q, the record's message %q", message(t, rec), text)
			}
			failedAt := int64(newest["created_millis"].(float64))
			if got := w.placed(k, failedAt); len(got) != 0 {
				t.Fatalf("the failed promotion lists %q", got)
			}
			w.wantTree("after the failure", "qa-local")
			w.wantTree("after the failure", "prod-local", all...)
			if stage, release := w.current(k); stage != "PROD" || release != "RELEASED" {
				t.Fatalf("after the failure the version is at %q, %s", stage, release)
			}
			w.wantOpen("the versions at QA after the failure", "admin", "release-bundles-by-environment/QA", 0)
		}
		w.promoted("the next promotion", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "PROD", "qa-local")
		w.wantTree("the next promotion", "qa-local", all...)
	})
}

// TestAccPromoteAfterSourceDeleted: a promotion places the version's
// content, not the source's: after the source files are deleted it has the
// same result.
func TestAccPromoteAfterSourceDeleted(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		w.setProperty("libs-local/app/a.txt", "team", "core")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		w.remove("libs-local/app/a.txt")
		w.put("libs-local/app/b.txt", "changed since")
		w.promoted("after the sources changed", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "", "qa-local")
		w.wantTree("after the sources changed", "qa-local", "app/a.txt", "a", "app/b.txt", "b")
		if got := w.properties("qa-local", "app/a.txt"); !reflect.DeepEqual(got, map[string][]string{"team": {"core"}}) {
			t.Fatalf("qa-local/app/a.txt has the properties %v", got)
		}
		w.wantTree("the source", "libs-local", "app/b.txt", "changed since")
	})
}

// TestAccPromoteFinalizesDraft: a promotion makes a draft final, signed
// with the pair the request names or else the draft's own, and promotes it,
// also when the draft's copy has not run by the time the request is
// answered. A draft whose promotion is refused for its stage or for
// content at a target is final all the same.
func TestAccPromoteFinalizesDraft(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.pair("draft-pair")
		w.pair("request-pair")
		w.put("libs-local/app/a.txt", "a")
		draft := func(version string, headers ...string) model.VersionKey {
			t.Helper()
			k := global("app", version)
			w.draftCreated("the draft "+version, w.create("admin", "async=false",
				drafted(fromArtifacts("app", version, named("libs-local/app/a.txt")...)), headers...), http.StatusCreated, k)
			return k
		}
		keyName := func(k model.VersionKey, millis int64) string {
			t.Helper()
			p, err := w.rel.Promotions().Get(t.Context(), k, time.UnixMilli(millis).UTC())
			if err != nil {
				t.Fatal(err)
			}
			return p.KeyName
		}

		// A request that waits.
		k := draft("1.0.0")
		millis := w.promoted("a draft, waiting", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		w.wantState("a draft, waiting", k, "COMPLETED")
		w.signedBy(k, model.DefaultKeyName)
		w.wantTree("a draft, waiting", "dev-local", "app/a.txt", "a")
		if got := keyName(k, millis); got != model.DefaultKeyName {
			t.Fatalf("the promotion names the key pair %q", got)
		}
		w.drain()
		w.wantState("after the queue's copy", k, "COMPLETED")

		// The draft's own pair, and the request's.
		k = draft("2.0.0", "X-JFrog-Signing-Key-Name", "draft-pair")
		millis = w.promoted("a draft with its own pair", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "", "qa-local")
		w.signedBy(k, "draft-pair")
		if got := keyName(k, millis); got != "draft-pair" {
			t.Fatalf("the promotion names the key pair %q, the statement is signed with draft-pair", got)
		}
		k = draft("3.0.0", "X-JFrog-Signing-Key-Name", "draft-pair")
		millis = w.promoted("a draft and a request with a pair", w.promote("admin", k, "async=false", `{"stage":"QA"}`,
			"X-JFrog-Signing-Key-Name", "request-pair"), http.StatusCreated, k, "QA", "", "qa-local")
		w.signedBy(k, "request-pair")
		if got := keyName(k, millis); got != "request-pair" {
			t.Fatalf("the promotion names the key pair %q", got)
		}

		// A request that does not wait, with the queue held back until it
		// is answered: the draft is final at once, and the promotion's work
		// finishes its copy.
		k = draft("4.0.0")
		millis = w.promoted("a draft, not waiting", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK,
			k, "PROD", "", "prod-local")
		w.wantState("a draft, before the work", k, "STARTED")
		w.wantPromotion("a draft, before the work", k, millis, "STARTED")
		w.wantTree("a draft, before the work", "prod-local")
		w.drainPromotions()
		w.wantState("a draft, after the promotion's work", k, "COMPLETED")
		w.wantPromotion("a draft, after the promotion's work", k, millis, "COMPLETED")
		w.wantTree("a draft, after the promotion's work", "prod-local", "app/a.txt", "a")
		w.drain()
		w.wantState("a draft, after the queue's copy", k, "COMPLETED")

		// The copy first, then the promotion.
		k = draft("5.0.0")
		millis = w.promoted("a draft, not waiting, the copy first", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK,
			k, "PROD", "", "prod-local")
		w.drain()
		w.wantState("after the copy", k, "COMPLETED")
		w.wantPromotion("after the copy", k, millis, "STARTED")
		w.drainPromotions()
		w.wantPromotion("after the promotion's work", k, millis, "COMPLETED")

		// Refused promotions leave the draft final.
		k = draft("6.0.0")
		w.refused("a draft to a stage outside the lifecycle", w.promote("admin", k, "async=false", `{"stage":"NOPE"}`),
			http.StatusBadRequest, "Stage: NOPE is not a part of project: default lifecycle")
		w.drain()
		w.wantState("a draft refused for its stage", k, "COMPLETED")
		if got := w.statuses(k); len(got) != 0 {
			t.Fatalf("a draft refused for its stage has the promotions %q", got)
		}
		w.put("libs-local/other/a.txt", "a")
		conflicting := global("other", "1.0.0")
		w.draftCreated("the draft of other", w.create("admin", "async=false",
			drafted(fromArtifacts("other", "1.0.0", named("libs-local/other/a.txt")...))), http.StatusCreated, conflicting)
		w.put("qa-local/other/a.txt", "not a")
		w.refused("a draft with a conflict", w.promote("admin", conflicting, "async=false", `{"stage":"QA"}`), http.StatusConflict,
			"Target artifact already exists, path: qa-local/other/a.txt"+disabledAt)
		w.drain()
		w.wantState("a draft refused for a conflict", conflicting, "COMPLETED")
		if got := w.statuses(conflicting); !slices.Equal(got, []string{"FAILED"}) {
			t.Fatalf("a draft refused for a conflict has the promotions %q", got)
		}
		w.refused("a draft with an unknown pair", w.promote("admin", draft("7.0.0"), "async=false", `{"stage":"DEV"}`,
			"X-JFrog-Signing-Key-Name", "nope"), http.StatusNotFound, "Key-pair nope not found")
		w.wantState("a draft refused for its key pair", global("app", "7.0.0"), "DRAFT")
	})
}

// TestAccPromoteDraftSnapshotFailure: a draft whose copy fails after the
// promotion made it final ends FAILED, with a FAILED promotion and no
// placed file.
func TestAccPromoteDraftSnapshotFailure(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w, items := faulty(t, st)
		w.put("libs-local/app/a.txt", "a")
		// lost fails the copy of a version's files into its folder, as a
		// blob store that lost the content does; the signed statement is
		// still written.
		lost := func(p artifactsapi.BundlePut) error {
			if p.Repository == storing && !strings.HasSuffix(p.Path, "/"+model.ManifestName) {
				return fmt.Errorf("the content of %s: %w", p.Path, artifactsapi.ErrNoContent)
			}
			return nil
		}
		for version, mode := range map[string]string{"1.0.0": "async=false", "2.0.0": ""} {
			k := global("app", version)
			w.draftCreated("the draft "+version, w.create("admin", "async=false",
				drafted(fromArtifacts("app", version, named("libs-local/app/a.txt")...))), http.StatusCreated, k)
			items.arm(lost)
			rec := w.promote("admin", k, mode, `{"stage":"DEV"}`)
			if mode == "" {
				w.promoted("a draft whose copy fails, not waiting", rec, http.StatusOK, k, "DEV", "", "dev-local", "dev-two")
				w.drainPromotions()
			} else if rec.Code != http.StatusConflict {
				t.Fatalf("a draft whose copy fails, waiting: %d %s", rec.Code, rec.Body)
			}
			items.arm(nil)
			w.drain()
			status := w.object("the status of the version", w.status("admin", "app", version, ""))
			if status["status"] != "FAILED" {
				t.Fatalf("the version %s is %v", version, status)
			}
			records := w.records(k)
			if len(records) != 1 || records[0]["status"] != "FAILED" || messageOf(records[0]) == "" {
				t.Fatalf("the promotions of %s are %v", version, records)
			}
			if mode != "" && message(t, rec) != messageOf(records[0]) {
				t.Fatalf("the answer is %q, the record's message %q", message(t, rec), messageOf(records[0]))
			}
			w.wantTree("a draft whose copy fails", "dev-local")
			w.wantTree("a draft whose copy fails", "dev-two")
			w.refused("a promotion of the failed version", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusBadRequest,
				"Invalid Release Bundle status: FAILED for promotion")
		}
	})
}
