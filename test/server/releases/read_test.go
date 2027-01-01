package releases_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	// wire is the form of a time in the Lifecycle answers.
	wire = "2006-01-02T15:04:05.000Z"

	noLimit   = "Bad request: [`The 'limit' parameter must be a positive number`]"
	overLimit = "Bad request: [`The 'limit' parameter must be less than or equal to 1000`]"
	noOffset  = "Bad request: [`The 'offset' parameter must be a positive number or zero`]"
)

// epoch is the creation time the read suites give their first version;
// tick(n) is n seconds after it, so the order of the versions by time is
// the suite's and not the clock's.
var epoch = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func tick(n int) time.Time { return epoch.Add(time.Duration(n) * time.Second) }

// user adds a user with the password "pw" who holds nothing.
func (w *world) user(name string) {
	w.t.Helper()
	if err := w.store.Users().Create(w.t.Context(), accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
		w.t.Fatal(err)
	}
}

// bundle creates name/version in the global storing repository from the
// files at paths, as releaser and to its end, and sets its creation time to
// tick(n).
func (w *world) bundle(name, version string, n int, paths ...string) model.VersionKey {
	w.t.Helper()
	k := global(name, version)
	w.created("the create of "+k.String(), w.create("releaser", "async=false", fromArtifacts(name, version, named(paths...)...)),
		http.StatusCreated, k)
	w.edit(k, func(v *model.Version) { v.Created = tick(n) })
	return k
}

// failed leaves a FAILED name/version behind, the create of a file that is
// not there, with its creation time at tick(n).
func (w *world) failed(name, version string, n int) model.VersionKey {
	w.t.Helper()
	k := global(name, version)
	w.refused("the failing create of "+k.String(),
		w.create("releaser", "async=false", fromArtifacts(name, version, named("libs-local/none/"+name+".txt")...)),
		http.StatusNotFound, "Release Bundle source artifact not found: libs-local:none/"+name+".txt")
	w.edit(k, func(v *model.Version) { v.Created = tick(n) })
	return k
}

// draft records a DRAFT name/version with files, created at tick(n). The
// record is written as a draft create writes it, without the document and
// the copies that go with it, which no read of these tests opens: so a
// test can give the draft files that no repository holds.
func (w *world) draft(name, version string, n int, files ...model.VersionFile) model.VersionKey {
	w.t.Helper()
	k := global(name, version)
	if err := w.rel.Versions().Create(w.t.Context(), model.Version{
		Key: k, Origin: model.BundleSource, Status: model.VersionDraft, KeyName: model.DefaultKeyName,
		ServiceID: instanceID, CreatedBy: "releaser", Created: tick(n), Updated: tick(n),
		ArtifactCount: len(files), ReleaseStatus: model.PreRelease,
	}); err != nil {
		w.t.Fatal(err)
	}
	if len(files) > 0 {
		if err := w.rel.VersionFiles().Add(w.t.Context(), k, files); err != nil {
			w.t.Fatal(err)
		}
	}
	return k
}

// edit changes the record of k.
func (w *world) edit(k model.VersionKey, change func(*model.Version)) {
	w.t.Helper()
	v, err := w.rel.Versions().Get(w.t.Context(), k)
	if err != nil {
		w.t.Fatal(err)
	}
	change(&v)
	if err := w.rel.Versions().Update(w.t.Context(), v); err != nil {
		w.t.Fatal(err)
	}
}

// get sends a GET as user.
func (w *world) get(user, path string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(http.MethodGet, path, user, "")
}

// object fails unless rec is 200 with a JSON object, and returns it.
func (w *world) object(step string, rec *httptest.ResponseRecorder) map[string]any {
	w.t.Helper()
	if rec.Code != http.StatusOK {
		w.t.Fatalf("%s: %d %s, want 200", step, rec.Code, rec.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		w.t.Fatalf("%s: decode %s: %v", step, rec.Body, err)
	}
	return doc
}

// entries is the objects of the list member of doc; a member that is
// absent or no list of objects fails the test.
func entries(t *testing.T, step string, doc map[string]any, member string) []map[string]any {
	t.Helper()
	list, ok := doc[member].([]any)
	if !ok {
		t.Fatalf("%s: %q of %v is no list", step, member, doc)
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		entry, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("%s: %v of %q is no object", step, e, member)
		}
		out = append(out, entry)
	}
	return out
}

