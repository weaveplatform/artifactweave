package accesstest

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"testing"
)

// clientFor is an HTTP client that trusts only pool and follows no
// redirect, as a browser step reads each answer itself.
func clientFor(pool *x509.CertPool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// TestUnitFixturesTLS: every fixture but the trusted proxy serves TLS
// under a CA of its own. A client built from its CertPool, or from its
// CAPEM, verifies the served certificate; a client trusting a second
// fixture's pool is refused at the handshake; and the fixture counts the
// request that reached it.
func TestUnitFixturesTLS(t *testing.T) {
	type fixture interface {
		CAPEM() []byte
		CertPool() *x509.CertPool
		Calls(string) int
	}
	saml := StartSAMLIdP(t)
	iss := StartIssuer(t)
	crowd := StartCrowd(t, CrowdOptions{AppName: "a", AppPassword: "b"})
	other := StartGitHub(t)
	for _, tc := range []struct {
		name     string
		f        fixture
		url      string
		endpoint string
	}{
		{"saml idp", saml.Primary, saml.Primary.MetadataURL(), "/metadata"},
		{"saml idp other", saml.Other, saml.Other.MetadataURL(), "/metadata"},
		{"oidc issuer", iss.Primary, iss.Primary.URL() + "/jwks", "/jwks"},
		{"github", StartGitHub(t), "", "/user"},
		{"google", StartGoogle(t), "", "/oauth2/v1/userinfo"},
		{"uaa", StartUAA(t), "", "/userinfo"},
		{"crowd", crowd, crowd.URL() + crowdBase + "config/cookie", "config/cookie"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := tc.url
			if p, ok := tc.f.(*OAuthProvider); ok {
				target = p.APIURL()
			}
			if _, err := clientFor(other.CertPool()).Get(target); err == nil {
				t.Fatal("a client trusting another fixture's CA was answered")
			}
			if tc.f.Calls(tc.endpoint) != 0 {
				t.Fatal("a refused handshake was counted")
			}
			fromPEM := x509.NewCertPool()
			if !fromPEM.AppendCertsFromPEM(tc.f.CAPEM()) {
				t.Fatal("CAPEM holds no certificate")
			}
			for _, pool := range []*x509.CertPool{tc.f.CertPool(), fromPEM} {
				resp, err := clientFor(pool).Get(target)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
			}
			if got := tc.f.Calls(tc.endpoint); got != 2 {
				t.Fatalf("Calls(%q) = %d, want 2", tc.endpoint, got)
			}
		})
	}
}
