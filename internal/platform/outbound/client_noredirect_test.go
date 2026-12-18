package outbound

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// TestUnitClientNoRedirectsReturnsEveryRedirect checks that NoRedirects
// hands a GET's same-origin redirect and a POST's redirect back as the
// answer, and that the redirect target is never requested.
func TestUnitClientNoRedirectsReturnsEveryRedirect(t *testing.T) {
	var followed atomic.Int32
	r := chi.NewRouter()
	r.HandleFunc("/from", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/to", http.StatusFound)
	})
	r.HandleFunc("/to", func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL)
	policy, err := NewPolicy([]string{Origin(base)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(ClientOptions{
		Revocation: revocation.Off(), Family: "webhook", Base: base, Policy: policy, NoRedirects: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		res, err := client.Do(request(t, method, srv.URL+"/from", ""))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/to" {
			t.Fatalf("%s: status %d location %q", method, res.StatusCode, res.Header.Get("Location"))
		}
	}
	if followed.Load() != 0 {
		t.Fatalf("redirect target requested %d times", followed.Load())
	}
}
