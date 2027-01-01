package app

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

const (
	smartRunRepository = "smart-archive-versions"
	smartRunPolicyKey  = "smart-run-versions"
	smartRunPolicyURL  = smartArchivePolicyBase + "/" + smartRunPolicyKey
)

type smartArchiveRunFixture struct {
	t       *testing.T
	rt      *Runtime
	router  http.Handler
	headers map[string]string
}

func openSmartArchiveRunFixture(t *testing.T, backend string) smartArchiveRunFixture {
	t.Helper()
	const password = "smart-archive-run-fixture"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	if backend == "postgres" {
		cfg.Database.Driver = backend
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	rt.stopLoops()
	rt.loops.Wait()
	router := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, ColdBlobs: rt.coldBlobs, Auth: rt.Auth, Tokens: rt.Tokens,
		Access: rt.modules.access.API(), Retention: rt.modules.retention,
	})
	headers := basic("admin", password)
	headers["Content-Type"] = "application/json"
	return smartArchiveRunFixture{t: t, rt: rt, router: router, headers: headers}
}

func newSmartArchiveRunFixture(t *testing.T, backend string, packageType repo.PackageType) smartArchiveRunFixture {
	t.Helper()
	f := openSmartArchiveRunFixture(t, backend)
	conf := repo.Config{Key: smartRunRepository, Class: repo.Local, PackageType: packageType}
	storekit.Must(t, f.rt.Store.Repos().Create(t.Context(), *repo.Defaults(&conf)))
	// keepLastNVersions names a condition, so 7.x's two-year default ages
	// (#1770) stay off and fresh fixture versions qualify.
	criteria := `"searchCriteria":{"packageTypes":["` + string(packageType) + `"],` +
		`"repos":["` + smartRunRepository + `"],"includedPackages":["**"],"keepLastNVersions":1}`
	body := archivePolicyBody(smartRunPolicyKey, `"description":"Select older versions","skipTrashcan":true,`+criteria)
	wantStatus(t, do(t, f.router, http.MethodPost, smartRunPolicyURL, f.headers, body), http.StatusCreated)
	wantStatus(t, do(t, f.router, http.MethodPost, smartRunPolicyURL+"/enablement", f.headers, `{"enabled":true}`), http.StatusOK)
	return f
}

func (f smartArchiveRunFixture) publishVersions(name string) model.Item {
	f.t.Helper()
	for _, version := range []string{"1.0.0", "2.0.0"} {
		wantStatus(f.t, do(f.t, f.router, http.MethodPut,
			npmBase+smartRunRepository+"/"+name, f.headers, npmPublishBody(name, version)), http.StatusCreated)
	}
	return storekit.Get[model.Item](f.t)(f.rt.Store.Items().Get(f.t.Context(), smartRunRepository, false, npm.CanonicalPath(name, "1.0.0")))
}

func (f smartArchiveRunFixture) trigger(query string) int64 {
	f.t.Helper()
	response := do(f.t, f.router, http.MethodPut, smartRunPolicyURL+"/run"+query, f.headers, "")
	wantStatus(f.t, response, http.StatusOK)
	var run artgen.ArchiveRunTriggered
	storekit.Must(f.t, json.Unmarshal(response.Body.Bytes(), &run))
	if run.TriggerId == nil || *run.TriggerId <= 0 {
		f.t.Fatalf("invalid trigger ID: %s", response.Body)
	}
	return int64(*run.TriggerId)
}

func (f smartArchiveRunFixture) execute(id int64) retmodel.ArchiveExecution {
	f.t.Helper()
	ctx := f.t.Context()
	storekit.Must(f.t, f.rt.Work.EnsureFresh(ctx, archive.WorkKind, strconv.FormatInt(id, 10)))
	return storekit.Get[retmodel.ArchiveExecution](f.t)(f.rt.Store.Archive().Execution(ctx, id))
}

func smartArchiveReportURL(policy string, id int64) string {
	return smartArchiveRunBase + "/downloadReport?" + url.Values{
		"policyKey": {policy}, "runId": {strconv.FormatInt(id, 10)},
	}.Encode()
}

