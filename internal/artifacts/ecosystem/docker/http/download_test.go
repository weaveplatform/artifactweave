package dockerhttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// pullRequest drops every value of each header a pull ignores from a copy,
// keeps If-None-Match and If-Modified-Since, which a pull answers with 304,
// and leaves the request it was given as it was sent. A request without
// any of them is returned as it is.
func TestUnitPullRequest(t *testing.T) {
	kept := []string{"If-None-Match", "If-Modified-Since", "Accept"}
	plain := httptest.NewRequest(http.MethodGet, "/v2/docker-local/app/manifests/v1", nil)
	for _, k := range kept {
		plain.Header.Set(k, k)
	}
	if got := pullRequest(plain, true); got != plain {
		t.Fatal("a request without an ignored header was copied")
	}
	for _, tc := range []struct {
		method string
		ranged bool
		want   string
	}{
		{http.MethodGet, true, "bytes=0-4"},
		{http.MethodGet, false, ""},
		{http.MethodHead, true, ""},
	} {
		r := httptest.NewRequest(tc.method, "/v2/docker-local/app/manifests/v1", nil)
		r.Header.Set("Range", "bytes=0-4")
		r.Header.Set("If-Range", "a")
		got := pullRequest(r, tc.ranged).Header
		if got.Get("Range") != tc.want || (got.Get("If-Range") == "") != (tc.want == "") {
			t.Fatalf("%s ranged=%t keeps %v", tc.method, tc.ranged, got)
		}
	}
	for _, name := range append([]string{"Range", "If-Range"}, ignoredOnPull...) {
		r := httptest.NewRequest(http.MethodHead, "/v2/docker-local/app/manifests/v1", nil)
		r.Header.Add(name, "a")
		r.Header.Add(name, "b")
		for _, k := range kept {
			r.Header.Set(k, k)
		}
		got := pullRequest(r, true)
		if got == r || len(got.Header.Values(name)) != 0 {
			t.Fatalf("%s: %v", name, got.Header)
		}
		for _, k := range kept {
			if got.Header.Get(k) != k {
				t.Fatalf("%s: %s dropped: %v", name, k, got.Header)
			}
		}
		if len(r.Header.Values(name)) != 2 {
			t.Fatalf("%s: the caller's request changed: %v", name, r.Header)
		}
	}
}
