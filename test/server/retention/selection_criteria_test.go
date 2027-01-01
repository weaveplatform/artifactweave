package retention_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// Before #1770 the generated decoder dropped both lists: the policy echoed no
// path rule and selected every version in the repository.
func folderPathRoutes(t *testing.T, db harness.Store) {
	t.Helper()
	w := newWorld(t, db)
	body := `{"key":"folder-policy","searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"],` +
		`"createdBeforeInDays":30,"includedFolderPaths":["@scope/*"],"excludedFolderPaths":["*/-"]}}`
	created := w.request("POST", policies+"/folder-policy", "admin", body, 201).Body.String()
	read := w.request("GET", policies+"/folder-policy", "admin", "", 200).Body.String()
	for _, got := range []string{created, read} {
		if !strings.Contains(got, `"includedFolderPaths":["@scope/*"]`) || !strings.Contains(got, `"excludedFolderPaths":["*/-"]`) {
			t.Fatal("folder paths were not stored and echoed", got)
		}
	}
	w.request("PUT", policies+"/folder-policy", "admin", strings.Replace(body, `,"excludedFolderPaths":["*/-"]`, "", 1), 200)
	if read := w.request("GET", policies+"/folder-policy", "admin", "", 200).Body.String(); strings.Contains(read, "excludedFolderPaths") {
		t.Fatal("an absent list was not removed on replace", read)
	}
	trimmed := strings.Replace(body, `["@scope/*"]`, `[" @scope/* ","@scope/*"]`, 1)
	if got := w.request("PUT", policies+"/folder-policy", "admin", trimmed, 200).Body.String(); !strings.Contains(got, `"includedFolderPaths":["@scope/*"]`) {
		t.Fatal("folder paths were not trimmed and deduplicated", got)
	}
	// A spelling 7.x does not have is no rule: it is neither stored nor taken
	// for the real one.
	guessed := strings.NewReplacer("includedFolderPaths", "includedPaths", "excludedFolderPaths", "excludedFolderPath").Replace(body)
	w.request("PUT", policies+"/folder-policy", "admin", guessed, 200)
	if read := w.request("GET", policies+"/folder-policy", "admin", "", 200).Body.String(); strings.Contains(read, "Path") {
		t.Fatal("a guessed spelling was accepted", read)
	}
	for _, refused := range []string{`["@scope/*/x"]`, `["@scope/**"]`, `["*/-"]`} {
		w.request("PUT", policies+"/folder-policy", "admin", strings.Replace(body, `["@scope/*"]`, refused, 1), 400)
	}
}

func TestAccPackageCleanupFolderPathRoutes(t *testing.T) { folderPathRoutes(t, inmem.New()) }

// Before #1770 a policy with no age, keep-count or included-property
// condition matched any age and deleted every unprotected version.
func defaultAgeContract(t *testing.T, newStore func(*testing.T) app.RouterStore) {
	t.Helper()
	db := newStore(t)
	w := newWorld(t, db)
	body := `{"key":"bare-policy","searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"]}}`
	w.request("POST", policies+"/bare-policy", "admin", body, 201)
	read := w.request("GET", policies+"/bare-policy", "admin", "", 200).Body.String()
	if !strings.Contains(read, `"createdBeforeInDays":730`) || !strings.Contains(read, `"lastDownloadedBeforeInDays":730`) {
		t.Fatal("a policy without conditions did not get the two-year default", read)
	}
	s := newSelectionWorld(t, newStore(t))
	s.repository("alpha-main", "alpha", repo.Maven)
	for _, v := range []string{"1.1", "1.2"} {
		s.version("alpha-main", repo.Maven, "org.example:widget", v, []string{"org/example/widget/" + v + "/widget-" + v + ".pom"})
	}
	p := selectionInput(repo.Maven)
	p.Criteria.CreatedBeforeInDays, p.Criteria.LastDownloadedBeforeInDays, p.Criteria.KeepLastNVersions = 0, 0, 0
	p.Criteria.IncludedProperties = nil
	if _, err := s.service.Create(t.Context(), p.Key, p); err != nil {
		t.Fatal(err)
	}
	selection, err := s.service.Select(t.Context(), p.Key)
	if err != nil {
		t.Fatal(err)
	}
	rows, reasons := collectSelection(t, selection, 2)
	if len(rows) != 0 || reasons["1.1"] != cleanup.ReasonCreated {
		t.Fatalf("a two-day-old version was selected without conditions: %d rows, %v", len(rows), reasons)
	}
}

func TestUnitPackageCleanupDefaultAge(t *testing.T) {
	defaultAgeContract(t, func(*testing.T) app.RouterStore { return inmem.New() })
}

func folderPathSelection(t *testing.T, newStore func(*testing.T) app.RouterStore) {
	t.Helper()
	w := newSelectionWorld(t, newStore(t))
	ctx := t.Context()
	w.repository("alpha-main", "alpha", repo.Maven)
	files := func(group, artifact, version string) []string {
		dir := strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version
		return []string{fmt.Sprintf("%s/%s-%s.pom", dir, artifact, version), fmt.Sprintf("%s/%s-%s.jar", dir, artifact, version)}
	}
	for _, v := range []string{"1.1", "1.2", "1.3"} {
		w.version("alpha-main", repo.Maven, "org.example:widget", v, files("org.example", "widget", v))
	}
	for _, v := range []string{"2.1", "2.2"} {
		w.version("alpha-main", repo.Maven, "com.other:tool", v, files("com.other", "tool", v))
	}
	p := selectionInput(repo.Maven)
	p.Criteria.IncludedFolderPaths = []string{"org/example/*"}
	p.Criteria.ExcludedFolderPaths = []string{"*/widget/1.2"}
	if _, err := w.service.Create(ctx, p.Key, p); err != nil {
		t.Fatal(err)
	}
	selection, err := w.service.Select(ctx, p.Key)
	if err != nil {
		t.Fatal(err)
	}
	rows, reasons := collectSelection(t, selection, 1)
	want := map[string]cleanup.Reason{
		"1.1": cleanup.ReasonSelected, "1.2": cleanup.ReasonPathExcluded, "1.3": cleanup.ReasonProtected,
		"2.1": cleanup.ReasonPathNotIncluded, "2.2": cleanup.ReasonProtected,
	}
	for version, reason := range want {
		if reasons[version] != reason {
			t.Fatalf("version %s reason = %q, want %q (all %v)", version, reasons[version], reason, reasons)
		}
	}
	if len(rows) != 2 || !strings.HasPrefix(rows[0].Path, "org/example/widget/1.1/") || !strings.HasPrefix(rows[1].Path, "org/example/widget/1.1/") {
		t.Fatalf("selected files outside the included folders: %+v", rows)
	}
}

func TestUnitPackageCleanupFolderPathSelection(t *testing.T) {
	folderPathSelection(t, func(*testing.T) app.RouterStore { return inmem.New() })
}

func TestAccPackageCleanupFolderPathSQLSelection(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{23}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			folderPathSelection(t, func(t *testing.T) app.RouterStore { return newStore(t) })
			folderPathRoutes(t, newStore(t))
			defaultAgeContract(t, func(t *testing.T) app.RouterStore { return newStore(t) })
		}, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}
