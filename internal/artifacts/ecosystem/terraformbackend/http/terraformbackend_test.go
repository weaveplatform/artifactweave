package terraformbackendhttp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

type fixture struct {
	t         *testing.T
	db        *inmem.Store
	items     *item.Service
	keys      *crypt.Keyring
	now       time.Time
	h         http.Handler
	principal func(kernel.Principal) kernel.Principal
	faults    []error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := crypt.New(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: db, keys: keys, now: time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)}
	f.items = &item.Service{
		Store:   db,
		Blobs:   blobs,
		Formats: ecosystem.Settings{TerraformBackend: tfbe.Settings{Keys: keys}}.For,
	}
	for _, c := range []repo.Config{{Key: "states", Class: repo.Local, PackageType: repo.TerraformBackend}, {Key: "states__nested", Class: repo.Local, PackageType: repo.TerraformBackend}, {Key: "other", Class: repo.Local}} {
		if err := db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []accesstest.User{{Name: "admin", Admin: true}, {Name: "alice"}, {Name: "bob"}, {Name: "reader"}, {Name: "writer"}, {Name: "ci"}, {Name: "deployer"}, {Name: "deleter"}, {Name: "scoped"}, {Name: "nobody"}} {
		if err := db.Users().Create(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	f.grant(
		"all",
		map[string]api.Actions{
			"alice":    api.ActionRead | api.ActionWrite | api.ActionAnnotate | api.ActionDelete,
			"bob":      api.ActionRead | api.ActionWrite | api.ActionAnnotate | api.ActionDelete,
			"ci":       api.ActionRead | api.ActionWrite | api.ActionAnnotate,
			"deployer": api.ActionRead | api.ActionWrite | api.ActionDelete,
			"reader":   api.ActionRead | api.ActionAnnotate,
			"writer":   api.ActionWrite | api.ActionAnnotate,
			"deleter":  api.ActionDelete,
		},
		"**",
	)
	f.grant("scoped", map[string]api.Actions{"scoped": api.ActionRead}, "workspaces/visible/**")
	api := accesstest.Over(t, db).API()
	f.h = f.router(
		Options{
			Items:        f.items,
			Keys:         keys,
			Now:          func() time.Time { return f.now },
			Fault:        func(_ *http.Request, err error) { f.faults = append(f.faults, err) },
			Authorizer:   api.Authorizer,
			Identity:     api.Identity,
			Restrictions: api.Restrictions,
		},
	)
	return f
}

func (f *fixture) grant(name string, users map[string]api.Actions, path string) {
	f.t.Helper()
	err := f.db.Permissions().
		Create(f.t.Context(), accesstest.Permission{Name: name, Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Actions: accesstest.Grants{Users: users}, Targets: map[string]accesstest.Target{"states": {Include: []string{path}}, "states__nested": {Include: []string{path}}}}}})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) router(o Options) http.Handler {
	principalOf := func(r *http.Request) kernel.Principal {
		name := r.Header.Get("X-User")
		u, err := f.db.Users().Get(r.Context(), name)
		if err != nil {
			f.t.Fatal(err)
		}
		p := kernel.Principal{
			Name:      name,
			Admin:     u.Admin,
			Groups:    u.Groups,
			Anonymous: name == "anonymous",
		}
		if f.principal != nil {
			p = f.principal(p)
		}
		return p
	}
	authorize := accesstest.Over(f.t, f.db).Middleware(f.t, false, principalOf)
	r := chi.NewRouter()
	r.Use(baseurl.Middleware("https://registry.test"))
	r.Use(func(next http.Handler) http.Handler {
		authorized := authorize(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-User") == "" {
				next.ServeHTTP(w, r)
				return
			}
			authorized.ServeHTTP(w, r)
		})
	})
	Register(r, o)
	return r
}

func (f *fixture) do(method, path, user, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got%d want%d: %s", w.Code, status, w.Body)
	}
	if status >= 400 {
		var body struct {
			Errors []struct{ Status, Title, Detail string }
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Errors) != 1 ||
			body.Errors[0].Status != fmt.Sprint(status) ||
			body.Errors[0].Title != http.StatusText(status) ||
			body.Errors[0].Detail == "" ||
			w.Header().Get("Content-Type") != mediaType {
			t.Fatalf("bad envelope: %s (%v)", w.Body, w.Header())
		}
	}
}