// column is the text member of each entry; an entry without it gives "".
func column(list []map[string]any, member string) []string {
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, _ := e[member].(string)
		out = append(out, s)
	}
	return out
}

// members is the names of doc's members, in order.
func members(doc map[string]any) []string {
	out := make([]string, 0, len(doc))
	for k := range doc {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// page fails unless doc is a page of a list: its release_bundles have want
// in member, in that order, and its other members are exactly rest, as
// numbers.
func (w *world) page(step string, doc map[string]any, member string, want []string, rest map[string]int) {
	w.t.Helper()
	if got := column(entries(w.t, step, doc, "release_bundles"), member); !slices.Equal(got, want) {
		w.t.Fatalf("%s: %q, want %q", step, got, want)
	}
	if len(doc) != len(rest)+1 {
		w.t.Fatalf("%s: the answer has the members %q, want release_bundles and %v", step, members(doc), rest)
	}
	for name, n := range rest {
		if got, ok := doc[name].(float64); !ok || int(got) != n {
			w.t.Fatalf("%s: %s is %v, want %d", step, name, doc[name], n)
		}
	}
}

// versionsOf lists the versions of name as user with query, and fails
// unless the answer is 200.
func (w *world) versionsOf(step, user, name, query string) map[string]any {
	w.t.Helper()
	path := bundles + "/records/" + name
	if query != "" {
		path += "?" + query
	}
	return w.object(step, w.get(user, path))
}

// TestAccBundleV2ReadVersion: the record read answers the captured body,
// with the files in the order of the statement's subjects and each with
// the properties the version recorded. With a limit it answers one window
// of them, without one all of them, and total_artifacts_count is the whole
// version's in both. A version that is unknown and one that is FAILED are
// the 404 of a path that is not found; a window that is no window is
// refused; a version of a project is read by project or repository_key.
func TestAccBundleV2ReadVersion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.put("fed-local/web/c.txt", "gamma")
		w.must(w.send(http.MethodPut, "/artifactory/api/storage/libs-local/app/a.txt?properties=team=core", "admin", ""),
			http.StatusNoContent)
		app := w.bundle("app", "1.0.0", 0, "fed-local/web/c.txt", "libs-local/app/a.txt", "libs-local/app/b.txt")
		record := bundles + "/records/app/1.0.0"

		file := func(path, repository, content string, properties ...any) map[string]any {
			if properties == nil {
				properties = []any{}
			}
			return map[string]any{
				"path": path, "checksum": sum(content), "source_repository_key": repository,
				"package_type": "generic", "size": float64(len(content)), "properties": properties,
			}
		}
		c, a, b := file("web/c.txt", "fed-local", "gamma"),
			file("app/a.txt", "libs-local", "alpha", map[string]any{"key": "team", "values": []any{"core"}}),
			file("app/b.txt", "libs-local", "beta")
		want := func(step string, rec *httptest.ResponseRecorder, files ...map[string]any) {
			t.Helper()
			doc := w.object(step, rec)
			if got := entries(t, step, doc, "artifacts"); len(got)+len(files) != 0 && !reflect.DeepEqual(got, files) {
				t.Fatalf("%s: the files are %v, want %v", step, got, files)
			}
			delete(doc, "artifacts")
			if !reflect.DeepEqual(doc, map[string]any{
				"service_id": instanceID, "created_by": "releaser", "created": tick(0).Format(wire),
				"created_millis": float64(tick(0).UnixMilli()), "total_artifacts_count": float64(3),
			}) {
				t.Fatalf("%s: the answer is %s", step, rec.Body)
			}
		}
		want("the whole version", w.get("releaser", record), c, a, b)
		want("the whole version from the second file", w.get("releaser", record+"?offset=1"), a, b)
		want("a window", w.get("releaser", record+"?limit=1&offset=1"), a)
		want("the largest window", w.get("releaser", record+"?limit=1000"), c, a, b)
		want("a window past the files", w.get("releaser", record+"?limit=5&offset=3"))
		want("the whole version past the files", w.get("releaser", record+"?offset=7"))
		// The answer agrees with what was signed.
		if got, wantSubjects := subjects(w.statement(app)), []string{
			"artifacts/generic/web/c.txt fed-local " + sum("gamma"),
			"artifacts/generic/app/a.txt libs-local " + sum("alpha"),
			"artifacts/generic/app/b.txt libs-local " + sum("beta"),
		}; !slices.Equal(got, wantSubjects) {
			t.Fatalf("subjects %q, want %q", got, wantSubjects)
		}

		w.refused("a limit of 0", w.get("releaser", record+"?limit=0"), http.StatusBadRequest, noLimit)
		w.refused("a limit below 0", w.get("releaser", record+"?limit=-1"), http.StatusBadRequest, noLimit)
		// The one list whose limit has no upper bound, as captured.
		want("a limit above 1000", w.get("releaser", record+"?limit=1001"), c, a, b)
		want("a far larger limit from the second file", w.get("releaser", record+"?limit=2000000000&offset=1"), a, b)
		w.refused("an offset below 0", w.get("releaser", record+"?offset=-1"), http.StatusBadRequest, noOffset)

		bad := w.failed("app", "bad", 1)
		notFound := func(k model.VersionKey) string {
			return "Path not found: " + k.Repository + "/" + k.Name + "/" + k.Version + "/release-bundle.json.evd"
		}
		w.refused("an unknown version", w.get("releaser", bundles+"/records/app/9"), http.StatusNotFound, notFound(global("app", "9")))
		w.refused("an unknown name", w.get("releaser", bundles+"/records/none/1"), http.StatusNotFound, notFound(global("none", "1")))
		w.refused("a FAILED version", w.get("releaser", bundles+"/records/app/bad"), http.StatusNotFound, notFound(bad))

		w.project("alpha")
		const alphaRepo = "alpha-" + storing
		inAlpha := model.VersionKey{Repository: alphaRepo, Name: "app", Version: "1.0.0"}
		w.created("a create in a project", w.create("admin", "project=alpha&async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/b.txt")...)), http.StatusCreated, inAlpha)
		for _, query := range []string{"project=alpha", "repository_key=" + alphaRepo, "project=nowhere&repository_key=" + alphaRepo} {
			doc := w.object("the project's version with "+query, w.get("admin", record+"?"+query))
			if got := entries(t, query, doc, "artifacts"); len(got) != 1 || got[0]["path"] != "app/b.txt" || doc["created_by"] != "admin" {
				t.Fatalf("the project's version with %s is %v", query, doc)
			}
		}
		w.refused("a project without the version", w.get("admin", bundles+"/records/app/bad?project=alpha"), http.StatusNotFound,
			notFound(model.VersionKey{Repository: alphaRepo, Name: "app", Version: "bad"}))
	})
}

