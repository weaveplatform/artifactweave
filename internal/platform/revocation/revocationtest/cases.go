package revocationtest

import (
	"bytes"
	"context"
	"log/slog"
	"math/big"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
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

// RevokeBeforeSend changes the list after connection acquisition but before
// handing the socket to the request writer. Only a fresh handshake may follow.
func (f *Fixture) RevokeBeforeSend(t *testing.T, set *revocation.Set) context.Context {
	t.Helper()
	f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, f.Now.Add(time.Hour))
	var acquired atomic.Int32
	t.Cleanup(func() {
		if got := acquired.Load(); got != 1 {
			t.Errorf("acquired %d connections, want one before the refused handshake", got)
		}
	})
	return httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		if acquired.Add(1) == 1 {
			if changed, err := set.Reload(); !changed || err != nil {
				t.Errorf("reload at connection handover: changed=%t, error=%v", changed, err)
			}
		}
	}})
}
