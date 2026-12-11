package peertls

import (
	"crypto/x509"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestUnitFixtureCertificateTrust(t *testing.T) {
	pair, public, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "peer.pem")
	if _, err := LoadRoots(path); err == nil {
		t.Fatal("accepted a missing fixture certificate")
	}
	if _, err := Roots([]byte("invalid")); err == nil {
		t.Fatal("accepted an invalid certificate")
	}
	if err := WritePublic(path, public); err != nil {
		t.Fatal(err)
	}
	if err := WritePublic(path, []byte("replacement")); err == nil {
		t.Fatal("replaced the existing fixture certificate")
	}
	pool, err := LoadRoots(path)
	if err != nil {
		t.Fatal(err)
	}
	opts := x509.VerifyOptions{Roots: pool, DNSName: "127.0.0.1"}
	if _, err := leaf.Verify(opts); err != nil {
		t.Fatal(err)
	}
	opts.DNSName = "localhost"
	var hostname x509.HostnameError
	if _, err := leaf.Verify(opts); !errors.As(err, &hostname) {
		t.Fatalf("incorrect loopback name: %v", err)
	}
	opts.DNSName = "127.0.0.1"
	_, other, err := Certificate()
	if err != nil {
		t.Fatal(err)
	}
	otherPool := x509.NewCertPool()
	otherPool.AppendCertsFromPEM(other)
	opts.Roots = otherPool
	var unknown x509.UnknownAuthorityError
	if _, err := leaf.Verify(opts); !errors.As(err, &unknown) {
		t.Fatalf("different fixture: %v", err)
	}
	opts.Roots = pool
	opts.CurrentTime = leaf.NotAfter.Add(time.Second)
	var invalid x509.CertificateInvalidError
	if _, err := leaf.Verify(opts); !errors.As(err, &invalid) || invalid.Reason != x509.Expired {
		t.Fatalf("expired certificate: %v", err)
	}
}
