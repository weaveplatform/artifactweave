package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

const legacyArchiveExecutions = "/artifactory/api/retention/archive/executions"

func legacyArchiveRunMatrix() []matrixRow {
	const policy = legacyArchivePolicyBase + "/archive-run-matrix-{p}"
	seed := func(t *testing.T, f *matrixFixture, principal string) {
		t.Helper()
		p := retmodel.ArchivePolicy{
			Key: "archive-run-matrix-" + principal, Family: retmodel.ArchiveRetentionV1, Enabled: true,
			Generation: "matrix-generation", Criteria: []byte(`{"aqlQuery":"items.find({})"}`),
		}
		storekit.Must(t, f.db.Archive().CreatePolicy(t.Context(), p))
	}
	return []matrixRow{
		at("GET "+legacyArchiveExecutions, "", administrators, 200),
		row("POST "+legacyArchivePolicy+"/preview", policy+"/preview", "", administrators, 200).seeding(seed),
		row("POST "+legacyArchivePolicy+"/stop", policy+"/stop", "", administrators, 202).seeding(seed),
		row("POST "+legacyArchivePolicy+"/trigger", policy+"/trigger", "", administrators, 202).seeding(seed),
	}
}

func legacyArchiveRunStatusRows() []statusCase {
	const key = "archive-run-status"
	const policy = legacyArchivePolicyBase + "/" + key
	const absent = legacyArchivePolicyBase + "/archive-run-absent"
	const fields = `"enabled":true,"cronExp":"0 0 2 * * ?","aqlQuery":"items.find({})"`
	return []statusCase{
		{"POST " + legacyArchivePolicy, policy, "admin", archivePolicyBody(key, fields), 201},
		{"GET " + legacyArchiveExecutions, legacyArchiveExecutions, "admin", "", 200},
		{"GET " + legacyArchiveExecutions, legacyArchiveExecutions + "?from=not-a-timestamp", "admin", "", 400},
		{"GET " + legacyArchiveExecutions, legacyArchiveExecutions + "?from=%ZZ", "user", "", 403},
		{"GET " + legacyArchiveExecutions, legacyArchiveExecutions, "user", "", 403},
		{"GET " + legacyArchiveExecutions, legacyArchiveExecutions, "", "", 401},
		{"POST " + legacyArchivePolicy + "/preview", policy + "/preview", "admin", "", 200},
		{"POST " + legacyArchivePolicy + "/preview", absent + "/preview", "admin", "", 404},
		{"POST " + legacyArchivePolicy + "/preview", policy + "/preview", "user", "", 403},
		{"POST " + legacyArchivePolicy + "/preview", policy + "/preview", "", "", 401},
		{
			"POST " + legacyArchivePolicy, legacyArchivePolicyBase + "/archive-run-invalid", "admin",
			archivePolicyBody("archive-run-invalid", `"enabled":false,"cronExp":"0 0 2 * * ?","aqlQuery":"builds.find({})"`), 201,
		},
		{"POST " + legacyArchivePolicy + "/preview", legacyArchivePolicyBase + "/archive-run-invalid/preview", "admin", "", 400},
		{"POST " + legacyArchivePolicy + "/stop", policy + "/stop", "admin", "", 202},
		{"POST " + legacyArchivePolicy + "/stop", absent + "/stop", "admin", "", 404},
		{"POST " + legacyArchivePolicy + "/stop", policy + "/stop", "user", "", 403},
		{"POST " + legacyArchivePolicy + "/stop", policy + "/stop", "", "", 401},
		{"POST " + legacyArchivePolicy + "/trigger", policy + "/trigger", "admin", "", 202},
		{"POST " + legacyArchivePolicy + "/trigger", absent + "/trigger", "admin", "", 404},
		{"POST " + legacyArchivePolicy + "/trigger", policy + "/trigger", "user", "", 403},
		{"POST " + legacyArchivePolicy + "/trigger", policy + "/trigger", "", "", 401},
	}
}

func TestAccLegacyArchiveRunRoutes(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testLegacyArchiveRunRoutes(t, backend) })
	}
}