func (f *fixture) create(name string) {
	f.t.Helper()
	expect(
		f.t,
		f.do(
			"POST",
			Prefix+"/organizations/states/workspaces",
			"admin",
			`{"data":{"type":"workspaces","attributes":{"name":"`+name+`","terraform-version":"1.2.9"}}}`,
		),
		201,
	)
}

func stateBody(serial int) string {
	return fmt.Sprintf(
		`{"version":4,"terraform_version":"1.16.4","serial":%d,"lineage":"fixture","outputs":{},"resources":[]}`,
		serial,
	)
}

func stateCreate(body string, serial int, inline bool) string {
	attrs := map[string]any{
		"md5":                tfbe.MD5([]byte(body)),
		"serial":             serial,
		"force":              true,
		"lineage":            "ignored",
		"json-state":         "ignored",
		"json-state-outputs": "ignored",
	}
	if inline {
		attrs["state"] = base64.StdEncoding.EncodeToString([]byte(body))
	}
	b, _ := json.Marshal(
		map[string]any{"data": map[string]any{"type": "state-versions", "attributes": attrs}},
	)
	return string(b)
}

type response struct {
	Data struct {
		ID, Type      string
		Attributes    map[string]any
		Relationships map[string]any
	}
}

func readResponse(t *testing.T, w *httptest.ResponseRecorder) response {
	t.Helper()
	var out response
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) pending(user, body string, serial int) (string, string) {
	f.t.Helper()
	w := f.do(
		"POST",
		Prefix+"/workspaces/states__app/state-versions",
		user,
		stateCreate(body, serial, false),
	)
	expect(f.t, w, 201)
	d := readResponse(f.t, w)
	if d.Data.Attributes["status"] != "pending" {
		f.t.Fatal(d)
	}
	return d.Data.ID, d.Data.Attributes["hosted-state-upload-url"].(string)
}

