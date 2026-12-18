package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/gen/operations"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	platsqltest "github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention"
	retapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

// keyedRequest is one request of a keyed operation's row.
type keyedRequest struct{ method, path, body string }

// keyedRow is how the table test drives one served key operation: the
// request its fixture answers, the same request with other bytes or
// effect parameters, and how many times its effect has happened.
type keyedRow struct {
	request, other keyedRequest
	effects        func(t *testing.T, s *appsql.Store) int
	prepare        func(t *testing.T, s keyedServer)
	configure      func(*testing.T, *appsql.Store, *Config)
	// A queued admission may refuse overlapping unkeyed work. Zero expects
	// another successful effect, as the synchronous operations do.
	repeatStatus int
}

// keyedFixtureRuns are the runs every row's fixture publishes: three of
// app #1, so a delete of number 1 that ran twice deletes two.
var keyedFixtureRuns = []string{
	"2026-10-15T09:30:00.000+0000",
	"2026-10-15T09:31:00.000+0000",
	"2026-10-15T09:32:00.000+0000",
}

// runsDeleted counts the fixture's runs of app #1 that are gone.
func runsDeleted(t *testing.T, s *appsql.Store) int {
	t.Helper()
	runs, _, err := s.Builds().Runs(t.Context(), "", "app", kernel.Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return len(keyedFixtureRuns) - len(runs)
}

const (
	keyedArchivePolicyPath      = "/artifactory/api/retention/archive/policies/keyed-archive"
	keyedSmartArchivePolicyPath = "/artifactory/api/archive/v2/packages/policies/keyed-smart-archive"
)

// keyedRows has one row per served operation that declares IdempotencyKey,
// by service and operation ID; TestAccKeyedOperationsReplayOnce fails for an
// operation without one, so a new key operation is added here.
var keyedRows = map[string]keyedRow{
	"artifactory runSmartArchivingPolicy": {
		request: keyedRequest{method: http.MethodPut, path: keyedSmartArchivePolicyPath + "/run"},
		other:   keyedRequest{method: http.MethodPut, path: keyedSmartArchivePolicyPath + "/run?dryRun=true"},
		prepare: func(t *testing.T, s keyedServer) {
			t.Helper()
			wantStatus(t, s.send(t, keyedRequest{
				method: http.MethodPost, path: keyedSmartArchivePolicyPath,
				body: `{"key":"keyed-smart-archive","searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"]}}`,
			}, ""), http.StatusCreated)
			wantStatus(t, s.send(t, keyedRequest{
				method: http.MethodPost, path: keyedSmartArchivePolicyPath + "/enablement", body: `{"enabled":true}`,
			}, ""), http.StatusOK)
		},
		effects: func(t *testing.T, s *appsql.Store) int {
			t.Helper()
			rows, _, err := s.Archive().Executions(t.Context(), retport.ExecutionFilter{
				PolicyFamily: retmodel.ArchiveSmartV2, PolicyKey: "keyed-smart-archive", Kind: retmodel.ExecutionArchive,
			}, kernel.Page{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			return len(rows)
		},
	},
	"artifactory restoreFromArchive": {
		request: keyedRequest{
			http.MethodPost, "/artifactory/api/retention/restore",
			`{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"warm","itemsToRestore":["origin/sub/file.bin"]}`,
		},
		other: keyedRequest{
			http.MethodPost, "/artifactory/api/retention/restore",
			`{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"warm","itemsToRestore":["origin/sub/other.bin"]}`,
		},
		configure: configureKeyedRestore,
		effects:   restoreAdmissions,
	},
	"artifactory restoreArchivedPackages": {
		request: keyedRequest{
			http.MethodPost, "/artifactory/api/archive/v2/restore/packages",
			`{"manifestPaths":["app-1.0-1.json"],"newDestinationPath":"warm"}`,
		},
		other: keyedRequest{
			http.MethodPost, "/artifactory/api/archive/v2/restore/packages",
			`{"manifestPaths":["app-2.0-1.json"],"newDestinationPath":"warm"}`,
		},
		configure: configureKeyedSmartRestore,
		effects:   restoreAdmissions,
	},
	"artifactory runArchivePolicy": {
		request: keyedRequest{method: http.MethodPost, path: keyedArchivePolicyPath + "/trigger"},
		other:   keyedRequest{method: http.MethodPost, path: keyedArchivePolicyPath + "/trigger", body: "{}"},
		prepare: func(t *testing.T, s keyedServer) {
			t.Helper()
			wantStatus(t, s.send(t, keyedRequest{
				method: http.MethodPost, path: keyedArchivePolicyPath,
				body: `{"key":"keyed-archive","enabled":true,"cronExp":"0 0 2 * * ?","searchCriteriaForm":{}}`,
			}, ""), http.StatusCreated)
		},
		effects: func(t *testing.T, s *appsql.Store) int {
			t.Helper()
			rows, _, err := s.Archive().Executions(t.Context(), retport.ExecutionFilter{
				PolicyFamily: retmodel.ArchiveRetentionV1, PolicyKey: "keyed-archive", Kind: retmodel.ExecutionArchive,
			}, kernel.Page{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			return len(rows)
		},
	},

	"artifactory runPackageCleanupPolicy": {
		request: keyedRequest{
			method: http.MethodPut,
			path:   "/artifactory/api/cleanup/packages/policies/keyed-cleanup/run?dryRun=true",
		},
		other: keyedRequest{
			method: http.MethodPut,
			path:   "/artifactory/api/cleanup/packages/policies/keyed-cleanup/run?dryRun=false",
		},
		prepare: func(t *testing.T, s keyedServer) {
			t.Helper()
			wantStatus(t, s.send(t, keyedRequest{
				method: http.MethodPost,
				path:   "/artifactory/api/cleanup/packages/policies/keyed-cleanup",
				body:   `{"key":"keyed-cleanup","searchCriteria":{"packageTypes":["generic"],"repos":["**"],"includedPackages":["**"]}}`,
			}, ""), http.StatusCreated)
		},
		effects:      cleanupAdmissions,
		repeatStatus: http.StatusBadRequest,
	},
	"artifactory appendBuild": {
		request: keyedRequest{http.MethodPost, buildsPath + "/append/app/1", `[{"id":"once"}]`},
		other:   keyedRequest{http.MethodPost, buildsPath + "/append/app/1", `[{"id":"other"}]`},
		effects: func(t *testing.T, s *appsql.Store) int {
			t.Helper()
			b, err := s.Builds().Get(t.Context(), "", "app", "1", time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			return len(b.Modules)
		},
	},
	"artifactory deleteBuilds": {
		request: keyedRequest{http.MethodDelete, buildsPath + "/app?buildNumbers=1", ""},
		other: keyedRequest{
			http.MethodDelete,
			buildsPath + "/app?buildNumbers=1&artifacts=1",
			"",
		},
		effects: runsDeleted,
	},
	"artifactory deleteBuildsMultiple": {
		request: keyedRequest{
			http.MethodPost, buildsPath + "/delete", `{"buildName":"app","buildNumbers":["1"]}`,
		},
		other: keyedRequest{
			http.MethodPost, buildsPath + "/delete", `{"buildName":"app","buildNumbers":["1","1"]}`,
		},
		effects: runsDeleted,
	},
	"artifactory promoteBuild": {
		request: keyedRequest{
			http.MethodPost,
			buildsPath + "/promote/app/1",
			`{"status":"released","artifacts":false}`,
		},
		other: keyedRequest{
			http.MethodPost,
			buildsPath + "/promote/app/1",
			`{"status":"rejected","artifacts":false}`,
		},
		effects: func(t *testing.T, s *appsql.Store) int {
			t.Helper()
			b, err := s.Builds().Get(t.Context(), "", "app", "1", time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Builds().Promotions(t.Context(), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			return len(got)
		},
	},
}

func configureKeyedRestore(t *testing.T, s *appsql.Store, cfg *Config) {
	t.Helper()
	cold := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	accessModule := storekit.Get[*access.Module](t)(access.New(access.Deps{Store: s, Authenticator: cfg.Auth}))
	cfg.Access = accessModule.API()
	cfg.ColdBlobs = cold
	artifactsModule := storekit.Get[*artifacts.Module](t)(artifacts.New(artifacts.Deps{
		Store: s, Blobs: cfg.Blobs, ColdBlobs: cold, Access: cfg.Access,
	}))
	cfg.Retention = storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store: s, Access: cfg.Access, ColdBlobs: cold, NamespaceID: s.Instance().NamespaceID,
		ArchiveRestorer: artifactsModule.API().ArchiveRestorer,
	}))

	ctx := t.Context()
	storekit.Must(t, instance.EnsureInstance(ctx, s))
	namespace := storekit.Get[string](t)(instance.EnsureNamespace(ctx, s.Instance()))
	storekit.Must(t, s.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "warm", Class: repo.Local})))
	at := storekit.At(1)
	run := storekit.Get[retmodel.ArchiveExecution](t)(s.Archive().CreateExecution(ctx, retmodel.ArchiveExecution{
		Kind: retmodel.ExecutionArchive, State: retmodel.ExecutionComplete, Started: at,
	}))
	for _, name := range []string{"file.bin", "other.bin"} {
		info := blobtest.Put(ctx, t, cold, []byte(name))
		hash := kernel.Checksums(info.Digests)
		storekit.Get[blob.Blob](t)(s.ColdBlobs().Ref(ctx, blob.Blob{Checksums: hash, Size: info.Size, Created: at}, 1))
		storekit.Get[artmodel.ArchivedItem](t)(s.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
			Namespace: namespace, ExecutionID: run.ID, ArchivedAt: at, ColdBlobSHA256: hash.SHA256,
			Item: artmodel.Item{RepoKey: "origin", Path: "sub", Name: name, Size: info.Size, Actual: hash, Created: at},
		}))
	}
}

