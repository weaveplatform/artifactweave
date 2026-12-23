package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

const (
	archiveRestorePath   = "/artifactory/api/retention/restore"
	archiveRestoreStatus = archiveRestorePath + "/executions"
)

type legacyRestoreCall func(method, uri, body string, status int, key ...string) *httptest.ResponseRecorder

func legacyRestoreRuntime(t *testing.T, backend string) (*Runtime, legacyRestoreCall) {
	t.Helper()
	ctx := t.Context()
	cfg := testConfig(t)
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
		cfg.MasterKey = keyOne
	}
	cfg.Bootstrap.AdminPassword = "archive-restore-test-password"
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	rt := storekit.Get[*Runtime](t)(OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	router := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, ColdBlobs: rt.coldBlobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Retention: rt.modules.retention, Access: rt.modules.access.API(), Logging: rt.Logging,
	})
	call := func(method, uri, body string, status int, key ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, uri, strings.NewReader(body))
		req.SetBasicAuth("admin", cfg.Bootstrap.AdminPassword)
		req.Header.Set("Content-Type", "application/json")
		if len(key) > 0 {
			req.Header.Set(idempotency.Header, key[0])
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s status %d, want %d: %s", method, uri, rec.Code, status, rec.Body.String())
		}
		return rec
	}
	return rt, call
}

func TestAccLegacyArchiveRestoreRoutes(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testLegacyArchiveRestoreRoutes(t, backend)
			testLegacyArchiveRestoreFallback(t, backend)
			t.Run("keyed", func(t *testing.T) {
				testLegacyArchiveRestoreReplay(t, backend)
			})
			t.Run("failure reasons", func(t *testing.T) {
				testLegacyArchiveRestoreFailureReasons(t, backend)
			})
		})
	}
}

func testLegacyArchiveRestoreRoutes(t *testing.T, backend string) {
	t.Helper()
	ctx := t.Context()
	rt, call := legacyRestoreRuntime(t, backend)
	now := time.Now().UTC()
	namespace := storekit.Get[string](t)(rt.Store.Instance().NamespaceID(ctx))
	destination := *repo.Defaults(&repo.Config{Key: "restore-local", Class: repo.Local})
	storekit.Must(t, rt.Store.Repos().Create(ctx, destination))
	paths := []string{"first.bin", "second.bin"}
	for _, name := range paths {
		seedColdRestoreRouteFile(t, rt, namespace, now, "origin", "sub", name, "")
	}
	call(http.MethodPost, archiveRestorePath,
		`{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"restore-local","itemsToRestore":["origin/sub/"]}`,
		http.StatusBadRequest)
	list := func() []model.ArchiveExecution {
		t.Helper()
		runs, _, err := rt.Store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionRestore}, kernel.Page{})
		storekit.Must(t, err)
		return runs
	}
	storekit.Same(t, "folder refusal publishes no execution", 0, len(list()))
	acceptedIDs := make(map[string]bool)
	for i, name := range paths {
		source := "origin/sub/" + name
		defaultNamespace := i == 0
		if !defaultNamespace {
			source = namespace + "/" + source
		}
		body := fmt.Sprintf(`{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"restore-local","itemsToRestore":[%q]}`, source)
		if !defaultNamespace {
			body = fmt.Sprintf(`{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"restore-local","addNamespace":false,"itemsToRestore":[%q]}`, source)
		}
		id := postLegacyArchiveRestore(t, call, body)
		acceptedIDs[strconv.FormatInt(id, 10)] = true
		awaitArchiveRestore(t, rt, id)
		download := call(http.MethodGet, "/artifactory/restore-local/sub/"+name, "", http.StatusOK)
		storekit.Same(t, "warm bytes", name, download.Body.String())
		call(http.MethodPost, archiveRestorePath, body, http.StatusBadRequest)
	}
	storekit.Same(t, "occupied destinations publish no additional work", len(paths), len(list()))
	for _, kind := range []model.ExecutionKind{model.ExecutionArchive, model.ExecutionPurge, model.ExecutionRestore} {
		past := now
		if kind == model.ExecutionRestore {
			past = past.Add(-2 * time.Hour)
		}
		_ = storekit.Get[model.ArchiveExecution](t)(rt.Store.Archive().CreateExecution(ctx, model.ArchiveExecution{
			Kind: kind, State: model.ExecutionComplete, Started: past,
		}))
	}
	call(http.MethodGet, archiveRestoreStatus+"?from=invalid", "", http.StatusBadRequest)
	call(http.MethodGet, archiveRestoreStatus+"?from=2&to=1", "", http.StatusBadRequest)
	history := call(http.MethodGet, fmt.Sprintf("%s?from=%d", archiveRestoreStatus, now.Add(-time.Hour).UnixMilli()), "", http.StatusOK)
	var rows []artgen.ColdStorageRestoreExecutionStatus
	storekit.Must(t, json.Unmarshal(history.Body.Bytes(), &rows))
	storekit.Same(t, "only restores in the window", len(paths), len(rows))
	for _, row := range rows {
		if row.RestoreOperationId == nil || !acceptedIDs[*row.RestoreOperationId] {
			t.Fatalf("history did not correlate to an accepted operation: %+v", row)
		}
		delete(acceptedIDs, *row.RestoreOperationId)
		if row.State == nil || string(*row.State) != string(model.ExecutionComplete) ||
			row.DestinationConfiguration == nil || *row.DestinationConfiguration != "central" {
			t.Fatalf("unexpected restore status: %+v", row)
		}
	}
}

