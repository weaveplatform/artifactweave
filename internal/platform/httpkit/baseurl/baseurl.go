package baseurl

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
)

type ctxKey struct{}

// OverrideHeader is the header Artifactory clients and proxies use to force the
// base URL for one request.
const OverrideHeader = "X-JFrog-Override-Base-Url"

// Resolve returns the base URL for r without a trailing slash. configured is
// the operator-supplied base URL and may be empty. A header that does not form
// a trusted URL is passed over for the next source, not refused: the request
// itself is fine, only its claim about the public address is not.
func Resolve(r *http.Request, configured string) string {
	if v := strings.TrimSpace(r.Header.Get(OverrideHeader)); trusted(v) {
		return strings.TrimRight(v, "/")
	}
	if configured != "" {
		return strings.TrimRight(configured, "/")
	}
	// A forwarded host counts only beside a forwarded scheme, as in Artifactory:
	// a proxy that describes the public address sends both, while a host alone
	// may be one a client sent and the proxy passed on.
	host := ForwardedHost(r)
	scheme := strings.ToLower(first(r.Header.Get("X-Forwarded-Proto")))
	if host != "" && trusted(scheme+"://"+host) {
		// A forwarded port is only meaningful when the host carries none; proxies
		// that put the port in X-Forwarded-Host must not get it twice.
		if port := first(r.Header.Get("X-Forwarded-Port")); isPort(port) && !hasPort(host) &&
			!isDefaultPort(scheme, port) {
			host = net.JoinHostPort(strings.Trim(host, "[]"), port)
		}
		return scheme + "://" + host
	}
	return requestScheme(r) + "://" + r.Host
}

// trusted reports whether a URL taken from a request header may become the base
// of the links clients follow and send credentials to: http or https, with a
// host, and without user information, a query or a fragment, any of which
// would change where a path appended to it leads. The rule is Artifactory
// 7.161.26's (HttpUtils.isTrustedOverrideBaseUrl, research 17).
func trusted(raw string) bool {
	// Artifactory's parser refuses these and url.Parse does not. An empty query
	// or fragment also has to be caught here, since url.Parse drops a lone "#".
	if strings.ContainsAny(raw, "?#\\\"<>^`{|} ") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil
}

// ForwardedHost is the host the client addressed as the outermost proxy saw
// it: the first entry of X-Forwarded-Host, or "" when there is none. Each
// proxy in a chain appends the host it received, so the first entry is the
// client-facing one and later entries are internal (research 17). An empty
// first entry names no host, so it is ignored rather than trusting a later,
// internal one.
func ForwardedHost(r *http.Request) string {
	return first(r.Header.Get("X-Forwarded-Host"))
}

// first is the first comma-separated entry of a forwarded header, trimmed.
func first(v string) string {
	entry, _, _ := strings.Cut(v, ",")
	return strings.TrimSpace(entry)
}

// hasPort reports whether host ends in a port, bracketed IPv6 included.
func hasPort(host string) bool {
	_, port, err := net.SplitHostPort(host)
	return err == nil && port != ""
}

func isPort(s string) bool {
	return s != "" && len(s) <= 5 && strings.Trim(s, "0123456789") == ""
}

// Middleware stores the resolved base URL in the request context, with
// configured as the fixed configured base URL.
func Middleware(configured string) func(http.Handler) http.Handler {
	return Dynamic(func(context.Context) string { return configured })
}

// Dynamic is Middleware with the configured base URL read per request:
// the configuration module's effective value, which an administrator
// changes at run time (PUT /api/system/configuration/baseUrl). It is read
// once per request and stored beside the resolved base, so the Docker
// subdomain method and every link in one answer agree on it.
func Dynamic(configured func(context.Context) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := configured(r.Context())
			ctx := context.WithValue(r.Context(), ctxKey{}, Resolve(r, c))
			ctx = context.WithValue(ctx, configuredKey{}, c)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// configuredKey holds the configured base URL Dynamic read.
type configuredKey struct{}

// Configured returns the configured base URL the middleware read for this
// request, whatever headers resolved the request's own base, and false
// when the middleware did not run.
func Configured(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(configuredKey{}).(string)
	return v, ok
}

// From returns the base URL stored by Middleware, or "" when the middleware
// did not run. Callers treat "" as a programming error, not a fallback.
func From(ctx context.Context) string {
	v, _ := ctx.Value(ctxKey{}).(string)
	return v
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func isDefaultPort(scheme, port string) bool {
	return (scheme == "https" && port == "443") || (scheme == "http" && port == "80")
}
