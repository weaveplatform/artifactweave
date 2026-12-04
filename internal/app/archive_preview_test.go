package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artifactport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	retentionmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retentionport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

const (
	archivePreviewBase  = "/artifactory/api/retention/archive/policies"
	archiveConvertRoute = archivePreviewBase + "/convertToAql"
	archivePreviewRoute = archivePreviewBase + "/preview"
	archiveEmptyModel   = `{"searchCriteriaForm":{"includedRepositories":{"values":["archive-empty"]}}}`
)

func archivePreviewMatrix() []matrixRow {
	return []matrixRow{
		at("POST "+archiveConvertRoute, "text/plain:{}", administrators, 200),
		at("POST "+archivePreviewRoute, archiveEmptyModel, administrators, 200),
	}
}

func archivePreviewStatusRows() []statusCase {
	return []statusCase{
		{"POST " + archiveConvertRoute, archiveConvertRoute, "admin", "text/plain:{}", 200},
		{"POST " + archiveConvertRoute, archiveConvertRoute, "admin", `text/plain:{"unknown":true}`, 400},
		{"POST " + archiveConvertRoute, archiveConvertRoute, "user", "text/plain:{}", 403},
		{"POST " + archiveConvertRoute, archiveConvertRoute, "", "text/plain:{}", 401},
		{"POST " + archivePreviewRoute, archivePreviewRoute, "admin", archiveEmptyModel, 200},
		{"POST " + archivePreviewRoute, archivePreviewRoute, "admin", `{}`, 400},
		{"POST " + archivePreviewRoute, archivePreviewRoute, "user", archiveEmptyModel, 403},
		{"POST " + archivePreviewRoute, archivePreviewRoute, "", archiveEmptyModel, 401},
	}
}

func TestAccArchivePreviewOverStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			testArchivePreview(t, backend)
		})
	}
}