// TestAccBundleV2ListVersions: the versions of a name are listed newest
// first, FAILED ones among them, in windows the request cuts and with the
// total of what the filters keep. Each captured order, filter and refusal
// is here: the semantic order with the versions that are not semantic last
// both ways, the prefix a filter_by is, tags and release statuses in
// lists, and the messages and permissions include adds.
func TestAccBundleV2ListVersions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		const file = "libs-local/app/a.txt"
		w.bundle("app", "1.0.0", 0, file)
		w.bundle("app", "1.2.0-rc1", 1, file)
		w.bundle("app", "1.2.0", 2, file)
		w.bundle("app", "1.10.0", 3, file)
		two := global("app", "2")
		w.created("a create by the administrator", w.create("admin", "async=false", fromArtifacts("app", "2", named(file)...)),
			http.StatusCreated, two)
		w.edit(two, func(v *model.Version) { v.Created = tick(4) })
		w.bundle("app", "abc", 5, file)
		w.failed("app", "bad", 6)
		w.bundle("web", "1.0.0", 7, file)
		w.edit(global("app", "1.0.0"), func(v *model.Version) { v.Tag = "t" })
		w.edit(global("app", "1.2.0"), func(v *model.Version) {
			v.Tag, v.CurrentStage, v.CurrentPromotion = "rc-1", "QA", tick(10)
		})
		w.edit(global("app", "1.10.0"), func(v *model.Version) {
			v.Tag, v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "rc-2", "PROD", tick(20), model.Released
		})

		all := map[string]int{"total": 7, "limit": 1000, "offset": 0}
		count := func(n int) map[string]int { return map[string]int{"total": n, "limit": 1000, "offset": 0} }
		for _, c := range []struct {
			step, query string
			want        []string
			rest        map[string]int
		}{
			{"the default order", "", []string{"bad", "abc", "2", "1.10.0", "1.2.0", "1.2.0-rc1", "1.0.0"}, all},
			{"a window", "limit=2&offset=3", []string{"1.10.0", "1.2.0"}, map[string]int{"total": 7, "limit": 2, "offset": 3}},
			{"the last window", "limit=1000&offset=6", []string{"1.0.0"}, map[string]int{"total": 7, "limit": 1000, "offset": 6}},
			{"a window past the list", "offset=7", []string{}, map[string]int{"total": 7, "limit": 1000, "offset": 7}},
			{"oldest first", "order_by=created&order_asc=true", []string{"1.0.0", "1.2.0-rc1", "1.2.0", "1.10.0", "2", "abc", "bad"}, all},
			{
				"by version", "order_by=release_bundle_version&order_asc=true",
				[]string{"1.0.0", "1.10.0", "1.2.0", "1.2.0-rc1", "2", "abc", "bad"},
				all,
			},
			{
				"by version, downwards", "order_by=release_bundle_version",
				[]string{"bad", "abc", "2", "1.2.0-rc1", "1.2.0", "1.10.0", "1.0.0"},
				all,
			},
			{
				"the semantic order", "order_by=release_bundle_semver",
				[]string{"1.10.0", "1.2.0", "1.2.0-rc1", "1.0.0", "bad", "abc", "2"},
				all,
			},
			{
				"the semantic order, upwards", "order_by=release_bundle_semver&order_asc=true",
				[]string{"1.0.0", "1.2.0-rc1", "1.2.0", "1.10.0", "2", "abc", "bad"},
				all,
			},
			{
				"by creator", "order_by=created_by&order_asc=true",
				[]string{"2", "1.0.0", "1.10.0", "1.2.0", "1.2.0-rc1", "abc", "bad"},
				all,
			},
			{
				"by promotion, the versions never promoted last", "order_by=promotion_created",
				[]string{"1.10.0", "1.2.0", "1.0.0", "1.2.0-rc1", "2", "abc", "bad"},
				all,
			},
			{
				"by promotion upwards, the versions never promoted still last", "order_by=promotion_created&order_asc=true",
				[]string{"1.2.0", "1.10.0", "1.0.0", "1.2.0-rc1", "2", "abc", "bad"},
				all,
			},
			{"the start of a version", "filter_by=1.2", []string{"1.2.0", "1.2.0-rc1"}, count(2)},
			{"the start of a version before a star", "filter_by=1*", []string{"1.10.0", "1.2.0", "1.2.0-rc1", "1.0.0"}, count(4)},
			{"text inside a version", "filter_by=.2", []string{}, count(0)},
			{"text inside a version, in another case", "filter_by=RC", []string{}, count(0)},
			{"the start of a version, in another case", "filter_by=ABC", []string{}, count(0)},
			{"a star that is not at the end", "filter_by=*rc1", []string{}, count(0)},
			{"the start of a creator", "filter_by=adm", []string{"2"}, count(1)},
			{"a tag", "tag=rc-1", []string{"1.2.0"}, count(1)},
			{"a tag in another case", "tag=RC-1", []string{}, count(0)},
			{"the start of a tag before a star", "tag=rc-*", []string{"1.10.0", "1.2.0"}, count(2)},
			{"two tags", "tag=t,rc-2", []string{"1.10.0", "1.0.0"}, count(2)},
			{"a release status", "release_status=RELEASED", []string{"1.10.0"}, count(1)},
			{"a release status in another case", "release_status=released", []string{"1.10.0"}, count(1)},
			{
				"two release statuses", "release_status=RELEASED,PRE_RELEASE",
				[]string{"bad", "abc", "2", "1.10.0", "1.2.0", "1.2.0-rc1", "1.0.0"},
				all,
			},
			{"a release status no version has", "release_status=TRUSTED_RELEASE", []string{}, count(0)},
			{"a filter and a tag", "filter_by=1.&tag=rc-*&order_by=release_bundle_version&order_asc=true", []string{"1.10.0", "1.2.0"}, count(2)},
			{"an include that is not known", "include=nonsense", []string{"bad", "abc", "2", "1.10.0", "1.2.0", "1.2.0-rc1", "1.0.0"}, all},
		} {
			w.page(c.step, w.versionsOf(c.step, "releaser", "app", c.query), "release_bundle_version", c.want, c.rest)
		}
		w.page("a name without a version", w.versionsOf("a name without a version", "releaser", "none", ""),
			"release_bundle_version", []string{}, count(0))

		// The members of a row: tag and the current promotion's three only
		// where the version has them, and neither messages nor permissions
		// unless asked for.
		rows := entries(t, "rows", w.versionsOf("rows", "releaser", "app", ""), "release_bundles")
		promoted, plain, failed := rows[3], rows[1], rows[0]
		if !reflect.DeepEqual(promoted, map[string]any{
			"status": "COMPLETED", "repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "1.10.0",
			"service_id": instanceID, "created_by": "releaser", "created": tick(3).Format(wire), "draft": false,
			"release_status": "RELEASED", "tag": "rc-2", "current_environment": "PROD", "current_stage": "PROD",
			"current_promotion_created": tick(20).Format(wire),
		}) {
			t.Fatalf("the promoted version is listed as %v", promoted)
		}
		if !reflect.DeepEqual(plain, map[string]any{
			"status": "COMPLETED", "repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "abc",
			"service_id": instanceID, "created_by": "releaser", "created": tick(5).Format(wire), "draft": false,
			"release_status": "PRE_RELEASE",
		}) {
			t.Fatalf("the version without a tag is listed as %v", plain)
		}
		if failed["status"] != "FAILED" || failed["release_bundle_version"] != "bad" || len(failed) != len(plain) {
			t.Fatalf("the FAILED version is listed as %v", failed)
		}

		rows = entries(t, "messages", w.versionsOf("messages", "releaser", "app", "include=messages"), "release_bundles")
		if !reflect.DeepEqual(rows[0]["messages"], []any{
			map[string]any{"text": "Release Bundle source artifact not found: libs-local:none/app.txt"},
		}) {
			t.Fatalf("the FAILED version's messages are %v", rows[0]["messages"])
		}
		for _, row := range rows[1:] {
			if _, ok := row["messages"]; ok {
				t.Fatalf("a COMPLETED version has messages: %v", row)
			}
		}
		// releaser holds Read and Write on the bundles, which creates and
		// does not promote: promote is true exactly when distribute is. The
		// administrator holds everything.
		for user, may := range map[string]map[string]any{
			"releaser": {"create": true, "promote": false, "distribute": false, "delete": false, "annotate": false},
			"admin":    {"create": true, "promote": true, "distribute": true, "delete": true, "annotate": true},
		} {
			for _, row := range entries(t, user, w.versionsOf(user, user, "app", "include=messages,permissions"), "release_bundles") {
				if !reflect.DeepEqual(row["permissions"], may) {
					t.Fatalf("%s is told %v of %v, want %v", user, row["permissions"], row["release_bundle_version"], may)
				}
			}
		}

		list := bundles + "/records/app"
		for _, c := range []struct{ step, query, text string }{
			{"a limit of 0", "limit=0", noLimit},
			{"a limit below 0", "limit=-3", noLimit},
			{"a limit above 1000", "limit=1001", overLimit},
			{"an offset below 0", "offset=-1", noOffset},
			{
				"an order the list does not have", "order_by=size",
				"Bad request: [`Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}`]",
			},
			{
				"the order by name, which the groups have", "order_by=release_bundle_name",
				"Bad request: [`Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}`]",
			},
			{
				"a release status that is none", "release_status=RELEASED,SHIPPED",
				"Bad request: [`Supported values for the 'release_status' parameter include {PRE_RELEASE, RELEASED, TRUSTED_RELEASE} (comma-separated values are allowed)`]",
			},
		} {
			w.refused(c.step, w.get("releaser", list+"?"+c.query), http.StatusBadRequest, c.text)
		}
	})
}

