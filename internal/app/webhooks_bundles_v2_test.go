package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// bundleHooks is the real server with a receiver on loopback, the source
// repository wh-src with one file, and the repository wh-dev of the stage
// DEV.
type bundleHooks struct {
	*webhookServer
	t    *testing.T
	recv *scriptedReceiver
	url  string
}

const (
	bundleVersions   = "/lifecycle/api/v2/release_bundle"
	bundlePromotions = "/lifecycle/api/v2/promotion/records/"
	versionTypes     = `"release_bundle_v2_started","release_bundle_v2_completed","release_bundle_v2_failed"`
	promotionTypes   = `"release_bundle_v2_promotion_started","release_bundle_v2_promotion_completed","release_bundle_v2_promotion_failed"`
)

func overBundleHooks(t *testing.T, run func(t *testing.T, w *bundleHooks)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			recv := &scriptedReceiver{}
			srv := httptest.NewServer(recv.router())
			t.Cleanup(srv.Close)
			cfg := testConfig(t)
			cfg.Listen = "127.0.0.1:0"
			cfg.Bootstrap.AdminPassword = "webhook-bundle-admin"
			cfg.Webhooks.AllowPrivateTargets = true
			cfg.Webhooks.RetryWait = 100 * time.Millisecond
			if backend == "postgres" {
				cfg.Database.Driver = backend
				cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
			}
			w := &bundleHooks{webhookServer: startWebhookServer(t, cfg), t: t, recv: recv, url: srv.URL}
			w.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/wh-src", `{"rclass":"local","packageType":"generic"}`)
			w.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/wh-dev",
				`{"rclass":"local","packageType":"generic","environments":["DEV"]}`)
			w.must(http.StatusCreated, http.MethodPut, "/artifactory/wh-src/app/a.txt", "the application")
			run(t, w)
		})
	}
}

// hook subscribes the path /<key> of the receiver, with more members of the
// subscription such as a project.
func (w *bundleHooks) hook(key, domain, types, criteria, more string) {
	w.t.Helper()
	w.must(http.StatusCreated, http.MethodPost, "/event/api/v1/subscriptions", `{"key":"`+key+`","enabled":true,`+more+
		`"event_filter":{"domain":"`+domain+`","event_types":[`+types+`],"criteria":`+criteria+`},`+
		`"handlers":[{"handler_type":"webhook","url":"`+w.url+`/`+key+`"}]}`)
}

// create posts a create of name/1.0.0 over the file at source with more
// members in the body, and returns the answer.
func (w *bundleHooks) create(want int, name, source, query string, more ...string) string {
	w.t.Helper()
	return w.must(want, http.MethodPost, bundleVersions+"?async=false"+query,
		`{"release_bundle_name":"`+name+`","release_bundle_version":"1.0.0","source_type":"artifacts",`+
			`"source":{"artifacts":[{"path":"`+source+`"}]}`+strings.Join(more, "")+`}`)
}

// promote posts a promotion of name/1.0.0 to DEV, with more of the query,
// and returns the record's creation time, in both forms.
func (w *bundleHooks) promote(name string, query ...string) (created string, millis int64) {
	w.t.Helper()
	var p struct {
		Created string `json:"created"`
		Millis  int64  `json:"created_millis"`
	}
	out := w.must(http.StatusCreated, http.MethodPost, bundlePromotions+name+"/1.0.0?async=false"+strings.Join(query, ""), `{"stage":"DEV"}`)
	if err := json.Unmarshal([]byte(out), &p); err != nil || p.Millis == 0 {
		w.t.Fatalf("the promotion's answer %s: %v", out, err)
	}
	return p.Created, p.Millis
}