func testLegacyArchiveRunRoutes(t *testing.T, backend string) {
	t.Helper()
	const password = "archive-legacy-admin"
	const repository = "legacy-archive-source"
	const policy = "legacy-archive-test"
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt := storekit.Get[*Runtime](t)(OpenRuntime(ctx, cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	rt.stopLoops()
	rt.loops.Wait()
	router := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth,
		Access: rt.modules.access.API(), Retention: rt.modules.retention,
	})
	headers := basic("admin", password)
	headers["Content-Type"] = "application/json"
	repositoryConfig := repo.Config{Key: repository, Class: repo.Local, PackageType: repo.Generic}
	storekit.Must(t, rt.Store.Repos().Create(ctx, *repo.Defaults(&repositoryConfig)))
	for _, f := range []struct{ path, bytes string }{{"a.txt", "first"}, {"b.txt", "second"}} {
		wantStatus(t, do(t, router, http.MethodPut, "/artifactory/"+repository+"/"+f.path, headers, f.bytes), http.StatusCreated)
	}
	policyURL := legacyArchivePolicyBase + "/" + policy
	const model = `{"aqlQuery":"items.find({\"repo\":\"legacy-archive-source\"}).sort({\"$asc\":[\"name\"]})"}`
	body := archivePolicyBody(policy, `"enabled":true,"cronExp":"0 0 2 * * ?","skipTrashcan":true,`+model[1:len(model)-1])
	wantStatus(t, do(t, router, http.MethodPost, policyURL, headers, body), http.StatusCreated)
	saved := do(t, router, http.MethodPost, policyURL+"/preview", headers, "")
	unsaved := do(t, router, http.MethodPost, archivePreviewRoute, headers, model)
	wantStatus(t, saved, http.StatusOK)
	wantStatus(t, unsaved, http.StatusOK)
	if saved.Body.String() != unsaved.Body.String() {
		t.Fatalf("saved preview %s differs from model preview %s", saved.Body, unsaved.Body)
	}
	var estimated artgen.ArchivePreview
	storekit.Must(t, json.Unmarshal(saved.Body.Bytes(), &estimated))
	if estimated.Count == nil || *estimated.Count != 2 || estimated.TotalSize == nil || *estimated.TotalSize != 11 {
		t.Fatalf("preview returned %s", saved.Body)
	}
	filter := retport.ExecutionFilter{PolicyFamily: retmodel.ArchiveRetentionV1, Kind: retmodel.ExecutionArchive, PolicyKey: policy}
	rows, _, err := rt.Store.Archive().Executions(ctx, filter, kernel.Page{})
	storekit.Must(t, err)
	if len(rows) != 0 {
		t.Fatalf("preview allocated executions: %+v", rows)
	}

	headers["Idempotency-Key"] = `"same-run"`
	triggered := do(t, router, http.MethodPost, policyURL+"/trigger", headers, "")
	replayed := do(t, router, http.MethodPost, policyURL+"/trigger", headers, "")
	wantStatus(t, triggered, http.StatusAccepted)
	wantStatus(t, replayed, http.StatusAccepted)
	const confirmation = "Execution was submitted successfully and will start in the background."
	if triggered.Body.String() != confirmation || replayed.Body.String() != confirmation || triggered.Header().Get("Content-Type") != "text/plain" {
		t.Fatalf("trigger=%s, replay=%s, media=%q", triggered.Body, replayed.Body, triggered.Header().Get("Content-Type"))
	}
	delete(headers, "Idempotency-Key")
	rows, _, err = rt.Store.Archive().Executions(ctx, filter, kernel.Page{})
	storekit.Must(t, err)
	if len(rows) != 1 || rows[0].State != retmodel.ExecutionPending {
		t.Fatalf("trigger or replay produced unexpected work: %+v", rows)
	}
	run := rows[0]
	testLegacyStopAfterCurrentUnit(t, rt, router, headers, policyURL, run.ID)
	checkLegacyStopResult(t, rt, router, headers, repository, run)
	testLegacyHistoryFilters(t, rt, router, headers)
	testLegacyInvalidSavedPreview(t, router, headers)
	testLegacyTriggerReplayLifetime(t, rt, router, headers, policyURL, body, filter)
}

