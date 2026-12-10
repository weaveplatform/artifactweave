package revocation_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"log/slog"
	"math/big"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnitLoad(t *testing.T) {
	for _, name := range []string{"PEM several blocks", "DER", "garbage", "broken PEM before valid block", "crl signed by the wrong issuer", "no configured issuer", "issuer certificate without a list", "issuing distribution point", "delta crl", "indirect crl entry", "critical entry extension", "unknown critical extension", "four minutes ahead", "six minutes ahead", "no NextUpdate", "stale at load", "issuer files without CRL files", "unreadable file", "non-CA issuer"} {
		t.Run(name, func(t *testing.T) {
			f := revocationtest.New(t)
			o := f.Options()
			o.Now = func() time.Time { return f.Now }
			var logs bytes.Buffer
			o.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			tmpl := &x509.RevocationList{Number: big.NewInt(2), ThisUpdate: f.Now.Add(-2 * time.Hour), NextUpdate: f.Now.Add(time.Hour)}
			f.Issuers(t, f.Intermediate)
			var der []byte
			invalid := true
			switch name {
			case "PEM several blocks":
				f.Issuers(t, f.Root, f.Intermediate)
				invalid = false
			case "DER":
				write(t, f.IssuerFile, f.Intermediate.Cert.Raw)
				der = f.Intermediate.DER(t, tmpl)
				invalid = false
			case "garbage":
				der = []byte("garbage")
			case "broken PEM before valid block":
				good, err := os.ReadFile(f.CRLFile)
				if err != nil {
					t.Fatal(err)
				}
				der = append([]byte("-----BEGIN X509 CRL-----\nbroken\n"), good...)
			case "crl signed by the wrong issuer":
				der = f.Other.DER(t, tmpl)
			case "no configured issuer":
				o.IssuerFiles = nil
			case "issuer certificate without a list":
				f.Issuers(t, f.Intermediate, f.Other)
				der = f.Intermediate.DER(t, tmpl)
			case "issuing distribution point", "delta crl", "unknown critical extension":
				ext := pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 28}, Value: []byte{5, 0}}
				if name == "delta crl" {
					ext.Id[3] = 27
				}
				if name == "unknown critical extension" {
					ext.Id[3] = 99
					ext.Critical = true
				}
				tmpl.ExtraExtensions = []pkix.Extension{ext}
				der = f.Intermediate.DER(t, tmpl)
			case "indirect crl entry", "critical entry extension":
				ext := pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 29}, Value: []byte{5, 0}}
				if name == "critical entry extension" {
					ext.Id[3] = 99
					ext.Critical = true
				}
				tmpl.RevokedCertificateEntries = []x509.RevocationListEntry{{SerialNumber: big.NewInt(55), RevocationTime: f.Now, ExtraExtensions: []pkix.Extension{ext}}}
				der = f.Intermediate.DER(t, tmpl)
			case "four minutes ahead", "six minutes ahead":
				tmpl.ThisUpdate = f.Now.Add(4 * time.Minute)
				invalid = false
				if name == "six minutes ahead" {
					tmpl.ThisUpdate = f.Now.Add(6 * time.Minute)
					invalid = true
				}
				der = f.Intermediate.DER(t, tmpl)
			case "no NextUpdate":
				der = resign(t, f.Intermediate, f.Intermediate.DER(t, tmpl), func(r *pkix.TBSCertificateList) { r.NextUpdate = time.Time{} })
			case "stale at load":
				tmpl.NextUpdate = f.Now.Add(-time.Minute)
				der = f.Intermediate.DER(t, tmpl)
				invalid = false
			case "issuer files without CRL files":
				o.CRLFiles = nil
			case "unreadable file":
				o.CRLFiles = []string{f.CRLFile + ".missing"}
			case "non-CA issuer":
				f.Issuers(t, f.Leaf)
			}
			if der != nil {
				write(t, f.CRLFile, der)
			}
			s, err := revocation.Load(o)
			if invalid {
				if !errors.Is(err, revocation.ErrInvalid) || s != nil || (!strings.Contains(err.Error(), f.IssuerFile) && !strings.Contains(err.Error(), f.CRLFile)) {
					t.Fatalf("set=%v err=%v", s, err)
				}
				return
			}
			if err != nil || !s.Enabled() {
				t.Fatal(err)
			}
			if name == "stale at load" && (!errors.Is(s.Check(state(f), "mail"), revocation.ErrStale) || !strings.Contains(logs.String(), `"level":"ERROR"`)) {
				t.Fatalf("stale startup %s", logs.String())
			}
		})
	}
}

