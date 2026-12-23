package oidcidp

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// DefaultTimeout bounds each call to an identity provider [I]: a sign-in
// waits on the browser's own request, which must not hang on a slow IdP.
const DefaultTimeout = 10 * time.Second

// MaxBody caps every answer an identity provider sends [I], as infraweave's
// githuboauth.MaxBody does: discovery, keys, tokens and user documents are
// all far smaller.
const MaxBody = 1 << 20

// errTooLarge refuses an answer past MaxBody. It is an error, never a
// shorter body: a JWKS or token cut at the cap could still parse.
var errTooLarge = errors.New("oauth sign-in: identity provider answer larger than 1 MiB")

// Options configures NewClient.
type Options struct {
	// Revocation is the runtime's outbound TLS revocation set, family
	// "oauth"; nil or an empty set checks nothing.
	Revocation *revocation.Set
	// RootCAs verifies the identity providers' certificates; nil is the
	// system trust. Tests pass their issuers' own CAs here.
	RootCAs *x509.CertPool
	// Timeout bounds each call; zero means DefaultTimeout.
	Timeout time.Duration
}

// NewClient is the one client every sign-in call goes through: token,
// userinfo, GitHub's user API, discovery and keys. It takes its proxy from
// the environment, checks revocation, caps each answer at MaxBody and
// follows no redirect, so a token endpoint cannot bounce a code or a
// client secret to another host.
func NewClient(o Options) *http.Client {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	tr := &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: o.RootCAs},
	}
	var base http.RoundTripper = tr
	if o.Revocation.Enabled() {
		// As idtoken's oidcTransport: the pool retires whole on a CRL
		// change, so HTTP/2 multiplexing cannot outlive a revocation.
		tr.TLSClientConfig = o.Revocation.Apply(tr.TLSClientConfig, "oauth")
		tr.ForceAttemptHTTP2 = true
		base = outbound.RevocableTransport(tr, o.Revocation)
	}
	return &http.Client{
		Timeout:       o.Timeout,
		Transport:     bounded{base: base},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// bounded caps every answer body it returns at MaxBody.
type bounded struct{ base http.RoundTripper }

func (b bounded) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := b.base.RoundTrip(r)
	if err != nil {
		return nil, err //nolint:wrapcheck // the transport's error, which the flow replaces before any caller sees it
	}
	if resp.ContentLength > MaxBody {
		_ = resp.Body.Close()
		return nil, errTooLarge
	}
	resp.Body = &capped{rc: resp.Body, left: MaxBody}
	return resp, nil
}

// capped reads at most MaxBody bytes and fails at the first byte past it.
type capped struct {
	rc   io.ReadCloser
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.rc.Read(p)
	if int64(n) > c.left {
		c.left = -1
		return 0, errTooLarge
	}
	c.left -= int64(n)
	if c.left == 0 && n > 0 && err == nil {
		// A reader that stops at exactly MaxBody, as x/oauth2's own limit
		// does, would never ask for the byte past it, and would parse the
		// cut answer: look for that byte now.
		var one [1]byte
		switch m, perr := c.rc.Read(one[:]); {
		case m > 0:
			c.left = -1
			return 0, errTooLarge
		case perr != nil:
			err = perr
		}
	}
	return n, err //nolint:wrapcheck // io.EOF must reach the reader unwrapped
}

func (c *capped) Close() error { return c.rc.Close() } //nolint:wrapcheck // the body's own close