func testLegacyStopAfterCurrentUnit(
	t *testing.T, rt *Runtime, router http.Handler, headers map[string]string, policyURL string, runID int64,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runs := rt.modules.retention.ArchiveRuns()
	baseMove := runs.Move
	reached, resume := make(chan struct{}), make(chan struct{})
	runs.Move = func(ctx context.Context, req artapi.ArchiveRequest, skipTrashcan bool, checks artapi.ArchiveChecks) (artapi.ArchiveResult, error) {
		select {
		case <-reached:
			return artapi.ArchiveResult{}, fmt.Errorf("worker started another unit after stop: %w", kernel.ErrStore)
		default:
			close(reached)
		}
		select {
		case <-ctx.Done():
			return artapi.ArchiveResult{}, ctx.Err()
		case <-resume:
			return baseMove(ctx, req, skipTrashcan, checks) //nolint:wrapcheck // the fixture delegates real archival unchanged
		}
	}
	now := time.Now()
	item, leased, err := rt.Store.WorkQueue().LeaseKey(ctx, archive.WorkKind, strconv.FormatInt(runID, 10),
		work.WorkLease{Holder: "legacy-archive-fixture", Now: now, Until: now.Add(time.Minute)})
	storekit.Must(t, err)
	if !leased {
		t.Fatal("trigger did not enqueue a claimable archive execution")
	}
	done := make(chan error, 1)
	go func() { done <- runs.Execute(ctx, item) }()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("worker returned before processing its first unit: %v", err)
	case <-ctx.Done():
		t.Fatal("worker did not start its first unit")
	}
	stopped := do(t, router, http.MethodPost, policyURL+"/stop", headers, "")
	wantStatus(t, stopped, http.StatusAccepted)
	if stopped.Body.Len() != 0 {
		t.Fatalf("stop response body = %q", stopped.Body)
	}
	close(resume)
	select {
	case err := <-done:
		storekit.Must(t, err)
	case <-ctx.Done():
		t.Fatal("worker did not settle after stop")
	}
}

func checkLegacyStopResult(
	t *testing.T, rt *Runtime, router http.Handler, headers map[string]string, repository string, run retmodel.ArchiveExecution,
) {
	t.Helper()
	ctx := t.Context()
	settled := storekit.Get[retmodel.ArchiveExecution](t)(rt.Store.Archive().Execution(ctx, run.ID))
	if settled.State != retmodel.ExecutionComplete || settled.Completed != 1 || settled.Failed != 0 || settled.Total != 2 || settled.SuccessBytes != 5 {
		t.Fatalf("stop produced inconsistent execution: %+v", settled)
	}
	records, _, err := rt.Store.ArchivedItems().Items(ctx, artport.ArchivedFilter{ExecutionID: run.ID}, kernel.Page{})
	storekit.Must(t, err)
	if len(records) != 1 || records[0].Item.FullPath() != "a.txt" {
		t.Fatalf("stop published unexpected archives: %+v", records)
	}
	reader, _, err := rt.coldBlobs.Open(ctx, records[0].ColdBlobSHA256)
	storekit.Must(t, err)
	body, readErr := io.ReadAll(reader)
	storekit.Must(t, reader.Close())
	storekit.Must(t, readErr)
	storekit.Same(t, "archived item bytes", "first", string(body))
	wantStatus(t, do(t, router, http.MethodGet, "/artifactory/"+repository+"/a.txt", headers, ""), http.StatusNotFound)
	wantStatus(t, do(t, router, http.MethodGet, "/artifactory/"+repository+"/b.txt", headers, ""), http.StatusOK)

	rec := do(t, router, http.MethodGet, legacyArchiveExecutions+"?searchStr=archive-test", headers, "")
	wantStatus(t, rec, http.StatusOK)
	var history []artgen.ArchiveExecutionStatus
	storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &history))
	storekit.Same(t, "public history after durable stop", []artgen.ArchiveExecutionStatus{{
		PolicyKey: &settled.PolicyKey, State: new(artgen.ArchiveExecutionStatusStateCOMPLETE),
		ProgressPercentage: new(settled.Progress()), TotalNumberOfArtifacts: &settled.Total,
		CompletedNumberOfArtifacts: &settled.Completed, FailedNumberOfArtifacts: &settled.Failed,
		TotalByteSize: &settled.TotalBytes, SuccessByteSize: &settled.SuccessBytes, FailureByteSize: &settled.FailureBytes,
		StartTime: new(settled.Started.UnixMilli()), FinishTime: new(settled.Finished.UnixMilli()),
	}}, history)
}