func testArchivePreview(t *testing.T, backend string) {
	const password = "archive-preview-admin"
	const body = "archive-preview-fixture"
	const first = "archive-source"
	const second = "archive-source-extra"
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = password
	if backend == "postgres" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	rt, err := OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), RuntimeOptions{})
	storekit.Must(t, err)
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	if rt.coldBlobs != nil {
		t.Fatal("fixture must exercise preview with no configured cold tier")
	}
	h := NewRouter(RouterConfig{
		Store: rt.Store, Blobs: rt.Blobs, Auth: rt.Auth, Access: rt.modules.access.API(),
		Retention: rt.modules.retention,
	})
	call := func(t *testing.T, path, media, body string, status int) string {
		t.Helper()
		headers := basic("admin", password)
		headers["Content-Type"] = media
		rec := do(t, h, http.MethodPost, path, headers, body)
		wantStatus(t, rec, status)
		return rec.Body.String()
	}

	clock := time.Now().UTC().Truncate(time.Microsecond)
	seed := func(repository, path string, size int64, created time.Time, properties artifactmodel.Properties) artifactmodel.Item {
		t.Helper()
		it := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Put(t.Context(), artifactmodel.Item{
			RepoKey: repository, Name: path, Size: size, Created: created,
		}))
		storekit.Must(t, rt.Store.Items().SetProperties(t.Context(), it.ID, properties, created))
		return it
	}
	for _, key := range []string{first, second} {
		c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}
		storekit.Must(t, rt.Store.Repos().Create(t.Context(), *repo.Defaults(&c)))
	}
	ready := artifactmodel.Properties{"ready": {"yes"}, "state": {"retire"}}
	protected := artifactmodel.Properties{"ready": {"yes"}, "state": {"retire"}, "guard": {"no", "keep"}}
	onlyOne := artifactmodel.Properties{"state": {"retire"}}
	saved := seed(first, "keep/shared/file.bin", 0, clock.Add(-72*time.Hour), ready)
	seed(second, "keep/shared/file.bin", 0, clock.Add(-72*time.Hour), ready)
	seed(first, "keep/shared/veto.bin", 9, clock.Add(-72*time.Hour), protected)
	seed(first, "keep/shared/missing.bin", 12, clock.Add(-72*time.Hour), onlyOne)
	deeper := seed(first, "keep/not/shared/deeper.bin", 4, clock.Add(-72*time.Hour), ready)
	cutoff := clock.Add(-48 * time.Hour)
	exact := seed(first, "keep/shared/cutoff.bin", 7, cutoff, ready)
	older := seed(first, "keep/shared/older.bin", 2, cutoff.Add(-time.Microsecond), ready)
	newer := seed(first, "keep/shared/newer.bin", 3, cutoff.Add(time.Microsecond), ready)
	for _, it := range []artifactmodel.Item{exact, older, newer} {
		storekit.Must(t, rt.Store.Items().RecordDownload(t.Context(), it.ID, artifactport.Download{At: it.Created, By: "archive-preview"}))
	}

	const baseForm = `"includedRepositories":{"values":["archive-source"]},
		"includedProperties":{"operator":"AND","properties":{"ready":["yes"],"state":["retire"]}},
		"excludedProperties":{"properties":{"guard":["keep"]}},
		"includedPathPatterns":{"values":["keep/*"]},"includedNamePatterns":{"values":["*.bin"]}`
	check := func(t *testing.T, raw string, want []int64, size int64) {
		t.Helper()
		var query string
		storekit.Must(t, json.Unmarshal([]byte(call(t, archiveConvertRoute, "text/plain; charset=utf-8", raw, 200)), &query))
		selector := archive.Selector{Tx: rt.Store, Items: search.ArchiveItemReader(rt.Store)}
		for name, policy := range map[string]any{"form": json.RawMessage(raw), "aql": query} {
			t.Run(name, func(t *testing.T) {
				key := "aqlQuery"
				if name == "form" {
					key = "searchCriteriaForm"
				}
				b, err := json.Marshal(map[string]any{key: policy})
				storekit.Must(t, err)
				p := retentionmodel.ArchivePolicy{Family: retentionmodel.ArchiveRetentionV1, Criteria: b}
				groups := storekit.Get[[]archive.Candidate](t)(selector.Select(t.Context(), p, clock))
				var ids []int64
				for _, group := range groups {
					for _, it := range group.Items {
						ids = append(ids, it.ID)
					}
				}
				slices.Sort(ids)
				if !slices.Equal(ids, want) {
					t.Fatalf("selected IDs %v, want %v", ids, want)
				}
				estimate := storekit.Get[archive.Estimate](t)(selector.Preview(t.Context(), p, clock))
				if estimate.Count != int64(len(want)) || estimate.TotalSize != size {
					t.Fatalf("estimate %+v, want %d files and %d bytes", estimate, len(want), size)
				}
			})
		}
	}
	t.Run("combined_filters_and_exclusive_creation_cutoff", func(t *testing.T) {
		check(t, "{"+baseForm+`,"deployedBeforeInDays":2}`, []int64{saved.ID, older.ID}, 2)
	})
	t.Run("exclusive_download_cutoff_and_never_downloaded", func(t *testing.T) {
		check(t, "{"+baseForm+`,"lastDownloadedBeforeInDays":2}`, []int64{saved.ID, older.ID}, 2)
	})
	t.Run("recursive_ant_path_with_whole_segment_wildcard", func(t *testing.T) {
		const raw = `{"includedRepositories":{"values":["archive-source"]},
			"includedPathPatterns":{"values":["keep/**/*"]},
			"includedNamePatterns":{"values":["file.bin","deeper.bin"]}}`
		check(t, raw, []int64{saved.ID, deeper.ID}, 4)
	})
	t.Run("empty_match", func(t *testing.T) {
		check(t, `{"includedRepositories":{"values":["archive-empty"]}}`, nil, 0)
	})

	t.Run("model_reads_only_and_inexact_path_still_previews", func(t *testing.T) {
		const full = "keep/shared/blob-proof.txt"
		headers := basic("admin", password)
		wantStatus(t, do(t, h, http.MethodPut, "/artifactory/"+first+"/"+full, headers, body), 201)
		before := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Get(t.Context(), first, false, full))
		const form = `{"includedRepositories":{"values":["archive-source"]},"includedPathPatterns":{"values":["**/sh*"]},"includedNamePatterns":{"values":["blob-proof.txt"]}}`
		var estimate archive.Estimate
		storekit.Must(t, json.Unmarshal([]byte(call(t, archivePreviewRoute, "application/json", `{"searchCriteriaForm":`+form+"}", 200)), &estimate))
		if estimate.Count != 1 || estimate.TotalSize != int64(len(body)) {
			t.Fatalf("estimate %+v", estimate)
		}
		for _, rejected := range []string{form, `{"unknown":true}`, `{"includedNamePatterns":{"values":["../bad"]}}`} {
			response := call(t, archiveConvertRoute, "text/plain", rejected, 400)
			if !strings.Contains(response, `"error"`) || !strings.Contains(response, `"errors"`) {
				t.Fatalf("cold-storage error shape: %s", response)
			}
		}
		call(t, archivePreviewRoute, "application/json",
			`{"aqlQuery":"items.find({\"created\":{\"$before\":\"106752d\"}})"}`, 400)
		after := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Get(t.Context(), first, false, full))
		storekit.Same(t, "hot item", before, after)
		policies := storekit.Get[[]retentionmodel.ArchivePolicy](t)(rt.Store.Archive().Policies(t.Context(), ""))
		executions, _, err := rt.Store.Archive().Executions(t.Context(), retentionport.ExecutionFilter{}, kernel.Page{})
		storekit.Must(t, err)
		archived, _, err := rt.Store.ArchivedItems().Items(t.Context(), artifactport.ArchivedFilter{}, kernel.Page{})
		storekit.Must(t, err)
		reader, _, err := rt.Blobs.Open(t.Context(), before.Actual.SHA256)
		storekit.Must(t, err)
		got, readErr := io.ReadAll(reader)
		storekit.Must(t, reader.Close())
		storekit.Must(t, readErr)
		if len(policies)+len(executions)+len(archived) != 0 || string(got) != body {
			t.Fatalf("preview changed storage: policies=%d executions=%d archives=%d", len(policies), len(executions), len(archived))
		}
	})
	t.Run("smart_and_legacy_packages_keep_complete_versions", func(t *testing.T) {
		checkArchivePackageSelection(t, rt, clock)
	})
}