func testLegacyArchiveRestoreFallback(t *testing.T, backend string) {
	t.Helper()
	rt, call := legacyRestoreRuntime(t, backend)
	ctx := t.Context()
	now := time.Now().UTC()
	namespace := storekit.Get[string](t)(rt.Store.Instance().NamespaceID(ctx))
	for _, key := range []string{"origin", "warm"} {
		cfg := *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})
		storekit.Must(t, rt.Store.Repos().Create(ctx, cfg))
	}
	original := seedColdRestoreRouteFile(t, rt, namespace, now, "origin", "solo", "file.bin", "")
	missing := seedColdRestoreRouteFile(t, rt, namespace, now, "gone", "nested", "file.bin", "")
	first := seedColdRestoreRouteFile(t, rt, namespace, now, "origin", "version", "first.bin", "demo")
	second := seedColdRestoreRouteFile(t, rt, namespace, now, "origin", "version/inner", "second.bin", "demo")
	call(http.MethodPut, "/artifactory/origin/version/first.bin", "existing", http.StatusCreated)

	call(http.MethodPost, archiveRestorePath,
		`{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"fallbackDestinationPath":"warm/../escape","itemsToRestore":["gone/nested/file.bin"]}`,
		http.StatusBadRequest)
	for _, tc := range []struct {
		kind, source, rule, destination string
		files                           []artmodel.ArchivedItem
	}{
		{"ARTIFACT_RESTORE", "origin/solo/file.bin", "original", "origin", []artmodel.ArchivedItem{original}},
		{"ARTIFACT_RESTORE", "gone/nested/file.bin", "fallback", "warm/prefix", []artmodel.ArchivedItem{missing}},
		{"PACKAGE_RESTORE", "origin/version/first.bin", "fallback", "warm/prefix", []artmodel.ArchivedItem{first, second}},
	} {
		id := postLegacyArchiveRestore(t, call, fmt.Sprintf(
			`{"restoreType":%q,"restoreToOriginal":true,"fallbackDestinationPath":"warm/prefix","itemsToRestore":[%q]}`,
			tc.kind, tc.source))
		awaitArchiveRestore(t, rt, id)
		verifyLegacyRestoreDestination(t, rt, call, id, tc.rule, tc.destination, tc.files)
	}

	call(http.MethodGet, "/artifactory/origin/version/inner/second.bin", "", http.StatusNotFound)
	occupied := call(http.MethodGet, "/artifactory/origin/version/first.bin", "", http.StatusOK)
	storekit.Same(t, "original occupant survives", "existing", occupied.Body.String())
	pkg := storekit.Get[artmodel.Package](t)(rt.Store.Packages().Find(ctx, "warm", "demo"))
	version := storekit.Get[artmodel.PackageVersion](t)(rt.Store.Packages().Version(ctx, pkg.ID, "1.0"))
	members := storekit.Get[[]int64](t)(rt.Store.Packages().Files(ctx, version.ID))
	storekit.Same(t, "complete version membership", 2, len(members))
	for _, row := range []artmodel.ArchivedItem{first, second} {
		item := storekit.Get[artmodel.Item](t)(rt.Store.Items().Get(ctx, "warm", false, "prefix/"+row.Item.FullPath()))
		if !slices.Contains(members, item.ID) {
			t.Fatalf("restored file %s is missing from the complete version", item.FullPath())
		}
	}
}