func testLegacyHistoryFilters(t *testing.T, rt *Runtime, router http.Handler, headers map[string]string) {
	t.Helper()
	ctx := t.Context()
	legacy, smart := retmodel.ArchiveRetentionV1, retmodel.ArchiveSmartV2
	inWindow := time.UnixMilli(storekit.At(2).UnixMilli()).UTC().Add(900 * time.Microsecond)
	for _, e := range []retmodel.ArchiveExecution{
		{PolicyKey: "team-archive-daily", PolicyFamily: legacy, Kind: retmodel.ExecutionArchive, Started: inWindow},
		{PolicyKey: "team-archive-weekly", PolicyFamily: legacy, Kind: retmodel.ExecutionArchive, Started: inWindow.Add(time.Second)},
		{PolicyKey: "team-archive-restore", PolicyFamily: legacy, Kind: retmodel.ExecutionRestore, Started: inWindow},
		{PolicyKey: "team-archive-smart", PolicyFamily: smart, Kind: retmodel.ExecutionArchive, Started: inWindow},
		{PolicyKey: "team-archive-older", PolicyFamily: legacy, Kind: retmodel.ExecutionArchive, Started: inWindow.Add(-time.Hour)},
		{PolicyKey: "different-team", PolicyFamily: legacy, Kind: retmodel.ExecutionArchive, Started: inWindow},
		{PolicyKey: "team-archive-queued", PolicyFamily: legacy, Kind: retmodel.ExecutionArchive},
	} {
		e.State = retmodel.ExecutionComplete
		if e.Started.IsZero() {
			e.State = retmodel.ExecutionPending
		} else {
			e.Finished = e.Started.Add(time.Second)
		}
		_ = storekit.Get[retmodel.ArchiveExecution](t)(rt.Store.Archive().CreateExecution(ctx, e))
	}
	params := url.Values{
		"from":      {strconv.FormatInt(inWindow.UnixMilli(), 10)},
		"to":        {strconv.FormatInt(inWindow.Add(time.Second).UnixMilli(), 10)},
		"searchStr": {"team-archive"},
	}
	rec := do(t, router, http.MethodGet, legacyArchiveExecutions+"?"+params.Encode(), headers, "")
	wantStatus(t, rec, http.StatusOK)
	var history []artgen.ArchiveExecutionStatus
	storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &history))
	if len(history) != 2 || history[0].PolicyKey == nil || *history[0].PolicyKey != "team-archive-weekly" ||
		history[1].PolicyKey == nil || *history[1].PolicyKey != "team-archive-daily" {
		t.Fatalf("filtered archive history returned %s", rec.Body)
	}
	pending := do(t, router, http.MethodGet, legacyArchiveExecutions+"?searchStr=team-archive-queued", headers, "")
	wantStatus(t, pending, http.StatusOK)
	var pendingHistory []artgen.ArchiveExecutionStatus
	storekit.Must(t, json.Unmarshal(pending.Body.Bytes(), &pendingHistory))
	if len(pendingHistory) != 1 || pendingHistory[0].PolicyKey == nil || *pendingHistory[0].PolicyKey != "team-archive-queued" ||
		pendingHistory[0].StartTime != nil || pendingHistory[0].FinishTime != nil || pendingHistory[0].State == nil ||
		*pendingHistory[0].State != artgen.ArchiveExecutionStatusStatePENDING {
		t.Fatalf("unbounded history returned unexpected pending execution: %s", pending.Body)
	}
	for _, q := range []string{"from=invalid", "from=%ZZ", "from=0&to=%ZZ", "to=9223372036854775808", "from=2&to=1"} {
		wantLegacyColdBadRequest(t, do(t, router, http.MethodGet, legacyArchiveExecutions+"?"+q, headers, ""))
	}
}