// x509.CreateRevocationList requires both Number and NextUpdate. Re-sign
// these ordinary test lists to exercise the documented optional-number rule.
func resign(t *testing.T, id revocationtest.Identity, der []byte, edit func(*pkix.TBSCertificateList)) []byte {
	t.Helper()
	var crl pkix.CertificateList
	_, err := asn1.Unmarshal(der, &crl)
	storekit.Must(t, err)
	crl.TBSCertList.Raw = nil
	edit(&crl.TBSCertList)
	body := storekit.Get[[]byte](t)(asn1.Marshal(crl.TBSCertList))
	sig := ed25519.Sign(id.Key, body)
	crl.SignatureValue = asn1.BitString{Bytes: sig, BitLength: 8 * len(sig)}
	return storekit.Get[[]byte](t)(asn1.Marshal(crl))
}

func TestUnitReload(t *testing.T) {
	t.Run("hourly limit per issuer and refusal cause", func(t *testing.T) {
		f := revocationtest.New(t)
		now := f.Now
		f.Lists(t, 1, nil, nil, now.Add(-time.Minute))
		var logs bytes.Buffer
		opts := f.Options()
		opts.Now = func() time.Time { return now }
		opts.Log = slog.New(slog.NewJSONHandler(&logs, nil))
		set, err := revocation.Load(opts)
		storekit.Must(t, err)
		for _, invalid := range [][]byte{[]byte("invalid"), []byte("-----BEGIN CERTIFICATE-----")} {
			write(t, f.CRLFile, invalid)
			for range 2 {
				_, err = set.Reload()
				storekit.WantErr(t, err, revocation.ErrInvalid)
			}
		}
		if strings.Count(logs.String(), "outbound TLS CRL stale") != 2 || strings.Count(logs.String(), "outbound TLS CRL reload refused") != 2 {
			t.Fatal(logs.String())
		}
		now = now.Add(time.Hour)
		_, err = set.Reload()
		storekit.WantErr(t, err, revocation.ErrInvalid)
		if strings.Count(logs.String(), "outbound TLS CRL stale") != 4 || strings.Count(logs.String(), "outbound TLS CRL reload refused") != 3 ||
			strings.Contains(logs.String(), f.CRLFile) {
			t.Fatal(logs.String())
		}
	})

	t.Run("each superseded list logged once", func(t *testing.T) {
		f := revocationtest.New(t)
		f.Issuers(t, f.Root)
		start, expiry := f.Now.Add(-time.Minute), f.Now.Add(time.Hour)
		first := f.Root.CRL(t, 1, start, expiry)
		second := f.Root.CRL(t, 2, start, expiry)
		revocationtest.Blocks(t, f.CRLFile, "X509 CRL", first, second)
		var logs bytes.Buffer
		opts := f.Options()
		opts.Log = slog.New(slog.NewJSONHandler(&logs, nil))
		set, err := revocation.Load(opts)
		storekit.Must(t, err)
		revocationtest.Blocks(t, f.CRLFile, "X509 CRL", first, second, f.Root.CRL(t, 3, start, expiry))
		changed, err := set.Reload()
		storekit.Must(t, err)
		if !changed || strings.Count(logs.String(), "outbound TLS CRL superseded") != 2 {
			t.Fatal(logs.String())
		}
	})

	t.Run("concurrent checks and subscription cancellation", func(t *testing.T) {
		f := revocationtest.New(t)
		o := f.Options()
		o.Log = slog.New(slog.DiscardHandler)
		set := storekit.Get[*revocation.Set](t)(revocation.Load(o))
		var calls atomic.Int64
		var stop func()
		stop = set.OnChange(func() { calls.Add(1); stop() })
		var checkers sync.WaitGroup
		done := make(chan struct{})
		for range 3 {
			checkers.Go(func() {
				cs := state(f)
				for {
					select {
					case <-done:
						return
					default:
						if err := set.Check(cs, "ldap"); err != nil && !errors.Is(err, revocation.ErrRevoked) {
							t.Errorf("partial list during reload: %v", err)
							return
						}
						unsubscribe := set.OnChange(func() {})
						unsubscribe()
					}
				}
			})
		}
		defer func() { close(done); checkers.Wait() }()
		for n := int64(2); n <= 9; n++ {
			var revoked []*big.Int
			if n%2 == 0 {
				revoked = serial(f.Leaf)
			}
			f.Lists(t, n, nil, revoked, f.Now.Add(time.Hour))
			changed, err := set.Reload()
			if !changed || err != nil {
				t.Fatal(changed, err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("callback ran %d times after canceling itself", calls.Load())
		}
	})
	t.Run("unnumbered list and numbered rollback", func(t *testing.T) {
		f := revocationtest.New(t)
		f.Issuers(t, f.Intermediate)
		writeLists := func(ders ...[]byte) { revocationtest.Blocks(t, f.CRLFile, "X509 CRL", ders...) }
		expiry := f.Now.Add(time.Hour)
		old := f.Intermediate.CRL(t, 9, f.Now.Add(-2*time.Hour), expiry)
		bare := resign(t, f.Intermediate, f.Intermediate.CRL(t, 1, f.Now.Add(-time.Hour), expiry, f.Leaf.Cert.SerialNumber), func(r *pkix.TBSCertificateList) {
			r.Extensions = slices.DeleteFunc(r.Extensions, func(ext pkix.Extension) bool { return ext.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 20}) })
		})
		writeLists(old, bare)
		set := f.Load(t)
		storekit.WantErr(t, set.Check(state(f), "ldap"), revocation.ErrRevoked)
		writeLists(bare, old)
		changed, err := set.Reload()
		if !changed || err != nil {
			t.Fatal(changed, err)
		}
		storekit.WantErr(t, set.Check(state(f), "ldap"), revocation.ErrRevoked)
		writeLists(bare)
		_, err = set.Reload()
		storekit.Must(t, err)
		writeLists(f.Intermediate.CRL(t, 8, f.Now, expiry))
		changed, err = set.Reload()
		if changed || !errors.Is(err, revocation.ErrInvalid) {
			t.Fatal(changed, err)
		}
		storekit.WantErr(t, set.Check(state(f), "ldap"), revocation.ErrRevoked)
	})
	for _, name := range []string{"changed content", "same size and time, new content", "unchanged bytes", "bad file", "older list", "issuer loses its list"} {
		t.Run(name, func(t *testing.T) {
			f := revocationtest.New(t)
			f.Lists(t, 2, nil, []*big.Int{big.NewInt(6)}, f.Now.Add(time.Hour))
			var logs bytes.Buffer
			tel, err := observe.New(observe.Options{Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tel.Shutdown(t.Context())
			o := f.Options()
			o.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			o.Meters = tel.Meters()
			set, err := revocation.Load(o)
			if err != nil {
				t.Fatal(err)
			}
			called := 0
			stop := set.OnChange(func() { called++ })
			canceled := set.OnChange(func() { t.Error("canceled callback fired") })
			canceled()
			canceled()
			invalid := false
			switch name {
			case "changed content", "same size and time, new content":
				fi, err := os.Stat(f.CRLFile)
				if err != nil {
					t.Fatal(err)
				}
				f.Lists(t, 3, nil, serial(f.Leaf), f.Now.Add(time.Hour))
				if name == "same size and time, new content" {
					if err := os.Chtimes(f.CRLFile, fi.ModTime(), fi.ModTime()); err != nil {
						t.Fatal(err)
					}
					after, err := os.Stat(f.CRLFile)
					if err != nil || after.Size() != fi.Size() || !after.ModTime().Equal(fi.ModTime()) {
						t.Fatal("fixture did not preserve size and time", err)
					}
				}
			case "bad file":
				write(t, f.CRLFile, []byte("invalid"))
				invalid = true
			case "older list":
				f.Lists(t, 1, nil, serial(f.Leaf), f.Now.Add(time.Hour))
				invalid = true
			case "issuer loses its list":
				f.Issuers(t, f.Intermediate)
				revocationtest.Blocks(t, f.CRLFile, "X509 CRL", f.Intermediate.CRL(t, 3, f.Now.Add(-time.Hour), f.Now.Add(time.Hour), f.Leaf.Cert.SerialNumber))
				invalid = true
			}
			changed, err := set.Reload()
			if invalid {
				if !errors.Is(err, revocation.ErrInvalid) || changed || called != 0 || set.Check(state(f), "mail") != nil {
					t.Fatalf("accepted partial reload: %v %v %d", changed, err, called)
				}
				if _, err = set.Reload(); !errors.Is(err, revocation.ErrInvalid) {
					t.Fatal(err)
				}
				var metrics bytes.Buffer
				if err := tel.WriteText(t.Context(), &metrics, nil); err != nil {
					t.Fatal(err)
				}
				if strings.Count(logs.String(), `"level":"ERROR"`) != 1 || strings.Contains(logs.String(), f.CRLFile) ||
					!strings.Contains(metrics.String(), "artifactweave_outbound_tls_crl_reload_failures_total 2") {
					t.Fatalf("logs=%s metrics=%s", logs.String(), metrics.String())
				}
			} else if name == "unchanged bytes" {
				if err != nil || changed || called != 0 {
					t.Fatal(changed, err, called)
				}
			} else if err != nil || !changed || called != 1 || !errors.Is(set.Check(state(f), "mail"), revocation.ErrRevoked) {
				t.Fatal(changed, err, called)
			}
			stop()
		})
	}
}