// sent waits for n requests on /<key> and returns the event type and the
// data object, byte for byte, of each, having held every body to the
// documented envelope.
func (w *bundleHooks) sent(key, domain string, n int) []string {
	w.t.Helper()
	var got []received
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got = nil
		for _, r := range w.recv.requests() {
			if r.path == "/"+key {
				got = append(got, r)
			}
		}
		if len(got) >= n {
			break
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("/%s received %d requests, want %d", key, len(got), n)
		}
	}
	out := make([]string, 0, len(got))
	for _, r := range got {
		var body struct {
			Domain    string          `json:"domain"`
			EventType string          `json:"event_type"`
			Data      json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(r.body), &body); err != nil || body.Domain != domain {
			w.t.Fatalf("/%s received %s: %v", key, r.body, err)
		}
		fx, err := deliverytest.For(domain, body.EventType)
		if err != nil {
			w.t.Fatal(err)
		}
		if err := deliverytest.Shape(fx.Payload, []byte(r.body)); err != nil {
			w.t.Fatalf("%s: %v\n%s", body.EventType, err, r.body)
		}
		out = append(out, body.EventType+" "+string(body.Data))
	}
	return out
}

// marked is sent for everything that reached /<key> before one more create:
// a subscription's events arrive in order, so once that version's two have
// come nothing older is still on its way.
func (w *bundleHooks) marked(key string, n int) []string {
	w.t.Helper()
	w.create(http.StatusCreated, "marker", "wh-src/app/a.txt", "")
	got := w.sent(key, "release_bundle_v2", n+2)
	if len(got) != n+2 || !strings.Contains(got[n], `"marker"`) || !strings.Contains(got[n+1], `"marker"`) {
		w.t.Fatalf("/%s received %q, want %d events and then the marker's two", key, got, n)
	}
	return got[:n]
}

