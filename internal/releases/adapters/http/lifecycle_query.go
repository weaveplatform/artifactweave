package releaseshttp

import (
	"net/http"
	"strings"
)

// bundleBooleans are the boolean query parameters of the release bundle v2
// and promotion operations.
var bundleBooleans = []string{"async", "fail_fast", "dry_run", "order_asc", "is_remote_delete_by_distribution"}

// BundleQuery rewrites the boolean query parameters of a release bundle v2
// or promotion request to what research 47 captured ("Boolean query
// parameters"; the promotion operations read theirs the same way), before
// the generated server binds them: "true" in any letter case is true, an
// empty value is the parameter left out, so its default, and anything else
// is false. None is refused.
//
// It runs before the binding and not on the binding's errors, because the
// generated binding takes "1" and "t" for true, where the capture reads
// both as false.
//
// It also takes the body from a delete of a version. The capture answers
// such a delete the same whatever its body holds, a body that is not JSON
// included, while the generated server decodes the body the specification
// declares and would refuse that one with 400. The limit on a request's
// declared length is applied before this, so it still holds. Every other
// request reaches next as it came.
func BundleQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !bundlePath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		raw, changed := r.URL.RawQuery, false
		if raw != "" {
			raw, changed = bundleQuery(r)
		}
		bodiless := r.Method == http.MethodDelete && versionPath(r.URL.Path)
		if !changed && !bodiless {
			next.ServeHTTP(w, r)
			return
		}
		// A shallow copy, so that the caller's request keeps the query and
		// the body it was sent with.
		r = r.WithContext(r.Context())
		if changed {
			u := *r.URL
			u.RawQuery = raw
			r.URL = &u
		}
		if bodiless {
			r.Body, r.ContentLength = http.NoBody, 0
		}
		next.ServeHTTP(w, r)
	})
}

// versionPath reports whether path is of one version's record: the two
// segments of its name and version after "records", and nothing more, so
// that a tag's delete is not taken for it.
func versionPath(path string) bool {
	_, rest, ok := strings.Cut(path, "/api/v2/release_bundle/records/")
	return ok && strings.Count(strings.Trim(rest, "/"), "/") == 1
}

// bundlePath reports whether path is of a release bundle v2 operation or of
// a promotion operation.
func bundlePath(path string) bool {
	for _, base := range []string{"/api/v2/release_bundle", "/api/v2/promotion"} {
		if _, rest, ok := strings.Cut(path, base); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			return true
		}
	}
	return false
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