// testLegacyArchiveRestoreFailureReasons reads a restore whose first unit
// failed through the history route on a SQL store: the optional failures
// extension names the unit's archived items and its reason (#2297).
func testLegacyArchiveRestoreFailureReasons(t *testing.T, backend string) {
	t.Helper()
	rt, call := legacyRestoreRuntime(t, backend)
	ctx := t.Context()
	run := storekit.Get[model.ArchiveExecution](t)(rt.Store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionRestore, PolicyFamily: model.ArchiveRetentionV1, State: model.ExecutionCompleteWithErrors,
		Started: time.Now().UTC(), Total: 3, Failed: 2, Completed: 1,
	}))
	file := func(id int64, p string) artapi.ArchiveRestoreFile {
		return artapi.ArchiveRestoreFile{ID: id, Size: 1, SHA: strings.Repeat("c", 64), Path: p}
	}
	target := []artapi.ArchiveRestoreDestination{{Repository: "warm", Incarnation: "initial"}}
	job := model.ArchiveRestoreJob{
		ExecutionID: run.ID, Credential: kernel.CredentialReference{Name: "admin", Password: true},
		Units: []artapi.ArchiveRestoreUnit{
			{WholeVersion: true, Destinations: target, Files: []artapi.ArchiveRestoreFile{file(1, "origin/v/a.jar"), file(2, "origin/v/a.pom")}},
			{Destinations: target, Files: []artapi.ArchiveRestoreFile{file(3, "origin/b.bin")}},
		},
	}
	restores := rt.Store.ArchiveRestore()
	storekit.Must(t, rt.Store.Tx(ctx, func(ctx context.Context) error {
		if err := restores.Create(ctx, job); err != nil {
			return err
		}
		if err := restores.Advance(ctx, run.ID, 0); err != nil {
			return err
		}
		return restores.Fail(ctx, run.ID, model.ArchiveRestoreFailure{Unit: 0, Reason: "origin/v stays archived"})
	}))
	history := call(http.MethodGet, archiveRestoreStatus, "", http.StatusOK)
	var rows []artgen.ColdStorageRestoreExecutionStatus
	storekit.Must(t, json.Unmarshal(history.Body.Bytes(), &rows))
	storekit.Same(t, "one restore", 1, len(rows))
	storekit.Same(t, "failure names its unit's items", &[]artgen.ColdStorageRestoreFailure{{
		Items: []string{"origin/v/a.jar", "origin/v/a.pom"}, Reason: "origin/v stays archived",
	}}, rows[0].Failures)
}

func verifyLegacyRestoreDestination(t *testing.T, rt *Runtime, call legacyRestoreCall, id int64, rule, destination string, files []artmodel.ArchivedItem) {
	t.Helper()
	ctx := t.Context()
	key, prefix, _ := strings.Cut(destination, "/")
	for _, row := range files {
		p := path.Join(prefix, row.Item.FullPath())
		download := call(http.MethodGet, "/artifactory/"+key+"/"+p, "", http.StatusOK)
		storekit.Same(t, "restored bytes", row.Item.Name, download.Body.String())
		updated := storekit.Get[artmodel.Item](t)(rt.Store.Items().Get(ctx, key, false, p))
		storekit.Same(t, "restored digest", row.ColdBlobSHA256, updated.Actual.SHA256)
		props := storekit.Get[artmodel.Properties](t)(rt.Store.Items().Properties(ctx, updated.ID))
		storekit.Same(t, "restored properties", row.Properties, props)
		cold := storekit.Get[artmodel.ArchivedItem](t)(rt.Store.ArchivedItems().Item(ctx, row.ID))
		storekit.Same(t, "archive record kept", row.ColdBlobSHA256, cold.ColdBlobSHA256)
		storekit.Same(t, "cold bytes kept", true, storekit.Get[bool](t)(rt.coldBlobs.Exists(ctx, cold.ColdBlobSHA256)))
	}
	history := call(http.MethodGet, archiveRestoreStatus, "", http.StatusOK)
	var rows []artgen.ColdStorageRestoreExecutionStatus
	storekit.Must(t, json.Unmarshal(history.Body.Bytes(), &rows))
	if len(rows) == 0 {
		t.Fatal("history returned no restore")
	}
	row := rows[0]
	if row.RestoreOperationId == nil || *row.RestoreOperationId != strconv.FormatInt(id, 10) ||
		row.DestinationConfiguration == nil || *row.DestinationConfiguration != rule ||
		row.Destination == nil || *row.Destination != destination ||
		row.CompletedNumberOfArtifacts == nil || *row.CompletedNumberOfArtifacts != int64(len(files)) {
		t.Fatalf("unexpected restore history for %d at %s: %s", id, destination, history.Body.String())
	}
}

