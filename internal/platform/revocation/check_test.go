package revocation_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func state(f *revocationtest.Fixture) tls.ConnectionState {
	return tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{f.Leaf.Cert, f.Intermediate.Cert, f.Root.Cert}}}
}
func serial(id revocationtest.Identity) []*big.Int { return []*big.Int{id.Cert.SerialNumber} }

func TestUnitCheck(t *testing.T) {
	for _, name := range []string{"unrevoked chain", "revoked leaf", "revoked intermediate", "same name other key", "issuer not configured", "expired crl", "two lists newest wins", "newest list stale", "one clean chain", "no verified chain", "previous verification", "anchor"} {
		t.Run(name, func(t *testing.T) {
			f := revocationtest.New(t)
			now := f.Now
			opt := f.Options()
			opt.Now = func() time.Time { return now }
			cs := state(f)
			var want error
			switch name {
			case "revoked leaf":
				f.Lists(t, 1, nil, serial(f.Leaf), now.Add(time.Hour))
				want = revocation.ErrRevoked
			case "revoked intermediate":
				f.Lists(t, 1, serial(f.Intermediate), nil, now.Add(time.Hour))
				want = revocation.ErrRevoked
			case "same name other key", "one clean chain":
				cs.VerifiedChains[0][1] = f.Other.Cert
				want = revocation.ErrUnverified
				if name == "one clean chain" {
					cs.VerifiedChains = append(cs.VerifiedChains, state(f).VerifiedChains[0])
					want = nil
				}
			case "issuer not configured":
				f.Issuers(t, f.Root)
				revocationtest.Blocks(t, f.CRLFile, "X509 CRL", f.Root.CRL(t, 1, now.Add(-time.Hour), now.Add(time.Hour), f.Leaf.Cert.SerialNumber))
			case "expired crl":
				want = revocation.ErrStale
			case "two lists newest wins", "newest list stale":
				f.Issuers(t, f.Intermediate)
				oldNext, newNext := now.Add(-time.Minute), now.Add(time.Hour)
				if name == "newest list stale" {
					oldNext, newNext = newNext, oldNext
					want = revocation.ErrStale
				}
				old := f.Intermediate.CRL(t, 1, now.Add(-2*time.Hour), oldNext, f.Leaf.Cert.SerialNumber)
				var newerSerials []*big.Int
				if name == "newest list stale" {
					newerSerials = serial(f.Leaf)
				}
				newer := f.Intermediate.CRL(t, 2, now.Add(-time.Hour), newNext, newerSerials...)
				revocationtest.Blocks(t, f.CRLFile, "X509 CRL", newer, old)
			case "no verified chain":
				cs.VerifiedChains = nil
				want = revocation.ErrUnverified
			case "anchor":
				cs.VerifiedChains = [][]*x509.Certificate{{f.Leaf.Cert}}
				f.Lists(t, 1, nil, serial(f.Leaf), now.Add(time.Hour))
			}
			set, err := revocation.Load(opt)
			if err != nil {
				t.Fatal(err)
			}
			if name == "expired crl" {
				now = now.Add(2 * time.Hour)
			}
			if name == "previous verification" {
				want = errors.New("previous callback refused")
				cfg := set.Apply(&tls.Config{MinVersion: tls.VersionTLS12, VerifyConnection: func(tls.ConnectionState) error { return want }}, "ldap")
				err = cfg.VerifyConnection(cs)
			} else {
				err = set.Check(cs, "ldap")
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
		})
	}
	t.Run("resumed session", testResumed)
}

func testResumed(t *testing.T) {
	f := revocationtest.New(t)
	router := chi.NewRouter()
	router.Get("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "fixture") })
	srv := f.Server(t, router)
	set := f.Load(t)
	resumed := false
	cfg := set.Apply(
		&tls.Config{
			MinVersion:         tls.VersionTLS13,
			RootCAs:            f.Roots,
			ClientSessionCache: tls.NewLRUClientSessionCache(1),
			VerifyConnection:   func(cs tls.ConnectionState) error { resumed = cs.DidResume; return nil },
		},
		"oidc",
	)
	dial := func() error {
		d := tls.Dialer{Config: cfg}
		conn, err := d.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, conn)
		return err
	}
	if err := dial(); err != nil || resumed {
		t.Fatal(err, resumed)
	}
	f.Lists(t, 2, nil, serial(f.Leaf), f.Now.Add(time.Hour))
	if changed, err := set.Reload(); !changed || err != nil {
		t.Fatal(changed, err)
	}
	if err := dial(); !errors.Is(err, revocation.ErrRevoked) || !resumed {
		t.Fatalf("second handshake: resumed=%v err=%v", resumed, err)
	}
}
