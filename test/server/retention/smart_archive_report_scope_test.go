package retention_test

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func TestAccSmartArchiveReportScopes(t *testing.T) {
	keys := storekit.Get[*crypt.Keyring](t)(crypt.New(bytes.Repeat([]byte{7}, 32)))
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store {
		return appsql.New(s.DB(), s.Dialect(), keys)
	}, func(t *testing.T, open func(*testing.T) *appsql.Store) {
		newWorld(t, open(t)).testSmartArchiveReportScope()
	}, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}

func (w policyWorld) testSmartArchiveReportScope() {
	t := w.t
	t.Helper()
	const policyKey, pkg = "archived-alpha-policy", "alpha-private-package"
	const owner, foreign = "cleanup-owner", "cleanup-user"
	policyPath := w.enableSmartPolicy(policyKey, "alpha", owner)
	w.request(http.MethodPut, "/access/api/v1/projects/beta/users/"+foreign, "admin", `{"roles":["Project Admin"]}`, http.StatusOK)
	runID := strconv.FormatInt(w.seedScopedArchiveReport(policyKey, pkg), 10)
	summary := smartArchiveRunRoutes + "/summaryReports?triggerId=" + runID
	report := smartArchiveRunRoutes + "/downloadReport?" + url.Values{"policyKey": {policyKey}, "runId": {runID}}.Encode()

	for _, caller := range []string{owner, "admin"} {
		w.checkSmartReportAllowed(summary, report, caller, policyKey, pkg)
	}
	w.checkSmartReportDenied(summary, report, foreign, policyKey, pkg)
	w.request(http.MethodGet, smartArchiveRunRoutes+"/downloadReport?policyKey=other-policy&runId="+runID, owner, "", http.StatusNotFound)

	w.request(http.MethodDelete, policyPath, owner, "", http.StatusOK)
	w.checkSmartReportAllowed(summary, report, owner, policyKey, pkg)
	w.enableSmartPolicy(policyKey, "beta", foreign)
	w.checkSmartReportAllowed(summary, report, owner, policyKey, pkg)
	w.checkSmartReportDenied(summary, report, foreign, policyKey, pkg)

	// The project is not deleted while its repository belongs to it. Detached,
	// the repository stays, and with it what the report names.
	w.request(http.MethodDelete, "/access/api/v1/projects/_/attach/repositories/alpha-npm", "admin", "", http.StatusNoContent)
	w.request(http.MethodDelete, "/access/api/v1/projects/alpha", "admin", "", http.StatusNoContent)
	w.request(http.MethodDelete, "/artifactory/api/repositories/alpha-build-info", "admin", "", http.StatusOK)
	w.request(http.MethodPost, "/access/api/v1/projects", "admin",
		`{"project_key":"alpha","display_name":"Recreated alpha"}`, http.StatusCreated)
	w.request(http.MethodPut, "/access/api/v1/projects/alpha/users/"+owner, "admin", `{"roles":["Project Admin"]}`, http.StatusOK)
	w.checkSmartReportDenied(summary, report, owner, policyKey, pkg)
	w.checkSmartReportAllowed(summary, report, "admin", policyKey, pkg)
}

func (w policyWorld) seedScopedArchiveReport(key, name string) int64 {
	t := w.t
	t.Helper()
	ctx := t.Context()
	p := storekit.Get[model.ArchivePolicy](t)(w.store.Archive().Policy(ctx, model.ArchiveSmartV2, key))
	auth, err := w.store.Projects().Authority(ctx, p.ProjectKey)
	storekit.Must(t, err)
	store, ok := w.store.(port.ArchiveRunPersistence)
	if !ok {
		t.Fatal("fixture does not persist archive runs")
	}
	started := time.Unix(5000, 0).UTC()
	run := storekit.Get[model.ArchiveExecution](t)(w.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		PolicyFamily: p.Family, PolicyKey: p.Key, PolicyGeneration: p.Generation, ProjectKey: p.ProjectKey,
		Kind: model.ExecutionArchive, State: model.ExecutionComplete, Started: started, Finished: started,
		Total: 1, Completed: 1, SuccessBytes: 3, TotalBytes: 3,
	}))
	state := model.ArchiveRunState{RunID: run.ID, NextUnit: 1, Snapshot: model.ArchiveRunSnapshot{
		Policy: p, ProjectIncarnation: string(auth.Incarnation), SelectedAt: started,
	}}
	unit := model.ArchiveRunUnit{RunID: run.ID, Ordinal: 1, State: model.ArchiveUnitPending, Candidate: model.ArchiveCandidate{
		Version: &artapi.IndexVersion{
			Package: artapi.IndexPackage{
				Repository: artapi.IndexRepository{Key: "alpha-npm", PackageType: repo.NPM, Project: p.ProjectKey},
				Name:       name,
			},
			Version: "1.0.0",
		},
		Items: []model.ArchiveCandidateItem{{ID: 1, Repository: "alpha-npm", Path: "selected", Size: 3}},
	}}
	storekit.Must(t, store.ArchiveRuns().CreateRun(ctx, state))
	storekit.Must(t, store.ArchiveRuns().CreateUnit(ctx, unit))
	unit.State = model.ArchiveUnitMoved
	storekit.Must(t, store.ArchiveRuns().SettleUnit(ctx, unit))
	state.Selected, state.NextUnit, state.UnitCount = true, 2, 1
	storekit.Must(t, store.ArchiveRuns().UpdateRun(ctx, state))
	return run.ID
}

func (w policyWorld) checkSmartReportAllowed(summary, report, caller, policy, pkg string) {
	t := w.t
	t.Helper()
	res := w.request(http.MethodGet, summary, caller, "", http.StatusOK)
	requireArchiveBody(t, res.Body.String(), policy, `"processedVirtualSizeBytes":3`)
	res = w.request(http.MethodGet, report, caller, "", http.StatusOK)
	storekit.Same(t, "report media type", "application/octet-stream", res.Header().Get("Content-Type"))
	storekit.Same(t, "report retained exact original scope bytes", [][]string{
		{"repository", "packageType", "packageName", "version", "outcome", "reason"},
		{"alpha-npm", "npm", pkg, "1.0.0", "archived", ""},
	}, storekit.Get[[][]string](t)(csv.NewReader(res.Body).ReadAll()))
}

func (w policyWorld) checkSmartReportDenied(summary, report, caller, policy, pkg string) {
	t := w.t
	t.Helper()
	for _, path := range []string{summary, report} {
		res := w.request(http.MethodGet, path, caller, "", http.StatusForbidden)
		if res.Header().Get("Content-Type") == "application/octet-stream" ||
			strings.Contains(res.Body.String(), pkg) || strings.Contains(res.Body.String(), policy) {
			t.Fatalf("scope denial disclosed saved report data: %s", res.Body)
		}
	}
}