func testLegacyArchiveRestoreReplay(t *testing.T, backend string) {
	t.Helper()
	rt, call := legacyRestoreRuntime(t, backend)
	ctx := t.Context()
	namespace := storekit.Get[string](t)(rt.Store.Instance().NamespaceID(ctx))
	now := time.Now().UTC()
	for _, name := range []string{"first.bin", "other.bin"} {
		seedColdRestoreRouteFile(t, rt, namespace, now, "origin", "sub", name, "")
	}
	storekit.Must(t, rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "warm", Class: repo.Local})))

	const key = `"legacy-restore-1"`
	const first = `{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"warm","itemsToRestore":["origin/sub/first.bin"]}`
	const other = `{"restoreType":"ARTIFACT_RESTORE","centralDestinationPath":"warm","itemsToRestore":["origin/sub/other.bin"]}`
	id := postLegacyArchiveRestore(t, call, first, key)
	awaitArchiveRestore(t, rt, id)
	storekit.Same(t, "completed request replays its operation ID", id, postLegacyArchiveRestore(t, call, first, key))
	call(http.MethodPost, archiveRestorePath, other, http.StatusUnprocessableEntity, key)

	runs, _, err := rt.Store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionRestore}, kernel.Page{})
	storekit.Must(t, err)
	storekit.Same(t, "one durable execution after replay and conflict", 1, len(runs))
	_, err = rt.Store.Items().Get(ctx, "warm", false, "sub/other.bin")
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

func postLegacyArchiveRestore(t *testing.T, call legacyRestoreCall, body string, key ...string) int64 {
	t.Helper()
	rec := call(http.MethodPost, archiveRestorePath, body, http.StatusAccepted, key...)
	var accepted artgen.ColdStorageRestoreAccepted
	storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &accepted))
	if accepted.RestoreOperationId == nil {
		t.Fatal("restore returned no operation ID")
	}
	return storekit.Get[int64](t)(strconv.ParseInt(*accepted.RestoreOperationId, 10, 64))
}

func seedColdRestoreRouteFile(t *testing.T, rt *Runtime, namespace string, at time.Time, repository, parent, name, pkg string) artmodel.ArchivedItem {
	t.Helper()
	ctx := t.Context()
	info := blobtest.Put(ctx, t, rt.coldBlobs, []byte(name))
	hashes := kernel.Checksums(info.Digests)
	_ = storekit.Get[blob.Blob](t)(rt.Store.ColdBlobs().Ref(ctx, blob.Blob{
		Checksums: hashes, Size: info.Size, Created: at,
	}, 1))
	row := artmodel.ArchivedItem{
		Namespace: namespace, PolicyKey: "legacy", ExecutionID: 102, ArchivedAt: at, ColdBlobSHA256: hashes.SHA256,
		Item:       artmodel.Item{RepoKey: repository, Path: parent, Name: name, Actual: hashes, Size: info.Size, Created: at},
		Properties: artmodel.Properties{"restore-test": {name}},
	}
	if pkg != "" {
		row.PackageType, row.PackageName, row.PackageVersion = string(repo.Generic), pkg, "1.0"
	}
	return storekit.Get[artmodel.ArchivedItem](t)(rt.Store.ArchivedItems().AddItem(ctx, row))
}

func awaitArchiveRestore(t *testing.T, rt *Runtime, id int64) {
	t.Helper()
	ctx := t.Context()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		e := storekit.Get[model.ArchiveExecution](t)(rt.Store.Archive().Execution(ctx, id))
		if !e.State.Active() {
			storekit.Same(t, "restore completed", model.ExecutionComplete, e.State)
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-timeout.C:
			t.Fatalf("restore job %d stayed %s", id, e.State)
		case <-ticker.C:
		}
	}
}

func archiveRestoreMatrix() []matrixRow {
	return []matrixRow{
		at(http.MethodPost+" "+archiveRestorePath, legacyRestoreProbe, administrators, http.StatusServiceUnavailable),
		at(http.MethodGet+" "+archiveRestoreStatus, "", administrators, http.StatusOK),
		// Without a cold tier an allowed caller is told to retry; nothing
		// archived exists for the search to find.
		at(http.MethodPost+" "+smartRestorePath, smartRestoreProbe, administrators, http.StatusServiceUnavailable),
		at(http.MethodPost+" "+smartSearchPath, smartSearchProbe, administrators, http.StatusOK),
	}
}