// configureKeyedSmartRestore archives two versions of the generic package
// app, each one file whose record carries the version's manifest name.
func configureKeyedSmartRestore(t *testing.T, s *appsql.Store, cfg *Config) {
	t.Helper()
	configureKeyedRestore(t, s, cfg)
	ctx := t.Context()
	namespace := storekit.Get[string](t)(instance.EnsureNamespace(ctx, s.Instance()))
	at := storekit.At(1)
	run := storekit.Get[retmodel.ArchiveExecution](t)(s.Archive().CreateExecution(ctx, retmodel.ArchiveExecution{
		Kind: retmodel.ExecutionArchive, State: retmodel.ExecutionComplete, Started: at,
	}))
	for _, version := range []string{"1.0", "2.0"} {
		info := blobtest.Put(ctx, t, cfg.ColdBlobs, []byte("app "+version))
		hash := kernel.Checksums(info.Digests)
		storekit.Get[blob.Blob](t)(s.ColdBlobs().Ref(ctx, blob.Blob{Checksums: hash, Size: info.Size, Created: at}, 1))
		storekit.Get[artmodel.ArchivedItem](t)(s.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
			Namespace: namespace, ExecutionID: run.ID, ArchivedAt: at, ColdBlobSHA256: hash.SHA256,
			PackageType: "generic", PackageName: "app", PackageVersion: version, ManifestName: "app-" + version + "-1.json",
			Item: artmodel.Item{RepoKey: "origin", Path: "app/" + version, Name: "app.bin", Size: info.Size, Actual: hash, Created: at},
		}))
	}
}

