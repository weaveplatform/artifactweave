package evidencehttp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// entityEnvelope is an envelope, signed by no known key, whose subject
// digest is the JSON object digest.
func entityEnvelope(digest string) string {
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":` + digest +
		`}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{}}`
	return `{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"ci-key","sig":"c2ln"}]}`
}

// TestUnitEntityRoutes: a create, a read and a revocation by an entity, a
// free one and one whose id is a path, at the plain and the escaped
// spelling; every query member reaches the service by its own name; and an
// answer never holds a package's name.
func TestUnitEntityRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, id, digest, path string
		spellings              []string
	}{
		{
			"a free entity", "app-1", `{"sbom":"app-1"}`, artifactsapi.EntityPlaceholder("sbom", "app-1"),
			[]string{"sbom/app-1", "sbom/app%2D1"},
		},
		{
			"an artifact", "org/app.jar", `{"sha256":"` + hexSHA(subjectContent) + `"}`, "org/app.jar",
			[]string{"artifact/org/app.jar", "artifact/org%2Fapp.jar"},
		},
		{
			"a package version", "@s/app/versions/1.0", `{"sha256":"` + hexSHA(subjectContent) + `"}`, "org/app.jar",
			[]string{"package-version/@s/app/versions/1.0", "package-version/@s%2Fapp%2Fversions%2F1.0"},
		},
	} {
		for _, address := range tc.spellings {
			api, _, admin := subjectAPI(t)
			api.Service.Leads = leadOf{asked: "libs-local @s/app 1.0", lead: artifactsapi.LeadFile{Repository: "libs-local", Path: "org/app.jar"}}
			h := chi.NewRouter()
			api.RegisterRoutes(h)
			do := func(method, target, body string) (int, map[string]any) {
				t.Helper()
				req := httptest.NewRequest(method, entityPrefix+target, strings.NewReader(body))
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req.WithContext(admin(req.Context())))
				var out map[string]any
				if rec.Body.Len() > 0 {
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
						t.Fatalf("%s %s: %d %s", method, target, rec.Code, rec.Body)
					}
				}
				return rec.Code, out
			}
			list := func(query string) []any {
				t.Helper()
				code, out := do(http.MethodGet, address+"?repo=libs-local"+query, "")
				found, _ := out["evidence"].([]any)
				if code != http.StatusOK || found == nil {
					t.Fatalf("GET %s%s: %d %v", address, query, code, out)
				}
				return found
			}
			if got := list(""); len(got) != 0 {
				t.Errorf("%s: before a create: %v", address, got)
			}
			code, created := do(http.MethodPost, address+"?repo=libs-local&providerId=ci", entityEnvelope(tc.digest))
			if code != http.StatusCreated || created["path"] != tc.path || created["repository"] != "libs-local" || created["provider_id"] != "ci" {
				t.Errorf("POST %s: %d %v; want evidence of %s", address, code, created, tc.path)
				continue
			}
			if subject := fmt.Sprint(created["subject"]); subject != "map[name: version:]" {
				t.Errorf("POST %s: the subject is %s, want it empty", address, subject)
			}
			if got := list("&predicate_categories=Workflow"); len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(created) {
				t.Errorf("GET %s: %v, want the created record", address, got)
			}
			if got := list("&predicate_categories=Other"); len(got) != 0 {
				t.Errorf("GET %s of another category: %v", address, got)
			}
			name, _ := created["name"].(string)
			if code, out := do(http.MethodDelete, address+"/"+name+"?repo=libs-local", ""); code != http.StatusNoContent || out != nil {
				t.Errorf("DELETE %s: %d %v, want 204 and no body", address, code, out)
			}
			if got := list(""); len(got) != 0 {
				t.Errorf("%s: after the revocation: %v", address, got)
			}
			if got := list("&include_revoked=true"); len(got) != 1 {
				t.Errorf("%s: after the revocation, with revoked evidence: %v", address, got)
			}
		}
	}
}

