package releaseshttp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestUnitLifecycleBundleQuery: a boolean query parameter of a release
// bundle v2 or promotion request is true for "true" in any letter case, left out when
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
		{"a promotion", http.MethodPost, "/lifecycle/api/v2/promotion/records/app/1?async=1", "async=false"},
		{"a promotion that waits", http.MethodPost, "/lifecycle/api/v2/promotion/records/app/1?async=FALSE&operation=move", "async=false&operation=move"},
		{"the order of a promotion list", http.MethodGet, "/lifecycle/api/v2/promotion/records/app?order_asc=True", "order_asc=true"},
		{"the promotions at a stage", http.MethodGet, "/lifecycle/api/v2/promotion/release-bundles-by-environment/DEV?order_asc=", ""},
		{"a path that only starts so", http.MethodGet, "/lifecycle/api/v2/release_bundles?async=1", "async=1"},
		{"a promotion path that only starts so", http.MethodGet, "/lifecycle/api/v2/promotions?async=1", "async=1"},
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

// TestUnitLifecycleDeleteBody: a delete of a version reaches the handler
// without its body, whatever it held and with or without a query, since a
// delete is answered the same for any body; the caller's request keeps it.
// A tag's delete, another method on the version and a delete elsewhere
// keep theirs.
func TestUnitLifecycleDeleteBody(t *testing.T) {
	var seen *http.Request
	handler := BundleQuery(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r }))
	const records = "/lifecycle/api/v2/release_bundle/records/"
	for _, c := range []struct {
		name, method, target string
		kept                 bool
	}{
		{"a delete", http.MethodDelete, records + "app/1", false},
		{"a delete with a query", http.MethodDelete, records + "app/1?async=no&project=alpha", false},
		{"a delete with a closing slash", http.MethodDelete, records + "app/1/", false},
		{"a tag's delete", http.MethodDelete, records + "app/1/tag", true},
		{"a delete of a name alone", http.MethodDelete, records + "app", true},
		{"a tag's write", http.MethodPut, records + "app/1/tag", true},
		{"a read of the version", http.MethodGet, records + "app/1", true},
		{"a promotion's delete", http.MethodDelete, "/lifecycle/api/v2/promotion/records/app/1", true},
	} {
		r := httptest.NewRequest(c.method, c.target, strings.NewReader("{"))
		handler.ServeHTTP(httptest.NewRecorder(), r)
		got, err := io.ReadAll(seen.Body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if want := map[bool]string{true: "{", false: ""}[c.kept]; string(got) != want || seen.ContentLength != int64(len(want)) {
			t.Errorf("%s: the handler read the body %q of the length %d, want %q", c.name, got, seen.ContentLength, want)
		}
		if sent, err := io.ReadAll(r.Body); err != nil || c.kept == (len(sent) != 0) || r.ContentLength != 1 {
			// A kept body is the one the handler has read to its end.
			t.Errorf("%s: the caller's request has %q left of the length %d (%v)", c.name, sent, r.ContentLength, err)
		}
	}
}