func (f smartArchiveRunFixture) checkReports(run retmodel.ArchiveExecution, rows [][]string) {
	t := f.t
	t.Helper()
	summaryPath := smartArchiveRunBase + "/summaryReports?triggerId=" + strconv.FormatInt(run.ID, 10)
	summary := do(t, f.router, http.MethodGet, summaryPath, f.headers, "")
	wantStatus(t, summary, http.StatusOK)
	var result artgen.ArchiveRunSummaryReport
	storekit.Must(t, json.Unmarshal(summary.Body.Bytes(), &result))
	storekit.Same(t, "public smart run identity", &artgen.ArchiveRunPolicySummary{
		RunId: new(int(run.ID)), PolicyName: &run.PolicyKey, DryRun: &run.DryRun,
		Status: new(string(run.State)), TriggeredBy: &run.TriggeredBy,
	}, result.PolicySummary)
	storekit.Same(t, "public smart run timing", &artgen.ArchiveRunTiming{
		StartedAt: &run.Started, FinishedAt: &run.Finished,
		DurationMillis: new(int(run.Finished.Sub(run.Started).Milliseconds())),
	}, result.ExecutionSummary)
	var processed, failed int
	for _, row := range rows {
		switch row[4] {
		case "archived", "dry_run":
			processed++
		case "failed":
			failed++
		}
	}
	storekit.Same(t, "public smart run version counts and virtual bytes", &artgen.ArchiveRunItemSummary{
		ItemType: new("package"), TotalItems: new(len(rows)), ProcessedItems: &processed,
		FailedItems: &failed, ProcessedVirtualSizeBytes: new(int(run.SuccessBytes)),
	}, result.ProcessedItemsSummary)
	if result.RunConfiguration == nil || result.RunConfiguration.Description == nil ||
		*result.RunConfiguration.Description != "Select older versions" {
		t.Fatalf("summary lost the admitted policy configuration: %s", summary.Body)
	}

	report := do(t, f.router, http.MethodGet, smartArchiveReportURL(run.PolicyKey, run.ID), f.headers, "")
	wantStatus(t, report, http.StatusOK)
	storekit.Same(t, "report media type", "application/octet-stream", report.Header().Get("Content-Type"))
	want := append([][]string{{"repository", "packageType", "packageName", "version", "outcome", "reason"}}, rows...)
	storekit.Same(t, "persisted version outcomes", want, storekit.Get[[][]string](t)(csv.NewReader(report.Body).ReadAll()))
}

func TestAccSmartArchiveRunRoutes(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			t.Run("dry_and_mixed_version_outcomes", func(t *testing.T) {
				testSmartArchiveVersionOutcomes(newSmartArchiveRunFixture(t, backend, repo.NPM))
			})
			t.Run("single_stop_finishes_current_version", func(t *testing.T) {
				testSmartArchiveStopBoundary(newSmartArchiveRunFixture(t, backend, repo.NPM))
			})
			t.Run("one_version_with_two_files", func(t *testing.T) {
				testSmartArchiveMultiFileVersionSummary(newSmartArchiveRunFixture(t, backend, repo.Maven))
			})
			t.Run("dry_and_real_run_share_project_scope", func(t *testing.T) {
				testSmartArchiveProjectSelection(openSmartArchiveRunFixture(t, backend))
			})
		})
	}
}

