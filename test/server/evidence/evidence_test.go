package evidence_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	base        = "/evidence/api/v1"
	versionPath = base + "/system/version"
	configPath  = base + "/config"
	// configBody is the whole answer: the captured members (research 46),
	// with is_saas false because this is not the hosted service, and
	// external evidence collection supported because creates are served
	// (ruling R8); the capture's false came from the trial's licence.
	configBody = `{"evidence_file_size_limit_mb":16,"external_evidence_collection_supported":true,"is_saas":false}`
)

// world is the production router over one store and a blob store, as
// serve builds it, with the seeded administrator and reader, a user who
// holds no permission.
type world struct {
	t     *testing.T
	store harness.Store
	h     http.Handler
}

func newWorld(t *testing.T, st harness.Store) world {
	t.Helper()
	support.Seed(t, st)
	auth, err := authn.NewAuthenticator(st.Users(), st.Settings(), authn.Options{Hash: support.TestHash})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Users().Create(t.Context(), accesstest.User{Name: "reader", PasswordHash: support.CheapHash}); err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return world{t: t, store: st, h: harness.Router(harness.Config{Store: st, Blobs: blobs, Auth: auth})}
}

// anonymous switches anonymous access, which the router reads per request.
func (w world) anonymous(on bool) {
	w.t.Helper()
	if err := w.store.Settings().Put(w.t.Context(), settings.SettingAnonymousAccess, on); err != nil {
		w.t.Fatal(err)
	}
}

// get sends a GET as user with password; an empty user sends no
// credentials.
func (w world) get(path, user, password string) *httptest.ResponseRecorder {
	w.t.Helper()
	var headers map[string]string
	if user != "" {
		headers = support.Basic(user, password)
	}
	return support.Do(w.t, w.h, http.MethodGet, path, headers, "")
}

// overStores runs suite over the in-memory store and over SQLite and
// PostgreSQL.
func overStores(t *testing.T, suite func(*testing.T, harness.Store)) {
	t.Helper()
	t.Run("inmem", func(t *testing.T) { suite(t, inmem.New()) })
	// The composite store seals columns on every engine, as serve does.
	keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) { suite(t, newStore(t)) },
		sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

// messageOnly fails unless rec is an Evidence error document: one object
// whose only member is errors, holding one object whose only member is a
// non-empty message. It decodes into maps so that a status, a code or a
// details member is seen, where a struct would drop it.
func messageOnly(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Errorf("%s: %d body is not a JSON object: %v: %s", name, rec.Code, err, rec.Body)
		return
	}
	var items []map[string]json.RawMessage
	if len(doc) != 1 || json.Unmarshal(doc["errors"], &items) != nil || len(items) != 1 {
		t.Errorf("%s: %d body %s, want errors alone with one entry", name, rec.Code, rec.Body)
		return
	}
	var message string
	if len(items[0]) != 1 || json.Unmarshal(items[0]["message"], &message) != nil || message == "" {
		t.Errorf("%s: %d error %s, want message alone", name, rec.Code, rec.Body)
	}
	if err := support.CheckEnvelope(apierror.ProfileEvidence, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes()); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

// TestAccEvidenceConfig: the configuration read answers its three members,
// external evidence collection supported among them, to every
// authenticated user at config and at config/, the spelling 7.x was
// captured at, and 401 to a request without credentials whether
// anonymous access is off or on [I] (research 46, "Artifactweave
// choices"). The service version beside it answers without credentials,
// and with bad ones, since jf reads it before anything else.
func TestAccEvidenceConfig(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		for _, anonymous := range []bool{false, true} {
			w.anonymous(anonymous)
			name := map[bool]string{false: "anonymous off", true: "anonymous on"}[anonymous]
			for _, path := range []string{configPath, configPath + "/"} {
				for _, user := range []string{"admin", "reader"} {
					rec := w.get(path, user, "pw")
					if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
						strings.TrimSpace(rec.Body.String()) != configBody {
						t.Errorf("%s: GET %s as %s: %d %q %s, want 200 application/json %s",
							name, path, user, rec.Code, rec.Header().Get("Content-Type"), rec.Body, configBody)
					}
				}
				for _, c := range []struct{ who, user, password string }{
					{"no credentials", "", ""},
					{"a wrong password", "admin", "not-the-password"},
				} {
					rec := w.get(path, c.user, c.password)
					if rec.Code != http.StatusUnauthorized {
						t.Errorf("%s: GET %s with %s: %d %s, want 401", name, path, c.who, rec.Code, rec.Body)
						continue
					}
					messageOnly(t, name+": GET "+path+" with "+c.who, rec)
				}
			}
			for _, c := range []struct{ who, user, password string }{
				{"no credentials", "", ""},
				{"a wrong password", "admin", "not-the-password"},
				{"reader", "reader", "pw"},
			} {
				rec := w.get(versionPath, c.user, c.password)
				if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain" || rec.Body.String() != "7.1791.0" {
					t.Errorf("%s: GET %s with %s: %d %q %q, want 200 text/plain 7.1791.0",
						name, versionPath, c.who, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
				}
			}
		}
	})
}

