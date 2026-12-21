package acceptance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

// identityFixtures are the identity-provider fixtures a scenario started,
// for the sign-in features to reuse: the SAML IdP, the OIDC issuer,
// navikt's mock-oauth2-server, the Crowd model and the trusted proxy.
type identityFixtures struct {
	saml   *accesstest.SAMLIdP
	oidc   *accesstest.Issuer
	navikt *containertest.OAuth2MockEndpoint
	crowd  *accesstest.Crowd
	proxy  *accesstest.Proxy
}

// scenarioTB is the test's testing.TB with Cleanup moved to the end of
// the scenario, so a fixture a scenario starts stops with it rather than
// when the whole feature run ends.
type scenarioTB struct {
	testing.TB
	w *world
}

func (s scenarioTB) Cleanup(f func()) { s.w.closers = append(s.w.closers, f) }

func (w *world) fixtureTB() testing.TB { return scenarioTB{TB: w.t, w: w} }

// registerIdentityFixtures binds the steps that start the identity-provider
// fixtures (internal/access/accesstest, pkg/containertest) and check that
// each serves its protocol over TLS under its own CA. They are fixture-only
// smoke checks: each fetch trusts the fixture's CertPool. The server's own
// trust of a fixture is proven by the sign-in features that add its root
// pool.
func (w *world) registerIdentityFixtures(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		w.idp = identityFixtures{}
		return ctx, nil
	})
	sc.Step(`^a SAML identity provider is running$`, w.startSAMLIdP)
	sc.Step(`^the SAML identity provider serves signed metadata over TLS$`, w.samlMetadataOverTLS)
	sc.Step(`^an OIDC issuer is running$`, w.startOIDCIssuer)
	sc.Step(`^navikt's OpenID Provider is running$`, w.startNavikt)
	sc.Step(`^the OIDC issuer and navikt serve discovery over TLS$`, w.discoveryOverTLS)
	sc.Step(`^a Crowd model is running for application "([^"]*)" with password "([^"]*)"$`, w.startCrowd)
	sc.Step(`^the Crowd model answers application "([^"]*)" with password "([^"]*)" with status (\d+)$`, w.crowdAnswers)
	sc.Step(`^a trusted proxy asserts "([^"]*)" in header "([^"]*)" in front of a recording server$`, w.startTrustedProxy)
	sc.Step(`^a request through the proxy claiming "([^"]*)" in header "([^"]*)" reaches the server as "([^"]*)"$`, w.throughProxy)
}

func (w *world) startSAMLIdP() error {
	w.idp.saml = accesstest.StartSAMLIdP(w.fixtureTB())
	return nil
}

func (w *world) startOIDCIssuer() error {
	w.idp.oidc = accesstest.StartIssuer(w.fixtureTB())
	return nil
}

func (w *world) startNavikt() error {
	ctx := context.Background()
	if err := containertest.CheckLinux(ctx); err != nil {
		w.t.Logf("skipping: %v", err)
		return godog.ErrSkip
	}
	ep, stop, err := containertest.RunOAuth2Mock(ctx)
	if err != nil {
		return err
	}
	w.closers = append(w.closers, stop)
	w.idp.navikt = &ep
	return nil
}

func (w *world) startCrowd(app, password string) error {
	w.idp.crowd = accesstest.StartCrowd(w.fixtureTB(), accesstest.CrowdOptions{AppName: app, AppPassword: password})
	return nil
}

// trusting is an HTTP client that trusts only pool.
func trusting(pool *x509.CertPool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &http.Client{Transport: tr}
}

func get(client *http.Client, url string) (int, []byte, error) {
	resp, err := client.Get(url) //nolint:noctx // a step's short fetch
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func (w *world) samlMetadataOverTLS() error {
	p := w.idp.saml.Primary
	status, body, err := get(trusting(p.CertPool()), p.MetadataURL())
	if err != nil {
		return err
	}
	if status != http.StatusOK || !strings.Contains(string(body), `entityID="`+p.EntityID()+`"`) ||
		!strings.Contains(string(body), "X509Certificate") || !strings.Contains(string(body), "SignatureValue") {
		return fmt.Errorf("metadata answered %d: %.200s", status, body)
	}
	// Another fixture's CA does not verify it.
	if _, _, err := get(trusting(w.idp.saml.Other.CertPool()), p.MetadataURL()); err == nil {
		return errors.New("a client trusting the other provider's CA was answered")
	}
	return nil
}

func (w *world) discoveryOverTLS() error {
	for _, c := range []struct {
		issuer string
		pool   *x509.CertPool
	}{
		{w.idp.oidc.Primary.URL(), w.idp.oidc.Primary.CertPool()},
		{w.idp.navikt.Issuer("artifactweave"), w.idp.navikt.CertPool()},
	} {
		status, body, err := get(trusting(c.pool), c.issuer+"/.well-known/openid-configuration")
		if err != nil {
			return err
		}
		var doc struct {
			Issuer  string `json:"issuer"`
			JWKSURI string `json:"jwks_uri"`
		}
		if err := json.Unmarshal(body, &doc); err != nil || status != http.StatusOK || doc.Issuer != c.issuer || doc.JWKSURI == "" {
			return fmt.Errorf("discovery at %s answered %d: %.200s", c.issuer, status, body)
		}
	}
	return nil
}

func (w *world) crowdAnswers(app, password string, want int) error {
	c := w.idp.crowd
	req, err := http.NewRequest(http.MethodGet, c.URL()+"/rest/usermanagement/1/config/cookie", nil) //nolint:noctx // a step's short fetch
	if err != nil {
		return err
	}
	req.SetBasicAuth(app, password)
	resp, err := trusting(c.CertPool()).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != want {
		return fmt.Errorf("the Crowd model answered %d, want %d", resp.StatusCode, want)
	}
	return nil
}

func (w *world) startTrustedProxy(user, header string) error {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(rw, strings.Join(r.Header.Values(header), ","))
	}))
	w.closers = append(w.closers, srv.Close)
	w.idp.proxy = accesstest.StartTrustedProxy(w.fixtureTB(), srv.URL, accesstest.ProxyOptions{
		Header: header, Value: func(*http.Request) string { return user },
	})
	return nil
}

func (w *world) throughProxy(claimed, header, want string) error {
	req, err := http.NewRequest(http.MethodGet, w.idp.proxy.URL()+"/", nil) //nolint:noctx // a step's short fetch
	if err != nil {
		return err
	}
	req.Header.Set(header, claimed)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if string(got) != want || len(w.idp.proxy.Requests()) != 1 {
		return fmt.Errorf("the server saw %q in %s, want %q", got, header, want)
	}
	return nil
}