// Replays the calls captured in research32, including the older inline
// upload and the credential-free upload used by current Terraform.
func TestAccRemoteBackendSequence(t *testing.T) {
	f := newFixture(t)
	expect(t, f.do("GET", Prefix+"/ping", "", ""), 204)
	expect(t, f.do("GET", Prefix+"/account/details", "alice", ""), 200)
	org := readResponse(t, f.do("GET", Prefix+"/organizations/states", "alice", ""))
	if org.Data.Type != "organizations" || org.Data.ID != "states" {
		t.Fatal(org)
	}
	ent := readResponse(t, f.do("GET", Prefix+"/organizations/states/entitlement-set", "alice", ""))
	if ent.Data.Attributes["operations"] != false || ent.Data.Attributes["state-storage"] != true {
		t.Fatal(ent)
	}
	f.create("app")
	ws := Prefix + "/workspaces/states__app"
	got := f.do("GET", Prefix+"/organizations/states/workspaces/app", "reader", "")
	expect(t, got, 200)
	d := readResponse(t, got)
	if d.Data.Attributes["execution-mode"] != "local" ||
		d.Data.Attributes["terraform-version"] != "1.2.9" ||
		d.Data.Relationships["organization"] == nil {
		t.Fatal(d)
	}
	expect(t, f.do("GET", ws+"/current-state-version", "alice", ""), 404)
	expect(t, f.do("POST", ws+"/actions/lock", "alice", `{"reason":"terraform"}`), 200)
	locked := f.do("POST", ws+"/actions/lock", "bob", "")
	expect(t, locked, 409)
	if !strings.Contains(locked.Body.String(), "locked by User alice") {
		t.Fatal(locked.Body)
	}
	expect(t, f.do("POST", ws+"/actions/unlock", "bob", ""), 409)
	expect(t, f.do("DELETE", Prefix+"/organizations/states/workspaces/app", "bob", ""), 409)
	expect(t, f.do("POST", ws+"/state-versions", "bob", stateCreate(stateBody(1), 1, false)), 409)
	id, upload := f.pending("alice", stateBody(1), 1)
	expect(t, f.do("GET", Prefix+"/state-versions/"+id, "alice", ""), 404)
	expect(t, f.do("PUT", upload, "", stateBody(1)), 200)
	expect(t, f.do("PUT", upload, "", stateBody(1)), 409)
	current := f.do("GET", ws+"/current-state-version", "reader", "")
	expect(t, current, 200)
	state := readResponse(t, current)
	if state.Data.ID != id || state.Data.Attributes["status"] != "finalized" ||
		state.Data.Attributes["serial"] != float64(1) {
		t.Fatal(state)
	}
	downloaded := f.do(
		"GET",
		state.Data.Attributes["hosted-state-download-url"].(string),
		"reader",
		"",
	)
	expect(t, downloaded, 200)
	if downloaded.Body.String() != stateBody(1) {
		t.Fatal(downloaded.Body)
	}
	expect(t, f.do("POST", ws+"/actions/unlock", "alice", ""), 200)
	expect(t, f.do("POST", ws+"/actions/unlock", "alice", ""), 409)
	// No pending version delays unlock, even when an upload never arrives.
	f.now = f.now.Add(time.Millisecond)
	_, _ = f.pending("alice", stateBody(2), 2)
	expect(t, f.do("POST", ws+"/actions/lock", "bob", ""), 200)
	// Releasing anyone's lock needs no Delete.
	expect(t, f.do("POST", ws+"/actions/force-unlock", "ci", ""), 200)
	expect(t, f.do("POST", ws+"/actions/force-unlock", "ci", ""), 409)
	// Older client state push writes directly, without Delete or a lock.
	inline := f.do("POST", ws+"/state-versions", "ci", stateCreate(stateBody(2), 2, true))
	expect(t, inline, 201)
	list := f.do(
		"GET",
		Prefix+"/state-versions?filter[organization][name]=states&filter[workspace][name]=app",
		"reader",
		"",
	)
	expect(t, list, 200)
	if !strings.Contains(list.Body.String(), id) ||
		!strings.Contains(list.Body.String(), `"total-count":2`) {
		t.Fatal(list.Body)
	}
	expect(t, f.do("GET", Prefix+"/state-versions/"+id, "reader", ""), 200)
	expect(t, f.do("POST", ws+"/actions/lock", "alice", ""), 200)
	expect(t, f.do("DELETE", Prefix+"/organizations/states/workspaces/app", "alice", ""), 204)
	expect(t, f.do("GET", ws, "alice", ""), 404)
}

// TestAccChangesNeedReadDeployAndAnnotate: a caller who lacks one of Read,
// Deploy and Annotate creates no workspace, changes no lock and writes no
// state, whatever else it holds. A caller with Read alone still reads both.
func TestAccChangesNeedReadDeployAndAnnotate(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	ws := Prefix + "/workspaces/states__app"
	// A missing workspace's answer, also to an administrator, is the one a
	// caller without rights gets for one that exists.
	missing := f.do("POST", Prefix+"/workspaces/states__none/actions/lock", "admin", "")
	expect(t, missing, 404)
	if !strings.Contains(missing.Body.String(), `"detail":"Not Found"`) ||
		strings.Contains(missing.Body.String(), "terraformstate") {
		t.Fatal(missing.Body)
	}
	refused := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		expect(t, w, status)
		if status == 404 && w.Body.String() != missing.Body.String() {
			t.Errorf("%s, want %s", w.Body, missing.Body)
		}
	}
	locked := func(want bool) {
		t.Helper()
		if got := readResponse(t, f.do("GET", ws, "admin", "")).Data.Attributes["locked"]; got != want {
			t.Errorf("locked = %v, want %t", got, want)
		}
	}
	for _, user := range []string{"reader", "writer", "deployer", "deleter", "nobody"} {
		refused(f.do("POST", Prefix+"/organizations/states/workspaces", user,
			`{"data":{"type":"workspaces","attributes":{"name":"new"}}}`), 403)
		refused(f.do("POST", ws+"/actions/lock", user, ""), 404)
		refused(f.do("POST", Prefix+"/workspaces/states__none/actions/lock", user, ""), 404)
		refused(f.do("POST", Prefix+"/workspaces/none__none/actions/lock", user, ""), 404)
		refused(f.do("POST", ws+"/state-versions", user, stateCreate(stateBody(1), 1, true)), 404)
		refused(f.do("POST", ws+"/state-versions", user, stateCreate(stateBody(1), 1, false)), 404)
		locked(false)
	}
	expect(t, f.do("GET", Prefix+"/organizations/states/workspaces/new", "admin", ""), 404)
	expect(t, f.do("GET", ws+"/current-state-version", "admin", ""), 404)
	expect(t, f.do("POST", ws+"/actions/lock", "ci", ""), 200)
	for _, user := range []string{"reader", "writer", "deployer", "deleter", "nobody"} {
		refused(f.do("POST", ws+"/actions/unlock", user, ""), 404)
		refused(f.do("POST", ws+"/actions/force-unlock", user, ""), 404)
		locked(true)
	}
	expect(t, f.do("POST", ws+"/state-versions", "ci", stateCreate(stateBody(1), 1, true)), 201)
	expect(t, f.do("POST", ws+"/actions/unlock", "ci", ""), 200)
	expect(t, f.do("GET", ws+"/current-state-version", "reader", ""), 200)
}