// TestUnitEntityRouteRefusals: the scopes are read from the query, a
// malformed address and a query value are 400, a body past the limit is
// 413, a revocation needs an id and a name, a store that fails one is the
// 503, and without evidence files every operation answers 501.
func TestUnitEntityRouteRefusals(t *testing.T) {
	h, files := subjectRouter(t)
	do := func(method, target string, body io.Reader) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, entityPrefix+target, body))
		var doc struct {
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
			t.Errorf("%s %s: %d %s, want one error", method, target, rec.Code, rec.Body)
			return rec.Code, ""
		}
		return rec.Code, doc.Errors[0].Message
	}
	const (
		scope    = "an entity takes only one scope: a repository, a project or an application"
		selector = "the path is not an entity type, an id and an evidence file name"
	)
	for _, tc := range []struct {
		target string
		code   int
		text   string
	}{
		{"sbom/app-1", http.StatusNotFound, "Repository sbom-entity not found"},
		{"sbom/app-1?project=p1", http.StatusNotFound, "Repository p1-sbom-entity not found"},
		{"sbom/app-1?application=shop", http.StatusNotFound, "Repository shop-sbom-entity not found"},
		{"sbom/app-1?repo=nowhere", http.StatusNotFound, "Repository nowhere not found"},
		{"sbom/app-1?repo=libs-local&project=p1", http.StatusBadRequest, scope},
		{"sbom/app-1?project=p1&application=shop", http.StatusBadRequest, scope},
		{"sbom/a/b", http.StatusBadRequest, "the entity id is not one path segment of the characters [-_.A-Za-z0-9]"},
		{"sbom/a%20b", http.StatusBadRequest, "the entity id is not one path segment of the characters [-_.A-Za-z0-9]"},
		{"sbom/", http.StatusBadRequest, "the entity id is not one path segment of the characters [-_.A-Za-z0-9]"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if code, text := do(method, tc.target, strings.NewReader(entityEnvelope(`{"sbom":"app-1"}`))); code != tc.code || text != tc.text {
				t.Errorf("%s %s: %d %q, want %d %q", method, tc.target, code, text, tc.code, tc.text)
			}
		}
	}
	for _, target := range []string{"sbom/app-1/", "sbom//doc.json"} {
		if code, text := do(http.MethodDelete, target, nil); code != http.StatusBadRequest || text != selector {
			t.Errorf("DELETE %s: %d %q, want 400 %q", target, code, text, selector)
		}
	}
	if code, text := do(http.MethodDelete, "sbom/app-1/doc.json?project=p1", nil); code != http.StatusNotFound || text != "Repository p1-sbom-entity not found" {
		t.Errorf("a revocation in a missing repository: %d %q", code, text)
	}
	if code, text := do(http.MethodGet, "sbom/app-1?repo=libs-local&include_revoked=maybe", nil); code != http.StatusBadRequest || text != "include_revoked is not a boolean" {
		t.Errorf("a query value that is no boolean: %d %q", code, text)
	}
	chunked := httptest.NewRequest(http.MethodPost, entityPrefix+"sbom/app-1?repo=libs-local", io.LimitReader(zeroes{}, maxBody+1))
	chunked.ContentLength = -1
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, chunked)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body past the limit: %d %s, want 413", rec.Code, rec.Body)
	}
	if len(files.stored) != 0 || len(files.entities) != 0 {
		t.Errorf("the refusals stored %d files and %d placeholders", len(files.stored), len(files.entities))
	}

	api, _, admin := subjectAPI(t)
	failure := errors.New("the database is away")
	api.Service.Store = brokenStore{Store: api.Service.Store, err: failure}
	broken := chi.NewRouter()
	api.RegisterRoutes(broken)
	var cause error
	req := httptest.NewRequest(http.MethodDelete, entityPrefix+"sbom/app-1/doc.json?repo=libs-local", nil)
	req = req.WithContext(httpkit.WithCause(admin(req.Context()), &cause))
	rec = httptest.NewRecorder()
	broken.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || !errors.Is(cause, failure) {
		t.Errorf("a revocation that cannot be written: %d %s, cause %v", rec.Code, rec.Body, cause)
	}

	bare := chi.NewRouter()
	EvidenceAPI{}.RegisterRoutes(bare)
	for _, target := range []string{"sbom/app-1", "artifact/org/app.jar"} {
		for method, suffix := range map[string]string{http.MethodGet: "", http.MethodPost: "", http.MethodDelete: "/doc.json"} {
			rec := httptest.NewRecorder()
			bare.ServeHTTP(rec, httptest.NewRequest(method, entityPrefix+target+suffix, failingBody{}))
			if rec.Code != http.StatusNotImplemented {
				t.Errorf("%s %s without evidence files: %d %s, want 501", method, target, rec.Code, rec.Body)
			}
		}
	}
}