func restoreAdmissions(t *testing.T, s *appsql.Store) int {
	t.Helper()
	ctx := t.Context()
	runs, _, err := s.Archive().Executions(ctx, retport.ExecutionFilter{Kind: retmodel.ExecutionRestore}, kernel.Page{Limit: 10})
	storekit.Must(t, err)
	for _, run := range runs {
		storekit.Same(t, "restore remains queued", retmodel.ExecutionPending, run.State)
		plan := storekit.Get[retmodel.ArchiveRestoreJob](t)(s.ArchiveRestore().Job(ctx, run.ID))
		storekit.Same(t, "one selected restore unit", 1, len(plan.Units))
		queued := storekit.Get[work.WorkItem](t)(s.WorkQueue().Get(ctx, restore.WorkKind, strconv.FormatInt(run.ID, 10)))
		storekit.Same(t, "restore work state", work.WorkPending, queued.State)
		storekit.Same(t, "restore work contains only its key", 0, len(queued.Payload))
	}
	return len(runs)
}

func cleanupAdmissions(t *testing.T, s *appsql.Store) int {
	t.Helper()
	runs, _, err := s.Cleanup().Runs(
		t.Context(), retport.RunFilter{PolicyKey: "keyed-cleanup"}, kernel.Page{Limit: 10},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.ID <= 0 || run.ID != run.TriggerID {
			t.Fatal("cleanup admission lost its stable integer trigger")
		}
		if !run.DryRun || run.Status != retapi.RunInProgress {
			t.Fatal("cleanup admission lost its active dry-run selection")
		}
		queued, err := s.WorkQueue().Get(t.Context(), cleanup.WorkKind, strconv.FormatInt(run.ID, 10))
		if err != nil {
			t.Fatal(err)
		}
		if queued.State != work.WorkPending || queued.Generation != 0 {
			t.Fatal("cleanup admission did not retain untouched queued work")
		}
	}
	return len(runs)
}

// keyedServer is a fresh store of backend, seeded with the fixture's runs,
// behind the server.
type keyedServer struct {
	store   *appsql.Store
	handler http.Handler
}

