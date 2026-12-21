package app

import (
	"net/http"
	"net/netip"
	"testing"
)

// httpSSOStatusRows covers the HTTP SSO settings (HSSO-01, HSSO-02). Both
// operations are administrator-only; the status router trusts no proxy, so
// an enabling body is refused (TestAccHTTPSSOStatusTrustedProxies answers it
// with a trust list), and a variable that names a credential header is
// refused before anything is written.
func httpSSOStatusRows() []statusCase {
	const (
		get  = "GET /access/api/v1/httpsso"
		put  = "PUT /access/api/v1/httpsso"
		base = "/access/api/v1/httpsso"
	)
	return []statusCase{
		{get, base, "admin", "", 200},
		{get, base, "user", "", 403},
		{get, base, "", "", 401},

		{put, base, "admin", `{"http_sso_proxied":false,"remote_user_request_variable":"REMOTE_USER"}`, 200},
		{put, base, "admin", `{"remote_user_request_variable":"Authorization"}`, 400},
		{put, base, "admin", `{"http_sso_proxied":true}`, 400},
		{put, base, "user", `{"http_sso_proxied":false}`, 403},
		{put, base, "", `{"http_sso_proxied":false}`, 401},
	}
}

// TestAccHTTPSSOStatusTrustedProxies: with http_sso.trusted_proxies set to
// 192.0.2.0/24, the router accepts the enabling body the status table
// refuses.
func TestAccHTTPSSOStatusTrustedProxies(t *testing.T) {
	h, _ := newStatusFixture(t, false, func(c *RouterConfig) {
		c.HTTPSSOTrustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	})
	headers := basic("admin", "pw")
	headers["Content-Type"] = "application/json"
	if rec := do(t, h, http.MethodPut, "/access/api/v1/httpsso", headers, `{"http_sso_proxied":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enabling with a trust list: %d %s", rec.Code, rec.Body)
	}
}
