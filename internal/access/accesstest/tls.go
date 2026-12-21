package accesstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// fixtureServer is the loopback HTTPS server every identity-provider
// fixture but the trusted proxy runs on. Its certificate is signed by a CA
// made for this server alone, so a client that trusts one fixture's
// CertPool is refused by every other: a sign-in test that reaches the wrong
// fixture fails at the handshake instead of passing against it. It counts
// the requests each route received.
type fixtureServer struct {
	srv   *httptest.Server
	caPEM []byte
	pool  *x509.CertPool

	mu    sync.Mutex
	calls map[string]int
}

// startFixtureServer serves the routes over TLS on 127.0.0.1 until t ends.
// Each request is counted under the chi route pattern it matches, such as
// "/session/{token}", or under its path when no route matches.
func startFixtureServer(t testing.TB, routes func(chi.Router)) *fixtureServer {
	t.Helper()
	f := &fixtureServer{calls: map[string]int{}}
	r := chi.NewRouter()
	// chi takes middleware only before the first route.
	r.Use(f.count(r))
	routes(r)
	cert, caPEM, pool := fixtureCertificate(t)
	f.caPEM, f.pool = caPEM, pool
	f.srv = httptest.NewUnstartedServer(r)
	// A server's own TLS settings: no outbound client is configured here,
	// which is why internal/layout exempts this file from its client rule.
	f.srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// count records the request before the handler runs. Counting after it
// would race the test: a client can read an answer whose headers were
// flushed early, such as signed metadata larger than the write buffer,
// before the handler returns.
func (f *fixtureServer) count(r *chi.Mux) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			key := r.Find(chi.NewRouteContext(), req.Method, req.URL.Path)
			if key == "" {
				key = req.URL.Path
			}
			f.mu.Lock()
			f.calls[key]++
			f.mu.Unlock()
			next.ServeHTTP(w, req)
		})
	}
}

// URL is the server's base URL, https://127.0.0.1:port.
func (f *fixtureServer) URL() string { return f.srv.URL }

// CAPEM is the PEM of the CA that signed the server's certificate.
func (f *fixtureServer) CAPEM() []byte { return append([]byte(nil), f.caPEM...) }

// CertPool holds only the CA that signed the server's certificate.
func (f *fixtureServer) CertPool() *x509.CertPool { return f.pool.Clone() }

// Calls is how many requests the route endpoint received, named by its
// chi pattern as the fixture's doc comment lists it.
func (f *fixtureServer) Calls(endpoint string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[endpoint]
}

// fixtureCertificate is a fresh CA and a server certificate it signs for
// the loopback names, so the fixture is reached as 127.0.0.1, ::1 or
// localhost.
func fixtureCertificate(t testing.TB) (tls.Certificate, []byte, *x509.CertPool) {
	t.Helper()
	now := time.Now()
	caKey := mustECKey(t)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "accesstest fixture CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key := mustECKey(t)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), pool
}

func mustECKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// errFixture reports a browser step at a fixture that failed.
var errFixture = errors.New("identity fixture")

// randomToken is 32 random bytes in base64url, for codes, tokens and IDs.
func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b64(b)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// writeJSON answers v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
