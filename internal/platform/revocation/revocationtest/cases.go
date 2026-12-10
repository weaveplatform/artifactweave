package revocationtest

import (
	"bytes"
	"log/slog"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// Exchange constructs the real client once and returns one complete protocol exchange.
type Exchange func(*testing.T, *Fixture, *revocation.Set) func() error

// Cases exercises each certificate position and reuses the same client after a changed list.
func Cases(t *testing.T, f *Fixture, family string, build Exchange) {
	t.Helper()
	for _, name := range []string{"unrevoked", "revoked leaf", "revoked intermediate", "expired crl", "connection made before a reload"} {
		t.Run(name, func(t *testing.T) {
			var root, leaf []*big.Int
			next := f.Now.Add(time.Hour)
			reason := "revoked"
			switch name {
			case "revoked leaf":
				leaf = []*big.Int{f.Leaf.Cert.SerialNumber}
			case "revoked intermediate":
				root = []*big.Int{f.Intermediate.Cert.SerialNumber}
			case "expired crl":
				next = f.Now.Add(-time.Minute)
				reason = "stale_crl"
			}
			f.Lists(t, 1, root, leaf, next)
			var logs bytes.Buffer
			o := f.Options()
			o.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			set, err := revocation.Load(o)
			must(t, err)
			exchange := build(t, f, set)
			if name == "connection made before a reload" {
				if err := exchange(); err != nil {
					t.Fatalf("unrevoked exchange: %v", err)
				}
				f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, next)
				if changed, err := set.Reload(); !changed || err != nil {
					t.Fatal(changed, err)
				}
			}
			err = exchange()
			if name == "unrevoked" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(logs.String(), `"family":"`+family+`"`) || !strings.Contains(logs.String(), `"reason":"`+reason+`"`) {
				t.Fatalf("err=%v logs=%s", err, logs.String())
			}
		})
	}
}