func TestAccWorkspaceListsAndIdentifiers(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"hidden", "visible", "prefix-a", "prefix-b", "with.dot", "with__separator"} {
		f.create(name)
	}
	for _, tc := range []struct {
		query, user      string
		expected         int
		contains, absent string
	}{
		{"", "scoped", 200, "visible", "hidden"},
		{"?search[name]=prefix&page[size]=1", "reader", 200, "prefix-a", "prefix-b"},
		{"?search[name]=prefix&page[size]=1&page[number]=2", "reader", 200, "prefix-b", "prefix-a"},
		{"?page[number]=9223372036854775807", "reader", 200, `"data":[]`, "hidden"},
		{"?page[size]=9999", "reader", 200, "hidden", ""},
		{"?page[size]=0", "reader", 400, "Invalid pagination", ""},
		{"?page[number]=x", "reader", 400, "Invalid pagination", ""},
	} {
		w := f.do("GET", Prefix+"/organizations/states/workspaces"+tc.query, tc.user, "")
		expect(t, w, tc.expected)
		if !strings.Contains(w.Body.String(), tc.contains) ||
			tc.absent != "" && strings.Contains(w.Body.String(), tc.absent) {
			t.Fatal(w.Body)
		}
	}
	// First existing repository alone is insufficient: the workspace must
	// exist at that split, otherwise the later repository is selected.
	expect(
		t,
		f.do(
			"POST",
			Prefix+"/organizations/states__nested/workspaces",
			"admin",
			`{"data":{"type":"workspaces","attributes":{"name":"app"}}}`,
		),
		201,
	)
	w := f.do("GET", Prefix+"/workspaces/states__nested__app", "admin", "")
	expect(t, w, 200)
	if readResponse(t, w).Data.Attributes["terraform-version"] != "latest" {
		t.Fatal(w.Body)
	}
	expect(t, f.do("DELETE", Prefix+"/workspaces/states__nested__app", "admin", ""), 204)
}