func testSmartArchiveProjectSelection(f smartArchiveRunFixture) {
	t := f.t
	t.Helper()
	const owner = "archive-project-owner"
	const oldVersion = "/com/example/scoped/1.0/scoped-1.0"
	admin := f.headers
	for _, project := range []string{"alpha", "beta"} {
		body := `{"project_key":"` + project + `","display_name":"Archive ` + project + `"}`
		wantStatus(t, do(t, f.router, http.MethodPost, "/access/api/v1/projects", admin, body), http.StatusCreated)
		body = `{"rclass":"local","packageType":"maven","projectKey":"` + project + `"}`
		wantStatus(t, do(t, f.router, http.MethodPut, "/artifactory/api/repositories/"+project+"-maven", admin, body), http.StatusOK)
		// Both projects receive the same candidate bytes and the same newer
		// version, so only repository ownership distinguishes the candidates.
		for _, version := range []string{"1.0", "2.0"} {
			path := "/artifactory/" + project + "-maven/com/example/scoped/" + version + "/scoped-" + version
			pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId>` +
				`<artifactId>scoped</artifactId><version>` + version + `</version></project>`
			wantStatus(t, do(t, f.router, http.MethodPut, path+".pom", admin, pom), http.StatusCreated)
			wantStatus(t, do(t, f.router, http.MethodPut, path+".jar", admin, "scoped package contents"), http.StatusCreated)
		}
	}
	storekit.Must(t, f.rt.Store.Users().Create(t.Context(), accesstest.User{Name: owner, PasswordHash: cheapHash}))
	wantStatus(t, do(t, f.router, http.MethodPut, "/access/api/v1/projects/alpha/users/"+owner, admin,
		`{"roles":["Project Admin"]}`), http.StatusOK)
	f.headers = basic(owner, "pw")
	f.headers["Content-Type"] = "application/json"
	fields := `"projectKey":"alpha","description":"Select older versions","skipTrashcan":true,` +
		`"searchCriteria":{"packageTypes":["maven"],"repos":["**"],"includedPackages":["**"],"keepLastNVersions":1}`
	wantStatus(t, do(t, f.router, http.MethodPost, smartRunPolicyURL, f.headers,
		archivePolicyBody(smartRunPolicyKey, fields)), http.StatusCreated)
	wantStatus(t, do(t, f.router, http.MethodPost, smartRunPolicyURL+"/enablement", f.headers,
		`{"enabled":true}`), http.StatusOK)

	for _, tc := range []struct {
		query, outcome string
		dry            bool
		wantAlpha      int
	}{
		{query: "?dryRun=true", outcome: "dry_run", dry: true, wantAlpha: http.StatusOK},
		{outcome: "archived", wantAlpha: http.StatusNotFound},
	} {
		run := f.execute(f.trigger(tc.query))
		storekit.Same(t, "terminal state", retmodel.ExecutionComplete, run.State)
		storekit.Same(t, "dry run status", tc.dry, run.DryRun)
		storekit.Same(t, "exact number of files in the project version", int64(2), run.Completed)
		f.checkReports(run, [][]string{{"alpha-maven", "maven", "com.example:scoped", "1.0", tc.outcome, ""}})
		for _, extension := range []string{".pom", ".jar"} {
			wantStatus(t, do(t, f.router, http.MethodGet, "/artifactory/alpha-maven"+oldVersion+extension, admin, ""), tc.wantAlpha)
			wantStatus(t, do(t, f.router, http.MethodGet, "/artifactory/beta-maven"+oldVersion+extension, admin, ""), http.StatusOK)
		}
	}
}

func testSmartArchiveMultiFileVersionSummary(f smartArchiveRunFixture) {
	t := f.t
	t.Helper()
	const jar = "widget test jar"
	versionPOM := func(version string) string {
		return `<project><modelVersion>4.0.0</modelVersion><groupId>org.example</groupId><artifactId>widget</artifactId><version>` +
			version + `</version></project>`
	}
	for _, version := range []string{"1.0", "2.0"} {
		path := "/artifactory/" + smartRunRepository + "/org/example/widget/" + version + "/widget-" + version
		wantStatus(t, do(t, f.router, http.MethodPut, path+".pom", f.headers, versionPOM(version)), http.StatusCreated)
		wantStatus(t, do(t, f.router, http.MethodPut, path+".jar", f.headers, jar), http.StatusCreated)
	}
	run := f.execute(f.trigger(""))
	storekit.Same(t, "execution still counts files", int64(2), run.Total)
	storekit.Same(t, "both files archived", int64(2), run.Completed)
	storekit.Same(t, "logical bytes include both files", int64(len(versionPOM("1.0"))+len(jar)), run.SuccessBytes)
	f.checkReports(run, [][]string{
		{smartRunRepository, "maven", "org.example:widget", "1.0", "archived", ""},
	})
}

func testSmartArchiveStopBoundary(f smartArchiveRunFixture) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	first := f.publishVersions("boundary-first")
	second := f.publishVersions("boundary-second")
	id := f.trigger("")
	runs := f.rt.modules.retention.ArchiveRuns()
	move := runs.Move
	attempted := 0
	runs.Move = func(ctx context.Context, req artapi.ArchiveRequest, skip bool, check artapi.ArchiveChecks) (artapi.ArchiveResult, error) {
		attempted++
		if attempted == 1 {
			response := do(t, f.router, http.MethodPut, smartArchiveRunBase+"/"+strconv.FormatInt(id, 10), f.headers, smartStopAction)
			wantStatus(t, response, http.StatusAccepted)
			if response.Body.Len() != 0 {
				t.Fatalf("stop returned bytes: %s", response.Body)
			}
		}
		return move(ctx, req, skip, check) //nolint:wrapcheck // exercise the normal mover and its worker fences
	}
	now := time.Now()
	job, acquired, err := f.rt.Store.WorkQueue().LeaseKey(ctx, archive.WorkKind, strconv.FormatInt(id, 10),
		work.WorkLease{Holder: "smart-archive-stop-fixture", Now: now, Until: now.Add(time.Minute)})
	storekit.Must(t, err)
	if !acquired {
		t.Fatal("trigger produced no claimable archive job")
	}
	storekit.Must(t, runs.Execute(ctx, job))
	storekit.Same(t, "moved only the current version", 1, attempted)
	state := storekit.Get[retmodel.ArchiveRunState](t)(f.rt.Store.ArchiveRuns().Run(ctx, id))
	storekit.Same(t, "durable stop reason", retmodel.ArchiveStopped, state.Reason)
	items, _, err := f.rt.Store.ArchivedItems().Items(ctx, artport.ArchivedFilter{ExecutionID: id}, kernel.Page{})
	storekit.Must(t, err)
	if len(items) != 1 || items[0].Item.ID != first.ID {
		t.Fatalf("stop did not finish the in-flight version: %+v", items)
	}
	cold, _, err := f.rt.coldBlobs.Open(ctx, items[0].ColdBlobSHA256)
	storekit.Must(t, err)
	data, readErr := io.ReadAll(cold)
	storekit.Must(t, cold.Close())
	storekit.Must(t, readErr)
	storekit.Same(t, "committed cold version bytes", npmTarballOf("boundary-first", "1.0.0"), data)
	storekit.Same(t, "next version stayed hot", second,
		storekit.Get[model.Item](t)(f.rt.Store.Items().GetByID(ctx, second.ID)))
	run := storekit.Get[retmodel.ArchiveExecution](t)(f.rt.Store.Archive().Execution(ctx, id))
	f.checkReports(run, [][]string{
		{smartRunRepository, "npm", "boundary-first", "1.0.0", "archived", ""},
		{smartRunRepository, "npm", "boundary-second", "1.0.0", "unprocessed", "stop_requested"},
	})
}

func testSmartArchiveVersionOutcomes(f smartArchiveRunFixture) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	available := f.publishVersions("smart-archivable")
	broken := f.publishVersions("smart-broken")
	broken.Actual.SHA256 = strings.Repeat("1", 64)
	broken = storekit.Get[model.Item](t)(f.rt.Store.Items().Put(ctx, broken))

	dryID := f.trigger("?dryRun=true")
	wantStatus(t, do(t, f.router, http.MethodGet, smartArchiveReportURL(smartRunPolicyKey, dryID), f.headers, ""), http.StatusNotFound)
	dryRun := f.execute(dryID)
	if !dryRun.DryRun || dryRun.State != retmodel.ExecutionComplete || dryRun.Total != 2 ||
		dryRun.Completed != 2 || dryRun.Failed != 0 || dryRun.SuccessBytes != available.Size+broken.Size {
		t.Fatalf("dry run returned inconsistent counters: %+v", dryRun)
	}
	storekit.Same(t, "dry run kept the hot version", available,
		storekit.Get[model.Item](t)(f.rt.Store.Items().GetByID(ctx, available.ID)))
	items, _, err := f.rt.Store.ArchivedItems().Items(ctx, artport.ArchivedFilter{ExecutionID: dryID}, kernel.Page{})
	storekit.Must(t, err)
	if len(items) != 0 {
		t.Fatalf("dry run wrote archive records: %+v", items)
	}
	f.checkReports(dryRun, [][]string{
		{smartRunRepository, "npm", "smart-archivable", "1.0.0", "dry_run", ""},
		{smartRunRepository, "npm", "smart-broken", "1.0.0", "dry_run", ""},
	})

	realID := f.trigger("")
	realRun := f.execute(realID)
	if realRun.DryRun || realRun.State != retmodel.ExecutionCompleteWithErrors || realRun.Total != 2 ||
		realRun.Completed != 1 || realRun.Failed != 1 || realRun.SuccessBytes != available.Size || realRun.FailureBytes != broken.Size {
		t.Fatalf("real run returned inconsistent counters: %+v", realRun)
	}
	items, _, err = f.rt.Store.ArchivedItems().Items(ctx, artport.ArchivedFilter{ExecutionID: realID}, kernel.Page{})
	storekit.Must(t, err)
	if len(items) != 1 || items[0].Item.ID != available.ID {
		t.Fatalf("mixed run archived unexpected versions: %+v", items)
	}
	storekit.Same(t, "failed version stayed hot", broken,
		storekit.Get[model.Item](t)(f.rt.Store.Items().GetByID(ctx, broken.ID)))
	f.checkReports(realRun, [][]string{
		{smartRunRepository, "npm", "smart-archivable", "1.0.0", "archived", ""},
		{smartRunRepository, "npm", "smart-broken", "1.0.0", "failed", "blob_unavailable"},
	})
	wantStatus(t, do(t, f.router, http.MethodGet, smartArchiveReportURL("other-policy", realID), f.headers, ""), http.StatusNotFound)
}
