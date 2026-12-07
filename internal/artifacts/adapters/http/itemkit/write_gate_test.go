package itemkit_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

type wantNothing struct{}

func (wantNothing) Wants(string, string, string) bool { return false }

func (wantNothing) Before(context.Context, artapi.GateRequest) (artapi.GateDecision, error) {
	return artapi.GateDecision{}, nil
}

// TestUnitGateWritesCarriesTheRequest: for a write request the middleware
// hands the item services the request's headers and base URL, and writes
// the warnings they add as X-JFrog-Worker-Warning before the status line,
// whether the handler writes the header, the body or flushes first; reads
// pass through untouched, and without a gate it is the handler itself.
func TestUnitGateWritesCarriesTheRequest(t *testing.T) {
	kit := &itemkit.Kit{Gate: wantNothing{}}
	var seen artapi.GateClient
	for name, answer := range map[string]func(http.ResponseWriter){
		"header": func(w http.ResponseWriter) { w.WriteHeader(http.StatusCreated) },
		"body":   func(w http.ResponseWriter) { _, _ = w.Write([]byte("x")) },
		"flush":  func(w http.ResponseWriter) { http.NewResponseController(w).Flush() }, //nolint:errcheck // a recorder flushes
	} {
		h := kit.GateWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = artapi.GateClientFrom(r.Context())
			artapi.AddGateWarning(r.Context(), "careful")
			answer(w)
		}))
		req := httptest.NewRequest(http.MethodPut, "/artifactory/libs/a", nil)
		req.Header.Set("User-Agent", "jf")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("X-JFrog-Worker-Warning") != "careful" || seen.Header.Get("User-Agent") != "jf" {
			t.Fatalf("%s: %v, client %+v", name, rec.Header(), seen)
		}
	}
	h := kit.GateWrites(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = artapi.GateClientFrom(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/artifactory/libs/a", nil))
	if seen.Header != nil {
		t.Fatalf("a read carried the request: %+v", seen)
	}
	plain := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if got := (&itemkit.Kit{}).GateWrites(plain); got == nil {
		t.Fatal("no handler without a gate")
	}
}
