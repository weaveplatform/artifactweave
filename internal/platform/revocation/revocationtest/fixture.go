package revocationtest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Identity owns an ephemeral certificate and its signing key.
type Identity struct {
	Cert *x509.Certificate
	Key  ed25519.PrivateKey
}

// Fixture owns an isolated chain and a second issuer of the same name.
type Fixture struct {
	Root, Intermediate, Other, Leaf Identity
	Roots                           *x509.CertPool
	TLS                             tls.Certificate
	IssuerFile, CRLFile             string
	Now                             time.Time
}

// New creates an independent certificate chain and initial unrevoked lists.
func New(t testing.TB, peerIPs ...net.IP) *Fixture {
	t.Helper()
	f := &Fixture{Now: time.Now().UTC().Truncate(time.Second), Roots: x509.NewCertPool()}
	f.Root = identity(t, f.Now, "fixture root", nil, true, 1)
	f.Intermediate = identity(t, f.Now, "fixture intermediate", &f.Root, true, 2)
	f.Other = identity(t, f.Now, "fixture intermediate", &f.Root, true, 3)
	f.Leaf = identity(t, f.Now, "localhost", &f.Intermediate, false, 4, peerIPs...)
	f.Roots.AddCert(f.Root.Cert)
	f.TLS = tls.Certificate{Certificate: [][]byte{f.Leaf.Cert.Raw, f.Intermediate.Cert.Raw}, PrivateKey: f.Leaf.Key, Leaf: f.Leaf.Cert}
	dir := t.TempDir()
	f.IssuerFile = filepath.Join(dir, "issuers.pem")
	f.CRLFile = filepath.Join(dir, "lists.pem")
	f.Issuers(t, f.Root, f.Intermediate)
	f.Lists(t, 1, nil, nil, f.Now.Add(time.Hour))
	return f
}

func identity(t testing.TB, now time.Time, name string, parent *Identity, ca bool, n int64, peerIPs ...net.IP) Identity {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(n),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  ca,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	if ca {
		template.KeyUsage |= x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	} else {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.DNSNames = []string{"localhost", "fixture.test"}
		template.IPAddresses = append([]net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}, peerIPs...)
	}
	if parent == nil {
		parent = &Identity{template, key}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent.Cert, pub, parent.Key)
	must(t, err)
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return Identity{cert, key}
}

// DER signs a CRL template exactly as provided.
func (id Identity) DER(t testing.TB, tmpl *x509.RevocationList) []byte {
	t.Helper()
	data, err := x509.CreateRevocationList(rand.Reader, tmpl, id.Cert, id.Key)
	must(t, err)
	return data
}

// CRL builds a complete numbered list for the given serials.
func (id Identity) CRL(t testing.TB, n int64, this, next time.Time, serials ...*big.Int) []byte {
	t.Helper()
	tmpl := &x509.RevocationList{Number: big.NewInt(n), ThisUpdate: this, NextUpdate: next}
	for _, serial := range serials {
		tmpl.RevokedCertificateEntries = append(tmpl.RevokedCertificateEntries, x509.RevocationListEntry{SerialNumber: serial, RevocationTime: this})
	}
	return id.DER(t, tmpl)
}

// Blocks writes a PEM bundle to path using a rename so reloads see complete fixtures.
func Blocks(t testing.TB, path, kind string, ders ...[]byte) {
	t.Helper()
	var body bytes.Buffer
	for _, der := range ders {
		must(t, pem.Encode(&body, &pem.Block{Type: kind, Bytes: der}))
	}
	must(t, os.WriteFile(path+".new", body.Bytes(), 0o600))
	must(t, os.Rename(path+".new", path))
}

// Issuers replaces the issuer bundle.
func (f *Fixture) Issuers(t testing.TB, ids ...Identity) {
	t.Helper()
	ders := make([][]byte, 0, len(ids))
	for _, id := range ids {
		ders = append(ders, id.Cert.Raw)
	}
	Blocks(t, f.IssuerFile, "CERTIFICATE", ders...)
}

// Lists installs both issuer CRLs. The first serials are revoked by the root.
func (f *Fixture) Lists(t testing.TB, n int64, rootSerials, leafSerials []*big.Int, next time.Time) {
	t.Helper()
	this := f.Now.Add(-2 * time.Hour)
	Blocks(t, f.CRLFile, "X509 CRL", f.Root.CRL(t, n, this, next, rootSerials...), f.Intermediate.CRL(t, n, this, next, leafSerials...))
}

// Options selects the fixture files for a revocation set.
func (f *Fixture) Options() revocation.Options {
	return revocation.Options{CRLFiles: []string{f.CRLFile}, IssuerFiles: []string{f.IssuerFile}}
}

// Load creates a set and fails the test on invalid fixture inputs.
func (f *Fixture) Load(t testing.TB) *revocation.Set {
	t.Helper()
	s, err := revocation.Load(f.Options())
	must(t, err)
	return s
}

// Server serves h with the fixture chain on a loopback TLS listener.
func (f *Fixture) Server(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{f.TLS}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}