func testLegacyInvalidSavedPreview(t *testing.T, router http.Handler, headers map[string]string) {
	t.Helper()
	const key = "invalid-saved-preview"
	const body = `{"aqlQuery":"builds.find({})"}`
	policy := legacyArchivePolicyBase + "/" + key
	input := archivePolicyBody(key, `"enabled":false,"cronExp":"0 0 2 * * ?",`+body[1:len(body)-1])
	wantStatus(t, do(t, router, http.MethodPost, policy, headers, input), http.StatusCreated)
	saved := do(t, router, http.MethodPost, policy+"/preview", headers, "")
	unsaved := do(t, router, http.MethodPost, archivePreviewRoute, headers, body)
	wantLegacyColdBadRequest(t, saved)
	wantLegacyColdBadRequest(t, unsaved)
	wantStatus(t, do(t, router, http.MethodGet, policy, headers, ""), http.StatusOK)
}

func wantLegacyColdBadRequest(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rec, http.StatusBadRequest)
	var envelope artgen.ColdStorageErrorResponse
	storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	if envelope.Error == nil || *envelope.Error == "" || len(envelope.Errors) != 1 || envelope.Errors[0].Status != http.StatusBadRequest {
		t.Fatalf("expected cold-storage error response, got %s", rec.Body)
	}
}

func testLegacyTriggerReplayLifetime(t *testing.T, rt *Runtime, router http.Handler, headers map[string]string,
	policyURL, enabled string, filter retport.ExecutionFilter,
) {
	t.Helper()
	const confirmation = "Execution was submitted successfully and will start in the background."
	keyed := maps.Clone(headers)
	keyed["Idempotency-Key"] = `"same-run"`
	ctx := t.Context()
	admin, err := rt.Store.Users().Get(ctx, "admin")
	storekit.Must(t, err)
	demoted := admin
	demoted.Admin = false
	storekit.Must(t, rt.Store.Users().Update(ctx, demoted))
	wantStatus(t, do(t, router, http.MethodPost, policyURL+"/trigger", keyed, ""), http.StatusForbidden)
	storekit.Must(t, rt.Store.Users().Update(ctx, admin))

	disabled := strings.Replace(enabled, `"enabled":true`, `"enabled":false`, 1)
	wantStatus(t, do(t, router, http.MethodPut, policyURL, headers, disabled), http.StatusOK)
	replay := do(t, router, http.MethodPost, policyURL+"/trigger", keyed, "")
	wantStatus(t, replay, http.StatusAccepted)
	if replay.Body.String() != confirmation {
		t.Fatalf("disabled policy replay = %q", replay.Body)
	}
	wantStatus(t, do(t, router, http.MethodPost, policyURL+"/trigger", headers, ""), http.StatusBadRequest)
	wantStatus(t, do(t, router, http.MethodDelete, policyURL, headers, ""), http.StatusOK)
	wantStatus(t, do(t, router, http.MethodPost, policyURL+"/trigger", keyed, ""), http.StatusNotFound)
	wantStatus(t, do(t, router, http.MethodPost, policyURL, headers, enabled), http.StatusCreated)
	wantStatus(t, do(t, router, http.MethodPost, policyURL+"/trigger", keyed, ""), http.StatusNotFound)
	rows, _, err := rt.Store.Archive().Executions(t.Context(), filter, kernel.Page{})
	storekit.Must(t, err)
	if len(rows) != 1 || rows[0].State != retmodel.ExecutionComplete {
		t.Fatalf("replaying an obsolete receipt changed executions: %+v", rows)
	}
}
