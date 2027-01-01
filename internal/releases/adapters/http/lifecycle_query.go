package releaseshttp

import (
	"net/http"
	"strings"
)

// bundleBooleans are the boolean query parameters of the release bundle v2
// operations.
var bundleBooleans = []string{"async", "fail_fast", "dry_run", "order_asc", "is_remote_delete_by_distribution"}

// BundleQuery rewrites the boolean query parameters of a release bundle v2
// request to what research 47 captured ("Boolean query parameters"), before
// the generated server binds them: "true" in any letter case is true, an
// empty value is the parameter left out, so its default, and anything else
// is false. None is refused.
//
// It runs before the binding and not on the binding's errors, because the
// generated binding takes "1" and "t" for true, where the capture reads
// both as false. Every other request reaches next as it came.
func BundleQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" && bundlePath(r.URL.Path) {
			if raw, changed := bundleQuery(r); changed {
				u := *r.URL
				u.RawQuery = raw
				// A shallow copy, so that the caller's request keeps the
				// query it was sent with.
				r = r.WithContext(r.Context())
				r.URL = &u
			}
		}
		next.ServeHTTP(w, r)
	})
}

// bundlePath reports whether path is of a release bundle v2 operation.
func bundlePath(path string) bool {
	_, rest, ok := strings.Cut(path, "/api/v2/release_bundle")
	return ok && (rest == "" || strings.HasPrefix(rest, "/"))
}

// bundleQuery returns r's query with each boolean parameter rewritten, and
// whether any was there. The first value of a repeated parameter decides.
func bundleQuery(r *http.Request) (string, bool) {
	q := r.URL.Query()
	changed := false
	for _, name := range bundleBooleans {
		values, ok := q[name]
		if !ok {
			continue
		}
		changed = true
		switch {
		case values[0] == "":
			q.Del(name)
		case strings.EqualFold(values[0], "true"):
			q.Set(name, "true")
		default:
			q.Set(name, "false")
		}
	}
	return q.Encode(), changed
}
