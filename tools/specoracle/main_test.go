package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const page = "# Create Repository\n\n```json\n" + `{
  "openapi": "3.1.0",
  "info": {"title": "x", "version": "7.x"},
  "servers": [{"url": "https://{jfrog_url}/artifactory/api"}],
  "paths": {"/repositories/{repoKey}": {"put": {
    "operationId": "createRepository",
    "responses": {"200": {"description": "ok"}}
  }}}
}` + "\n```\n"

const spec = `openapi: 3.0.3
info: {title: ours, version: 0.1.0}
servers:
  - url: /artifactory
paths:
  /api/repositories/{key}:
    put:
      operationId: createRepo
      parameters:
        - {name: key, in: path, required: true, schema: {type: string}}
      responses:
        "200": {description: ok}
`

// TestAccFetchReadsKnownPagesFromTheCommittedInventory runs the fetch
// command the parity job runs, against a docs site where the family's own
// index answers 404 as repositories-api's did on 2026-11-12. The pages the
// committed inventory lists for the family find its section of the parent
// index, so the family is still compared. The same run reads the site index,
// and names the family it lists that the catalogue in -api lacks.
func TestAccFetchReadsKnownPagesFromTheCommittedInventory(t *testing.T) {
	r := chi.NewRouter()
	var base string
	r.Get("/artifactory/reference/repositories-api/llms.txt", http.NotFound)
	r.Get("/artifactory/reference/llms.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("## API Reference: JFrog Artifactory Repositories API\n" +
			"- Repositories\n  - [Create Repository](" + base + "/artifactory/reference/createrepository.md): d\n"))
	})
	r.Get(
		"/artifactory/reference/createrepository.md",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(page))
		},
	)
	r.Get("/llms.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(
			"- [Repositories](" + base + "/artifactory/reference/repositories-api/llms.txt)\n" +
				"- [New](" + base + "/security/reference/new-api/llms.txt)\n"))
	})
	server := httptest.NewServer(r)
	defer server.Close()
	base = server.URL

	saved, savedSite, savedFindings := Indexes, siteIndex, findings
	var printed strings.Builder
	t.Cleanup(func() { Indexes, siteIndex, findings = saved, savedSite, savedFindings })
	index := base + "/artifactory/reference/repositories-api/llms.txt"
	Indexes = []string{index}
	siteIndex = base + "/llms.txt"
	findings = &printed

	api := t.TempDir()
	catalogue, err := json.Marshal(specoracle.Sources{
		Sources: []specoracle.Source{{
			Slug: specoracle.FamilySlug(index), Index: index, Project: "artifactory",
			Status: "fetched", Checked: "2026-12-19",
		}},
		Roots: []specoracle.Root{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(api, SourcesFile), catalogue, 0o600); err != nil {
		t.Fatal(err)
	}
	inv := specoracle.Inventory{Operations: []specoracle.OpRecord{{
		Family: specoracle.FamilySlug(index),
		Key:    "PUT /artifactory/api/repositories/{}",
		Source: base + "/artifactory/reference/createrepository.md",
	}}}
	if err := inv.WriteJSON(filepath.Join(api, InventoryFile)); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	if err := run([]string{"fetch", "-cache", cache, "-api", api}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(
		filepath.Join(cache, "artifactory-repositories-api", "createrepository.json"),
	); err != nil {
		t.Fatalf("the family's page should be cached from the parent index: %v", err)
	}
	if want := "uncatalogued family: " + base + "/security/reference/new-api/llms.txt; " +
		"add a row to api/oracle-sources.json, or make its withdrawn row fetched\n"; printed.String() != want {
		t.Errorf("fetch printed %q, want %q", printed.String(), want)
	}
	if err := specoracle.CheckFamilies(cache); err != nil {
		t.Fatal(err)
	}
}

// TestUnitCommandsRefuseACacheMissingAFamily: the baseline and the inventory
// are committed, so neither is rewritten from a cache that lacks a family,
// while the same commands still run on a complete cache.
func TestUnitCommandsRefuseACacheMissingAFamily(t *testing.T) {
	api := t.TempDir()
	if err := os.WriteFile(filepath.Join(api, "x.openapi.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := func(t *testing.T, families ...specoracle.FamilyRecord) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "artifactory-a"), 0o750); err != nil {
			t.Fatal(err)
		}
		block := page[strings.Index(page, "{") : strings.LastIndex(page, "}")+1]
		if err := os.WriteFile(
			filepath.Join(dir, "artifactory-a", "p.json"),
			[]byte(block),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(specoracle.Manifest{
			Families: families,
			Entries: []specoracle.ManifestEntry{
				{
					Index:  "https://d/a/llms.txt",
					Family: "artifactory-a",
					URL:    "https://d/p",
					File:   "artifactory-a/p.json",
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(dir, specoracle.ManifestFile),
			data,
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a := specoracle.FamilyRecord{
		Index:  "https://d/a/llms.txt",
		Family: "artifactory-a",
		Source: "https://d/a/llms.txt",
	}
	b := specoracle.FamilyRecord{
		Index:  "https://d/b/llms.txt",
		Family: "artifactory-b",
		Error:  "status 404",
	}
	incomplete := cache(t, a, b)
	md := filepath.Join(t.TempDir(), "inventory.md")
	for _, args := range [][]string{
		{"baseline", "-cache", incomplete, "-api", api, "-update"},
		{"inventory", "-cache", incomplete, "-api", api, "-out", md},
	} {
		err := run(args)
		if !errors.Is(err, errIncompleteCache) || !errors.Is(err, specoracle.ErrMissingFamily) ||
			!strings.Contains(
				err.Error(),
				"artifactory-b, index https://d/b/llms.txt: status 404",
			) {
			t.Errorf("%s = %v, want a refusal naming artifactory-b", args[0], err)
		}
	}
	for _, f := range []string{BaselineFile, InventoryFile} {
		if _, err := os.Stat(filepath.Join(api, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written from an incomplete cache: %v", f, err)
		}
	}
	if err := run([]string{"report", "-cache", incomplete, "-api", api}); err != nil {
		t.Errorf("report only warns: %v", err)
	}

	complete := cache(t, a)
	if err := run([]string{"baseline", "-cache", complete, "-api", api, "-update"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"inventory", "-cache", complete, "-api", api, "-out", md}); err != nil {
		t.Fatal(err)
	}
}

// TestUnitFetchProblemsNotesVerifiedDefinitions: the three administration
// indexes JFrog retired answer 404 on every fetch, and their verified full
// definitions stand in (#2270). That is a note, not a failure, while a
// parent-index stand-in, a missing family and a failed page still count.
func TestUnitFetchProblemsNotesVerifiedDefinitions(t *testing.T) {
	m := specoracle.Manifest{
		Families: []specoracle.FamilyRecord{
			{Family: "fine", Source: "https://d/fine/llms.txt"},
			{
				Family: "verified", Error: "status 404", Source: "https://r/registry",
				Section: "System API", Discovery: "https://d/getclusterlocks",
			},
			{Family: "parent", Error: "status 404", Source: "https://d/llms.txt", Section: "Repos"},
			{Family: "missing", Error: "status 404"},
		},
		Entries: []specoracle.ManifestEntry{
			{URL: "https://d/ok"},
			{URL: "https://d/broken", Error: "status 500"},
		},
	}
	var out strings.Builder
	if got := fetchProblems(&out, m); got != 3 {
		t.Errorf("failures = %d, want 3 (parent, missing, broken page)", got)
	}
	for _, want := range []string{
		`  note: verified: status 404; its full definition "System API" in https://r/registry stands in`,
		`  parent: status 404; took its pages from "Repos" in https://d/llms.txt`,
		"  missing: status 404",
		"  https://d/broken: status 500",
	} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "fine") {
		t.Errorf("a family without an error was reported:\n%s", out.String())
	}
}

// wantSource is a catalogue row a ticket added, with the values it gave.
type wantSource struct {
	slug, status string
	phases       []string
}

// wantRoot is a path prefix a ticket added, with the phases that own it.
type wantRoot struct {
	prefix string
	phases []string
}

// TestUnitSourceCatalogue holds api/oracle-sources.json, Indexes,
// api/oracle-inventory.json and api/src to one another. Each is edited by
// hand or regenerated on its own, so without this a family could be fetched
// and never catalogued, or catalogued as fetched and absent from the
// inventory, and an operation could sit under a prefix no phase owns.
func TestUnitSourceCatalogue(t *testing.T) {
	root := repopath.Root(t)
	cat, err := specoracle.ReadSources(filepath.Join(root, "api", SourcesFile))
	if err != nil {
		t.Fatalf("read api/%s: %v", SourcesFile, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "api", InventoryFile))
	if err != nil {
		t.Fatal(err)
	}
	var inv specoracle.Inventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatalf("parse api/%s: %v", InventoryFile, err)
	}

	// The counts CAT-01 left; later tickets only add.
	if len(cat.Sources) < 29 || len(cat.Roots) < 16 {
		t.Errorf("catalogue has %d sources and %d roots, want at least 29 and 16",
			len(cat.Sources), len(cat.Roots))
	}

	fetched := cat.Indexes("fetched")
	sort.Strings(fetched)
	indexes := slices.Clone(Indexes)
	sort.Strings(indexes)
	if !slices.Equal(fetched, indexes) {
		t.Errorf("the fetched rows' indexes and Indexes differ:\n catalogue %v\n Indexes   %v",
			fetched, indexes)
	}

	status := map[string]string{}
	for _, s := range cat.Sources {
		status[s.Slug] = s.Status
	}
	families := map[string]bool{}
	keys := map[string]bool{}
	for _, op := range inv.Operations {
		families[op.Family] = true
		keys[op.Key] = true
		if status[op.Family] != "fetched" {
			t.Errorf("inventory family %s (%s) is not a fetched row", op.Family, op.Key)
		}
	}
	for _, s := range cat.Sources {
		checkSourceRow(t, s, status, families)
		// An inventory regenerated from a crawl that has a withdrawn
		// operation back must take it out of its row too.
		for _, key := range s.Operations {
			if keys[key] {
				t.Errorf("source %s: withdrawn operation %s is in the inventory", s.Slug, key)
			}
		}
	}

	bases, err := serviceBases(filepath.Join(root, "api", "src"))
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, op := range inv.Operations {
		if prefix := longestRoot(cat.Roots, op.Path); prefix == "" {
			t.Errorf("%s: no root is a prefix of its path", op.Key)
		} else {
			used[prefix] = true
		}
		if op.Family == "security-runtime-security-restful-api" &&
			!strings.HasPrefix(op.Path, "/runtime/api/v1/") {
			t.Errorf("%s: a Runtime operation outside /runtime/api/v1/", op.Key)
		}
	}
	for _, r := range cat.Roots {
		if !used[r.Prefix] {
			t.Errorf("root %s: no inventory operation is under it", r.Prefix)
		}
		switch {
		case (r.Spec == "") == (len(r.Phases) == 0):
			t.Errorf("root %s: wants exactly one of spec and phases", r.Prefix)
		case r.Spec != "" && bases[r.Spec] != r.Prefix:
			t.Errorf("root %s: spec %q has servers[0].url %q in api/src",
				r.Prefix, r.Spec, bases[r.Spec])
		}
	}

	for _, want := range []wantSource{
		{"security-xray-rest-apis", "fetched", []string{"P26", "P27"}},
		{"security-runtime-security-restful-api", "fetched", []string{"P27"}},
		{"security-jfrog-curation-api", "fetched", []string{"P27"}},
		{"security-zero-touch-remediation-rest-apis", "fetched", []string{"P27"}},
		{"security-jfrog-security-apis", "prose-only", nil},
		{"governance-jfrog-artifactory-evidence-api", "fetched", []string{"P23"}},
		{"governance-release-lifecycle-management-api", "fetched", []string{"P24"}},
		{"governance-jfrog-platform-lifecycle-and-stages-api", "fetched", []string{"P24"}},
		{"governance-apptrust-service-api", "fetched", []string{"P25"}},
		{"governance-jfrog-unified-policy-service-apis", "fetched", []string{"P25"}},
		{"governance-evaluation-service-api", "fetched", []string{"P25"}},
		{"governance-governance-lifecycle-api-reference", "prose-only", nil},
		{"integrations-jfrog-platform-onemodel-api", "fetched", []string{"P26"}},
		{"integrations-jfrog-artifactory-plugins-api", "fetched", []string{"P40"}},
		{"administration-jfrog-platform-ldap-api", "withdrawn", nil},
		{"administration-jfrog-platform-permissions-api", "withdrawn", nil},
		{"administration-jfrog-platform-system-configuration-api", "withdrawn", nil},
		{"administration-jfrog-platform-workers-api", "duplicate", nil},
		{"catalog", "unpublished", []string{"P26"}},
		{"pipelines", "unpublished", []string{"P40"}},
	} {
		i := slices.IndexFunc(cat.Sources, func(s specoracle.Source) bool {
			return s.Slug == want.slug
		})
		if i < 0 {
			t.Errorf("source %s is absent", want.slug)
			continue
		}
		if got := cat.Sources[i]; got.Status != want.status ||
			!slices.Equal(got.Phases, want.phases) {
			t.Errorf("source %s is %s with phases %v, want %s with %v",
				want.slug, got.Status, got.Phases, want.status, want.phases)
		}
	}
	// Mission Control's index repeats pages of the REST APIs family, so it
	// is fetched only if it holds a key that family lacks.
	if st := status["administration-jfrog-platform-mission-control-api"]; st != "fetched" &&
		st != "duplicate" {
		t.Errorf("source administration-jfrog-platform-mission-control-api is %q, "+
			"want fetched or duplicate", st)
	}
	catalogued := map[string]bool{}
	for _, s := range cat.Sources {
		catalogued[s.Index] = true
	}
	for _, index := range listedFamilies {
		if !catalogued[index] {
			t.Errorf("no source row has the listed family index %s", index)
		}
	}
	for _, want := range []wantRoot{
		{"/xray", []string{"P26", "P27"}},
		{"/runtime", []string{"P27"}},
		{"/lifecycle", []string{"P24"}},
		{"/apptrust", []string{"P25"}},
		{"/unifiedpolicy", []string{"P25"}},
		{"/evaluation", []string{"P25"}},
		// P23 serves one of its operations, so it names a spec in place of
		// its phase; its family's source row keeps P26.
		{"/onemodel", nil},
	} {
		i := slices.IndexFunc(cat.Roots, func(r specoracle.Root) bool {
			return r.Prefix == want.prefix
		})
		if i < 0 {
			t.Errorf("root %s is absent", want.prefix)
			continue
		}
		if got := cat.Roots[i]; !slices.Equal(got.Phases, want.phases) {
			t.Errorf("root %s has phases %v, want %v", want.prefix, got.Phases, want.phases)
		}
	}
}

// listedFamilies are the 39 family indexes https://docs.jfrog.com/llms.txt
// listed on 2026-12-19: a dated snapshot that proves the catalogue was
// complete that day. The living check is specoracle.CheckListed, which the
// parity test runs against each fresh crawl.
var listedFamilies = []string{
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-import-export-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-loggers-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-artifactory-security-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-groups-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-ldap-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-mission-control-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-permissions-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-rest-apis/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-system-configuration-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/jfrog-platform-workers-api/llms.txt",
	"https://docs.jfrog.com/administration/reference/storage-and-archive/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/artifacts-storage-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/federated-repositories-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/jfrog-artifactory-repositories-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/jfrog-distribution-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/package-type-specific-apis/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/release-bundles-v1-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/repository-replication-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/retention-release-bundle-v1-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/searches-api/llms.txt",
	"https://docs.jfrog.com/artifactory/reference/trash-cangarbage-collection-api/llms.txt",
	"https://docs.jfrog.com/governance/reference/apptrust-service-api/llms.txt",
	"https://docs.jfrog.com/governance/reference/evaluation-service-api/llms.txt",
	"https://docs.jfrog.com/governance/reference/governance-lifecycle-api-reference/llms.txt",
	"https://docs.jfrog.com/governance/reference/jfrog-artifactory-evidence-api/llms.txt",
	"https://docs.jfrog.com/governance/reference/jfrog-platform-lifecycle-and-stages-api/llms.txt",
	"https://docs.jfrog.com/governance/reference/jfrog-unified-policy-service-apis/llms.txt",
	"https://docs.jfrog.com/governance/reference/release-lifecycle-management-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-build-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-live-logs-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-artifactory-plugins-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-platform-onemodel-api/llms.txt",
	"https://docs.jfrog.com/integrations/reference/jfrog-platform-webhooks-api/llms.txt",
	"https://docs.jfrog.com/projects/reference/jfrog-platform-projects-api/llms.txt",
	"https://docs.jfrog.com/security/reference/jfrog-curation-api/llms.txt",
	"https://docs.jfrog.com/security/reference/jfrog-security-apis/llms.txt",
	"https://docs.jfrog.com/security/reference/runtime-security-restful-api/llms.txt",
	"https://docs.jfrog.com/security/reference/xray-rest-apis/llms.txt",
	"https://docs.jfrog.com/security/reference/zero-touch-remediation-rest-apis/llms.txt",
}

// checkSourceRow applies the rules of a row's status that need the other
// rows or the inventory; ReadSources has checked the row's own form.
func checkSourceRow(
	t *testing.T,
	s specoracle.Source,
	status map[string]string,
	families map[string]bool,
) {
	t.Helper()
	switch s.Status {
	case "fetched":
		if !families[s.Slug] {
			t.Errorf("source %s: fetched, with no operation in the inventory", s.Slug)
		}
	case "prose-only":
		if s.Reason == "" {
			t.Errorf("source %s: prose-only without a reason", s.Slug)
		}
	case "duplicate":
		if status[s.CoveredBy] != "fetched" {
			t.Errorf("source %s: covered_by %q is not a fetched row", s.Slug, s.CoveredBy)
		}
	case "unpublished":
		if s.Index != "" || s.Reference == "" || s.Reason == "" || len(s.Phases) == 0 {
			t.Errorf("source %s: unpublished wants no index, and a reference, "+
				"a reason and phases", s.Slug)
		}
	}
}

// longestRoot returns the longest prefix of roots that path is under: the
// prefix followed by "/" or the end of the path. Prefixes are unique
// (ReadSources), so the longest is exactly one.
func longestRoot(roots []specoracle.Root, path string) string {
	best := ""
	for _, r := range roots {
		if (path == r.Prefix || strings.HasPrefix(path, r.Prefix+"/")) &&
			len(r.Prefix) > len(best) {
			best = r.Prefix
		}
	}
	return best
}

// TestUnitFetchAndReportNameUncataloguedFamilies: a family the docs site
// lists and api/oracle-sources.json lacks is named by checkListed and printed
// by report with the remedy, and is silent once the row exists.
func TestUnitFetchAndReportNameUncataloguedFamilies(t *testing.T) {
	const (
		have = "https://d/artifactory/reference/a/llms.txt"
		lack = "https://d/security/reference/new-api/llms.txt"
	)
	api := t.TempDir()
	if err := os.WriteFile(filepath.Join(api, "x.openapi.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cache, "artifactory-a"), 0o750); err != nil {
		t.Fatal(err)
	}
	block := page[strings.Index(page, "{") : strings.LastIndex(page, "}")+1]
	if err := os.WriteFile(
		filepath.Join(cache, "artifactory-a", "p.json"),
		[]byte(block),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(specoracle.Manifest{
		Families: []specoracle.FamilyRecord{{Index: have, Family: "artifactory-a", Source: have}},
		Entries: []specoracle.ManifestEntry{
			{Index: have, Family: "artifactory-a", URL: "https://d/p", File: "artifactory-a/p.json"},
		},
		Listed: []string{have, lack},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(cache, specoracle.ManifestFile),
		manifest,
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	catalogue := func(t *testing.T, rows ...specoracle.Source) {
		t.Helper()
		data, err := json.Marshal(specoracle.Sources{Sources: rows, Roots: []specoracle.Root{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(api, SourcesFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report := func(t *testing.T) string {
		t.Helper()
		var out strings.Builder
		saved := findings
		findings = &out
		t.Cleanup(func() { findings = saved })
		if err := run([]string{"report", "-cache", cache, "-api", api}); err != nil {
			t.Fatalf("report only prints the finding: %v", err)
		}
		findings = saved
		return out.String()
	}
	rowA := specoracle.Source{
		Slug: "artifactory-a", Index: have, Project: "artifactory",
		Status: "fetched", Checked: "2026-12-19",
	}
	const line = "uncatalogued family: " + lack + "; add a row to api/oracle-sources.json, or make its withdrawn row fetched\n"

	catalogue(t, rowA)
	err = checkListed(cache, api)
	if !errors.Is(err, specoracle.ErrUncataloguedFamily) || !strings.Contains(err.Error(), lack) {
		t.Errorf("checkListed = %v, want ErrUncataloguedFamily naming %s", err, lack)
	}
	if got := report(t); got != line {
		t.Errorf("report printed %q, want %q", got, line)
	}

	catalogue(t, rowA, specoracle.Source{
		Slug: "security-new-api", Index: lack, Project: "security",
		Status: "prose-only", Reason: "lists no definition", Checked: "2026-12-19",
	})
	if err := checkListed(cache, api); err != nil {
		t.Errorf("checkListed with the row added = %v, want nil", err)
	}
	if got := report(t); got != "" {
		t.Errorf("report with the row added printed %q, want nothing", got)
	}

	// A withdrawn row does not answer for an index the site lists again, and
	// report names its operation, back in another family.
	withdrawn := specoracle.Source{
		Slug: "security-new-api", Index: lack, Project: "security",
		Status: "withdrawn", Reason: "gone", Checked: "2026-12-28",
		Operations: []string{"GET /xray/api/v1/gone"},
	}
	catalogue(t, rowA, withdrawn)
	if got := report(t); got != line {
		t.Errorf("report with a withdrawn row printed %q, want %q", got, line)
	}
	theirs, err := specoracle.Load(cache)
	if err != nil || len(theirs.Ops) != 1 {
		t.Fatalf("the cache holds %d operations (%v), want one", len(theirs.Ops), err)
	}
	for key := range theirs.Ops {
		withdrawn.Operations = []string{key}
	}
	catalogue(t, rowA, withdrawn)
	if got := report(t); !strings.HasPrefix(got, line) ||
		!strings.Contains(got, withdrawn.Operations[0]+" of source security-new-api is in family artifactory-a") {
		t.Errorf("report with a withdrawn operation back printed %q", got)
	}

	// Without a catalogue the list cannot be checked, and the command says
	// so instead of passing.
	if err := os.Remove(filepath.Join(api, SourcesFile)); err != nil {
		t.Fatal(err)
	}
	if err := checkListed(cache, api); err == nil || !strings.Contains(err.Error(), SourcesFile) {
		t.Errorf("checkListed without a catalogue = %v, want an error naming it", err)
	}
	if got := report(t); !strings.Contains(got, SourcesFile) {
		t.Errorf("report without a catalogue printed %q, want the read error", got)
	}
}