const (
	smartRestorePath  = "/artifactory/api/archive/v2/restore/packages"
	smartSearchPath   = "/artifactory/api/retention/searchPackages"
	smartRestoreProbe = `{"manifestPaths":["app-1.0-1.json"],"newDestinationPath":"libs-local"}`
	smartSearchProbe  = `{"packageType":"npm"}`
)

const legacyRestoreProbe = `{"restoreType":"ARTIFACT_RESTORE","restoreToOriginal":true,"itemsToRestore":["origin/file"]}`

func archiveRestoreStatusRows() []statusCase {
	post, get := http.MethodPost+" "+archiveRestorePath, http.MethodGet+" "+archiveRestoreStatus
	return []statusCase{
		{post, archiveRestorePath, "admin", legacyRestoreProbe, http.StatusServiceUnavailable},
		{post, archiveRestorePath, "user", legacyRestoreProbe, http.StatusForbidden},
		{post, archiveRestorePath, "", legacyRestoreProbe, http.StatusUnauthorized},
		{get, archiveRestoreStatus, "admin", "", http.StatusOK},
		{get, archiveRestoreStatus, "user", "", http.StatusForbidden},
		{get, archiveRestoreStatus, "", "", http.StatusUnauthorized},
		{http.MethodPost + " " + smartRestorePath, smartRestorePath, "admin", smartRestoreProbe, http.StatusServiceUnavailable},
		{http.MethodPost + " " + smartRestorePath, smartRestorePath, "user", smartRestoreProbe, http.StatusForbidden},
		{http.MethodPost + " " + smartRestorePath, smartRestorePath, "", smartRestoreProbe, http.StatusUnauthorized},
		{http.MethodPost + " " + smartSearchPath, smartSearchPath, "admin", smartSearchProbe, http.StatusOK},
		{http.MethodPost + " " + smartSearchPath, smartSearchPath, "admin", `{}`, http.StatusBadRequest},
		{http.MethodPost + " " + smartSearchPath, smartSearchPath, "user", smartSearchProbe, http.StatusForbidden},
		{http.MethodPost + " " + smartSearchPath, smartSearchPath, "", smartSearchProbe, http.StatusUnauthorized},
	}
}

func apiReviewArchiveRestore(e *apiReviewOperation) {
	if e.State != "implemented" {
		return
	}
	switch e.OperationID {
	case "restoreFromArchive":
		e.Effects = "validate and resolve archived files and destination; atomically admit an execution and ID-only work, sharing a receipt transaction when keyed; verification, warm publication and progress run in the background"
		e.Pagination = "one bounded plan with at most 30,000 distinct files after expansion"
		e.Evidence = append(e.Evidence, "internal/retention/adapters/http/idempotency.go")
	case "getRestoreProcessStatus":
		e.Effects = "read restore-only execution history using the requested start window; no mutation or blob access"
		e.Pagination = "complete array; restore kind and time bounds applied before keyset pages"
	case "restoreArchivedPackages":
		e.Effects = "resolve each manifest to its whole archived version in the caller's scope; atomically admit a Smart restore execution and ID-only work, or a failed execution past 10,000 files; publication runs in the background"
		e.Pagination = "one bounded plan with at most 10,000 distinct files after expansion"
		e.Family = "archive-restore"
		e.Admission += "; platform administrator, or project administrator with projectKey"
		e.Evidence = append(e.Evidence,
			"internal/retention/adapters/http/archive_packages.go",
			"internal/retention/bind_restore_smart.go",
			"internal/artifacts/core/item/archive_restore_selection.go",
			"internal/app/archive_smart_restore_test.go: TestAccSmartArchivePackageSearchAndRestore",
		)
		return
	case "searchPackageArchives":
		e.Effects = "read archived manifest records in the caller's scope; no mutation or blob access"
		e.Pagination = "complete array in one page, newest archive first; scope applied before grouping"
		e.Family = "archive-restore"
		e.Admission += "; platform administrator, or project administrator with projectKey"
		e.Evidence = append(e.Evidence,
			"internal/retention/adapters/http/archive_packages.go",
			"internal/artifacts/core/search/archived_packages.go",
			"internal/app/archive_smart_restore_test.go: TestAccSmartArchivePackageSearchAndRestore",
		)
		return
	default:
		return
	}
	e.Family = "archive-restore"
	e.Admission += "; platform administrator required"
	e.Evidence = append(e.Evidence,
		"internal/retention/adapters/http/archive_restore.go",
		"internal/retention/core/restore/admission.go",
		"internal/retention/core/restore/execute.go",
		"internal/artifacts/core/item/archive_restore_stage.go",
		"internal/app/archive_restore_test.go: TestAccLegacyArchiveRestoreRoutes",
	)
}