func newKeyedServer(t *testing.T, backend, dsn string, row keyedRow) keyedServer {
	t.Helper()
	ctx := t.Context()
	var (
		s   *appsql.Store
		err error
	)
	if backend == "sqlite" {
		s, err = sqlite.Open(ctx, filepath.Join(t.TempDir(), "keyed.db"), sqlite.Options{})
	} else {
		s, err = postgres.Open(ctx, dsn, postgres.Options{MaxOpenConns: 4})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if backend == "postgres" {
		appstoretest.Reset(t, s.DB(), pgdrv.Dialect)
	}
	cheapSeed(t, s)
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(s.Users(), s.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Store: s, Blobs: blobs, Auth: a}
	if row.configure != nil {
		row.configure(t, s, &cfg)
	}
	h := New(cfg)
	for _, started := range keyedFixtureRuns {
		wantStatus(t, do(t, h, http.MethodPut, buildsPath, basic("admin", "pw"),
			fmt.Sprintf(`{"name":"app","number":"1","started":%q,"modules":[]}`, started),
		), http.StatusNoContent)
	}
	server := keyedServer{store: s, handler: h}
	if row.prepare != nil {
		row.prepare(t, server)
	}
	return server
}

func (k keyedServer) send(t *testing.T, r keyedRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	headers := basic("admin", "pw")
	if r.body != "" {
		headers["Content-Type"] = "application/json"
	}
	if key != "" {
		headers["Idempotency-Key"] = key
	}
	return do(t, k.handler, r.method, r.path, headers, r.body)
}

// answer is what a test compares of a response: its status, its headers
// other than the per-request ones, and its body.
func answer(rec *httptest.ResponseRecorder) string {
	h := rec.Header().Clone()
	h.Del("X-Request-Id")
	h.Del("Date")
	return fmt.Sprintf("%d %v %s", rec.Code, h, rec.Body)
}

// Every served operation that declares IdempotencyKey, on SQLite and
// PostgreSQL: the same key twice has one effect and answers the same; the
// same key with other bytes or effect parameters answers 422 and has none;
// without a key the operation answers as it does with one and either repeats
// its effect or preserves its refusal of overlapping queued work.
func TestAccKeyedOperationsReplayOnce(t *testing.T) {
	index, err := operations.NewIndex(operations.Table)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, op := range operations.Table {
		if !op.IdempotencyKey {
			continue
		}
		id := op.Service + " " + op.OperationID
		declared[id] = true
		row, ok := keyedRows[id]
		if !ok {
			t.Errorf("%s declares IdempotencyKey but has no row", id)
			continue
		}
		for _, r := range []keyedRequest{row.request, row.other} {
			req := httptest.NewRequestWithContext(context.Background(), r.method, r.path, nil)
			if got, found := index.FindRequest(req); !found || got.OperationID != op.OperationID {
				t.Errorf(
					"%s: %s %s is %s, not this operation",
					id,
					r.method,
					r.path,
					got.OperationID,
				)
			}
		}
	}
	for id := range keyedRows {
		if !declared[id] {
			t.Errorf("row %s names no operation that declares IdempotencyKey", id)
		}
	}
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			dsn := ""
			if backend == "postgres" {
				dsn = platsqltest.ScratchDSN(t, platsqltest.PostgresDSN(t))
			}
			for id, row := range keyedRows {
				t.Run(id, func(t *testing.T) {
					keyed := newKeyedServer(
						t,
						backend,
						dsn,
						row,
					)
					first := keyed.send(t, row.request, `"once"`)
					if first.Code/100 != 2 {
						t.Fatalf("keyed: %s", answer(first))
					}
					if again := keyed.send(
						t,
						row.request,
						`"once"`,
					); answer(
						again,
					) != answer(
						first,
					) {
						t.Errorf("replay answered\n%s\nwant\n%s", answer(again), answer(first))
					}
					if n := row.effects(t, keyed.store); n != 1 {
						t.Errorf("keyed twice: %d effects, want 1", n)
					}
					wantStatus(
						t,
						keyed.send(t, row.other, `"once"`),
						http.StatusUnprocessableEntity,
					)
					if n := row.effects(t, keyed.store); n != 1 {
						t.Errorf("after a refused reuse: %d effects, want 1", n)
					}

					plain := newKeyedServer(
						t,
						backend,
						dsn,
						row,
					)
					if got := plain.send(t, row.request, ""); answer(got) != answer(first) {
						t.Errorf("without a key\n%s\nwant\n%s", answer(got), answer(first))
					}
					repeated := plain.send(t, row.request, "")
					wantEffects := 2
					if row.repeatStatus != 0 {
						wantStatus(t, repeated, row.repeatStatus)
						wantEffects = 1
					} else if repeated.Code/100 != 2 {
						t.Fatalf("unkeyed repeat: %s", answer(repeated))
					}
					if n := row.effects(t, plain.store); n != wantEffects {
						t.Errorf("without a key twice: %d effects, want %d", n, wantEffects)
					}
				})
			}
		})
	}
}