func TestAccRefusals(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	for _, tc := range []struct {
		method, path, user, body string
		status                   int
	}{
		{"GET", "/account/details", "", "", 401},
		{"GET", "/organizations/states", "nobody", "", 403},
		{"GET", "/organizations/other", "admin", "", 404},
		{"GET", "/organizations/missing", "admin", "", 404},
		{"GET", "/organizations/states/entitlement-set", "nobody", "", 403},
		{"GET", "/organizations/states/workspaces", "nobody", "", 403},
		{"GET", "/workspaces/states__app", "nobody", "", 403},
		{"GET", "/organizations/states/workspaces/missing", "admin", "", 404},
		{"GET", "/workspaces/malformed", "admin", "", 404},
		{"DELETE", "/workspaces/states__app", "reader", "", 403},
		{"POST", "/organizations/missing/workspaces", "admin", "{}", 404},
		{"POST", "/organizations/states/workspaces", "reader", `{"data":{"type":"workspaces","attributes":{"name":"new"}}}`, 403},
		{"POST", "/organizations/states/workspaces", "admin", "{", 400},
		{"POST", "/organizations/states/workspaces", "admin", "{}", 400},
		{"POST", "/organizations/states/workspaces", "admin", `{"data":{"type":"workspaces","attributes":{"name":"app"}}}`, 422},
		{"POST", "/organizations/states/workspaces", "admin", `{"data":{"type":"workspaces","attributes":{"name":"bad/name"}}}`, 422},
		{"POST", "/organizations/states/workspaces", "admin", `{} {}`, 400},
		{"POST", "/organizations/states/workspaces", "admin", `{} rubbish`, 400},
		{"GET", "/state-versions", "admin", "", 400},
		{"GET", "/state-versions?filter[organization][name]=states", "admin", "", 400},
		{"GET", "/state-versions?filter[organization][name]=states&filter[workspace][name]=app", "nobody", "", 403},
		{"GET", "/state-versions?filter[organization][name]=states&filter[workspace][name]=missing", "admin", "", 404},
		{"GET", "/state-versions/bad", "admin", "", 404},
		{"GET", "/state-versions/states__app__123/download", "admin", "", 404},
		{"POST", "/workspaces/states__app/state-versions", "reader", "{}", 404},
		{"POST", "/workspaces/malformed/actions/lock", "admin", "", 404},
		{"POST", "/workspaces/states__app/state-versions", "admin", "{}", 400},
		{"POST", "/workspaces/states__app/state-versions", "admin", "{", 400},
		{"POST", "/workspaces/states__app/state-versions", "admin", `{"data":{"type":"state-versions","attributes":{}}}`, 422},
		{"POST", "/workspaces/states__app/state-versions", "admin", `{"data":{"type":"state-versions","attributes":{"serial":-1,"md5":"bad"}}}`, 422},
		{"PUT", "/state-versions/states__app__123/content", "", "{}", 403},
		{"GET", "/runs", "admin", "", 404},
		{"PATCH", "/workspaces/states__app", "admin", "{}", 404},
		{"POST", "/ping", "admin", "", 404},
	} {
		t.Run(
			tc.method+tc.path+tc.user+tc.body,
			func(t *testing.T) { expect(t, f.do(tc.method, Prefix+tc.path, tc.user, tc.body), tc.status) },
		)
	}
	for _, body := range []string{`{"serial":0}`, `{"serial":3}`} {
		doc := stateCreate(body, 1, true)
		expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "admin", doc), 422)
	}
	doc := stateCreate("notstate", 0, true)
	expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "admin", doc), 422)
	doc = strings.Replace(
		stateCreate(stateBody(1), 1, true),
		base64.StdEncoding.EncodeToString([]byte(stateBody(1))),
		"%%%",
		1,
	)
	expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "admin", doc), 422)
	doc = strings.Replace(
		stateCreate(stateBody(1), 1, true),
		tfbe.MD5([]byte(stateBody(1))),
		strings.Repeat("0", 32),
		1,
	)
	expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "admin", doc), 422)
}