func (w *bundleHooks) equal(step string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Fatalf("%s delivered\n%s\nwant\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// created reads the creation time of name/1.0.0 in the storing repository
// of project.
func (w *bundleHooks) created(name, project string) string {
	w.t.Helper()
	var v struct {
		Created string `json:"created"`
	}
	query := ""
	if project != "" {
		query = "?project=" + project
	}
	out := w.must(http.StatusOK, http.MethodGet, bundleVersions+"/records/"+name+"/1.0.0"+query, "")
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Created == "" {
		w.t.Fatalf("the version reads %s: %v", out, err)
	}
	return v.Created
}

// projectOf is the project_key the events of a storing repository carry.
func projectOf(repository string) string {
	if project, ok := strings.CutSuffix(repository, "-release-bundles-v2"); ok {
		return project
	}
	return "default"
}

// versionEvent is a delivered release_bundle_v2 event of name/1.0.0.
func versionEvent(kind, repository, name, created string) string {
	return versionData(kind, repository, name, created, `"draft":false`)
}

// draftEvent is one of a version that is a draft, with the message of a
// failure unless it is "".
func draftEvent(kind, name, created, message string) string {
	rest := `"draft":true`
	if message != "" {
		rest += `,"message":"` + message + `"`
	}
	return versionData(kind, "release-bundles-v2", name, created, rest)
}

func versionData(kind, repository, name, created, rest string) string {
	return "release_bundle_v2_" + kind + ` {"repository_key":"` + repository + `","release_bundle_name":"` + name +
		`","release_bundle_version":"1.0.0","created":"` + created + `","created_by":"admin","project_key":"` +
		projectOf(repository) + `",` + rest + `}`
}

// promotionEvents are the two events a promotion of name/1.0.0 to DEV that
// completes delivers.
func promotionEvents(repository, name, created string, millis int64) []string {
	return promotionEventsIn(projectOf(repository), repository, name, created, millis)
}

// promotionEventsIn is promotionEvents for a storing repository that
// belongs to project, whatever its key says.
func promotionEventsIn(project, repository, name, created string, millis int64) []string {
	return []string{
		promotionEvent("started", repository, name, created, millis, project, ""),
		promotionEvent("completed", repository, name, created, millis, project, ""),
	}
}

func promotionEvent(kind, repository, name, created string, millis int64, project, message string) string {
	if message != "" {
		message = `,"message":"` + message + `"`
	}
	return fmt.Sprintf(`release_bundle_v2_promotion_%s {"repository_key":"%s","release_bundle_name":"%s",`+
		`"release_bundle_version":"1.0.0","environment":"DEV","created":"%s","created_millis":%d,"created_by":"admin","project_key":"%s"%s}`,
		kind, repository, name, created, millis, project, message)
}

// project creates the project key, whose lifecycle has the stage DEV and
// whose repository <key>-wh-dev takes what is promoted there.
func (w *bundleHooks) project(key string) {
	w.t.Helper()
	w.must(http.StatusCreated, http.MethodPost, "/access/api/v1/projects", `{"project_key":"`+key+`","display_name":"`+key+`"}`)
	w.must(http.StatusOK, http.MethodPatch, "/access/api/v2/lifecycle?project_key="+key, `{"promote_stages":["DEV"]}`)
	w.must(http.StatusOK, http.MethodPut, "/artifactory/api/repositories/"+key+"-wh-dev",
		`{"rclass":"local","packageType":"generic","projectKey":"`+key+`","environments":["DEV"]}`)
}

// TestAccWebhookReleaseBundleV2Created: a version that is created delivers
// its start and its completion, in that order and with the documented
// data, to a subscription to any release bundle and to one that lists the
// bundle under its storing repository, and nothing to one that lists
// another bundle, the same name under another repository, or excludes it.
func TestAccWebhookReleaseBundleV2Created(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const domain = "release_bundle_v2"
		w.hook("any", domain, versionTypes, `{"anyReleaseBundle":true}`, "")
		w.hook("named", domain, versionTypes, `{"selectedReleaseBundles":{"release-bundles-v2":["app"]}}`, "")
		for key, criteria := range map[string]string{
			"other":     `{"selectedReleaseBundles":{"release-bundles-v2":["web","marker"]}}`,
			"elsewhere": `{"selectedReleaseBundles":{"alpha-release-bundles-v2":["app"],"release-bundles-v2":["marker"]}}`,
			"excluded":  `{"anyReleaseBundle":true,"excludePatterns":["ap*"]}`,
		} {
			w.hook(key, domain, versionTypes, criteria, "")
		}
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "")
		created := w.created("app", "")
		want := []string{
			versionEvent("started", "release-bundles-v2", "app", created),
			versionEvent("completed", "release-bundles-v2", "app", created),
		}
		w.equal("the create", w.sent("any", domain, 2), want...)
		w.equal("the create, by name,", w.sent("named", domain, 2), want...)
		w.equal("the create, to any,", w.marked("any", 2), want...)
		for _, key := range []string{"other", "elsewhere", "excluded"} {
			if got := w.sent(key, domain, 2); len(got) != 2 || !strings.Contains(got[0], `"marker"`) {
				t.Errorf("/%s received %q, want the marker's two events", key, got)
			}
		}
	})
}

