package retention_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

func TestAccCleanupFolderPathRunsReference(t *testing.T) { cleanupFolderPathRuns(t, inmem.New()) }

func TestAccCleanupFolderPathRunsSQL(t *testing.T) {
	keys := storekit.Get[*crypt.Keyring](t)(crypt.New(bytes.Repeat([]byte{7}, 32)))
	sqltest.RunModule(
		t, appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) { cleanupFolderPathRuns(t, newStore(t)) },
		sqltest.WithPostgres(), sqltest.WithKeyring(keys),
	)
}

// cleanupFolderPathRuns holds #1770's agreement between the three readings
// of a policy with folder paths: the dry run's report names the files the
// actual run then deletes, and no others. A version outside the included
// folder and one inside an excluded folder would both be selected without
// the lists, so a run that ignored either would delete too much.
func cleanupFolderPathRuns(t *testing.T, db harness.Store) {
	t.Helper()
	f := newCleanupExecutorFixture(t, db)
	storekit.Must(t, db.Repos().Create(f.ctx, *repo.Defaults(&repo.Config{Key: "folders", Class: repo.Local, PackageType: repo.Maven})))
	file := func(dir, name, version, extension string) string {
		return dir + "/" + name + "/" + version + "/" + name + "-" + version + extension
	}
	packages := []struct{ dir, name string }{{"com/acme", "app"}, {"com/acme", "pinned"}, {"org/other", "tool"}}
	for _, p := range packages {
		for _, version := range []string{"1.0", "2.0"} {
			for _, extension := range []string{".pom", ".jar"} {
				path := "/artifactory/folders/" + file(p.dir, p.name, version, extension)
				if r := support.Do(t, f.handler, http.MethodPut, path, support.Basic("admin", "pw"), "<project/>"); r.Code != http.StatusCreated {
					t.Fatalf("deploy %s: %d %s", path, r.Code, r.Body)
				}
			}
		}
	}
	w := policyWorld{t: t, store: db, h: f.handler}
	const key = "folder-runs"
	w.request(http.MethodPost, policies+"/"+key, "admin", `{"key":"`+key+`","searchCriteria":{"packageTypes":["maven"],"repos":["folders"],`+
		`"includedPackages":["**"],"includedProjects":["default"],"keepLastNVersions":1,`+
		`"includedFolderPaths":["com/acme/*"],"excludedFolderPaths":["*/pinned/*"]}}`, http.StatusCreated)
	w.request(http.MethodPost, policies+"/"+key+"/enablement", "admin", `{"enabled":true}`, http.StatusOK)

	want := []string{file("com/acme", "app", "1.0", ".jar"), file("com/acme", "app", "1.0", ".pom")}
	for _, dry := range []bool{true, false} {
		run := cleanupPolicyReportRun(t, f, key, dry)
		id := strconv.FormatInt(run.ID, 10)
		cleaned, outcome := int64(len(want)), "deleted"
		if dry {
			cleaned, outcome = 0, "selected"
		}
		if run.TotalItems != int64(len(want)) || run.CleanedItems != cleaned {
			t.Fatalf("dry=%t run: %d selected and %d cleaned, want %d and %d", dry, run.TotalItems, run.CleanedItems, len(want), cleaned)
		}
		var summary artgen.CleanupRunSummary
		response := w.request(http.MethodGet, cleanupReports+"summaryReports?policyKey="+key+"&triggerId="+id, "admin", "", http.StatusOK)
		storekit.Must(t, json.Unmarshal(response.Body.Bytes(), &summary))
		if summary.ProcessedItemsSummary == nil || httpkit.Deref(summary.ProcessedItemsSummary.ProcessedItems) != int64(len(want)) {
			t.Fatalf("dry=%t summary disagrees with its run: %s", dry, response.Body)
		}
		response = w.request(http.MethodGet, cleanupReports+"downloadReport?policyKey="+key+"&runId="+id, "admin", "", http.StatusOK)
		rows := storekit.Get[[][]string](t)(csv.NewReader(response.Body).ReadAll())
		var paths []string
		for _, row := range rows[1:] {
			if row[0] != "folders" || row[4] != outcome {
				t.Fatalf("dry=%t report row %v", dry, row)
			}
			paths = append(paths, row[1])
		}
		slices.Sort(paths)
		if !slices.Equal(paths, want) {
			t.Fatalf("dry=%t report names %v, want %v", dry, paths, want)
		}
		for _, p := range packages {
			for _, version := range []string{"1.0", "2.0"} {
				path := file(p.dir, p.name, version, ".jar")
				status := http.StatusOK
				if !dry && slices.Contains(want, path) {
					status = http.StatusNotFound
				}
				if r := support.Do(t, f.handler, http.MethodGet, "/artifactory/folders/"+path, support.Basic("admin", "pw"), ""); r.Code != status {
					t.Fatalf("dry=%t left %s answering %d, want %d", dry, strings.TrimPrefix(path, "/"), r.Code, status)
				}
			}
		}
	}
}