func TestAccUploadCapability(t *testing.T) {
	for _, kind := range []string{"bad-signature", "expired", "future", "wrong-id", "lock", "revoked", "narrowed", "restricted", "disabled", "deleted", "recreated", "wrong-md5", "wrong-serial", "scope"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			f.create("app")
			id, upload := f.pending("alice", stateBody(1), 1)
			status := 403
			body := stateBody(1)
			switch kind {
			case "restricted":
				if _, err := f.db.APIRestrictions().
					Put(t.Context(), accesstest.APIRestriction{User: "alice", Actor: "admin", Reason: "Stop uploads", Changed: f.now, Until: f.now.Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
			case "bad-signature":
				upload += "x"
			case "expired":
				f.now = f.now.Add(uploadLifetime)
			case "future":
				f.now = f.now.Add(-time.Second)
			case "wrong-id":
				upload = strings.Replace(upload, id, "states__app__1", 1)
			case "lock":
				expect(
					t,
					f.do("POST", Prefix+"/workspaces/states__app/actions/lock", "bob", ""),
					200,
				)
				status = 409
			case "revoked":
				if err := f.db.Permissions().Delete(t.Context(), "all"); err != nil {
					t.Fatal(err)
				}
			case "narrowed":
				// Deploy alone no longer writes the state.
				if err := f.db.Permissions().Delete(t.Context(), "all"); err != nil {
					t.Fatal(err)
				}
				f.grant("all", map[string]api.Actions{"alice": api.ActionRead | api.ActionWrite}, "**")
			case "disabled":
				u, _ := f.db.Users().Get(t.Context(), "alice")
				u.Status = accesstest.UserDisabled
				if err := f.db.Users().Update(t.Context(), u); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				if err := f.db.Users().Delete(t.Context(), "alice"); err != nil {
					t.Fatal(err)
				}
			case "recreated":
				expect(t, f.do("DELETE", Prefix+"/workspaces/states__app", "admin", ""), 204)
				// The new record must invalidate the capability even at the same clock tick.
				f.create("app")
			case "wrong-md5":
				body = stateBody(2)
				status = 422
			case "wrong-serial":
				id, upload = f.pending("alice", stateBody(1), 2)
				status = 422
			case "scope":
				u, _ := url.Parse(upload)
				h := handler{o: Options{Keys: f.keys, Now: func() time.Time { return f.now }}}
				cl, _ := h.verify(u.Query().Get("token"), id)
				cl.Scope = new(string)
				if err := hWith(
					f,
				).authorizeUpload(httptest.NewRequest("PUT", upload, nil), mustRepo(t, f), "app", cl); err == nil {
					t.Fatal("empty token scope gained Deploy")
				}
				return
			}
			expect(t, f.do("PUT", upload, "", body), status)
			expect(
				t,
				f.do("GET", Prefix+"/workspaces/states__app/current-state-version", "admin", ""),
				404,
			)
			if kind == "restricted" {
				if _, err := f.db.APIRestrictions().
					Put(t.Context(), accesstest.APIRestriction{User: "alice", Actor: "admin", Reason: "Recovered", Changed: f.now}); err != nil {
					t.Fatal(err)
				}
				expect(t, f.do("PUT", upload, "", body), 200)
			}
		})
	}
}

