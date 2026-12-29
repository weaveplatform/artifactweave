package evidencehttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// brokenStore is a store that begins no transaction.
type brokenStore struct {
	port.Store
	err error
}

func (s brokenStore) Tx(context.Context, func(context.Context) error) error { return s.err }

// TestUnitRevokeRoute: a DELETE of a selector answers 204 with no body and
// revokes the evidence it names, at both spellings of the path; the
// record then shows only to a read that asks for revoked evidence, with
// the three revocation members; a name that names nothing answers 204
// too; and the document posted again is active under its id.
func TestUnitRevokeRoute(t *testing.T) {
	h, files := subjectRouter(t)
	do := func(method, target, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
		return rec
	}
	list := func(query string) []map[string]any {
		t.Helper()
		rec := do(http.MethodGet, subjectPrefix+"libs-local/org/app.jar"+query, "")
		var listed struct {
			Evidence []map[string]any `json:"evidence"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", query, rec.Code, rec.Body)
		}
		return listed.Evidence
	}
	body := envelopeBody()
	var created map[string]any
	if rec := do(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", body); rec.Code != http.StatusCreated ||
		json.Unmarshal(rec.Body.Bytes(), &created) != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	name, _ := created["name"].(string)
	document := ".evidence/" + hexSHA("org/app.jar") + "/" + hexSHA(subjectContent) + "/" + name

	// A name that names no evidence.
	if rec := do(http.MethodDelete, selectorPrefix+"libs-local/org/app.jar/none.json", ""); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("revoking a name that names nothing: %d %q, want 204 and no body", rec.Code, rec.Body)
	}
	if got := list(""); len(got) != 1 || len(files.properties) != 0 {
		t.Fatalf("after revoking a name that names nothing: %v listed, properties %v", got, files.properties)
	}

	for i, target := range []string{
		selectorPrefix + "libs-local/org/app.jar/" + name,
		// One segment, as a client that escapes the selector sends it.
		selectorPrefix + "libs-local%2Forg%2Fapp.jar%2F" + name,
	} {
		rec := do(http.MethodDelete, target, "")
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("DELETE %s: %d %q, want 204 and no body", target, rec.Code, rec.Body)
		}
		if got := list(""); len(got) != 0 {
			t.Errorf("revoked evidence is listed by default: %v", got)
		}
		got := list("?include_revoked=true")
		if len(got) != 1 || got[0]["id"] != created["id"] || got[0]["revoked"] != true ||
			got[0]["revoked_at"] != "2026-03-01T12:00:00Z" || got[0]["revoked_by"] != "admin" || got[0]["verified"] != false {
			t.Errorf("the revoked record: %v", got)
		}
		want := facts.OfRevocation("admin", serviceClock)
		if props := files.properties[document]; len(props) != 1 || len(props[facts.Revocation]) != 1 ||
			props[facts.Revocation][0] != want[facts.Revocation][0] {
			t.Errorf("the revoked file's properties: %v, want %v", props, want)
		}

		// The same bytes again reactivate it under its id.
		var again map[string]any
		rec = do(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", body)
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &again) != nil || again["id"] != created["id"] {
			t.Fatalf("round %d: the document posted again: %d %s", i, rec.Code, rec.Body)
		}
		for _, member := range []string{"revoked", "revoked_at", "revoked_by"} {
			if _, has := again[member]; has {
				t.Errorf("the reactivated record carries %s: %v", member, again)
			}
		}
		if got := list(""); len(got) != 1 || got[0]["id"] != created["id"] {
			t.Errorf("the reactivated record is not listed: %v", got)
		}
		if props := files.properties[document]; len(props) != 2 || len(props[facts.Verdict]) != 1 || len(props[facts.Revocation]) != 0 {
			t.Errorf("the reactivated file's properties: %v, want a verdict and no revocation", props)
		}
	}
	if rec := do(http.MethodPost, subjectPrefix+"libs-local/org/app.jar", body); rec.Code != http.StatusConflict {
		t.Errorf("the document while active: %d %s, want 409", rec.Code, rec.Body)
	}
}

// TestUnitRevokeRouteRefusals: a selector of fewer than three segments is
// refused before the service is asked; the service's refusal is answered
// as it is; a revocation that cannot be written is the 503 with its code
// and Retry-After, and leaves its cause for the access log; and without
// evidence files the operation answers 501.
func TestUnitRevokeRouteRefusals(t *testing.T) {
	h, _ := subjectRouter(t)
	errorOf := func(rec *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var doc struct {
			Errors []map[string]any `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
			t.Fatalf("error body %s", rec.Body)
		}
		return doc.Errors[0]
	}
	for _, target := range []string{
		"libs-local", "libs-local/", "libs-local/doc.json", "libs-local%2Fdoc.json", "libs-local//doc.json",
		"libs-local/org/app.jar/", "%2Forg%2Fapp.jar%2Fdoc.json", "libs-local/%2F/doc.json",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, selectorPrefix+target, nil))
		if got := errorOf(rec); rec.Code != http.StatusBadRequest || len(got) != 1 ||
			got["message"] != "the selector is not a repository key, a subject path and an evidence file name" {
			t.Errorf("DELETE %s: %d %s, want 400", target, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, selectorPrefix+"nowhere/org/app.jar/doc.json", nil))
	if got := errorOf(rec); rec.Code != http.StatusNotFound || got["message"] != "Repository nowhere not found" {
		t.Errorf("a revocation in an unknown repository: %d %s", rec.Code, rec.Body)
	}

	// The store begins no transaction.
	api, _, admin := subjectAPI(t)
	failure := errors.New("the database is away")
	api.Service.Store = brokenStore{Store: api.Service.Store, err: failure}
	broken := chi.NewRouter()
	api.RegisterRoutes(broken)
	var cause error
	req := httptest.NewRequest(http.MethodDelete, selectorPrefix+"libs-local/org/app.jar/doc.json", nil)
	req = req.WithContext(httpkit.WithCause(admin(req.Context()), &cause))
	rec = httptest.NewRecorder()
	broken.ServeHTTP(rec, req)
	got := errorOf(rec)
	if rec.Code != http.StatusServiceUnavailable || len(got) != 2 || got["code"] != "REVOCATION_NOT_PROPAGATED" ||
		got["message"] != "The revocation was not stored; try again." || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("a revocation that cannot be written: %d %s, Retry-After %q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	if !errors.Is(cause, failure) {
		t.Errorf("the access log's cause is %v, want the store's failure", cause)
	}
	// A refusal leaves no cause: it is the answer, not a fault.
	cause = nil
	req = httptest.NewRequest(http.MethodDelete, selectorPrefix+"libs-local/doc.json", nil)
	req = req.WithContext(httpkit.WithCause(admin(req.Context()), &cause))
	broken.ServeHTTP(httptest.NewRecorder(), req)
	if cause != nil {
		t.Errorf("a refused selector left the cause %v", cause)
	}

	bare := chi.NewRouter()
	EvidenceAPI{}.RegisterRoutes(bare)
	for _, target := range []string{"libs-local/org/app.jar/doc.json", "libs-local%2Forg%2Fapp.jar%2Fdoc.json", "libs-local"} {
		rec := httptest.NewRecorder()
		bare.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, selectorPrefix+target, failingBody{}))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("DELETE %s without evidence files: %d %s, want 501", target, rec.Code, rec.Body)
		}
	}
}

// TestUnitRevokedView: the three revocation members of revoked evidence,
// with the time in UTC.
func TestUnitRevokedView(t *testing.T) {
	got, err := json.Marshal(view(evidenceapi.Evidence{
		ID: "id", RevokedAt: serviceClock.In(time.FixedZone("east", 3600)), RevokedBy: "bob",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"revoked":true`, `"revoked_at":"2026-03-01T12:00:00Z"`, `"revoked_by":"bob"`} {
		if !strings.Contains(string(got), part) {
			t.Errorf("view %s lacks %s", got, part)
		}
	}
	// Revoked by no one named: the member is there, and empty.
	got, err = json.Marshal(view(evidenceapi.Evidence{ID: "id", RevokedAt: serviceClock}))
	if err != nil || !strings.Contains(string(got), `"revoked_by":""`) {
		t.Errorf("a revocation without a name: %s, %v", got, err)
	}
}
