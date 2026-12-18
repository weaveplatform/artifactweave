package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

const (
	smartPackageSearch  = "/artifactory/api/retention/searchPackages"
	smartPackageRestore = "/artifactory/api/archive/v2/restore/packages"
)

// TestAccSmartArchivePackageSearchAndRestore runs the Smart Archiving
// handoff over HTTP: archive a two-file Maven version, find it by search,
// restore it with the manifestName the search answered, and read the
// restore's summary by its runSummaryId (#2231).
func TestAccSmartArchivePackageSearchAndRestore(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { testSmartArchivePackageSearchAndRestore(t, backend) })
	}
}

func testSmartArchivePackageSearchAndRestore(t *testing.T, backend string) {
	f := newSmartArchiveRunFixture(t, backend, repo.Maven)
	ctx := t.Context()
	pom := func(version string) string {
		return `<project><modelVersion>4.0.0</modelVersion><groupId>org.example</groupId><artifactId>widget</artifactId><version>` +
			version + `</version></project>`
	}
	for _, version := range []string{"1.0", "2.0"} {
		path := "/artifactory/" + smartRunRepository + "/org/example/widget/" + version + "/widget-" + version
		wantStatus(t, do(t, f.router, http.MethodPut, path+".pom", f.headers, pom(version)), http.StatusCreated)
		wantStatus(t, do(t, f.router, http.MethodPut, path+".jar", f.headers, "jar "+version), http.StatusCreated)
	}
	archived := f.execute(f.trigger(""))
	storekit.Same(t, "one version archived", int64(2), archived.Completed)

	search := func(body string, status int) *artgen.ArchivePackageSearchResults {
		t.Helper()
		rec := do(t, f.router, http.MethodPost, smartPackageSearch, f.headers, body)
		wantStatus(t, rec, status)
		if status != http.StatusOK {
			return nil
		}
		var out artgen.ArchivePackageSearchResults
		storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return &out
	}
	found := search(`{"packageType":"Maven"}`, http.StatusOK)
	if len(found.Results) != 1 {
		t.Fatalf("search results %+v", found)
	}
	hit := found.Results[0]
	storekit.Same(t, "manifest name", fmt.Sprintf("widget-1.0-%d.json", hit.ArchivingTime), hit.ManifestName)
	storekit.Same(t, "found version", artgen.ArchivePackageSearchResult{
		ManifestName: hit.ManifestName, PackageType: "maven", PackageName: "org.example:widget", Version: "1.0",
		OriginalRepository: smartRunRepository, ArchivingTime: hit.ArchivingTime,
	}, hit)
	storekit.Same(t, "one page", [3]int{0, 1, 1}, [3]int{found.Range.StartPos, found.Range.EndPos, found.Range.Total})
	none := search(`{"packageType":"maven","repositories":["elsewhere"],"name":"org.example:*"}`, http.StatusOK)
	storekit.Same(t, "other repository", 0, len(none.Results))
	for body, message := range map[string]string{
		`{"packageType":""}`: "Package type cannot be blank",
		`{"packageType":"maven","archiveTimeFrom":2,"archiveTimeTo":1}`: "Param 'archiveTimeTo' should be greater or equal to 'archiveTimeFrom'",
	} {
		rec := do(t, f.router, http.MethodPost, smartPackageSearch, f.headers, body)
		wantStatus(t, rec, http.StatusBadRequest)
		var refusal artgen.ColdStorageErrorResponse
		storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &refusal))
		storekit.Same(t, "validation message", message, refusal.Errors[0].Message)
	}

	destination := *repo.Defaults(&repo.Config{Key: "smart-restored", Class: repo.Local, PackageType: repo.Maven})
	storekit.Must(t, f.rt.Store.Repos().Create(ctx, destination))
	wantStatus(t, do(t, f.router, http.MethodPost, smartPackageRestore, f.headers,
		`{"manifestPaths":["widget-9.9-1.json"],"newDestinationPath":"smart-restored"}`), http.StatusBadRequest)
	rec := do(t, f.router, http.MethodPost, smartPackageRestore, f.headers,
		`{"manifestPaths":["archived-packages-metadata/`+hit.ManifestName+`"],"newDestinationPath":"smart-restored"}`)
	wantStatus(t, rec, http.StatusOK)
	var started artgen.ArchiveRestoreStarted
	storekit.Must(t, json.Unmarshal(rec.Body.Bytes(), &started))
	storekit.Same(t, "restore answer", "Restore process was initialized successfully.", started.ResponseMessage)
	storekit.Must(t, f.rt.Work.EnsureFresh(ctx, restore.WorkKind, strconv.Itoa(started.RunSummaryId)))
	for name, body := range map[string]string{"widget-1.0.pom": pom("1.0"), "widget-1.0.jar": "jar 1.0"} {
		got := do(t, f.router, http.MethodGet, "/artifactory/smart-restored/org/example/widget/1.0/"+name, f.headers, "")
		wantStatus(t, got, http.StatusOK)
		storekit.Same(t, "restored bytes of "+name, body, got.Body.String())
	}
	_, err := f.rt.Store.Items().Get(ctx, smartRunRepository, false, "org/example/widget/1.0/widget-1.0.jar")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "the archive keeps its copy", 1, len(search(`{"packageType":"maven"}`, http.StatusOK).Results))

	summary := do(t, f.router, http.MethodGet, smartArchiveRunBase+"/summaryReports?triggerId="+strconv.Itoa(started.RunSummaryId), f.headers, "")
	wantStatus(t, summary, http.StatusOK)
	var report artgen.ArchiveRunSummaryReport
	storekit.Must(t, json.Unmarshal(summary.Body.Bytes(), &report))
	storekit.Same(t, "restore identity", fmt.Sprintf("retention_restore_package_%d", started.RunSummaryId), *report.PolicySummary.PolicyName)
	storekit.Same(t, "restore status", "COMPLETE", *report.PolicySummary.Status)
	storekit.Same(t, "restored versions", [3]int{1, 1, 0}, [3]int{
		*report.ProcessedItemsSummary.TotalItems, *report.ProcessedItemsSummary.ProcessedItems, *report.ProcessedItemsSummary.FailedItems,
	})
	if report.RunConfiguration != nil {
		t.Fatalf("a restore reports no policy configuration: %s", summary.Body)
	}
	restored := storekit.Get[model.Item](t)(f.rt.Store.Items().Get(ctx, "smart-restored", false, "org/example/widget/1.0/widget-1.0.jar"))
	storekit.Same(t, "restored into the new destination", "smart-restored", restored.RepoKey)
}