// TestAccWebhookReleaseBundleV2FailedAndDraft: a version whose source is
// missing delivers a start and a failure with the text of the answer, and
// so does a draft. A draft that is created delivers its start alone, and
// its update nothing; made final, by a finalize or by its promotion, it
// delivers a start and a completion that carry the time of that and not
// the draft's.
func TestAccWebhookReleaseBundleV2FailedAndDraft(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const (
			domain = "release_bundle_v2"
			ours   = "release-bundles-v2"
			text   = "Release Bundle source artifact not found: wh-src:app/none.txt"
		)
		w.hook("any", domain, versionTypes, `{"anyReleaseBundle":true}`, "")
		w.create(http.StatusNotFound, "broken", "wh-src/app/none.txt", "")
		w.create(http.StatusNotFound, "unfinished", "wh-src/app/none.txt", "", `,"draft":true`)
		// A FAILED version is read as one that is not there, so its time is
		// the one its first event gives.
		failed := w.sent("any", domain, 4)
		broken, unfinished := w.createdIn(failed[0]), w.createdIn(failed[2])
		want := []string{
			versionEvent("started", ours, "broken", broken),
			versionData("failed", ours, "broken", broken, `"draft":false,"message":"`+text+`"`),
			draftEvent("started", "unfinished", unfinished, ""),
			draftEvent("failed", "unfinished", unfinished, text),
		}
		w.equal("the failed creates", failed, want...)

		w.must(http.StatusCreated, http.MethodPut, "/artifactory/wh-src/app/b.txt", "more of it")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "", `,"draft":true`)
		w.must(http.StatusOK, http.MethodPatch, bundleVersions+"?async=false", `{"release_bundle_name":"app","release_bundle_version":"1.0.0",`+
			`"add_sources":[{"source_type":"artifacts","artifacts":[{"path":"wh-src/app/b.txt"}]}]}`)
		drafted := w.created("app", "")
		want = append(want, draftEvent("started", "app", drafted, ""))
		w.equal("the draft and its update", w.marked("any", 5), want...)

		// The time of the finalize is read from an event: it must be later
		// than the draft's, which the record keeps, and the same in both.
		w.must(http.StatusOK, http.MethodPost, bundleVersions+"/app/1.0.0/finalize?async=false", "")
		got := w.sent("any", domain, 9)[7:]
		final := w.createdIn(got[0])
		if w.created("app", "") != drafted || final <= drafted {
			t.Fatalf("made final at %s, drafted at %s, recorded at %s", final, drafted, w.created("app", ""))
		}
		w.equal("the finalize", got, versionEvent("started", ours, "app", final), versionEvent("completed", ours, "app", final))

		w.hook("dev", "release_bundle_v2_promotion", promotionTypes, `{"selectedEnvironments":["DEV"]}`, "")
		w.create(http.StatusCreated, "direct", "wh-src/app/b.txt", "", `,"draft":true`)
		drafted = w.created("direct", "")
		created, millis := w.promote("direct")
		got = w.sent("any", domain, 12)[9:]
		final = w.createdIn(got[1])
		if final < drafted {
			t.Fatalf("made final at %s by its promotion, drafted at %s", final, drafted)
		}
		w.equal("the promotion of a draft", got, draftEvent("started", "direct", drafted, ""),
			versionEvent("started", ours, "direct", final), versionEvent("completed", ours, "direct", final))
		w.equal("the promotion of a draft", w.sent("dev", "release_bundle_v2_promotion", 2), promotionEvents(ours, "direct", created, millis)...)
	})
}

// createdIn is the creation time in an event as sent returns it. Times are
// all written alike, so they compare as text.
func (w *bundleHooks) createdIn(event string) string {
	w.t.Helper()
	_, data, _ := strings.Cut(event, " ")
	var v struct {
		Created string `json:"created"`
	}
	if err := json.Unmarshal([]byte(data), &v); err != nil || v.Created == "" {
		w.t.Fatalf("the event %s: %v", event, err)
	}
	return v.Created
}

// TestAccWebhookReleaseBundleV2Promotion: a promotion delivers its start
// and its completion with the time of its record, in both forms, to a
// subscription to its stage and to no other; one that the request itself
// records FAILED delivers its start and its failure, with the refusal's
// text.
func TestAccWebhookReleaseBundleV2Promotion(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const domain = "release_bundle_v2_promotion"
		w.hook("prod", domain, promotionTypes, `{"selectedEnvironments":["PROD"]}`, "")
		w.hook("dev", domain, promotionTypes, `{"selectedEnvironments":["PROD","DEV"]}`, "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "")
		created, millis := w.promote("app")
		want := promotionEvents("release-bundles-v2", "app", created, millis)
		w.equal("the promotion", w.sent("dev", domain, 2), want...)

		w.must(http.StatusBadRequest, http.MethodPost, bundlePromotions+"app/1.0.0?async=false",
			`{"stage":"DEV","overwrite_strategy":"never-heard-of"}`)
		var list struct {
			Promotions []struct {
				Status  string `json:"status"`
				Created string `json:"created"`
				Millis  int64  `json:"created_millis"`
			} `json:"promotions"`
		}
		out := w.must(http.StatusOK, http.MethodGet, bundlePromotions+"app/1.0.0", "")
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Promotions) != 2 || list.Promotions[0].Status != "FAILED" {
			t.Fatalf("the promotions are %s, %v", out, err)
		}
		refused := list.Promotions[0]
		w.equal("the refused promotion", w.sent("dev", domain, 4), append(want,
			promotionEvent("started", "release-bundles-v2", "app", refused.Created, refused.Millis, "default", ""),
			promotionEvent("failed", "release-bundles-v2", "app", refused.Created, refused.Millis, "default",
				"Invalid promotion overwrite strategy type was provided: never-heard-of"))...)
		for _, r := range w.recv.requests() {
			if r.path == "/prod" {
				t.Errorf("a subscription to PROD received %s", r.body)
			}
		}
	})
}

