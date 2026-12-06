package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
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

func TestAccArchiveNamespaceRestoresAfterRestart(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Bootstrap.AdminPassword = "archive-namespace-restore-admin"
			cfg.MasterKey = keyOne
			cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
			if backend == "postgres" {
				cfg.Database.Driver = backend
				cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
			} else {
				cfg.Database.DSN = filepath.Join(cfg.DataDir, "namespace-restart.sqlite")
			}
			testArchiveNamespaceRestoresAfterRestart(t, cfg)
		})
	}
}

func testArchiveNamespaceRestoresAfterRestart(t *testing.T, cfg config.Config) {
	t.Helper()
	const repository = "namespace-archive"
	const file = "/artifactory/" + repository + "/folder/item.bin"
	const contents = "archived before namespace restart"
	logger := slog.New(slog.DiscardHandler)
	previous := seedArchiveNamespaceIdentity(t, cfg, logger, "")
	storekit.Same(t, "upgrade starts without an archive namespace", "", previous.NamespaceID)

	headers := basic("admin", cfg.Bootstrap.AdminPassword)
	open := func() (*Runtime, http.Handler) {
		t.Helper()
		rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, logger, RuntimeOptions{}))
		router := NewRouter(RouterConfig{
			Store: rt.Store, Blobs: rt.Blobs, ColdBlobs: rt.coldBlobs, Auth: rt.Auth, Tokens: rt.Tokens,
			Retention: rt.modules.retention, Access: rt.modules.access.API(), Logging: rt.Logging,
		})
		return rt, router
	}
	namespace := func() string {
		rt, router := open()
		defer func() { storekit.Must(t, rt.Close(context.Background())) }()
		// Drive the work admitted through HTTP once so the reopen cannot race an
		// archive worker that is still publishing the original record.
		rt.stopLoops()
		rt.loops.Wait()
		id := storekit.Get[string](t)(rt.Store.Instance().NamespaceID(t.Context()))
		if id == "" {
			t.Fatal("starting the upgraded instance did not assign a namespace")
		}
		assertArchiveNamespaceHTTP(t, rt, cfg, id)
		archiveFileBeforeNamespaceRestart(t, rt, router, headers, repository, file, contents)
		return id
	}()

	rt, router := open()
	defer func() { storekit.Must(t, rt.Close(context.Background())) }()
	previous.NamespaceID = namespace
	assertArchiveNamespaceIdentity(t, previous, storekit.Get[instance.InstanceIdentity](t)(rt.Store.Instance().Get(t.Context())))
	assertArchiveNamespaceHTTP(t, rt, cfg, namespace)
	wantStatus(t, do(t, router, http.MethodGet, file, headers, ""), http.StatusNotFound)

	headers["Content-Type"] = "text/plain"
	query := `items.find({"repo":"namespace-archive","path":"folder","name":"item.bin"}).include("repo","path","name")`
	search := do(t, router, http.MethodPost, archiveAQLRoute, headers, query)
	wantStatus(t, search, http.StatusOK)
	result := archiveResponse[struct {
		Results []struct{ Repo, Path, Name string } `json:"results"`
	}](t, search.Body.Bytes())
	storekit.Same(t, "one archived item survived restart", 1, len(result.Results))
	item := result.Results[0]
	archivedPath := path.Join(item.Repo, item.Path, item.Name)
	storekit.Same(t, "archive AQL preserved namespace and path", namespace+"/"+repository+"/folder/item.bin", archivedPath)

	headers["Content-Type"] = "application/json"
	body := fmt.Sprintf(`{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"addNamespace":false,"itemsToRestore":[%q]}`, archivedPath)
	rec := do(t, router, http.MethodPost, archiveRestorePath, headers, body)
	wantStatus(t, rec, http.StatusAccepted)
	accepted := archiveResponse[artgen.ColdStorageRestoreAccepted](t, rec.Body.Bytes())
	if accepted.RestoreOperationId == nil {
		t.Fatal("restore omitted its execution ID")
	}
	awaitArchiveRestore(t, rt, storekit.Get[int64](t)(strconv.ParseInt(*accepted.RestoreOperationId, 10, 64)))
	download := do(t, router, http.MethodGet, file, headers, "")
	wantStatus(t, download, http.StatusOK)
	storekit.Same(t, "restored bytes after restart", contents, download.Body.String())
}

func archiveFileBeforeNamespaceRestart(
	t *testing.T, rt *Runtime, router http.Handler, headers map[string]string, repository, file, contents string,
) {
	t.Helper()
	const policy = "archive-restart"
	const policyURL = legacyArchivePolicyBase + "/" + policy
	headers["Content-Type"] = "application/json"
	wantStatus(t, do(t, router, http.MethodPut, "/artifactory/api/repositories/"+repository, headers,
		`{"rclass":"local","packageType":"generic"}`), http.StatusOK)
	wantStatus(t, do(t, router, http.MethodPut, file, headers, contents), http.StatusCreated)
	criteria := `"enabled":true,"cronExp":"0 0 0 1 1 ? 2099","skipTrashcan":true,` +
		`"aqlQuery":"items.find({\"repo\":\"namespace-archive\",\"name\":\"item.bin\"})"`
	wantStatus(t, do(t, router, http.MethodPost, policyURL, headers, archivePolicyBody(policy, criteria)), http.StatusCreated)
	wantStatus(t, do(t, router, http.MethodPost, policyURL+"/trigger", headers, ""), http.StatusAccepted)
	ctx := t.Context()
	runs, _, err := rt.Store.Archive().Executions(ctx, port.ExecutionFilter{PolicyKey: policy, Kind: model.ExecutionArchive}, kernel.Page{})
	storekit.Must(t, err)
	storekit.Same(t, "one archive execution", 1, len(runs))
	id := runs[0].ID
	storekit.Must(t, rt.Work.EnsureFresh(ctx, archive.WorkKind, strconv.FormatInt(id, 10)))
	execution := storekit.Get[model.ArchiveExecution](t)(rt.Store.Archive().Execution(ctx, id))
	storekit.Same(t, "pre-restart archive completed", model.ExecutionComplete, execution.State)
	storekit.Same(t, "one file archived", int64(1), execution.Completed)
	wantStatus(t, do(t, router, http.MethodGet, file, headers, ""), http.StatusNotFound)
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
