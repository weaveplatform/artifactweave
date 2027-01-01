package app

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/go-cmp/cmp"
)

// TestAccLifecycleRoutes holds the edges of the Lifecycle mount: what no
// operation takes answers as 7.x does, in plain text and not in the JSON
// envelope of the catch-all, and the one path that spans segments reaches
// its operation however many it has (research 47, "Reads"). This router
// has no releases module, so that operation answers the 501 the generated
// ones answer without one; lifecyclePromotionStatusPart has its answers
// over a store.
func TestAccLifecycleRoutes(t *testing.T) {
	h := testHandler()
	router, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("the router is a %T", h)
	}
	const (
		byArtifact = `{"errors":[{"status":501,"message":"not implemented by artifactweave yet"}]}`
		notFound   = "404 page not found\n"
	)
	for _, tc := range []struct {
		name, method, path, pattern string
		status                      int
		contentType, body           string
	}{
		{
			"an unknown path", http.MethodGet, "/lifecycle/api/v2/nothing", "/lifecycle/*",
			http.StatusNotFound, "text/plain; charset=utf-8", notFound,
		},
		{
			"a version of the API that does not exist", http.MethodGet, "/lifecycle/api/v1/release_bundle/names", "/lifecycle/*",
			http.StatusNotFound, "text/plain; charset=utf-8", notFound,
		},
		{
			"a method the path does not take", http.MethodDelete, "/lifecycle/api/v2/release_bundle/names", "/lifecycle/*",
			http.StatusNotFound, "text/plain; charset=utf-8", notFound,
		},
		{
			"a write to the promotions of a path", http.MethodPost, "/lifecycle/api/v2/promotion/libs-local/a/b.txt", "/lifecycle/*",
			http.StatusNotFound, "text/plain; charset=utf-8", notFound,
		},
		{
			"the promotions of a path of one segment", http.MethodGet, "/lifecycle/api/v2/promotion/libs-local",
			"/lifecycle/api/v2/promotion/{repositoryPath}",
			http.StatusNotImplemented, "application/json", byArtifact,
		},
		{
			"the promotions of a path of three segments", http.MethodGet, "/lifecycle/api/v2/promotion/libs-local/a/b.txt",
			"/lifecycle/api/v2/promotion/*",
			http.StatusNotImplemented, "application/json", byArtifact,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := router.Find(chi.NewRouteContext(), tc.method, tc.path); got != tc.pattern {
				t.Fatalf("matched %q, want %q", got, tc.pattern)
			}
			rec := do(t, h, tc.method, tc.path, nil, "")
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.contentType {
				t.Errorf("content type %q, want %q", got, tc.contentType)
			}
			if tc.contentType != "application/json" {
				if got := rec.Body.String(); got != tc.body {
					t.Errorf("body %q, want %q", got, tc.body)
				}
				return
			}
			if diff := cmp.Diff(decode(t, tc.body), decode(t, rec.Body.String())); diff != "" {
				t.Errorf("body (-want +got):\n%s", diff)
			}
		})
	}
}