// TestAccBundleV2Latest: the read of a name's latest version answers the
// newest COMPLETED one, passing over a newer FAILED one and a newer draft,
// with the record read's body and a window of its files. The documented
// filters and orders choose among the completed versions. A name without a
// completed version, and one that is unknown, are the captured 404, which
// names no version.
func TestAccBundleV2Latest(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.bundle("app", "1.0.0", 1, "libs-local/app/a.txt")
		w.bundle("app", "2.0.0", 2, "libs-local/app/a.txt", "libs-local/app/b.txt")
		w.bundle("app", "0.5.0", 3, "libs-local/app/b.txt")
		w.failed("app", "3.0.0", 4)
		w.draft("app", "4.0.0", 5)
		w.failed("bad", "1", 6)
		w.draft("sketch", "1", 7)
		w.edit(global("app", "1.0.0"), func(v *model.Version) { v.Tag = "t" })
		w.edit(global("app", "2.0.0"), func(v *model.Version) { v.ReleaseStatus = model.Released })
		latest := bundles + "/records/app/latest"

		for _, c := range []struct {
			step, query string
			created     int
			paths       []string
		}{
			{"the newest completed version", "", 3, []string{"app/b.txt"}},
			{"the oldest", "order_by=created&order_asc=true", 1, []string{"app/a.txt"}},
			{"the highest version as text", "order_by=release_bundle_version", 2, []string{"app/a.txt", "app/b.txt"}},
			{"the lowest semantic version", "order_by=release_bundle_semver&order_asc=true", 3, []string{"app/b.txt"}},
			{"the newest with a tag", "tag=t", 1, []string{"app/a.txt"}},
			{"the newest with a release status", "release_status=RELEASED", 2, []string{"app/a.txt", "app/b.txt"}},
			{"the newest whose version starts so", "filter_by=1", 1, []string{"app/a.txt"}},
			{"a window of its files", "release_status=RELEASED&limit=1&offset=1", 2, []string{"app/b.txt"}},
		} {
			doc := w.object(c.step, w.get("releaser", latest+"?"+c.query))
			total := 1
			if c.created == 2 {
				total = 2
			}
			if got := column(entries(t, c.step, doc, "artifacts"), "path"); !slices.Equal(got, c.paths) ||
				doc["created"] != tick(c.created).Format(wire) || doc["created_millis"] != float64(tick(c.created).UnixMilli()) ||
				doc["total_artifacts_count"] != float64(total) || doc["service_id"] != instanceID ||
				doc["created_by"] != "releaser" || len(doc) != 6 {
				t.Fatalf("%s: the answer is %v", c.step, doc)
			}
		}

		none := func(name string) string { return "Records not found, repository: " + storing + ", name: " + name }
		w.refused("a name with only a FAILED version", w.get("releaser", bundles+"/records/bad/latest"), http.StatusNotFound, none("bad"))
		w.refused("a name with only a draft", w.get("releaser", bundles+"/records/sketch/latest"), http.StatusNotFound, none("sketch"))
		w.refused("an unknown name", w.get("releaser", bundles+"/records/none/latest"), http.StatusNotFound, none("none"))
		w.refused("a filter that keeps none", w.get("releaser", latest+"?tag=nightly"), http.StatusNotFound, none("app"))
		w.refused("a limit of 0", w.get("releaser", latest+"?limit=0"), http.StatusBadRequest, noLimit)
		w.refused("a limit above 1000", w.get("releaser", latest+"?limit=1001"), http.StatusBadRequest, overLimit)
		w.refused("an offset below 0", w.get("releaser", latest+"?offset=-1"), http.StatusBadRequest, noOffset)
		w.refused("the order by name", w.get("releaser", latest+"?order_by=release_bundle_name"), http.StatusBadRequest,
			"Bad request: [`Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}`]")
		w.refused("an order the list does not have", w.get("releaser", latest+"?order_by=size"), http.StatusBadRequest,
			"Bad request: [`Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}`]")
	})
}

