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
// index, so the family is still compared.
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
	server := httptest.NewServer(r)
	defer server.Close()
	base = server.URL

	saved := Indexes
	t.Cleanup(func() { Indexes = saved })
	index := base + "/artifactory/reference/repositories-api/llms.txt"
	Indexes = []string{index}

	api := t.TempDir()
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
	for _, op := range inv.Operations {
		families[op.Family] = true
		if status[op.Family] != "fetched" {
			t.Errorf("inventory family %s (%s) is not a fetched row", op.Family, op.Key)
		}
	}
	for _, s := range cat.Sources {
		checkSourceRow(t, s, status, families)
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
	for _, want := range []wantRoot{
		{"/xray", []string{"P26", "P27"}},
		{"/runtime", []string{"P27"}},
		{"/evidence", []string{"P23"}},
		{"/lifecycle", []string{"P24"}},
		{"/apptrust", []string{"P25"}},
		{"/unifiedpolicy", []string{"P25"}},
		{"/evaluation", []string{"P25"}},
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
