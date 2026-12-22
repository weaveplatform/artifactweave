package saml

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// TestUnitSAMLSPKey: the SP key is generated once, concurrently or not,
// sealed as the general document's secret and never in its body; its
// certificate is derived the same on every call and after the store is
// reopened; storing it keeps every revision; certificateIsPresent reads
// true after; and the general switch keeps it.
func TestUnitSAMLSPKey(t *testing.T) {
	svc, configs := newService(t)
	ctx := t.Context()
	if g, err := svc.General(ctx); err != nil || g.CertificatePresent {
		t.Fatalf("certificate present before first use: %+v %v", g, err)
	}
	before, err := svc.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]SPKey, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() {
			k, err := svc.SPKey(ctx)
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		})
	}
	wg.Wait()
	for _, k := range keys[1:] {
		if !k.Key.Equal(keys[0].Key) || !bytes.Equal(k.Certificate.Raw, keys[0].Certificate.Raw) {
			t.Fatal("concurrent first uses made two keys or two certificates")
		}
	}
	after, err := svc.Snapshot(ctx)
	if err != nil || after.Revision != before.Revision || after.GeneralRevision != before.GeneralRevision ||
		!after.General.CertificatePresent {
		t.Fatalf("storing the key changed a revision: %+v %+v %v", before, after, err)
	}
	d, err := configs.Get(ctx, configdoc.ConfigSAMLGeneral, generalKey)
	if err != nil || d.Secrets[secretSPKey] == "" || strings.Contains(string(d.Document), d.Secrets[secretSPKey]) ||
		strings.Contains(string(d.Document), "PRIVATE KEY") {
		t.Fatalf("the key is not only a sealed secret: %s %v", d.Document, err)
	}
	k := keys[0]
	if k.Key.N.BitLen() != spKeyBits || !k.Certificate.NotBefore.Equal(time.Unix(1, 0)) ||
		k.Certificate.NotAfter.Sub(k.Certificate.NotBefore) != spCertificateLife || k.Certificate.SerialNumber.Sign() <= 0 {
		t.Fatalf("certificate %+v", k.Certificate)
	}
	reopened := Service{Configs: configs, Tx: svc.Tx, Guard: svc.Guard}
	again, err := reopened.SPKey(ctx)
	if err != nil || !bytes.Equal(again.Certificate.Raw, k.Certificate.Raw) {
		t.Fatal("the certificate differs after a restart", err)
	}
	if err := svc.Tx.Tx(ctx, func(ctx context.Context) error { return svc.SetGeneral(ctx, false) }); err != nil {
		t.Fatal(err)
	}
	kept, err := svc.SPKey(ctx)
	if err != nil || !kept.Key.Equal(k.Key) {
		t.Fatal("the general switch dropped the key", err)
	}
	if g, err := svc.General(ctx); err != nil || g.Enable || !g.CertificatePresent {
		t.Fatalf("%+v %v", g, err)
	}
}

// TestUnitSAMLSPKeyCorrupt: a stored key or creation time that does not
// decode is a store error, as is SPKey without its transaction and guard.
func TestUnitSAMLSPKeyCorrupt(t *testing.T) {
	if _, err := (Service{}).SPKey(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ key, created string }{
		"base64":  {"%%", "2026-01-01T00:00:00Z"},
		"pkcs8":   {"bm90LWEta2V5", "2026-01-01T00:00:00Z"},
		"created": {"", "yesterday"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, configs := newService(t)
			ctx := t.Context()
			good, err := svc.SPKey(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_ = good
			d, err := configs.Get(ctx, configdoc.ConfigSAMLGeneral, generalKey)
			if err != nil {
				t.Fatal(err)
			}
			var doc generalDocument
			_ = json.Unmarshal(d.Document, &doc)
			doc.SPKeyCreated = c.created
			d.Document, _ = json.Marshal(doc)
			if c.key != "" {
				d.Secrets = map[string]string{secretSPKey: c.key}
			}
			if err := configs.Put(ctx, d); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SPKey(ctx); !errors.Is(err, kernel.ErrStore) {
				t.Fatal(err)
			}
		})
	}
	svc, configs := newService(t)
	if err := configs.Put(t.Context(), configdoc.ConfigDocument{
		Kind: configdoc.ConfigSAMLGeneral, Key: generalKey, Document: []byte("{"), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SPKey(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Fatal(err)
	}
}

// TestUnitSAMLInternalPasswordDefault: the first write that leaves an
// enabled setting under the enabled general switch writes a never-written
// internal password switch off; a disabled setting, a general switch that
// is off, and an administrator's value write nothing.
func TestUnitSAMLInternalPasswordDefault(t *testing.T) {
	open := func(t *testing.T) (Service, settings.SettingsStore) {
		t.Helper()
		db := memtx.New()
		mem := platformmem.New(db)
		return Service{
			Configs: mem.Configs(), Settings: mem.Settings(), Tx: db,
			Guard: func(context.Context) error { return nil },
		}, mem.Settings()
	}
	value := func(t *testing.T, st settings.SettingsStore) (bool, bool) {
		t.Helper()
		var on bool
		err := st.Get(t.Context(), settings.SettingBasicAuthEnabled, &on)
		if errors.Is(err, kernel.ErrNotFound) {
			return false, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return on, true
	}
	t.Run("enabled setting", func(t *testing.T) {
		svc, st := open(t)
		if _, err := svc.Create(t.Context(), create(t, "Default")); err != nil {
			t.Fatal(err)
		}
		if on, set := value(t, st); !set || on {
			t.Fatal("the switch was not written off", on, set)
		}
	})
	t.Run("disabled, then general off, then on", func(t *testing.T) {
		svc, st := open(t)
		ch := create(t, "Default")
		ch.EnableIntegration = ptr(false)
		if _, err := svc.Create(t.Context(), ch); err != nil {
			t.Fatal(err)
		}
		if _, set := value(t, st); set {
			t.Fatal("a disabled setting wrote the switch")
		}
		if err := svc.SetGeneral(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Replace(t.Context(), accessapi.SAMLChange{Name: "Default", EnableIntegration: ptr(true)}); err != nil {
			t.Fatal(err)
		}
		if _, set := value(t, st); set {
			t.Fatal("a setting under the general switch off wrote the switch")
		}
		if err := svc.SetGeneral(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if on, set := value(t, st); !set || on {
			t.Fatal("switching general on did not write the switch off", on, set)
		}
	})
	t.Run("administrator's value", func(t *testing.T) {
		svc, st := open(t)
		if err := st.Put(t.Context(), settings.SettingBasicAuthEnabled, true); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Create(t.Context(), create(t, "Default")); err != nil {
			t.Fatal(err)
		}
		if on, _ := value(t, st); !on {
			t.Fatal("an administrator's true was overwritten")
		}
	})
	t.Run("descriptor apply", func(t *testing.T) {
		svc, st := open(t)
		if _, err := svc.Apply(t.Context(), []accessapi.SAMLChange{create(t, "Default")}); err != nil {
			t.Fatal(err)
		}
		if on, set := value(t, st); !set || on {
			t.Fatal("apply did not write the switch off", on, set)
		}
	})
}