// TestAccWebhookReleaseBundleV2ProjectScope: a project's subscription is
// sent the events of its own storing repository alone, though another has
// a bundle of the same name, and a global one the events of both.
func TestAccWebhookReleaseBundleV2ProjectScope(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		w.must(http.StatusCreated, http.MethodPost, "/access/api/v1/projects", `{"project_key":"alpha","display_name":"alpha"}`)
		const (
			domain = "release_bundle_v2"
			theirs = "alpha-release-bundles-v2"
		)
		w.hook("project", domain, versionTypes, `{"anyReleaseBundle":true}`, `"project_key":"alpha",`)
		w.hook("global", domain, versionTypes, `{"anyReleaseBundle":true}`, "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "&project=alpha")
		ours, own := w.created("app", ""), w.created("app", "alpha")
		want := []string{versionEvent("started", theirs, "app", own), versionEvent("completed", theirs, "app", own)}
		w.equal("to the project", w.sent("project", domain, 2), want...)
		w.equal("to every project", w.sent("global", domain, 4), append([]string{
			versionEvent("started", "release-bundles-v2", "app", ours), versionEvent("completed", "release-bundles-v2", "app", ours),
		}, want...)...)
	})
}

// TestAccWebhookReleaseBundleV2PromotionProjectScope: a project's
// subscription is sent the promotions of its own storing repository alone,
// though another has a bundle of the same name that is promoted to the same
// stage, and a global one the promotions of both.
func TestAccWebhookReleaseBundleV2PromotionProjectScope(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const (
			domain = "release_bundle_v2_promotion"
			dev    = `{"selectedEnvironments":["DEV"]}`
		)
		w.project("alpha")
		w.hook("project", domain, promotionTypes, dev, `"project_key":"alpha",`)
		w.hook("global", domain, promotionTypes, dev, "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "&project=alpha")
		created, millis := w.promote("app")
		ours := promotionEvents("release-bundles-v2", "app", created, millis)
		created, millis = w.promote("app", "&project=alpha")
		theirs := promotionEvents("alpha-release-bundles-v2", "app", created, millis)
		w.equal("to the project", w.sent("project", domain, 2), theirs...)
		w.equal("to every project", w.sent("global", domain, 4), append(ours, theirs...)...)
	})
}