// TestAccBundleV2NamesAndGroups: the names read lists the names that have
// a version that is neither FAILED nor a draft, each with its project; the
// groups read lists every name with its latest version, FAILED and draft
// ones counted and able to be the latest, in the captured orders, windows
// and filters, and with the time range JFrog documents.
func TestAccBundleV2NamesAndGroups(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		const file = "libs-local/app/a.txt"
		names, groups := bundles+"/names", bundles+"/groups"

		empty := w.object("names of an empty repository", w.get("releaser", names))
		w.page("names of an empty repository", empty, "release_bundle_name", []string{}, nil)
		w.page("groups of an empty repository", w.object("groups of an empty repository", w.get("releaser", groups)),
			"release_bundle_name", []string{}, map[string]int{"total": 0, "limit": 10, "offset": 0})

		w.bundle("app", "1.0.0", 1, file)
		w.failed("bad", "v0", 2)
		w.bundle("base", "1.0", 3, file)
		w.failed("base", "0.9", 4)
		w.bundle("app", "2.0.0", 5, file)
		w.draft("sketch", "0.1", 6)
		w.draft("base", "2.0", 0)
		w.edit(global("app", "1.0.0"), func(v *model.Version) { v.CurrentStage, v.CurrentPromotion = "QA", tick(10) })
		w.project("alpha")
		const alphaRepo = "alpha-" + storing
		w.created("a create in a project", w.create("admin", "project=alpha&async=false", fromArtifacts("lib", "1", named(file)...)),
			http.StatusCreated, model.VersionKey{Repository: alphaRepo, Name: "lib", Version: "1"})

		listed := entries(t, "names", w.object("names", w.get("releaser", names)), "release_bundles")
		if !reflect.DeepEqual(listed, []map[string]any{
			{"repository_key": storing, "release_bundle_name": "app", "draft": false, "project_key": "default", "project_name": "Default"},
			{"repository_key": storing, "release_bundle_name": "base", "draft": false, "project_key": "default", "project_name": "Default"},
		}) {
			t.Fatalf("the names are %v", listed)
		}
		for _, query := range []string{"project=alpha", "repository_key=" + alphaRepo} {
			listed = entries(t, query, w.object(query, w.get("admin", names+"?"+query)), "release_bundles")
			if !reflect.DeepEqual(listed, []map[string]any{
				{"repository_key": alphaRepo, "release_bundle_name": "lib", "draft": false, "project_key": "alpha", "project_name": "alpha"},
			}) {
				t.Fatalf("the project's names with %s are %v", query, listed)
			}
		}

		at := func(n int) string { return tick(n).Format(wire) }
		four := map[string]int{"total": 4, "limit": 10, "offset": 0}
		count := func(n int) map[string]int { return map[string]int{"total": n, "limit": 10, "offset": 0} }
		for _, c := range []struct {
			step, query string
			want        []string
			rest        map[string]int
		}{
			{"the default order, the latest creation first", "", []string{"sketch", "app", "base", "bad"}, four},
			{"created upwards", "order_by=created&order_asc=true", []string{"bad", "base", "app", "sketch"}, four},
			{"by name", "order_by=release_bundle_name&order_asc=true", []string{"app", "bad", "base", "sketch"}, four},
			{"by name, downwards", "order_by=release_bundle_name", []string{"sketch", "base", "bad", "app"}, four},
			{"by latest version", "order_by=release_bundle_version_latest", []string{"bad", "app", "base", "sketch"}, four},
			{"a window", "limit=2&offset=1", []string{"app", "base"}, map[string]int{"total": 4, "limit": 2, "offset": 1}},
			{"a window past the list", "limit=1000&offset=4", []string{}, map[string]int{"total": 4, "limit": 1000, "offset": 4}},
			{"the start of a name", "filter_by=ba", []string{"base", "bad"}, count(2)},
			{"the start of a name before a star", "filter_by=ba*", []string{"base", "bad"}, count(2)},
			{"the start of a name, in another case", "filter_by=BA", []string{}, count(0)},
			{"text inside a name", "filter_by=pp", []string{}, count(0)},
			{"a star inside a filter", "filter_by=a*p", []string{}, count(0)},
			{"an empty filter", "filter_by=", []string{"sketch", "app", "base", "bad"}, four},
			{"created from a time on", "from=" + at(5), []string{"sketch", "app"}, count(2)},
			{"created up to a time", "to=" + at(2), []string{"app", "base", "bad"}, count(3)},
			{"created within a range, the event named", "event=CREATED&from=" + at(2) + "&to=" + at(3), []string{"base", "bad"}, count(2)},
			{"a time without a fraction", "from=" + tick(6).Format(time.RFC3339), []string{"sketch"}, count(1)},
			{"a time in epoch milliseconds", "to=" + strconv.FormatInt(tick(1).UnixMilli(), 10), []string{"app", "base"}, count(2)},
			{"an empty range", "from=" + at(100), []string{}, count(0)},
			{"promoted at any time", "event=PROMOTED", []string{"app"}, count(1)},
			{"promoted within a range", "event=PROMOTED&from=" + at(11), []string{}, count(0)},
			{"distributed, which nothing is", "event=DISTRIBUTED", []string{}, count(0)},
		} {
			w.page(c.step, w.object(c.step, w.get("releaser", groups+"?"+c.query)), "release_bundle_name", c.want, c.rest)
		}
		// A row's members: the latest version, a FAILED one or a draft too,
		// and the count of all of the name's versions.
		rows := entries(t, "rows", w.object("rows", w.get("releaser", groups)), "release_bundles")
		row := func(name, latest string, created, versions int, draft bool) map[string]any {
			return map[string]any{
				"repository_key": storing, "project_key": "default", "project_name": "Default", "service_id": instanceID,
				"created": at(created), "release_bundle_name": name, "draft": draft,
				"release_bundle_version_latest": latest, "release_bundle_versions_count": float64(versions),
			}
		}
		if want := []map[string]any{
			row("sketch", "0.1", 6, 1, true), row("app", "2.0.0", 5, 2, false),
			row("base", "0.9", 4, 3, false), row("bad", "v0", 2, 1, false),
		}; !reflect.DeepEqual(rows, want) {
			t.Fatalf("the groups are %v, want %v", rows, want)
		}
		rows = entries(t, "project", w.object("project", w.get("admin", groups+"?project=alpha")), "release_bundles")
		if len(rows) != 1 || rows[0]["repository_key"] != alphaRepo || rows[0]["project_key"] != "alpha" ||
			rows[0]["project_name"] != "alpha" || rows[0]["release_bundle_name"] != "lib" {
			t.Fatalf("the project's groups are %v", rows)
		}

		for _, c := range []struct{ step, query, text string }{
			{"a limit of 0", "limit=0", noLimit},
			{"a limit above 1000", "limit=1001", overLimit},
			{"an offset below 0", "offset=-1", noOffset},
			{
				"an order the list does not have", "order_by=release_bundle_version",
				"Bad request: [`Supported values for the 'order_by' parameter include {release_bundle_name, release_bundle_version_latest, created}`]",
			},
			{
				"an event in another case", "event=created",
				"Bad request: [`Supported values for the 'event' parameter include {CREATED, PROMOTED, DISTRIBUTED, UPDATED, FINALIZED}`]",
			},
			{"a from that is no time", "from=x", "Bad request: [`Invalid 'from': x`]"},
			{"a to that is no time", "to=yesterday", "Bad request: [`Invalid 'to': yesterday`]"},
		} {
			w.refused(c.step, w.get("releaser", groups+"?"+c.query), http.StatusBadRequest, c.text)
		}
	})
}
