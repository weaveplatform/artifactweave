package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

const (
	archiveNamespacePath = "/artifactory/api/retention/namespace"
	archiveNamespaceKey  = "jfrogColdStorageNamespaceId"
)

func archiveNamespaceMatrix() []matrixRow {
	return []matrixRow{at(http.MethodGet+" "+archiveNamespacePath, "", administrators, http.StatusOK)}
}

func archiveNamespaceStatusRows() []statusCase {
	const route = http.MethodGet + " " + archiveNamespacePath
	return []statusCase{
		{route, archiveNamespacePath, "admin", "", http.StatusOK},
		{route, archiveNamespacePath, "user", "", http.StatusForbidden},
		{route, archiveNamespacePath, "", "", http.StatusUnauthorized},
	}
}

func TestAccArchiveNamespaceOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			for _, scenario := range []string{"fresh-no-tier", "concurrent-upgrade", "assigned-namespace"} {
				t.Run(scenario, func(t *testing.T) {
					cfg := testConfig(t)
					cfg.Bootstrap.AdminPassword = "archive-namespace-test-password"
					cfg.MasterKey = keyOne
					if backend == "postgres" {
						cfg.Database.Driver = "postgres"
						cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
					} else {
						cfg.Database.DSN = filepath.Join(cfg.DataDir, "archive-namespace.sqlite")
					}
					testArchiveNamespace(t, cfg, scenario)
				})
			}
		})
	}
}

func testArchiveNamespace(t *testing.T, cfg config.Config, scenario string) {
	log := slog.New(slog.DiscardHandler)
	var before instance.InstanceIdentity
	var runtimes []*Runtime
	switch scenario {
	case "fresh-no-tier":
		runtimes = []*Runtime{storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, log, RuntimeOptions{}))}
	case "concurrent-upgrade":
		before = seedArchiveNamespaceIdentity(t, cfg, log, "")
		other := cfg
		other.DataDir = t.TempDir()
		runtimes = openArchiveNamespacePair(t, cfg, other, log)
	case "assigned-namespace":
		before = seedArchiveNamespaceIdentity(t, cfg, log, "existing-namespace")
		runtimes = []*Runtime{storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, log, RuntimeOptions{}))}
	}
	t.Run("running", func(t *testing.T) {
		defer func() {
			for _, rt := range runtimes {
				if err := rt.Close(context.Background()); err != nil {
					t.Error(err)
				}
			}
		}()
		for _, rt := range runtimes {
			after := storekit.Get[instance.InstanceIdentity](t)(rt.Store.Instance().Get(t.Context()))
			if before.InstanceID == "" {
				before = after
				storekit.Must(t, rt.Store.Users().Create(t.Context(), accesstest.User{Name: "user", PasswordHash: cheapHash}))
			}
			if before.NamespaceID == "" {
				before.NamespaceID = after.NamespaceID
			}
			assertArchiveNamespaceIdentity(t, before, after)
			assertArchiveNamespaceHTTP(t, rt, cfg, before.NamespaceID)
		}
	})
	t.Run("restart", func(t *testing.T) {
		rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, log, RuntimeOptions{}))
		t.Cleanup(func() {
			if err := rt.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		assertArchiveNamespaceIdentity(t, before, storekit.Get[instance.InstanceIdentity](t)(rt.Store.Instance().Get(t.Context())))
		assertArchiveNamespaceHTTP(t, rt, cfg, before.NamespaceID)
	})
}

func seedArchiveNamespaceIdentity(t *testing.T, cfg config.Config, log *slog.Logger, namespace string) instance.InstanceIdentity {
	t.Helper()
	ctx := t.Context()
	keys := storekit.Get[*crypt.Keyring](t)(Keyring(cfg))
	store := storekit.Get[*appsql.Store](t)(OpenStore(ctx, cfg, appsql.Options{Keyring: keys}))
	defer func() { storekit.Must(t, store.Close()) }()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	storekit.Must(t, err)
	storekit.Must(t, store.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@00000000-0000-4000-8000-000000000001", PublicKey: pub, PrivateKey: priv,
		NamespaceID: namespace, ProtocolVersion: instance.ProtocolVersion,
	}))
	storekit.Must(t, seedPrincipals(ctx, cfg, store, authHash, log))
	storekit.Must(t, store.Users().Create(ctx, accesstest.User{Name: "user", PasswordHash: cheapHash}))
	// Pre-P16 installations already have their token signing key.
	_, err = openTokens(ctx, store, tokenKeyBits)
	storekit.Must(t, err)
	return storekit.Get[instance.InstanceIdentity](t)(store.Instance().Get(ctx))
}

func openArchiveNamespacePair(t *testing.T, cfg, other config.Config, log *slog.Logger) []*Runtime {
	t.Helper()
	type result struct {
		runtime *Runtime
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, site := range []config.Config{cfg, other} {
		go func() {
			<-start
			rt, err := OpenRuntime(t.Context(), site, log, RuntimeOptions{})
			results <- result{runtime: rt, err: err}
		}()
	}
	close(start)
	var runtimes []*Runtime
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Error(r.err)
			continue
		}
		runtimes = append(runtimes, r.runtime)
	}
	return runtimes
}

func assertArchiveNamespaceIdentity(t *testing.T, before, after instance.InstanceIdentity) {
	t.Helper()
	if after.NamespaceID == "" || before.NamespaceID != after.NamespaceID ||
		before.InstanceID != after.InstanceID || before.ProtocolVersion != after.ProtocolVersion ||
		!bytes.Equal(before.PublicKey, after.PublicKey) || !bytes.Equal(before.PrivateKey, after.PrivateKey) {
		t.Fatalf("identity changed: namespace %q -> %q, instance %q -> %q, protocol %d -> %d, public key matches %t, private key matches %t",
			before.NamespaceID, after.NamespaceID, before.InstanceID, after.InstanceID, before.ProtocolVersion, after.ProtocolVersion,
			bytes.Equal(before.PublicKey, after.PublicKey), bytes.Equal(before.PrivateKey, after.PrivateKey))
	}
}

func assertArchiveNamespaceHTTP(t *testing.T, rt *Runtime, cfg config.Config, namespace string) {
	t.Helper()
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Tokens: rt.Tokens, Retention: rt.modules.retention,
		Access: rt.modules.access.API(), Configuration: rt.modules.configuration.API(), Logging: rt.Logging,
	})
	for _, tc := range []struct {
		name, password string
		code           int
	}{
		{"admin", cfg.Bootstrap.AdminPassword, http.StatusOK},
		{"anonymous", "", http.StatusUnauthorized},
		{"user", "pw", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, archiveNamespacePath, nil)
			if tc.password != "" {
				req.SetBasicAuth(tc.name, tc.password)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.code {
				t.Fatalf("namespace status %d, want %d: %s", rec.Code, tc.code, rec.Body.String())
			}
			var body map[string]json.RawMessage
			storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &body))
			if tc.code == http.StatusOK {
				if len(body) != 1 {
					t.Fatalf("unexpected namespace projection: %s", rec.Body.String())
				}
				var id string
				storekit.Must(t, json.Unmarshal(body[archiveNamespaceKey], &id))
				if id == "" || id != namespace {
					t.Fatalf("namespace %q, want %q", id, namespace)
				}
			} else if len(body) != 3 || body[archiveNamespaceKey] != nil || body["errors"] == nil || body["error"] == nil || body["message"] == nil {
				t.Fatalf("unexpected cold-storage error: %s", rec.Body.String())
			}
		})
	}
}