// TestAccWebhookReleaseBundleV2FollowsRepository: once a storing repository
// is given to another project, by the projects API or by an update of the
// repository, the events of the versions it holds go to that project's
// subscriptions and no longer to the first one's. Detached, or once the
// project it is kept for is deleted, it is in no project, and they go to
// none's. A project it was given to is not deleted while it holds it.
func TestAccWebhookReleaseBundleV2FollowsRepository(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const (
			domain  = "release_bundle_v2_promotion"
			storing = "alpha-release-bundles-v2"
		)
		for _, project := range []string{"alpha", "beta", "gamma"} {
			w.project(project)
			w.hook(project, domain, promotionTypes, `{"selectedEnvironments":["DEV"]}`, `"project_key":"`+project+`",`)
		}
		w.hook("every", domain, promotionTypes, `{"selectedEnvironments":["DEV"]}`, "")
		for _, name := range []string{"one", "two", "three", "four", "five"} {
			w.create(http.StatusCreated, name, "wh-src/app/a.txt", "&project=alpha")
		}
		var all []string
		want := map[string][]string{}
		promote := func(project, name string) {
			t.Helper()
			created, millis := w.promote(name, "&repository_key="+storing)
			events := promotionEventsIn(project, storing, name, created, millis)
			all = append(all, events...)
			w.equal("the promotion of "+name+" to every project", w.sent("every", domain, len(all)), all...)
			if project != "default" {
				want[project] = events
				w.equal("the promotion in "+project, w.sent(project, domain, 2), events...)
			}
		}
		const attached = "/access/api/v1/projects/_/attach/repositories/" + storing
		promote("alpha", "one")
		w.must(http.StatusNoContent, http.MethodPut, attached+"/beta?force=true", "")
		promote("beta", "two")
		w.must(http.StatusNoContent, http.MethodDelete, attached, "")
		promote("default", "three")
		w.must(http.StatusOK, http.MethodPost, "/artifactory/api/repositories/"+storing, `{"projectKey":"gamma"}`)
		promote("gamma", "four")
		w.must(http.StatusOK, http.MethodDelete, "/artifactory/api/repositories/gamma-wh-dev", "")
		w.must(http.StatusBadRequest, http.MethodDelete, "/access/api/v1/projects/gamma", "")
		w.must(http.StatusNoContent, http.MethodPut, attached+"/alpha?force=true", "")
		w.must(http.StatusOK, http.MethodDelete, "/artifactory/api/repositories/alpha-wh-dev", "")
		w.must(http.StatusNoContent, http.MethodDelete, "/access/api/v1/projects/alpha", "")
		promote("default", "five")
		for project, events := range want {
			w.equal("to "+project+" in all", w.sent(project, domain, 2), events...)
		}
	})
}

// TestAccWebhookReleaseBundleV2SilentOperations: a promotion's deletion, a
// rollback and a version's deletion deliver nothing in the two domains, and
// a version's restore its completion alone, with the creation time the
// version had.
func TestAccWebhookReleaseBundleV2SilentOperations(t *testing.T) {
	overBundleHooks(t, func(t *testing.T, w *bundleHooks) {
		const promotions = "release_bundle_v2_promotion"
		w.hook("any", "release_bundle_v2", versionTypes, `{"anyReleaseBundle":true}`, "")
		w.hook("dev", promotions, promotionTypes, `{"selectedEnvironments":["DEV"]}`, "")
		w.create(http.StatusCreated, "app", "wh-src/app/a.txt", "")
		created := w.created("app", "")
		_, millis := w.promote("app")
		w.must(http.StatusNoContent, http.MethodDelete, fmt.Sprintf("%sapp/1.0.0/%d?async=false", bundlePromotions, millis), "")
		w.promote("app")
		w.must(http.StatusCreated, http.MethodPost, "/lifecycle/api/v2/promotion/rollback/app/1.0.0?from_stage=DEV&async=false", "")
		w.must(http.StatusNoContent, http.MethodDelete, bundleVersions+"/records/app/1.0.0?async=false", "")
		w.must(http.StatusCreated, http.MethodPost, bundleVersions+"/records/app/1.0.0/restore", "")

		const ours = "release-bundles-v2"
		w.equal("the version", w.marked("any", 3), versionEvent("started", ours, "app", created),
			versionEvent("completed", ours, "app", created), versionEvent("completed", ours, "app", created))
		// The promotion after them all is the fifth and the sixth event.
		w.promote("marker")
		got := w.sent("dev", promotions, 6)
		if len(got) != 6 || !strings.Contains(got[4], `"marker"`) || !strings.Contains(got[5], `"marker"`) {
			t.Errorf("the promotions delivered %q", got)
		}
	})
}