func TestAccUploadCannotCrossWorkspaceRecreationDuringBodyRead(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	_, upload := f.pending("alice", stateBody(1), 1)
	body := strings.NewReader(stateBody(1))
	var once sync.Once
	r := httptest.NewRequest("PUT", upload, readFunc(func(p []byte) (int, error) {
		once.Do(func() {
			// Run after the handler validates the capability but before the
			// storage transaction begins, without timing-dependent goroutines.
			expect(t, f.do("DELETE", Prefix+"/workspaces/states__app", "admin", ""), 204)
			f.create("app")
			f.now = f.now.Add(time.Millisecond)
			expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "admin",
				stateCreate(stateBody(2), 2, true)), 201)
		})
		return body.Read(p)
	}))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	expect(t, w, 403)
	current := f.do("GET", Prefix+"/workspaces/states__app/current-state-version", "admin", "")
	expect(t, current, 200)
	if got := readResponse(t, current).Data.Attributes["serial"]; got != float64(2) {
		t.Fatalf("recreated workspace's state changed: %v", got)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func hWith(f *fixture) handler {
	api := accesstest.Over(f.t, f.db).API()
	return handler{
		o: Options{
			Items:        f.items,
			Keys:         f.keys,
			Now:          func() time.Time { return f.now },
			Authorizer:   api.Authorizer,
			Identity:     api.Identity,
			Restrictions: api.Restrictions,
		},
		states: &terraformstate.Service{Items: f.items, Keys: f.keys},
	}
}

func mustRepo(t *testing.T, f *fixture) repo.Config {
	t.Helper()
	c, err := f.db.Repos().Get(t.Context(), "states")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAccConcurrentLocksAndUploads(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	run := func(method, path, body string, want map[int]int) {
		t.Helper()
		var group sync.WaitGroup
		codes := make(chan int, 8)
		for range 8 {
			group.Go(func() { codes <- f.do(method, path, "alice", body).Code })
		}
		group.Wait()
		close(codes)
		counts := map[int]int{}
		for code := range codes {
			counts[code]++
		}
		if fmt.Sprint(counts) != fmt.Sprint(want) {
			t.Fatalf("statuses %v want%v", counts, want)
		}
	}
	run("POST", Prefix+"/workspaces/states__app/actions/lock", "", map[int]int{200: 1, 409: 7})
	_, upload := f.pending("alice", stateBody(1), 1)
	run("PUT", upload, stateBody(1), map[int]int{200: 1, 409: 7})
}

func TestAccBodyLimitsAndDisconnect(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	// This exceeds the old parser bug's 20,000,000-character boundary.
	big := `{"serial":1,"padding":"` + strings.Repeat("x", 21<<20) + `"}`
	_, upload := f.pending("alice", big, 1)
	expect(t, f.do("PUT", upload, "", big), 200)
	// The JSON envelope has its own 64 MiB limit. Ignored fields
	// cannot hide an oversized body after the required fields.
	body := `{"data":{"type":"workspaces","attributes":{"name":"large"}},"padding":"` + strings.Repeat(
		"x",
		bodyLimit,
	) + `"}`
	expect(t, f.do("POST", Prefix+"/organizations/states/workspaces", "admin", body), 413)
	expect(t, f.do("POST", Prefix+"/workspaces/states__app/state-versions", "alice", body), 413)
	f.now = f.now.Add(time.Millisecond)
	_, upload = f.pending("alice", stateBody(2), 2)
	req := httptest.NewRequest(
		"PUT",
		upload,
		io.MultiReader(strings.NewReader("{"), brokenReader{}),
	)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	expect(t, w, 500)
	if len(f.faults) != 1 {
		t.Fatal(f.faults)
	}
	current := readResponse(
		t,
		f.do("GET", Prefix+"/workspaces/states__app/current-state-version", "admin", ""),
	)
	if current.Data.Attributes["serial"] != float64(1) {
		t.Fatal(current)
	}
}

func TestAccRawStateUploadLimit(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	// The digest and serial are correct for the entire state, so the size is
	// the only reason to refuse it. The transport supplies no Content-Length.
	const start = `{"serial":1,"padding":"`
	const end = `"}`
	body := start + strings.Repeat("x", (64<<20)+1-len(start)-len(end)) + end
	id, upload := f.pending("alice", body, 1)
	req := httptest.NewRequest("PUT", upload, io.MultiReader(strings.NewReader(body)))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	expect(t, w, http.StatusRequestEntityTooLarge)
	if !strings.Contains(w.Body.String(), `"detail":"Request body is too large"`) {
		t.Fatalf("unexpected size error: %s", w.Body)
	}
	expect(t, f.do("GET", Prefix+"/state-versions/"+id, "alice", ""), http.StatusNotFound)
	expect(t, f.do("GET", Prefix+"/workspaces/states__app/current-state-version", "alice", ""), http.StatusNotFound)
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestAccMissingDependenciesAndRouteBoundaries(t *testing.T) {
	f := newFixture(t)
	f.create("app")
	f.h = f.router(Options{Items: f.items})
	expect(
		t,
		f.do(
			"POST",
			Prefix+"/workspaces/states__app/state-versions",
			"alice",
			stateCreate(stateBody(1), 1, false),
		),
		501,
	)
	expect(t, f.do("PUT", Prefix+"/state-versions/states__app__1/content?token=a.b", "", "{}"), 403)
	f.h = f.router(Options{})
	expect(t, f.do("GET", Prefix+"/account/details", "alice", ""), 501)
	expect(t, f.do("GET", Prefix+"/ping", "", ""), 204)
	for _, path := range []string{Prefix, Prefix + "/ping", Prefix + "/state-versions/a/content", "/other", Prefix + "other"} {
		want := strings.HasPrefix(path, Prefix) && path != Prefix+"other"
		if IsPath(path) != want {
			t.Fatal(path)
		}
	}
	for _, tc := range []struct {
		method, path string
		skip         bool
	}{{"GET", Prefix + "/ping", true}, {"PUT", Prefix + "/state-versions/a/content", true}, {"GET", Prefix + "/state-versions/a/content", false}, {"PUT", Prefix + "/state-versions/a/content/extra", false}, {"PUT", Prefix + "/state-versions//content", false}, {"PUT", Prefix + "/account/details?token=x", false}} {
		if SkipsAuthentication(httptest.NewRequest(tc.method, tc.path, nil)) != tc.skip {
			t.Fatal(tc)
		}
	}
}

type fixedToken struct{ token accesstest.Token }

func (v fixedToken) Verify(
	context.Context,
	string,
) (accesstest.Token, error) {
	return v.token, nil
}

func TestAccCapabilityPreservesTokenIdentityScopeAndExpiry(t *testing.T) {
	for _, kind := range []string{"scoped", "named-group", "transient", "synthetic", "transient-stored"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			f.create("app")
			name, scope, identity := "alice", "artifact:states/workspaces/app/state.latest.json:r,w,a", kernel.TokenIdentity(
				"",
			)
			if kind != "scoped" {
				scope = "applied-permissions/groups:backend"
				if err := f.db.Groups().
					Create(t.Context(), accesstest.Group{Name: "backend", AutoJoin: true}); err != nil {
					t.Fatal(err)
				}
				if err := f.db.Permissions().
					Create(t.Context(), accesstest.Permission{Name: "backend-group", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Targets: map[string]accesstest.Target{"states": {}}, Actions: accesstest.Grants{Groups: map[string]api.Actions{"backend": api.ActionRead | api.ActionWrite | api.ActionAnnotate}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "transient" {
				name = "ghost"
				identity = kernel.IdentityTransient
				scope = "applied-permissions/user"
			}
			if kind == "transient-stored" {
				identity = kernel.IdentityTransient
			}
			if kind == "synthetic" {
				name = "ghost"
				identity = kernel.IdentitySynthetic
			}
			parsed, err := kernel.ParseScope(scope)
			if err != nil {
				t.Fatal(err)
			}
			authn := accesstest.Over(t, f.db, accesstest.WithTokenVerifier(fixedToken{
				accesstest.Token{
					ID:        "original-token",
					Subject:   "jfac@fixture/users/" + name,
					Scope:     parsed,
					Identity:  identity,
					ExpiresAt: f.now.Add(30 * time.Second),
				},
			})).API().Authenticator
			p, err := authn.Token(t.Context(), "token", "")
			if err != nil {
				t.Fatal(err)
			}
			f.principal = func(kernel.Principal) kernel.Principal { return p }
			id, upload := f.pending("alice", stateBody(1), 1)
			u, _ := url.Parse(upload)
			cl, valid := hWith(f).verify(u.Query().Get("token"), id)
			expectedIdentity := identity
			if kind == "transient-stored" {
				expectedIdentity = kernel.IdentityStored
			}
			if !valid || cl.Scope == nil || *cl.Scope != scope ||
				cl.Expires != f.now.Add(30*time.Second).Unix() ||
				cl.Identity != expectedIdentity {
				t.Fatalf("capability widened token: %+v", cl)
			}
			if kind == "transient-stored" {
				if err := f.db.Users().Delete(t.Context(), "alice"); err != nil {
					t.Fatal(err)
				}
				expect(t, f.do("PUT", upload, "", stateBody(1)), 403)
				return
			}
			expect(t, f.do("PUT", upload, "", stateBody(1)), 200)
			// The state records the token's user as its creator, the name
			// its subject ends in, as locked.by does (#2512).
			latest, err := f.db.Items().Get(t.Context(), "states", false, tfbe.LatestPath("app"))
			if err != nil {
				t.Fatal(err)
			}
			props, err := f.db.Items().Properties(t.Context(), latest.ID)
			if err != nil || len(props[tfbe.PropCreator]) != 1 || props[tfbe.PropCreator][0] != name ||
				len(props[tfbe.PropCreated]) != 1 || props[tfbe.PropCreated][0] != fmt.Sprint(f.now.UnixMilli()) {
				t.Fatalf("the uploaded state's properties = %v, %v", props, err)
			}
			f.now = f.now.Add(time.Millisecond)
			_, upload = f.pending("alice", stateBody(2), 2)
			f.now = f.now.Add(30 * time.Second)
			expect(t, f.do("PUT", upload, "", stateBody(2)), 403)
		})
	}
}
