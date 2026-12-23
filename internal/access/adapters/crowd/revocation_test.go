package crowd

import (
	"crypto/tls"
	"net/http"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

// TestUnitCrowdClientRevocation runs the Crowd client
// against the Crowd model behind the revocation fixture's TLS listener:
// the fixture serves the certificate chain whose CRLs each case revokes,
// and passes every request on to the model. The family the refusal is logged and counted
// under is the client's, "crowd".
func TestUnitCrowdClientRevocation(t *testing.T) {
	m, snap := crowdModel(t)
	target, err := url.Parse(m.URL())
	if err != nil {
		t.Fatal(err)
	}
	front := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: target.Scheme, Host: target.Host})
	front.Transport = &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: m.CertPool()}}
	revocationtest.Cases(t, revocationtest.New(t), "crowd", func(t *testing.T, f *revocationtest.Fixture, set *revocation.Set) func() error {
		srv := f.Server(t, front)
		client := &Client{Revocation: set, RootCAs: f.Roots}
		s := snap
		s.Settings.ServerURL = srv.URL + "/crowd"
		return func() error {
			_, err := client.CookieConfig(t.Context(), s)
			return err
		}
	})
}