func checkArchivePackageSelection(t *testing.T, rt *Runtime, clock time.Time) {
	t.Helper()
	const repoKey = "archive-packages"
	const excludedRepo = repoKey + "-omit"
	const packageName = "sample"
	ctx := t.Context()
	created := clock.Add(-4 * 24 * time.Hour)

	seedRepo := func(key string) artifactmodel.Package {
		t.Helper()
		c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.NPM}
		storekit.Must(t, rt.Store.Repos().Create(ctx, *repo.Defaults(&c)))
		return storekit.Get[artifactmodel.Package](t)(rt.Store.Packages().Ensure(ctx,
			artifactmodel.Package{RepoKey: key, Type: repo.NPM, Name: packageName}))
	}
	seedVersion := func(pkg artifactmodel.Package, version string, guard bool) []int64 {
		t.Helper()
		v := storekit.Get[artifactmodel.PackageVersion](t)(rt.Store.Packages().PutVersion(ctx,
			artifactmodel.PackageVersion{PackageID: pkg.ID, Version: version, Created: created}))
		ids := []int64{}
		for n, path := range []string{npm.CanonicalPath(packageName, version), "sample/metadata-" + version + ".json"} {
			it := storekit.Get[artifactmodel.Item](t)(rt.Store.Items().Put(ctx,
				artifactmodel.Item{RepoKey: pkg.RepoKey, Name: path, Created: created, Size: int64(n + 1)}))
			storekit.Must(t, rt.Store.Packages().LinkFile(ctx, artifactmodel.VersionFile{VersionID: v.ID, ItemID: it.ID}))
			if n == 0 {
				properties := artifactmodel.Properties{"stage": {"retire"}}
				if guard {
					properties["guard"] = []string{"keep"}
				}
				storekit.Must(t, rt.Store.Items().SetProperties(ctx, it.ID, properties, created))
			}
			ids = append(ids, it.ID)
		}
		return ids
	}
	pkg := seedRepo(repoKey)
	want := seedVersion(pkg, "1.0.0", false)
	seedVersion(pkg, "1.0.1", true)
	seedVersion(pkg, "1.0.2", false)
	seedVersion(pkg, "1.0.3", false)
	seedVersion(pkg, "2.0.0", false)
	other := seedRepo(excludedRepo)
	seedVersion(other, "1.0.0", false)
	seedVersion(other, "2.0.0", false)

	selector := rt.modules.retention.ArchiveSelection()
	smart := retentionmodel.ArchivePolicy{Family: retentionmodel.ArchiveSmartV2, Criteria: []byte(`{
		"packageTypes":["npm"],"repos":["archive-packages*"],"excludedRepos":["*-omit"],"includedPackages":["sample"],
		"includedPackageVersions":["1.*"],"excludedPackageVersions":["1.0.2"],
		"keepLastNVersions":2,"createdBeforeInDays":2,"lastDownloadedBeforeInDays":2,
		"includedProperties":{"stage":["retire"]},"excludedProperties":{"guard":["keep"]}
	}`)}
	legacy := retentionmodel.ArchivePolicy{Family: retentionmodel.ArchiveRetentionV1, Criteria: []byte(`{
		"packageRetention":true,"packageSearchCriteriaForm":{
			"packageType":"npm","packageRepos":["archive-packages"],"componentName":"sam*","version":"1.0.0"
		}
	}`)}
	for name, policy := range map[string]retentionmodel.ArchivePolicy{"smart": smart, "legacy": legacy} {
		t.Run(name, func(t *testing.T) {
			got := storekit.Get[[]archive.Candidate](t)(selector.Select(t.Context(), policy, clock))
			if len(got) != 1 || got[0].Version == nil || got[0].Version.Version != "1.0.0" {
				t.Fatalf("package candidates %+v", got)
			}
			var ids []int64
			for _, it := range got[0].Items {
				ids = append(ids, it.ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("selected IDs %v, want complete version %v", ids, want)
			}
			estimate := storekit.Get[archive.Estimate](t)(selector.Preview(t.Context(), policy, clock))
			if estimate.Count != 2 || estimate.TotalSize != 3 {
				t.Fatalf("package estimate %+v", estimate)
			}
		})
	}
	smart.ProjectKey = "other-project"
	got := storekit.Get[archive.Estimate](t)(selector.Preview(ctx, smart, clock))
	if got != (archive.Estimate{}) {
		t.Fatalf("project scope leaked candidate: %+v", got)
	}
}