// TestAccEvidenceErrorShape: a 400, a 401, a 404, a 405 and a 501 below
// /evidence/ carry {"errors":[{"message":"…"}]} and nothing else: no
// status, which the default envelope would add, and no code, which only a
// 503 may carry (TestUnitEvidenceProfile). The 501 is checked from a
// generated stub and from a hand-written one, which write through
// different code.
func TestAccEvidenceErrorShape(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		admin := support.Basic("admin", "pw")
		for _, c := range []struct {
			name, method, path string
			headers            map[string]string
			anonymous          bool
			status             int
		}{
			{"401 without credentials", http.MethodGet, configPath, nil, false, 401},
			{"401 for the anonymous user", http.MethodGet, configPath, nil, true, 401},
			{"404 for an unknown path", http.MethodGet, base + "/nothing", admin, false, 404},
			{"404 for the old prefix route", http.MethodPost, "/evidence/example", admin, false, 404},
			{"405 for a method no operation has", http.MethodPost, versionPath, admin, false, 405},
			{"501 from a generated stub", http.MethodPost, base + "/evidence/prepare", admin, false, 501},
			{"400 from a generated operation", http.MethodGet, base + "/evidence-search", admin, false, 400},
			{"400 from a generated operation's binding", http.MethodGet, base + "/evidence-search?repository_key=libs-local&limit=many", admin, false, 400},
			{"404 from a generated operation", http.MethodGet, base + "/evidence-by-id/0123abcd", admin, false, 404},
			{"501 from a hand-written stub", http.MethodGet, base + "/entity/artifact/libs-local/a/b.txt", admin, false, 501},
			{"501 from a hand-written stub, escaped", http.MethodGet, base + "/entity/artifact/libs-local%2Fa%2Fb.txt", admin, false, 501},
			{"404 from a served operation", http.MethodGet, base + "/subject/nowhere/a/b.txt", admin, false, 404},
			{"404 from a served operation, escaped", http.MethodGet, base + "/subject/nowhere%2Fa%2Fb.txt", admin, false, 404},
			{"400 from a served operation", http.MethodGet, base + "/subject/libs-local", admin, false, 400},
		} {
			w.anonymous(c.anonymous)
			rec := support.Do(t, w.h, c.method, c.path, c.headers, "")
			if rec.Code != c.status {
				t.Errorf("%s: %s %s: %d %s, want %d", c.name, c.method, c.path, rec.Code, rec.Body, c.status)
				continue
			}
			messageOnly(t, c.name, rec)
		}
	})
}

// TestAccEvidenceStubsIgnoreRequestBody: the creates and deletes that are
// not served yet answer their 501 without reading the request, at the
// {param} and at the wildcard pattern of each. They are mounted outside the management body
// limit, so a stub that read its body would read it unbounded
// (internal/app TestAccEveryBodyRouteIsBounded lists them as reading none).
func TestAccEvidenceStubsIgnoreRequestBody(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		for _, c := range []struct{ method, path, pattern string }{
			{http.MethodPost, "/entity/artifact/example", "/entity/{type}/{id}"},
			{http.MethodPost, "/entity/artifact/example/a/b.txt", "/entity/{type}/*"},
			{http.MethodDelete, "/evidence/example", "/evidence/{selector}"},
			{http.MethodDelete, "/evidence/example/a/b.txt", "/evidence/*"},
			{http.MethodDelete, "/entity/artifact/example/e.json", "/entity/{type}/{id}/{evidenceName}"},
			{http.MethodDelete, "/entity/artifact/example/a/b.txt/e.json", "/entity/{type}/{id}/*"},
		} {
			// A response is evidence only for the route that ran.
			if got := w.h.(chi.Router).Find(chi.NewRouteContext(), c.method, base+c.path); got != base+c.pattern {
				t.Errorf("%s %s: matched %q, want %q", c.method, c.path, got, base+c.pattern)
				continue
			}
			rec := support.DoWithBody(t, w.h, c.method, base+c.path, support.Basic("admin", "pw"), support.UnreadBody(t))
			if rec.Code != http.StatusNotImplemented {
				t.Errorf("%s %s: %d %s, want 501", c.method, c.path, rec.Code, rec.Body)
				continue
			}
			messageOnly(t, c.method+" "+c.path, rec)
		}
	})
}
