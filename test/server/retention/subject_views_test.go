package retention_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// TestAccSubjectRunViews proves criterion 7 of CLN-01a: the shared views and
// reports, served on the package service's routes, return release bundle and
// build runs as they return package runs.
func TestAccSubjectRunViews(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		f := newSubjectFixture(t, newStore(t))
		f.subjects.add(
			f.subject(model.CleanupReleaseBundle, "app-a", "1", 100),
			f.subject(model.CleanupReleaseBundle, "app-b", "1", 50),
			f.subject(model.CleanupBuild, "app-a", "9", 7),
		)
		bundlePolicy := subjectPolicy("bundle-policy", model.CleanupReleaseBundle, "")
		bundlePolicy.CronExp = "0 0 2 * * ?"
		storekit.Get[model.CleanupPolicy](t)(f.bundles.Create(f.caller, bundlePolicy.Key, bundlePolicy))
		storekit.Must(t, f.bundles.Enable(f.caller, bundlePolicy.Key, true))
		f.enabled(t, "build-policy", model.CleanupBuild)
		bundleRun, bundleWork, _ := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
		storekit.Must(t, f.executor.Execute(f.ctx, bundleWork))
		buildRun, buildWork, _ := f.admit(t, "build-policy", model.CleanupBuild, true)
		storekit.Must(t, f.executor.Execute(f.ctx, buildWork))
		w := policyWorld{t: t, store: f.db, h: f.handler}
		decode := func(path string, out any) {
			t.Helper()
			storekit.Must(t, json.Unmarshal(w.request(http.MethodGet, path, "admin", "", http.StatusOK).Body.Bytes(), out))
		}

		var overview artgen.CleanupPolicyView
		decode("/artifactory/api/cleanup/policies/view?itemTypes=releaseBundle,build", &overview)
		last := map[string]artgen.CleanupPolicyEntry{}
		for _, entry := range *overview.Policies {
			last[*entry.PolicyKey] = entry
		}
		bundleView, buildView := last["bundle-policy"], last["build-policy"]
		if len(last) != 2 || bundleView.LastRunData == nil || *bundleView.LastRunData.RunId != int(bundleRun.ID) || *bundleView.LastRunData.TotalItems != 2 ||
			bundleView.NextRunTime == nil || *bundleView.ItemType != "releaseBundle" {
			t.Fatal("the policy view lost the bundle policy's last or next run", overview)
		}
		if buildView.LastRunData == nil || *buildView.LastRunData.RunId != int(buildRun.ID) || !*buildView.LastRunData.DryRun || *buildView.ItemType != "build" {
			t.Fatal("the policy view lost the build policy's last run", overview)
		}

		var runs artgen.CleanupPolicyRunView
		decode("/artifactory/api/cleanup/policies/runs/view?itemTypes=releaseBundle,build&sortBy=runId&sortOrder=asc", &runs)
		if runs.RunViews == nil || len(*runs.RunViews) != 2 || *runs.Pagination.Total != 2 {
			t.Fatal("the run view did not list both subject runs", runs)
		}
		bundleRow, buildRow := (*runs.RunViews)[0], (*runs.RunViews)[1]
		if *bundleRow.RunId != int(bundleRun.ID) || *bundleRow.ItemType != "releaseBundle" || *bundleRow.CleanedItems != 2 || *bundleRow.CleanedSize != 150 ||
			*bundleRow.TotalItems != 2 || *bundleRow.Status != "COMPLETED" {
			t.Fatal("the run view lost the bundle run's facts", bundleRow)
		}
		if *buildRow.ItemType != "build" || !*buildRow.DryRun || *buildRow.CleanedItems != 0 || *buildRow.TotalItems != 1 {
			t.Fatal("the run view lost the build dry run's facts", buildRow)
		}
		var packageOnly artgen.CleanupPolicyRunView
		decode("/artifactory/api/cleanup/policies/runs/view?itemTypes=package", &packageOnly)
		if *packageOnly.Pagination.Total != 0 {
			t.Fatal("the package filter returned a subject run")
		}

		var exact artgen.CleanupPolicyRunViewEntry
		decode(cleanupReports+"bundle-policy/"+strconv.FormatInt(bundleRun.ID, 10), &exact)
		if *exact.RunId != int(bundleRun.ID) || *exact.ItemType != "releaseBundle" || *exact.CleanedItems != 2 || *exact.CleanedSize != 150 {
			t.Fatal("the run by trigger id lost the bundle run", exact)
		}
		w.request(http.MethodGet, cleanupReports+"build-policy/"+strconv.FormatInt(bundleRun.ID, 10), "admin", "", http.StatusNotFound)

		var summary artgen.CleanupRunSummary
		decode(cleanupReports+"summaryReports?policyKey=bundle-policy&triggerId="+strconv.FormatInt(bundleRun.ID, 10), &summary)
		items, target, criteria := summary.ProcessedItemsSummary, summary.RunConfiguration.Target, summary.RunConfiguration.CleanupCriteria
		if *items.ItemType != "releaseBundle" || *items.TotalItems != 2 || *items.ProcessedItems != 2 || *items.ProcessedVirtualSizeBytes != 150 ||
			*items.ProcessedPhysicalSizeBytes != 150 || *items.FailedItems != 0 {
			t.Fatal("the summary lost the bundle run's totals", items)
		}
		if target.ReposIncluded != nil || target.PackageTypes != nil || target.PackagesIncluded != nil || target.IncludeAllProjects == nil {
			t.Fatal("a subject summary carried a package target", target)
		}
		if criteria.CreatedBefore == nil || *criteria.CreatedBefore != "30 days" || criteria.KeepLastNVersions != nil || criteria.LastDownloadedBeforeInDays != nil {
			t.Fatal("a subject summary carried package criteria", criteria)
		}

		response := w.request(http.MethodGet, cleanupReports+"downloadReport?policyKey=build-policy&runId="+strconv.FormatInt(buildRun.ID, 10), "admin", "", http.StatusOK)
		if got, want := response.Body.String(), "repository,path,size,sha256,outcome,reason\nartifactory-build-info,app-a/9,7,,selected,selected\n"; got != want {
			t.Fatalf("dry build report:\n%s", got)
		}
		f.packageUntouched(t)
	})
}
