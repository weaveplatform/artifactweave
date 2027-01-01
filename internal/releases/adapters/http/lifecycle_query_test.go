package releaseshttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestUnitLifecycleBundleQuery: a boolean query parameter of a release
// bundle v2 request is true for "true" in any letter case, left out when
// it is empty and false for anything else, "1" and "t" included; other
// parameters, other paths and the caller's own request are left alone.
func TestUnitLifecycleBundleQuery(t *testing.T) {
	var seen *http.Request
	handler := BundleQuery(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r }))
	const create = "/lifecycle/api/v2/release_bundle"
	for _, c := range []struct{ name, method, target, want string }{
		{"true", http.MethodPost, create + "?async=true", "async=true"},
		{"true in capitals", http.MethodPost, create + "?async=TRUE", "async=true"},
		{"true in mixed case", http.MethodPost, create + "?dry_run=tRuE", "dry_run=true"},
		{"false", http.MethodPost, create + "?async=false", "async=false"},
		{"one", http.MethodPost, create + "?async=1", "async=false"},
		{"t", http.MethodPost, create + "?fail_fast=t", "fail_fast=false"},
		{"yes", http.MethodPatch, create + "?dry_run=yes", "dry_run=false"},
		{"zero", http.MethodPatch, create + "?async=0", "async=false"},
		{"a word", http.MethodDelete, create + "/records/app/1?async=perhaps", "async=false"},
		{"empty", http.MethodPost, create + "?async=", ""},
		{"empty, without the sign", http.MethodPost, create + "?async", ""},
		{"empty beside another", http.MethodPost, create + "?async=&project=alpha", "project=alpha"},
		{"a repeated one, by its first value", http.MethodPost, create + "?async=zz&async=true", "async=false"},
		{"every one", http.MethodDelete, create + "/records/app/1?is_remote_delete_by_distribution=1&async=True", "async=true&is_remote_delete_by_distribution=false"},
		{"the order of a list", http.MethodGet, create + "/records/deleted?order_asc=TRUE&order_by=name", "order_asc=true&order_by=name"},
		{"the order of a list, not true", http.MethodGet, create + "/records/app?order_asc=t", "order_asc=false"},
		{"a finalize", http.MethodPost, create + "/app/1/finalize?async=yes", "async=false"},
		{"no boolean", http.MethodGet, create + "/names?project=alpha&limit=zz", "project=alpha&limit=zz"},
		{"no query", http.MethodGet, create + "/names", ""},
		{"a promotion", http.MethodPost, "/lifecycle/api/v2/promotion/records/app/1?async=1", "async=1"},
		{"a path that only starts so", http.MethodGet, "/lifecycle/api/v2/release_bundles?async=1", "async=1"},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		sent := r.URL.RawQuery
		handler.ServeHTTP(httptest.NewRecorder(), r)
		if seen.URL.RawQuery != c.want {
			t.Errorf("%s: %s reached the handler as %q, want %q", c.name, c.target, seen.URL.RawQuery, c.want)
		}
		if seen.URL.Path != r.URL.Path || seen.Method != c.method {
			t.Errorf("%s: the request reached the handler as %s %s", c.name, seen.Method, seen.URL.Path)
		}
		if r.URL.RawQuery != sent {
			t.Errorf("%s: the caller's request now has the query %q", c.name, r.URL.RawQuery)
		}
	}
}
