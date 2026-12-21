package containertest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// navikt's mock-oauth2-server, pinned by its index digest, which covers
// linux/amd64 and linux/arm64 (checked with docker buildx imagetools
// inspect on 2026-12-21). It is a real OpenID Provider written
// independently of this project, so a relying party proven against it
// was not written against the in-process issuer of internal/access/
// accesstest alone. .github/workflows/emulator-copy.yml reads these four
// lines, so keep each on one line in this shape, and runs whenever this
// file changes, so a bump copies the new digest in the same change.
const (
	oauth2MockDigest  = "sha256:67da92438a93d4a79d5b7104c3bca6c150a12c21d8f5de154269bec741a2d531"
	OAuth2MockImage   = "ghcr.io/navikt/mock-oauth2-server:8.1.0@" + oauth2MockDigest
	oauth2MockCopy    = "ghcr.io/weaveplatform/artifactweave-emulators/mock-oauth2-server"
	oauth2MockCopyTag = "8.1.0"
)

// oauth2MockSources: navikt publishes only on ghcr.io, so the second
// source is the project's own copy, as for Azurite (#1463).
var oauth2MockSources = []string{OAuth2MockImage, oauth2MockCopy + ":" + oauth2MockCopyTag + "@" + oauth2MockDigest}

// oauth2MockConfig turns on the sign-in form and TLS under a certificate
// the server generates at start for localhost and 127.0.0.1.
const oauth2MockConfig = `{"interactiveLogin":true,"httpServer":{"type":"NettyWrapper","ssl":{}}}`

// OAuth2MockEndpoint addresses a mock-oauth2-server, whose every path
// segment is an issuer of its own, with its own keys.
type OAuth2MockEndpoint struct {
	// BaseURL is https://host:port, without a trailing slash.
	BaseURL string
	// CAPEM is the self-signed certificate the server presents, the only
	// thing a client needs to trust to reach it.
	CAPEM []byte
}

// Issuer is the identifier of the issuer at path segment name, which is
// also its base URL.
func (e OAuth2MockEndpoint) Issuer(name string) string { return e.BaseURL + "/" + name }

// OAuth2Mock starts mock-oauth2-server for t, or skips t where Docker
// cannot run Linux containers.
func OAuth2Mock(t *testing.T) OAuth2MockEndpoint {
	t.Helper()
	RequireLinux(t)
	ep, stop, err := RunOAuth2Mock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return ep
}

// RunOAuth2Mock starts mock-oauth2-server and returns its endpoint and a
// function that removes it, for callers without a *testing.T; check
// CheckLinux first. It returns once the default issuer serves discovery.
func RunOAuth2Mock(ctx context.Context) (OAuth2MockEndpoint, func(), error) {
	return runOAuth2Mock(ctx, oauth2MockSources)
}

// runOAuth2Mock is RunOAuth2Mock from the given sources, so a test can
// start it from its second source alone.
func runOAuth2Mock(ctx context.Context, sources []string) (OAuth2MockEndpoint, func(), error) {
	image, err := requireImage(ctx, sources...)
	if err != nil {
		return OAuth2MockEndpoint{}, nil, fmt.Errorf("start mock-oauth2-server: %w", err)
	}
	ctr, err := testcontainers.Run(ctx, image,
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithEnv(map[string]string{"JSON_CONFIG": oauth2MockConfig}),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/default/.well-known/openid-configuration").
			WithPort("8080/tcp").
			// The certificate is generated at start; it is trusted only
			// once read, below.
			WithTLS(true, &tls.Config{InsecureSkipVerify: true}). //nolint:gosec // read before trusted
			WithStartupTimeout(2*time.Minute)),
	)
	stop := func() { _ = testcontainers.TerminateContainer(ctr) }
	if err != nil {
		stop()
		return OAuth2MockEndpoint{}, nil, fmt.Errorf("start mock-oauth2-server: %w", err)
	}
	base, err := ctr.PortEndpoint(ctx, "8080/tcp", "https")
	if err != nil {
		stop()
		return OAuth2MockEndpoint{}, nil, fmt.Errorf("mock-oauth2-server endpoint: %w", err)
	}
	certPEM, err := presentedCertificate(ctx, base)
	if err != nil {
		stop()
		return OAuth2MockEndpoint{}, nil, err
	}
	return OAuth2MockEndpoint{BaseURL: strings.TrimSuffix(base, "/"), CAPEM: certPEM}, stop, nil
}

// presentedCertificate is the PEM of the leaf certificate the server at
// base presents, which it generated at start and signed itself.
func presentedCertificate(ctx context.Context, base string) ([]byte, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("mock-oauth2-server endpoint: %w", err)
	}
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // read before trusted
	conn, err := dialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, fmt.Errorf("mock-oauth2-server certificate: %w", err)
	}
	defer func() { _ = conn.Close() }()
	tc, ok := conn.(*tls.Conn)
	if !ok || len(tc.ConnectionState().PeerCertificates) == 0 {
		return nil, fmt.Errorf("mock-oauth2-server at %s presents no certificate", base)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tc.ConnectionState().PeerCertificates[0].Raw}), nil
}

// CertPool holds the server's certificate.
func (e OAuth2MockEndpoint) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(e.CAPEM)
	return pool
}

// errOAuth2Mock reports a browser step at mock-oauth2-server that failed.
var errOAuth2Mock = errors.New("mock-oauth2-server")

// maxHops bounds the redirects SignIn follows at the server.
const maxHops = 10

// SignIn plays the browser at an issuer of the server: it sends the
// authorization request authorizeURL with client, which must trust
// CAPEM, fills in the sign-in form with subject and a JSON object of
// claims, and follows the server's redirects until one leaves its host. It
// returns that redirect's target: the relying party's redirect URI with a
// code or an error, and the state.
func (e OAuth2MockEndpoint) SignIn(
	ctx context.Context, client *http.Client, authorizeURL, subject string, claims map[string]any,
) (*url.URL, error) {
	at, err := url.Parse(authorizeURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errOAuth2Mock, err)
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errOAuth2Mock, err)
	}
	for range maxHops {
		resp, err := c.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errOAuth2Mock, req.URL.Redacted(), err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errOAuth2Mock, req.URL.Redacted(), err)
		}
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			next, err := req.URL.Parse(resp.Header.Get("Location"))
			if err != nil {
				return nil, fmt.Errorf("%w: redirect from %s: %w", errOAuth2Mock, req.URL.Redacted(), err)
			}
			if next.Host != at.Host {
				return next, nil
			}
			if req, err = http.NewRequestWithContext(ctx, http.MethodGet, next.String(), nil); err != nil {
				return nil, fmt.Errorf("%w: %w", errOAuth2Mock, err)
			}
		case resp.StatusCode == http.StatusOK && strings.Contains(string(body), `name="username"`):
			if req, err = loginRequest(ctx, req.URL, subject, claims); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: %s answered %d: %.200s", errOAuth2Mock, req.URL.Redacted(), resp.StatusCode, body)
		}
	}
	return nil, fmt.Errorf("%w: more than %d redirects at %s", errOAuth2Mock, maxHops, at.Host)
}

// loginRequest posts the subject and claims to the sign-in form at u.
func loginRequest(ctx context.Context, u *url.URL, subject string, claims map[string]any) (*http.Request, error) {
	if claims == nil {
		claims = map[string]any{}
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return nil, fmt.Errorf("%w: claims: %w", errOAuth2Mock, err)
	}
	form := url.Values{"username": {subject}, "claims": {string(raw)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errOAuth2Mock, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req, nil
}
