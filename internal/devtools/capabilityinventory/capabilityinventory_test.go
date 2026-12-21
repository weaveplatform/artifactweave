package capabilityinventory

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	inventoryDir = "docs/implementation/capability-inventory"
	gapsMarkdown = "docs/implementation/capability-gaps.md"

	featurePath = "test/acceptance/features/scim.feature"
	goTestPath  = "test/server/ping_test.go"
	// recipePath is the one evidence file of the fixture's npm recipe.
	recipePath = "test/acceptance/features/recipe.feature"
	npmRecipe  = "docs/client-recipes/src/npm.json"

	opDelivered = "GET /access/api/v1/system/ping"
	opPartial   = "GET /access/api/v1/scim/v2/Users"
	opStub      = "POST /access/api/v1/scim/v2/Users"
	opRefused   = "PUT /access/api/v1/scim/v2/Users/{id}"
	opAbsent    = "DELETE /access/api/v1/scim/v2/Users/{id}"
	opInert     = "PATCH /access/api/v1/scim/v2/Users/{id}"
	opBinding   = "HEAD /access/api/v1/system/ping"

	gapOpen = "GAP-ACC-0001"
	// refusalSite is a subject of kind refusal.
	refusalSite = "internal/app/router.go#(Server).Handle"
	gapClosed   = "GAP-ACC-0002"
	gapFormat   = "GAP-FMT-0001"

	// npmLimitation is the one limitation sentence of the fixture's npm
	// recipe.
	npmLimitation = "A repeated publish of an existing version is refused."
)

// fixture is a complete, valid inventory. A test changes it and writes it,
// then may edit the written bytes.
type fixture struct {
	gaps    GapFile
	ops     KindFile
	formats KindFile
	// extra holds kind files a case adds, written under their kind's file
	// name; the valid fixture has none.
	extra []KindFile
	// catalog is the package format inventory and recipes the client recipes
	// by type, which the format rules F1 to F5 read from the root.
	catalog formatCatalog
	recipes map[string]clientRecipe
}

// addRow adds a row to the fixture's extra file of the kind, creating the
// file when the fixture has none.
func (f *fixture) addRow(kind string, r Row) {
	for i := range f.extra {
		if f.extra[i].Kind == kind {
			f.extra[i].Rows = append(f.extra[i].Rows, r)
			return
		}
	}
	f.extra = append(f.extra, KindFile{Schema: 1, Kind: kind, Rows: []Row{r}})
}

func validFixture() *fixture {
	return &fixture{
		gaps: GapFile{
			Schema: 1,
			Areas: map[string]string{
				"ACC": "Access: identity, authentication, tokens, SCIM, projects",
				"FMT": "Package formats and repository classes",
			},
			Gaps: []Gap{
				{
					ID:        gapOpen,
					Title:     "SCIM user provisioning",
					Current:   "The SCIM operations answer the generated 501.",
					Contract:  []string{"https://example.test/scim", "docs/research/contract.md#scim"},
					Phase:     "P22",
					DependsOn: []string{"P21"},
					Acceptance: Acceptance{
						Path:   featurePath,
						Anchor: "An identity provider deactivates a user",
						Proves: "A SCIM client deactivates a user and the user's tokens stop working.",
					},
					Status: StatusOpen,
				},
				{
					ID:        gapClosed,
					Title:     "Access ping",
					Current:   "The ping operation answers.",
					Contract:  []string{"docs/research/contract.md"},
					Phase:     "P21",
					DependsOn: []string{},
					Acceptance: Acceptance{
						Path:   goTestPath,
						Anchor: "TestAccPing",
						Proves: "A client pings Access and gets OK.",
					},
					Status:   StatusClosed,
					ClosedBy: 1234,
				},
				{
					ID:        gapFormat,
					Title:     "npm virtual repositories",
					Current:   "A virtual npm repository resolves some requests.",
					Contract:  []string{"https://example.test/npm"},
					Phase:     "P28",
					DependsOn: []string{gapOpen},
					Acceptance: Acceptance{
						Path:   featurePath,
						Anchor: "A client installs through a virtual repository",
						Proves: "An npm client installs a package through a virtual repository.",
					},
					Status: StatusOpen,
				},
			},
		},
		ops: KindFile{
			Schema: 1,
			Kind:   "operation",
			Rows: []Row{
				{Subject: opAbsent, Schema: SchemaAbsent, Runtime: RuntimeAbsent, Gap: gapOpen},
				{Subject: opPartial, Schema: SchemaDivergent, Runtime: RuntimePartial, Gap: gapOpen},
				{
					Subject: opDelivered,
					Schema:  SchemaPresent,
					Runtime: RuntimeDelivered,
					Evidence: []Evidence{
						{Path: goTestPath, Anchor: "TestAccPing"},
						{Path: featurePath, Anchor: "A client pings Access"},
					},
					Note: "The one delivered operation of the fixture.",
				},
				{
					Subject:   opBinding,
					Schema:    SchemaPresent,
					Runtime:   RuntimeBinding,
					CoveredBy: []string{"operation " + opDelivered, "operation GET /access/api/v1/scim/*"},
				},
				{Subject: opInert, Schema: SchemaPresent, Runtime: RuntimeInert, Gap: gapOpen},
				// The stub row has no gap: the listed predicate of the tests
				// accepts it, as a guard's unmapped list would.
				{Subject: opStub, Schema: SchemaPresent, Runtime: RuntimeStub},
				{Subject: opRefused, Schema: SchemaPresent, Runtime: RuntimeRefused, Gap: gapOpen},
			},
		},
		formats: KindFile{
			Schema: 1,
			Kind:   "format-class",
			Rows: []Row{
				{
					Subject: "npm/L",
					Schema:  SchemaPresent,
					Runtime: RuntimeDelivered,
					Evidence: []Evidence{
						{Path: featurePath, Anchor: "A client installs <package>"},
						{Path: recipePath, Anchor: "A client publishes a package"},
					},
					Attrs: map[string]string{"client": "npm", "recipe": "publish,install"},
				},
				{
					Subject: "npm/V",
					Schema:  SchemaPresent,
					Runtime: RuntimePartial,
					Gap:     gapFormat,
					Attrs:   map[string]string{"client": "npm", "recipe": "install"},
				},
				// npm/F is not registered: its row records a class the
				// contract documents and the repository API rejects.
				{Subject: "npm/F", Schema: SchemaAbsent, Runtime: RuntimeAbsent, Gap: gapFormat},
			},
		},
		catalog: formatCatalog{Rows: []formatRow{{
			Type:     "npm",
			Classes:  "LV",
			Client:   "npm",
			Status:   "native",
			Evidence: featurePath,
			VirtualEvidence: []virtualProof{
				{Kind: "client", Path: featurePath, Anchor: "A client installs <package>"},
				{Kind: "server", Path: goTestPath, Anchor: "TestAccPing"},
			},
		}}},
		recipes: map[string]clientRecipe{"npm": {
			Publish:     recipeOperation{Classes: "L"},
			Install:     recipeOperation{Classes: "LV"},
			Limitations: []string{npmLimitation},
			Evidence:    []recipeEvidence{{Path: recipePath}},
		}},
	}
}

// researchAttrs returns the attributes of a valid research row with the
// hand-off answer, overlaid with extra.
func researchAttrs(extra map[string]string) map[string]string {
	attrs := map[string]string{
		"origin":                 OriginResearch,
		"source_class":           "D",
		"handoff":                "0034",
		"applicability_evidence": "D",
	}
	for k, v := range extra {
		attrs[k] = v
	}
	return attrs
}

func (f *fixture) row(file *KindFile, subject string) *Row {
	for i := range file.Rows {
		if file.Rows[i].Subject == subject {
			return &file.Rows[i]
		}
	}
	panic("fixture has no row " + subject)
}

// isSubject returns a predicate for slices.DeleteFunc that matches the row
// with the given subject.
func isSubject(subject string) func(Row) bool {
	return func(r Row) bool { return r.Subject == subject }
}

func (f *fixture) gap(id string) *Gap {
	for i := range f.gaps.Gaps {
		if f.gaps.Gaps[i].ID == id {
			return &f.gaps.Gaps[i]
		}
	}
	panic("fixture has no gap " + id)
}

// listedStub is the predicate of the tests: it accepts the fixture's one
// unmapped row and nothing else.
func listedStub(kind, subject string) bool {
	return kind == "operation" && subject == opStub
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// encode writes the canonical form by the tests' own means, not Canonical's,
// so the two are checked against each other. A scenario outline's title
// holds < and >, which the canonical form keeps as they are.
func encode(t *testing.T, v any) string {
	t.Helper()
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// write builds a repository in a new directory: the inventory of f, the plan
// with the phases it names, the files its evidence and contracts name, and
// the three files the file table accepts without owning. It returns the
// repository root and the inventory directory.
func (f *fixture) write(t *testing.T) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	writeFile(t, root, "docs/implementation/plan.md",
		"# Plan\n\n## P21: Enterprise authentication\n\nText.\n\n## P22: SCIM\n\n## P28: Existing ecosystem gaps\n")
	writeFile(t, root, "docs/research/contract.md", "# Contract\n")
	writeFile(t, root, featurePath, "Feature: Fixture\n\n"+
		"  Scenario: A client pings Access\n    Given a server\n\n"+
		"  Scenario Outline: A client installs <package>\n    Given a server\n")
	writeFile(t, root, recipePath, "Feature: Recipe\n\n  Scenario: A client publishes a package\n    Given a server\n")
	writeFile(t, root, goTestPath, "package server\n\n"+
		"import \"testing\"\n\n"+
		"type suite struct{}\n\n"+
		"func TestAccPing(t *testing.T) {}\n\n"+
		"func TestUnitPing(t *testing.T) {}\n\n"+
		"func helper() {}\n\n"+
		"func (suite) TestAccMethod(t *testing.T) {}\n")

	sort.SliceStable(f.gaps.Gaps, func(i, j int) bool { return f.gaps.Gaps[i].ID < f.gaps.Gaps[j].ID })
	for _, file := range []*KindFile{&f.ops, &f.formats} {
		sort.SliceStable(file.Rows, func(i, j int) bool { return file.Rows[i].Subject < file.Rows[j].Subject })
	}
	writeFile(t, root, inventoryDir+"/gaps.json", encode(t, f.gaps))
	writeFile(t, root, inventoryDir+"/operations.json", encode(t, f.ops))
	writeFile(t, root, inventoryDir+"/formats.json", encode(t, f.formats))
	for _, file := range f.extra {
		i := slices.IndexFunc(Kinds, func(k Kind) bool { return k.Name == file.Kind })
		if i < 0 {
			t.Fatalf("fixture adds a file of unknown kind %s", file.Kind)
		}
		sort.SliceStable(file.Rows, func(a, b int) bool { return file.Rows[a].Subject < file.Rows[b].Subject })
		writeFile(t, root, inventoryDir+"/"+Kinds[i].File, encode(t, file))
	}
	writeFile(t, root, FormatInventoryPath, encode(t, f.catalog))
	for typ, rec := range f.recipes {
		writeFile(t, root, recipeDir+"/"+typ+".json", encode(t, rec))
	}
	writeFile(t, root, inventoryDir+"/README.md", "# Capability inventory\n")
	writeFile(t, root, inventoryDir+"/unmapped-gaps.json", "{\"keys\": [\"operation "+opStub+"\"]}\n")
	writeFile(t, root, inventoryDir+"/changes.json", "{\"changes\": []}\n")
	writeFile(t, root, inventoryDir+"/sources/example.json", "[\"a\", \"b\"]\n")
	writeFile(t, root, scenarioTF, "resource \"artifactory_local_npm_repository\" \"npm\" {\n  key = \"npm-local\"\n}\n\n"+
		"data \"artifactory_repositories\" \"all\" {}\n")
	writeFile(t, root, checkerPath, "print(\"fixture\")\n")
	return root, filepath.Join(root, filepath.FromSlash(inventoryDir))
}

// edit replaces old with replacement in a written file; old must occur.
func edit(t *testing.T, root, rel, old, replacement string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%s does not contain %q", rel, old)
	}
	if err := os.WriteFile(path, bytes.Replace(data, []byte(old), []byte(replacement), 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

// problems is what the tests that build an inventory on disk share: Load,
// then Validate on what Load returned, and both lists of problems together.
func problems(t *testing.T, dir, root string, listed func(kind, subject string) bool) []string {
	t.Helper()
	inv, found := Load(dir)
	found = append(found, Validate(inv, root, listed)...)
	text := make([]string, len(found))
	for i, p := range found {
		text[i] = p.String()
	}
	return text
}

func containing(problems []string, fragment string) bool {
	return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, fragment) })
}

func TestUnitValidateAcceptsACompleteInventory(t *testing.T) {
	root, dir := validFixture().write(t)
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Fatalf("a complete inventory has problems:\n%s", strings.Join(got, "\n"))
	}
	inv, _ := Load(dir)
	if got := len(inv.Gaps.Gaps); got != 3 {
		t.Errorf("Load returned %d gaps, want 3", got)
	}
	if got := len(inv.Files["operation"].Rows); got != len(RuntimeValues) {
		t.Errorf("Load returned %d operation rows, want one for each of the %d runtime values", got, len(RuntimeValues))
	}
	if got := len(inv.Files["format-class"].Rows); got != 3 {
		t.Errorf("Load returned %d format-class rows, want 3", got)
	}
	if _, present := inv.Files["refusal"]; present {
		t.Error("Load returned a file for a kind that has none")
	}
}

func TestUnitValidateRejects(t *testing.T) {
	gapsJSON := inventoryDir + "/gaps.json"
	opsJSON := inventoryDir + "/operations.json"
	cases := []struct {
		name string
		// mutate changes the fixture before it is written; after edits the
		// written files.
		mutate func(f *fixture)
		after  func(t *testing.T, root string)
		// load says that Load reports the problem: only it sees the directory
		// and the bytes. Validate reports every other one.
		load bool
		want string
	}{
		{
			name:  "unknown file in the directory",
			after: func(t *testing.T, root string) { writeFile(t, root, inventoryDir+"/extra.json", "{}\n") },
			load:  true,
			want:  "extra.json: unknown file",
		},
		{
			name: "unknown JSON key",
			after: func(t *testing.T, root string) {
				edit(t, root, opsJSON, `"kind": "operation",`, `"kind": "operation", "owner": "nobody",`)
			},
			load: true,
			want: `unknown field "owner"`,
		},
		{
			name:   "schema other than 1",
			mutate: func(f *fixture) { f.ops.Schema = 2 },
			want:   "operations.json: schema must be 1",
		},
		{
			name:   "kind not matching the file",
			mutate: func(f *fixture) { f.ops.Kind = "format-class" },
			want:   `kind "format-class" does not match the file`,
		},
		{
			name:   "duplicate subject",
			mutate: func(f *fixture) { f.ops.Rows = append(f.ops.Rows, *f.row(&f.ops, opInert)) },
			want:   "duplicate subject",
		},
		{
			name:   "subject not matching the kind's pattern",
			mutate: func(f *fixture) { f.row(&f.formats, "npm/L").Subject = "npm/X" },
			want:   "npm/X: subject does not match the form of kind format-class",
		},
		{
			name:   "unknown schema value",
			mutate: func(f *fixture) { f.row(&f.ops, opInert).Schema = "declared" },
			want:   `unknown schema value "declared"`,
		},
		{
			name:   "unknown runtime value",
			mutate: func(f *fixture) { f.row(&f.ops, opInert).Runtime = "done" },
			want:   `unknown runtime value "done"`,
		},
		{
			name:   "delivered with a gap",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Gap = gapOpen },
			want:   "delivered row cites a gap",
		},
		{
			name:   "delivered without evidence",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Evidence = nil },
			want:   "delivered row has no evidence",
		},
		{
			name: "evidence path missing",
			mutate: func(f *fixture) {
				f.row(&f.ops, opDelivered).Evidence[0].Path = "test/server/missing_test.go"
			},
			want: `evidence path "test/server/missing_test.go" does not exist`,
		},
		{
			name:   "feature anchor missing",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Evidence[1].Anchor = "A client pings" },
			want:   `no scenario titled "A client pings"`,
		},
		{
			name:   "_test.go anchor missing",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Evidence[0].Anchor = "TestAccMethod" },
			want:   "no top-level function TestAccMethod",
		},
		{
			name:   "_test.go anchor not starting TestAcc",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Evidence[0].Anchor = "helper" },
			want:   `anchor "helper" must start TestAcc`,
		},
		{
			name:   "TestUnit anchor on a kind whose unit_evidence flag is off",
			mutate: func(f *fixture) { f.row(&f.ops, opDelivered).Evidence[0].Anchor = "TestUnitPing" },
			want:   "unit_evidence flag is off",
		},
		{
			name: "stub without a gap that the predicate does not accept",
			mutate: func(f *fixture) {
				f.ops.Rows = append(f.ops.Rows, Row{
					Subject: "POST /access/api/v1/tokens", Schema: SchemaPresent, Runtime: RuntimeStub,
				})
			},
			want: "POST /access/api/v1/tokens: runtime stub requires a gap",
		},
		{
			name:   "row citing an unknown gap",
			mutate: func(f *fixture) { f.row(&f.ops, opInert).Gap = "GAP-ACC-0009" },
			want:   `row cites unknown gap "GAP-ACC-0009"`,
		},
		{
			name:   "row citing a closed gap",
			mutate: func(f *fixture) { f.row(&f.ops, opInert).Gap = gapClosed },
			want:   "row cites closed gap " + gapClosed,
		},
		{
			name: "binding on a kind that does not allow it",
			mutate: func(f *fixture) {
				r := f.row(&f.formats, "npm/V")
				r.Runtime, r.Gap, r.CoveredBy = RuntimeBinding, "", []string{"format-class npm/L"}
				f.row(&f.ops, opInert).Gap = gapFormat
			},
			want: "kind format-class does not allow runtime binding",
		},
		{
			name:   "binding without covered_by",
			mutate: func(f *fixture) { f.row(&f.ops, opBinding).CoveredBy = nil },
			want:   "binding row has no covered_by",
		},
		{
			name:   "binding with a gap",
			mutate: func(f *fixture) { f.row(&f.ops, opBinding).Gap = gapOpen },
			want:   "binding row cites a gap",
		},
		{
			name: "binding with evidence",
			mutate: func(f *fixture) {
				f.row(&f.ops, opBinding).Evidence = []Evidence{{Path: goTestPath, Anchor: "TestAccPing"}}
			},
			want: "binding row carries evidence",
		},
		{
			name: "covered_by naming a missing row",
			mutate: func(f *fixture) {
				f.row(&f.ops, opBinding).CoveredBy = []string{"operation GET /access/api/v1/absent"}
			},
			want: `covered_by "operation GET /access/api/v1/absent" names a row that does not exist`,
		},
		{
			name: "covered_by prefix matching nothing",
			mutate: func(f *fixture) {
				f.row(&f.ops, opBinding).CoveredBy = []string{"operation GET /access/api/v2/*"}
			},
			want: `covered_by prefix "operation GET /access/api/v2/*" matches no row`,
		},
		{
			name: "attribute name not allowed for the kind",
			mutate: func(f *fixture) {
				f.row(&f.ops, opInert).Attrs = map[string]string{"colour": "blue"}
			},
			want: `attribute "colour" is not allowed for kind operation`,
		},
		{
			name: "a worker-action subject that is not upper case with underscores",
			mutate: func(f *fixture) {
				f.addRow("worker-action", Row{
					Subject: "before_download", Schema: SchemaNotApplicable, Runtime: RuntimeAbsent, Gap: gapOpen,
				})
			},
			want: "before_download: subject does not match the form of kind worker-action",
		},
		{
			name: "a webhook-event subject with an empty segment",
			mutate: func(f *fixture) {
				f.addRow("webhook-event", Row{
					Subject: "artifact/", Schema: SchemaNotApplicable, Runtime: RuntimeAbsent, Gap: gapOpen,
				})
			},
			want: "artifact/: subject does not match the form of kind webhook-event",
		},
		{
			name: "attrs.phase on a delivered worker-action row",
			mutate: func(f *fixture) {
				f.addRow("worker-action", Row{
					Subject: "BEFORE_DOWNLOAD", Schema: SchemaNotApplicable, Runtime: RuntimeDelivered,
					Evidence: []Evidence{{Path: goTestPath, Anchor: "TestAccPing"}},
					Attrs:    map[string]string{"phase": "P27"},
				})
			},
			want: `BEFORE_DOWNLOAD: attribute "phase" is not allowed on a row with runtime delivered`,
		},
		{
			name: "attrs.topic on an absent webhook-event row",
			mutate: func(f *fixture) {
				f.addRow("webhook-event", Row{
					Subject: "artifact_lifecycle/archive", Schema: SchemaNotApplicable, Runtime: RuntimeAbsent,
					Gap: gapOpen, Attrs: map[string]string{"topic": "artifact.archived"},
				})
			},
			want: `artifact_lifecycle/archive: attribute "topic" is not allowed on a row with runtime absent`,
		},
		{
			name:   "an areas key not matching [A-Z]{2,8}",
			mutate: func(f *fixture) { f.gaps.Areas["acc"] = "Lower case" },
			want:   "acc: area key must match [A-Z]{2,8}",
		},
		{
			name: "gap ID with an unknown area",
			mutate: func(f *fixture) {
				f.gap(gapFormat).ID = "GAP-ZZZ-0001"
				f.row(&f.formats, "npm/V").Gap = "GAP-ZZZ-0001"
			},
			want: `gap ID names unknown area "ZZZ"`,
		},
		{
			name: "gap ID not four digits",
			mutate: func(f *fixture) {
				f.gap(gapFormat).ID = "GAP-FMT-001"
				f.row(&f.formats, "npm/V").Gap = "GAP-FMT-001"
			},
			want: `gap ID number "001" must be four digits`,
		},
		{
			name:   "a hole in an area's numbering",
			mutate: func(f *fixture) { f.gap(gapClosed).ID = "GAP-ACC-0003" },
			want:   "numbering of area ACC has a hole: GAP-ACC-0002 is missing",
		},
		{
			name:   "duplicate gap ID",
			mutate: func(f *fixture) { f.gaps.Gaps = append(f.gaps.Gaps, *f.gap(gapOpen)) },
			want:   gapOpen + ": duplicate gap ID",
		},
		{
			name:   "empty title",
			mutate: func(f *fixture) { f.gap(gapOpen).Title = "" },
			want:   "title is empty",
		},
		{
			name:   "empty current",
			mutate: func(f *fixture) { f.gap(gapOpen).Current = " " },
			want:   "current is empty",
		},
		{
			name:   "empty contract",
			mutate: func(f *fixture) { f.gap(gapOpen).Contract = []string{} },
			want:   "contract is empty",
		},
		{
			name:   "empty phase",
			mutate: func(f *fixture) { f.gap(gapOpen).Phase = "" },
			want:   "phase is empty",
		},
		{
			name: "a contract entry that is neither an https:// URL nor a repository path",
			mutate: func(f *fixture) {
				f.gap(gapOpen).Contract = []string{"http://example.test/scim"}
			},
			want: `contract "http://example.test/scim" is neither an https:// URL nor a repository path`,
		},
		{
			name: "contract path that does not exist",
			mutate: func(f *fixture) {
				f.gap(gapOpen).Contract = []string{"docs/research/absent.md#scim"}
			},
			want: `contract path "docs/research/absent.md" does not exist`,
		},
		{
			name:   "phase with no plan heading",
			mutate: func(f *fixture) { f.gap(gapOpen).Phase = "P9c" },
			want:   `owning phase "P9c" has no heading "## P9c: " in docs/implementation/plan.md`,
		},
		{
			name: "depends_on absent",
			after: func(t *testing.T, root string) {
				edit(t, root, gapsJSON, "      \"depends_on\": [],\n", "")
			},
			load: true,
			want: gapClosed + ": depends_on is absent",
		},
		{
			name:   "depends_on naming an unknown gap",
			mutate: func(f *fixture) { f.gap(gapOpen).DependsOn = []string{"GAP-ACC-0007"} },
			want:   `depends_on names unknown gap "GAP-ACC-0007"`,
		},
		{
			name:   "depends_on naming a phase with no plan heading",
			mutate: func(f *fixture) { f.gap(gapOpen).DependsOn = []string{"P98"} },
			want:   `depends_on names phase "P98", which has no heading`,
		},
		{
			name:   "a gap that depends on itself",
			mutate: func(f *fixture) { f.gap(gapOpen).DependsOn = []string{gapOpen} },
			want:   gapOpen + ": gap depends on itself",
		},
		{
			name:   "a dependency cycle through a second gap",
			mutate: func(f *fixture) { f.gap(gapOpen).DependsOn = []string{gapFormat} },
			want:   "dependency cycle: " + gapOpen + " -> " + gapFormat + " -> " + gapOpen,
		},
		{
			name:   "acceptance.path outside the allowed roots",
			mutate: func(f *fixture) { f.gap(gapOpen).Acceptance.Path = "docs/scim.feature" },
			want:   `acceptance path "docs/scim.feature" must lie under test/, internal/, pkg/ or api/`,
		},
		{
			name:   "acceptance.path ending neither .feature nor _test.go",
			mutate: func(f *fixture) { f.gap(gapOpen).Acceptance.Path = "test/acceptance/scim.txt" },
			want:   `acceptance path "test/acceptance/scim.txt" must end .feature or _test.go`,
		},
		{
			name:   "unknown status value",
			mutate: func(f *fixture) { f.gap(gapClosed).Status = "done" },
			want:   `unknown status "done"`,
		},
		{
			name:   "closed gap without closed_by",
			mutate: func(f *fixture) { f.gap(gapClosed).ClosedBy = 0 },
			want:   "closed gap needs closed_by",
		},
		{
			name:   "open gap with closed_by",
			mutate: func(f *fixture) { f.gap(gapOpen).ClosedBy = 77 },
			want:   "open gap carries closed_by",
		},
		{
			name:   "closed gap whose acceptance anchor does not resolve",
			mutate: func(f *fixture) { f.gap(gapClosed).Acceptance.Anchor = "TestAccGone" },
			want:   "closed gap's acceptance test does not resolve",
		},
		{
			name: "open gap cited by no row",
			mutate: func(f *fixture) {
				f.row(&f.formats, "npm/V").Gap = gapOpen
				f.row(&f.formats, "npm/F").Gap = gapOpen
			},
			want: gapFormat + ": open gap is cited by no row",
		},
		{
			name:   "F1: a registered pair with no row",
			mutate: func(f *fixture) { f.formats.Rows = slices.DeleteFunc(f.formats.Rows, isSubject("npm/L")) },
			want: "formats.json: npm/L: F1: " + FormatInventoryPath +
				" registers this pair and formats.json has no row for it",
		},
		{
			name:   "F1: a registered pair whose schema is not present",
			mutate: func(f *fixture) { f.row(&f.formats, "npm/V").Schema = SchemaNotApplicable },
			want:   `npm/V: F1: registered pair has schema "not-applicable"; a registered pair's schema is present`,
		},
		{
			name: "F2: an unregistered pair with schema present",
			mutate: func(f *fixture) {
				f.formats.Rows = append(f.formats.Rows, Row{
					Subject: "cargo/V", Schema: SchemaPresent, Runtime: RuntimeAbsent, Gap: gapFormat,
				})
			},
			want: "cargo/V: F2: " + FormatInventoryPath +
				" does not register this pair, so its row has schema absent, runtime absent and a gap",
		},
		{
			name: "F2: an unregistered pair that is partial",
			mutate: func(f *fixture) {
				f.row(&f.formats, "npm/F").Runtime = RuntimePartial
			},
			want: "npm/F: F2: ",
		},
		{
			name:   "F2: an unregistered pair with no gap",
			mutate: func(f *fixture) { f.row(&f.formats, "npm/F").Gap = "" },
			want:   "npm/F: F2: ",
		},
		{
			name: "F3: a delivered virtual pair proved only by a server anchor",
			mutate: func(f *fixture) {
				r := f.row(&f.formats, "npm/V")
				r.Runtime, r.Gap = RuntimeDelivered, ""
				r.Evidence = []Evidence{{Path: goTestPath, Anchor: "TestAccPing"}}
			},
			want: "npm/V: F3: delivered virtual pair has no evidence entry equal to a virtual_evidence entry of kind client of type npm",
		},
		{
			name: "F4: a delivered pair of a planned type",
			mutate: func(f *fixture) {
				f.catalog.Rows = append(f.catalog.Rows, formatRow{Type: "releasebundles", Classes: "L", Status: "planned"})
				f.formats.Rows = append(f.formats.Rows, Row{
					Subject:  "releasebundles/L",
					Schema:   SchemaPresent,
					Runtime:  RuntimeDelivered,
					Evidence: []Evidence{{Path: featurePath, Anchor: "A client pings Access"}},
				})
			},
			want: "releasebundles/L: F4: type releasebundles has format-inventory status planned, so its pair is partial and cites a gap",
		},
		{
			name: "F4: a partial pair of a gap type with no gap",
			mutate: func(f *fixture) {
				f.catalog.Rows = append(f.catalog.Rows, formatRow{Type: "skills", Classes: "L", Status: "gap"})
				f.formats.Rows = append(f.formats.Rows, Row{Subject: "skills/L", Schema: SchemaPresent, Runtime: RuntimePartial})
			},
			want: "skills/L: F4: type skills has format-inventory status gap",
		},
		{
			name: "F5: delivered evidence in a file no format source lists",
			mutate: func(f *fixture) {
				r := f.row(&f.formats, "npm/L")
				r.Evidence = append(r.Evidence, Evidence{Path: "test/acceptance/features/other.feature", Anchor: "Elsewhere"})
			},
			after: func(t *testing.T, root string) {
				writeFile(t, root, "test/acceptance/features/other.feature", "Feature: Other\n\n  Scenario: Elsewhere\n")
			},
			want: `npm/L: F5: evidence path "test/acceptance/features/other.feature" is not the type's evidence file, ` +
				"a virtual_evidence path of the type or an evidence path of docs/client-recipes/src/npm.json",
		},
		{
			name:   "C1: a client workflow subject in neither form",
			mutate: func(f *fixture) { f.addRow(clientKind, clientCell("npm/publish")) },
			want:   "client-workflows.json: npm/publish: subject does not match the form of kind client-workflow",
		},
		{
			name: "C2: a recipe attribute that names no recipe source",
			mutate: func(f *fixture) {
				r := clientCell("npm/L/publish")
				r.Attrs["recipe"] = recipeDir + "/missing.json"
				f.addRow(clientKind, r)
			},
			want: `npm/L/publish: C2: attribute recipe "docs/client-recipes/src/missing.json" is not an existing file under ` +
				recipeDir + "/",
		},
		{
			name: "C3: delivered client evidence in a file no format source lists",
			mutate: func(f *fixture) {
				r := clientCell("npm/L/publish")
				r.Evidence = []Evidence{{Path: "test/acceptance/features/other.feature", Anchor: "Elsewhere"}}
				f.addRow(clientKind, r)
			},
			after: func(t *testing.T, root string) {
				writeFile(t, root, "test/acceptance/features/other.feature", "Feature: Other\n\n  Scenario: Elsewhere\n")
			},
			want: `npm/L/publish: C3: evidence path "test/acceptance/features/other.feature" is not the type's evidence file, ` +
				"a virtual_evidence path of the type or an evidence path of docs/client-recipes/src/npm.json",
		},
		{
			name: "C4: a row of a type with a recipe source and no recipe attribute",
			mutate: func(f *fixture) {
				r := clientCell("npm/L/publish")
				delete(r.Attrs, "recipe")
				f.addRow(clientKind, r)
			},
			want: "npm/L/publish: C4: type npm has the recipe source " + npmRecipe + ", which attribute recipe names",
		},
		{
			name: "C5: a cell row with no client attribute",
			mutate: func(f *fixture) {
				r := clientCell("npm/L/publish")
				delete(r.Attrs, "client")
				f.addRow(clientKind, r)
			},
			want: `npm/L/publish: C5: a cell row names the format inventory's client "npm" in attribute client`,
		},
		{
			name: "C6: a limitation reference that matches no sentence",
			mutate: func(f *fixture) {
				r := clientCell("npm/L/publish")
				r.Attrs["limitation"] = "npm#000000000000"
				f.addRow(clientKind, r)
			},
			want: `npm/L/publish: C6: attribute limitation "npm#000000000000" matches no limitation sentence of ` + npmRecipe,
		},
		{
			name: "C7: a reviewed limitation with no reason",
			mutate: func(f *fixture) {
				f.addRow(clientKind, clientCell("npm/L/publish"))
				f.extra[0].ReviewedLimitations = []ReviewedLimitation{{Ref: LimitationRef("npm", npmLimitation)}}
			},
			want: "client-workflows.json: " + LimitationRef("npm", npmLimitation) + ": C7: reviewed limitation has no reason",
		},
		{
			name:   "a provider row in none of the three forms",
			mutate: func(f *fixture) { f.addRow(providerKind, providerRow("jfrog/artifactory/resources/artifactory_x")) },
			want: "provider-resources.json: jfrog/artifactory/resources/artifactory_x: subject does not match the form of kind " +
				"provider-resource: jfrog/<provider>/<resource or data>/<name>, or jfrog/<provider>",
		},
		{
			name: "a .tf evidence entry whose file does not declare the block",
			mutate: func(f *fixture) {
				r := providerRow(npmResource)
				r.Evidence[0].Anchor = `resource "artifactory_local_pypi_repository"`
				f.addRow(providerKind, r)
			},
			want: `evidence ` + scenarioTF + `: declares no block resource "artifactory_local_pypi_repository"`,
		},
		{
			name: "a delivered provider row proved by a feature file",
			mutate: func(f *fixture) {
				r := providerRow(npmResource)
				r.Evidence = []Evidence{{Path: featurePath, Anchor: "A client pings Access"}}
				f.addRow(providerKind, r)
			},
			want: npmResource + ": a delivered row's evidence is a .tf file under deploy/artifactweave/terraform/",
		},
		{
			name: "deprecated other than true",
			mutate: func(f *fixture) {
				r := providerRow(npmResource)
				r.Attrs["deprecated"] = "yes"
				f.addRow(providerKind, r)
			},
			want: npmResource + `: attribute "deprecated" is "yes"; it is true`,
		},
		{
			name: "a checker that is not a test/terraform checker",
			mutate: func(f *fixture) {
				r := providerRow(npmResource)
				r.Attrs["checker"] = "test/terraform/run.sh"
				f.addRow(providerKind, r)
			},
			want: npmResource + `: attribute checker "test/terraform/run.sh" is not an existing test/terraform/check-*.py`,
		},
		{
			name: "a resource attribute on a resource row",
			mutate: func(f *fixture) {
				r := providerRow(npmResource)
				r.Attrs["resource"] = npmResource
				f.addRow(providerKind, r)
			},
			want: npmResource + ": attribute resource is for a data source row only",
		},
		{
			name: "a provider-level row that is delivered",
			mutate: func(f *fixture) {
				r := providerRow("jfrog/xray")
				r.Schema = SchemaAbsent
				delete(r.Attrs, "checker")
				f.addRow(providerKind, r)
			},
			want: "provider-resources.json: jfrog/xray: a provider-level row is never delivered",
		},
		{
			name: "a jf subject with an empty segment",
			mutate: func(f *fixture) {
				f.addRow(clientKind, Row{
					Subject: "jf//upload", Schema: SchemaNotApplicable, Runtime: RuntimePartial, Gap: gapOpen,
					Attrs: map[string]string{"jf_version": "2.131.0"},
				})
			},
			want: "client-workflows.json: jf//upload: subject does not match the form of kind client-workflow",
		},
		{
			name: "a jf row without jf_version",
			mutate: func(f *fixture) {
				f.addRow(clientKind, Row{Subject: "jf/rt/upload", Schema: SchemaNotApplicable, Runtime: RuntimePartial, Gap: gapOpen})
			},
			want: "client-workflows.json: jf/rt/upload: a jf row has no attribute jf_version",
		},
		{
			name: "a local_only entry with no reason",
			mutate: func(f *fixture) {
				f.addRow(clientKind, clientCell("npm/L/publish"))
				f.extra[0].LocalOnly = []LocalOnly{{Path: "config add"}}
			},
			want: "client-workflows.json: jf/config/add: local_only entry has no reason",
		},
		{
			name:  "the format inventory does not decode",
			after: func(t *testing.T, root string) { writeFile(t, root, FormatInventoryPath, "{") },
			want: "formats.json: the format rules cannot read their sources: " + FormatInventoryPath +
				" does not decode",
		},
		{
			name:  "a client recipe does not decode",
			after: func(t *testing.T, root string) { writeFile(t, root, npmRecipe, "[]") },
			want:  "formats.json: the format rules cannot read their sources: " + npmRecipe + " does not decode",
		},
		{
			name:   "operation origin other than oracle and research",
			mutate: func(f *fixture) { f.row(&f.ops, opAbsent).Attrs = map[string]string{"origin": "catalogue"} },
			want:   opAbsent + `: attribute "origin" is "catalogue"; it is oracle or research`,
		},
		{
			name: "research origin on a row a spec declares",
			mutate: func(f *fixture) {
				f.row(&f.ops, opPartial).Attrs = map[string]string{"origin": OriginResearch, "spec": "access.openapi.yaml"}
			},
			want: opPartial + `: attribute "origin" is "research" on a row with attribute "spec"; a research row is held by no spec`,
		},
		{
			name: "applicability outside the three values",
			mutate: func(f *fixture) {
				f.row(&f.ops, opAbsent).Attrs = researchAttrs(map[string]string{"applicability": "maybe"})
			},
			want: opAbsent + `: attribute "applicability" is "maybe"; it is served or superseded or not-established`,
		},
		{
			name: "superseded without a replacement",
			mutate: func(f *fixture) {
				f.row(&f.ops, opAbsent).Attrs = researchAttrs(map[string]string{"applicability": ApplicabilitySuperseded})
			},
			want: opAbsent + `: applicability superseded names no attribute "replacement"`,
		},
		{
			name: "not-established without a question",
			mutate: func(f *fixture) {
				f.row(&f.ops, opAbsent).Attrs = researchAttrs(map[string]string{"applicability": ApplicabilityNotEstablished})
			},
			want: opAbsent + `: applicability not-established names no attribute "question"`,
		},
		{
			name: "applicability without its evidence class",
			mutate: func(f *fixture) {
				attrs := researchAttrs(map[string]string{"applicability": ApplicabilityServed})
				delete(attrs, "applicability_evidence")
				f.row(&f.ops, opAbsent).Attrs = attrs
			},
			want: opAbsent + `: attribute "applicability" has no attribute "applicability_evidence"`,
		},
		{
			name: "parity exception whose operation is not a row",
			mutate: func(f *fixture) {
				f.addRow("parity-exception", parityRow(RuntimePartial, map[string]string{"operation": "GET /nothing"}))
			},
			want: parityFinding + `: attribute "operation" names "GET /nothing", which is not the subject of an operation row`,
		},
		{
			name: "parity exception whose deviation is not in the register",
			mutate: func(f *fixture) {
				f.addRow("parity-exception", parityRow(RuntimeDelivered, map[string]string{"operation": opDelivered, "deviation": "DV-9"}))
			},
			after: func(t *testing.T, root string) { writeFile(t, root, RegisterPath, parityRegister) },
			want:  parityFinding + `: attribute "deviation" names DV-9, which is not a row of ` + RegisterPath,
		},
		{
			name: "delivered parity exception without a deviation",
			mutate: func(f *fixture) {
				f.addRow("parity-exception", parityRow(RuntimeDelivered, map[string]string{"operation": opDelivered}))
			},
			want: parityFinding + ": a delivered parity exception names the deviation that records the difference",
		},
		{
			name: "parity exception with a deviation beside a gap",
			mutate: func(f *fixture) {
				f.addRow("parity-exception", parityRow(RuntimePartial, map[string]string{"operation": opDelivered, "deviation": "DV-1"}))
			},
			after: func(t *testing.T, root string) { writeFile(t, root, RegisterPath, parityRegister) },
			want:  parityFinding + `: attribute "deviation" is for a delivered row; a row with runtime partial cites a gap`,
		},
		{
			name: "refusal status that is not three digits",
			mutate: func(f *fixture) {
				f.addRow("refusal", Row{
					Subject: refusalSite, Schema: SchemaNotApplicable, Runtime: RuntimeRefused, Gap: gapOpen,
					Attrs: map[string]string{"status": "5xx"},
				})
			},
			want: refusalSite + `: attribute "status" is "5xx"; it matches ^[0-9]{3}$`,
		},
		{
			name:   "gap with an empty acceptance anchor",
			mutate: func(f *fixture) { f.gap(gapOpen).Acceptance.Anchor = "" },
			want:   gapOpen + ": acceptance anchor is empty",
		},
		{
			name:   "gap with an empty acceptance proves",
			mutate: func(f *fixture) { f.gap(gapOpen).Acceptance.Proves = " " },
			want:   gapOpen + ": acceptance proves is empty",
		},
		{
			name: "an inert-field subject in none of the kind's forms",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repo/xrayIndex", RuntimeInert, nil))
			},
			want: "repo/xrayIndex: subject does not match the form of kind inert-field",
		},
		{
			name: "an inert-field disposition other than derived",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repository/enableNpmSupport", RuntimeDelivered,
					map[string]string{"disposition": "computed", "reader": "internal/artifacts/api/repo/views.go#Full"}))
			},
			want: `repository/enableNpmSupport: attribute "disposition" is "computed"; it is derived`,
		},
		{
			name: "an inert-field evidence_class outside the five classes",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repository/xrayIndex", RuntimeInert, map[string]string{"evidence_class": "X"}))
			},
			want: `repository/xrayIndex: attribute "evidence_class" is "X"; it is S or D or KB or J or I`,
		},
		{
			name: "an inert-field reader not of the form <Go file>#<symbol>",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repository/offline", RuntimeDelivered,
					map[string]string{"reader": "internal/artifacts/core/remote/fetch.go"}))
			},
			want: `repository/offline: attribute "reader" is "internal/artifacts/core/remote/fetch.go"; it matches`,
		},
		{
			name: "a reviewed note with an empty reason",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repository/xrayIndex", RuntimeInert, nil))
				f.extra[len(f.extra)-1].ReviewedNotes = []ReviewedNote{{Path: "docs/research/contract.md", Phrase: "stored only"}}
			},
			want: "inert-fields.json: reviewed_notes[0]: reason is empty",
		},
		{
			name: "an inert-field source outside xsd, yaml and both",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("descriptor/xrayConfig", RuntimeRefused, map[string]string{"source": "json"}))
			},
			want: `descriptor/xrayConfig: attribute "source" is "json"; it is xsd or yaml or both`,
		},
		{
			name: "a refused inert-field row that is not a descriptor section or field",
			mutate: func(f *fixture) {
				f.addRow("inert-field", inertField("repository/xrayIndex", RuntimeRefused, nil))
			},
			want: "repository/xrayIndex: runtime refused is allowed only on descriptor/<section> or descriptor/<section>.<field path>",
		},
		{
			name: "a consumer subject in none of the five forms",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("graphql-type/catalog/package", nil))
			},
			want: "graphql-type/catalog/package: subject does not match the form of kind consumer",
		},
		{
			name: "a consumer replacement that names no worker-action row",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("plugin-point/download/altresponse",
					map[string]string{"replacement": "worker-action NOT_AN_ACTION"}))
			},
			want: `plugin-point/download/altresponse: attribute "replacement" is "worker-action NOT_AN_ACTION", which names no worker-action row`,
		},
		{
			name: "a consumer calls entry in neither form",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("mcp-tool/x/tool", map[string]string{"calls": "GET /artifactory/api/repositories"}))
			},
			want: `mcp-tool/x/tool: attribute "calls" entry "GET /artifactory/api/repositories" is not operation <subject>, consumer <subject> or undocumented <description>`,
		},
		{
			name: "a consumer package that is not a package directory under internal/",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("graphql-field/catalog/package", map[string]string{"package": "cmd/artifactweave"}))
			},
			want: `graphql-field/catalog/package: attribute "package" is "cmd/artifactweave"; it is a package directory under internal/`,
		},
		{
			name: "a consumer caller on a ui/ route the ledger lists",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("ui/GET /ui/native-login", map[string]string{"caller": "browser"}))
			},
			after: func(t *testing.T, root string) {
				writeFile(t, root, LedgerPath, `[{"route": "GET /ui/native-login", "state": "implemented"}]`+"\n")
			},
			want: `ui/GET /ui/native-login: attribute "caller" is for a route the API ledger lacks`,
		},
		{
			name: "a consumer proof_phase other than P41",
			mutate: func(f *fixture) {
				f.addRow(consumerKind, consumerRow("mcp-tool/x/tool", map[string]string{"proof_phase": "P40"}))
			},
			want: `mcp-tool/x/tool: attribute "proof_phase" is "P40"; it is P41`,
		},
		{
			name: "a file not in canonical form",
			after: func(t *testing.T, root string) {
				edit(t, root, gapsJSON, "  \"schema\": 1,", "    \"schema\": 1,")
			},
			load: true,
			want: "gaps.json: is not in canonical form",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := validFixture()
			if tc.mutate != nil {
				tc.mutate(f)
			}
			root, dir := f.write(t)
			if tc.after != nil {
				tc.after(t, root)
			}
			got := problems(t, dir, root, listedStub)
			if !containing(got, tc.want) {
				t.Fatalf("no problem contains %q; got:\n%s", tc.want, strings.Join(got, "\n"))
			}
			_, loaded := Load(dir)
			byLoad := slices.ContainsFunc(loaded, func(p Problem) bool { return strings.Contains(p.String(), tc.want) })
			if byLoad != tc.load {
				t.Fatalf("problem reported by Load: %t, want %t", byLoad, tc.load)
			}
		})
	}
}

func TestUnitValidateReportsEveryProblem(t *testing.T) {
	f := validFixture()
	f.row(&f.ops, opRefused).Schema = "declared"
	f.row(&f.ops, opAbsent).Attrs = map[string]string{"colour": "blue"}
	f.gap(gapOpen).Title = ""
	root, dir := f.write(t)
	want := []string{
		"gaps.json: " + gapOpen + ": title is empty",
		"operations.json: " + opAbsent + `: attribute "colour" is not allowed for kind operation`,
		"operations.json: " + opRefused + `: unknown schema value "declared"`,
	}
	if got := problems(t, dir, root, listedStub); !slices.Equal(got, want) {
		t.Fatalf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUnitRenderAndDrift(t *testing.T) {
	f := validFixture()
	// Check is the strict path and accepts no unmapped row.
	f.row(&f.ops, opStub).Gap = gapOpen
	root, dir := f.write(t)
	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load: %v", found)
	}
	rendered := string(Render(inv))
	for _, id := range []string{gapOpen, gapClosed, gapFormat} {
		// A gap that another depends on is also named in that gap's row, so
		// the count is of register rows, which start with the ID.
		if got := strings.Count(rendered, "\n| "+id+" |"); got != 1 {
			t.Errorf("Render has %d register rows for %s, want 1", got, id)
		}
	}
	for _, want := range []string{
		"`docs/implementation/capability-inventory/`",
		"[README.md](capability-inventory/README.md)",
		"| Kind | `delivered` | `partial` | `stub` | `refused` | `absent` | `inert` | `binding` | Total |",
		"| `operation` | 1 | 1 | 1 | 1 | 1 | 1 | 1 | 7 |",
		"| `format-class` | 1 | 1 | 0 | 0 | 1 | 0 | 0 | 3 |",
		"| `consumer` | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |",
		"| Total | 2 | 2 | 1 | 1 | 2 | 1 | 1 | 10 |",
		// Present or divergent, and neither delivered nor binding: the
		// partial (divergent), stub, refused and inert operations and the
		// partial npm/V. Counting present alone gives 4, and counting the
		// binding row gives 6.
		"\n5 rows have a committed schema and are not delivered at runtime.\n",
		"| ID | Title | Current behaviour | Contract | Phase | Depends on | Acceptance | Rows by kind | Status |",
		"| " + gapOpen + " | SCIM user provisioning | The SCIM operations answer the generated 501. | " +
			"<https://example.test/scim>, `docs/research/contract.md#scim` | P22 | P21 | " +
			"`An identity provider deactivates a user` in `" + featurePath + "`: " +
			"A SCIM client deactivates a user and the user's tokens stop working. | operation 5 | open |",
		"| none | closed by [#1234](https://github.com/weaveplatform/artifactweave/pull/1234) |",
		"| " + gapOpen + " | `A client installs through a virtual repository` in",
		"| format-class 2 | open |",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("Render lacks %q in:\n%s", want, rendered)
		}
	}

	output := filepath.Join(root, filepath.FromSlash(gapsMarkdown))
	check := func() []string {
		var text []string
		for _, p := range Check(dir, output, root, nil) {
			text = append(text, p.String())
		}
		return text
	}
	stale := []string{filepath.ToSlash(output) + ": is stale; run make capability-inventory"}
	if got := check(); !slices.Equal(got, stale) {
		t.Errorf("Check without the Markdown: %q, want %q", got, stale)
	}
	writeFile(t, root, gapsMarkdown, rendered)
	if got := check(); len(got) != 0 {
		t.Errorf("Check with the rendered Markdown: %q", got)
	}
	// A Windows checkout of the Markdown has CRLF line ends.
	writeFile(t, root, gapsMarkdown, strings.ReplaceAll(rendered, "\n", "\r\n"))
	if got := check(); len(got) != 0 {
		t.Errorf("Check with CRLF line ends: %q", got)
	}
	writeFile(t, root, gapsMarkdown, rendered+"x\n")
	if got := check(); !slices.Equal(got, stale) {
		t.Errorf("Check with changed Markdown: %q, want %q", got, stale)
	}
	// Check passes no predicate: an unmapped row fails it, and Load's and
	// Validate's problems come back with the drift, sorted by file.
	writeFile(t, root, gapsMarkdown, rendered)
	writeFile(t, root, inventoryDir+"/operations.json", encode(t, validFixture().ops))
	writeFile(t, root, inventoryDir+"/extra.json", "{}\n")
	got := check()
	want := []string{
		stale[0],
		"extra.json: unknown file in the inventory directory; the ticket that adds a file registers it in the file table",
		"operations.json: " + opStub + ": runtime stub requires a gap",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Check:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestUnitFormatRulesReadTheirSources(t *testing.T) {
	// Without the format inventory under the root no format rule applies,
	// so a registered-looking pair with no row is no problem.
	f := validFixture()
	f.formats.Rows = slices.DeleteFunc(f.formats.Rows, isSubject("npm/L"))
	root, dir := f.write(t)
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(FormatInventoryPath))); err != nil {
		t.Fatal(err)
	}
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Errorf("format rules without the format inventory: %q", got)
	}

	// A type with no recipe file has no recipe evidence paths; a source that
	// cannot be read is one problem, not a rule per pair.
	for _, tc := range []struct {
		name, dir, want string
	}{
		{"format inventory", FormatInventoryPath, FormatInventoryPath + " cannot be read"},
		{"recipe", npmRecipe, npmRecipe + " cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := validFixture().write(t)
			path := filepath.Join(root, filepath.FromSlash(tc.dir))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o750); err != nil {
				t.Fatal(err)
			}
			got := problems(t, dir, root, listedStub)
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Errorf("problems: %q, want one containing %q", got, tc.want)
			}
		})
	}

	f = validFixture()
	f.recipes = nil
	f.row(&f.formats, "npm/L").Evidence = f.row(&f.formats, "npm/L").Evidence[:1]
	root, dir = f.write(t)
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Errorf("a type without a recipe: %q", got)
	}
}

func TestUnitNextID(t *testing.T) {
	inv := Inventory{Gaps: GapFile{
		Schema: 1,
		Areas:  map[string]string{"ACC": "Access", "UI": "Web console"},
		Gaps:   []Gap{{ID: "GAP-ACC-0001"}, {ID: "GAP-ACC-0002"}},
	}}
	for area, want := range map[string]string{"ACC": "GAP-ACC-0003", "UI": "GAP-UI-0001"} {
		got, err := NextID(inv, area)
		if err != nil || got != want {
			t.Errorf("NextID(%s) = %q, %v; want %q", area, got, err, want)
		}
	}
	if got, err := NextID(inv, "ZZZ"); err == nil || !strings.Contains(err.Error(), `unknown area "ZZZ"`) {
		t.Errorf("NextID of an unknown area = %q, %v; want an error", got, err)
	}
}

func TestUnitCommittedInventoryIsValid(t *testing.T) {
	root := repopath.Root(t)
	if _, err := os.Stat(repopath.Path(t, inventoryDir+"/gaps.json")); err != nil {
		t.Fatalf("capability inventory missing: %v", err)
	}
	// The guards' unmapped lists are read as -check reads them: a row a list
	// names may lack its gap. The lists' own rules, and that they only
	// shrink, are internal/devtools/capabilityguard's.
	listed := map[string]bool{}
	lists, err := filepath.Glob(repopath.Path(t, inventoryDir+"/unmapped-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range lists {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var list struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, key := range list.Keys {
			listed[key] = true
		}
	}
	excused := func(kind, subject string) bool { return listed[kind+" "+subject] }
	for _, p := range Check(repopath.Path(t, inventoryDir), repopath.Path(t, gapsMarkdown), root, excused) {
		t.Error(p)
	}
}

func TestUnitMappedAndRow(t *testing.T) {
	f := validFixture()
	inv := Inventory{Gaps: f.gaps, Files: map[string]KindFile{"operation": f.ops}}
	for subject, want := range map[string]bool{
		opDelivered: true,  // delivered
		opBinding:   true,  // binding
		opPartial:   true,  // cites an open gap
		opStub:      false, // exists, cites nothing
	} {
		r, ok := inv.Row("operation", subject)
		if !ok {
			t.Fatalf("Row(%q) not found", subject)
		}
		if got := r.Mapped(inv.Gaps); got != want {
			t.Errorf("%s: Mapped = %t, want %t", subject, got, want)
		}
	}
	closed := Row{Subject: opInert, Runtime: RuntimeInert, Gap: gapClosed}
	if closed.Mapped(inv.Gaps) {
		t.Error("a row citing a closed gap is mapped")
	}
	unknown := Row{Subject: opInert, Runtime: RuntimeInert, Gap: "GAP-ACC-0009"}
	if unknown.Mapped(inv.Gaps) {
		t.Error("a row citing an unknown gap is mapped")
	}
	if _, ok := inv.Row("operation", "GET /absent"); ok {
		t.Error("Row found a subject the inventory lacks")
	}
	if _, ok := inv.Row("refusal", opDelivered); ok {
		t.Error("Row found a subject in a kind with no file")
	}
}

func TestUnitKindTable(t *testing.T) {
	files := map[string]bool{}
	for _, k := range Kinds {
		if files[k.File] || k.Name == "" || k.SubjectForm == "" {
			t.Errorf("kind %q: file %q is repeated or a field is empty", k.Name, k.File)
		}
		files[k.File] = true
		// INV-09 sets the worker-action and webhook-event forms, INV-08 the
		// inert-field form, INV-05 allows the format-class attributes,
		// INV-06 and INV-06b the client-workflow ones, INV-07 the
		// provider-resource ones and INV-02a and INV-02b the operation
		// attributes; every other kind still has INV-01's: no attribute and
		// the flag off.
		want := map[string]struct {
			attrs    []string
			runtimes map[string][]string
			unit     bool
		}{
			"worker-action": {
				attrs:    []string{"phase", "scenario", "ticket"},
				runtimes: map[string][]string{"phase": {RuntimeAbsent}},
				unit:     true,
			},
			"webhook-event": {
				attrs:    []string{"topic"},
				runtimes: map[string][]string{"topic": {RuntimeDelivered, RuntimePartial}},
			},
			"format-class": {
				attrs: []string{"client", "recipe"},
			},
			"client-workflow": {
				attrs: []string{"client", "jf_version", "limitation", "recipe"},
			},
			"provider-resource": {
				attrs: []string{"checker", "deprecated", "resource"},
			},
			"operation": {
				attrs: []string{
					"applicability", "applicability_evidence", "handler", "handoff", "ledger_state", "operation_id",
					"oracle_key", "origin", "question", "replacement", "source_class", "spec",
				},
			},
			"refusal": {
				attrs: []string{"status"},
			},
			"parity-exception": {
				attrs: []string{"deviation", "operation"},
			},
			// INV-08 completes inert-field and INV-08b adds source.
			"inert-field": {
				attrs:    []string{"disposition", "evidence_class", "reader", "source"},
				runtimes: map[string][]string{"disposition": {RuntimeDelivered}, "reader": {RuntimeDelivered}},
				unit:     true,
			},
			// INV-11 completes consumer.
			"consumer": {
				attrs: []string{"caller", "calls", "package", "proof_phase", "replacement"},
			},
		}[k.Name]
		if k.UnitEvidence != want.unit || !slices.Equal(k.Attrs, want.attrs) ||
			len(k.AttrRuntimes) != len(want.runtimes) {
			t.Errorf("kind %s: unit_evidence %t, attributes %v, runtime limits %v", k.Name, k.UnitEvidence, k.Attrs, k.AttrRuntimes)
		}
		for name, runtimes := range want.runtimes {
			if !slices.Equal(k.AttrRuntimes[name], runtimes) {
				t.Errorf("kind %s: attribute %s is limited to %v, want %v", k.Name, name, k.AttrRuntimes[name], runtimes)
			}
		}
		if k.ReviewedLimitations != (k.Name == "client-workflow") {
			t.Errorf("kind %s: reviewed_limitations allowed = %t", k.Name, k.ReviewedLimitations)
		}
		if k.LocalOnly != (k.Name == "client-workflow") {
			t.Errorf("kind %s: local_only allowed = %t", k.Name, k.LocalOnly)
		}
		if k.Binding != (k.Name == "operation" || k.Name == "refusal") {
			t.Errorf("kind %s: binding allowed = %t", k.Name, k.Binding)
		}
	}
	if len(Kinds) != 11 {
		t.Errorf("%d kinds, want 11", len(Kinds))
	}
	for _, tc := range []struct {
		kind, subject string
		want          bool
	}{
		{"operation", "GET /artifactory/api/docker/{}/v2/_catalog", true},
		{"operation", "get /artifactory/api/x", false},
		{"operation", "GET artifactory", false},
		{"refusal", "internal/app/router.go#notSupported", true},
		{"refusal", "internal/app/router.go#(Server).Handle", true},
		{"refusal", "internal/app/router.go#(*Server).Handle", true},
		{"refusal", "internal/app/router.go#package", true},
		{"refusal", "internal/app/router.go", false},
		{"refusal", "internal/app/router.txt#F", false},
		{"parity-exception", "GET /artifactory/api/docker/{}/v2/_catalog :: missing response 400 property errors[].status", true},
		{"parity-exception", "GET /artifactory/api/docker/{}/v2/_catalog", false},
		{"format-class", "npm/L", true},
		{"format-class", "npm/LR", false},
		{"worker-action", "BEFORE_DOWNLOAD", true},
		{"worker-action", "AFTER_WORKLOAD_STATE_CHANGE_REQUEST", true},
		{"worker-action", "before_download", false},
		{"worker-action", "BEFORE DOWNLOAD", false},
		{"webhook-event", "artifact/deployed", true},
		{"webhook-event", "app_trust/entry_gate_evaluation_started", true},
		{"webhook-event", "curation", true},
		{"webhook-event", "artifact/", false},
		{"webhook-event", "/deployed", false},
		{"webhook-event", "artifact//deployed", false},
		{"webhook-event", "artifact/deployed/x", false},
		{"deviation", devID(9), true},
		{"deviation", "DV-9", false},
		{"client-workflow", "npm/F/publish", true},
		{"client-workflow", "npm/limitation/virtual-search", true},
		{"client-workflow", "npm/limitation/sumdb", true},
		{"client-workflow", "npm/local/publish", false},
		{"client-workflow", "npm/F/yank", false},
		{"client-workflow", "npm/limitation/Virtual-Search", false},
		{"client-workflow", "npm/limitation/-search", false},
		{"client-workflow", "npm/limitation/", false},
		{"client-workflow", "jf/rt/upload", true},
		{"client-workflow", "jf/Install-PSResource", true},
		{"client-workflow", "jf", false},
		{"client-workflow", "jf/", false},
		{"client-workflow", "jf/rt/", false},
		{"client-workflow", "jf/rt upload", false},
		{"provider-resource", "jfrog/artifactory/resource/artifactory_local_npm_repository", true},
		{"provider-resource", "jfrog/platform/data/platform_oidc_configuration", true},
		{"provider-resource", "jfrog/artifactory/artifactory_local_npm_repository", false},
		{"provider-resource", "artifactory_local_npm_repository", false},
		{"provider-resource", "jfrog/artifactory/ephemeral/artifactory_x", false},
		{"provider-resource", "jfrog/xray", true},
		{"provider-resource", "jfrog/mission-control", true},
		{"provider-resource", "jfrog/", false},
		{"provider-resource", "jfrog/Xray", false},
		{"inert-field", "repository/xrayIndex", true},
		{"inert-field", "repository/contentSynchronisation.statistics.enabled", true},
		{"inert-field", "repository/maxUniqueTags@remote", true},
		{"inert-field", "repository/ddebSupported@virtual/debian", true},
		{"inert-field", "repository/maxUniqueTags@edge", false},
		{"inert-field", "build-info/governance", true},
		{"inert-field", "worker/version", true},
		{"inert-field", "request/POST /artifactory/api/system/usage", true},
		{"inert-field", "xrayIndex", false},
		{"inert-field", "descriptor/xrayConfig", true},
		{"inert-field", "descriptor/security.ldapSettings.search.managerDn", true},
		{"inert-field", "descriptor/", false},
		{"consumer", " padded", false},
		{"consumer", "", false},
	} {
		i := slices.IndexFunc(Kinds, func(k Kind) bool { return k.Name == tc.kind })
		if i < 0 {
			t.Fatalf("no kind %s", tc.kind)
		}
		if got := Kinds[i].Subject.MatchString(tc.subject); got != tc.want {
			t.Errorf("%s subject %q: match = %t, want %t", tc.kind, tc.subject, got, tc.want)
		}
	}
	if !slices.ContainsFunc(Kinds, func(k Kind) bool { return k.Name == "deviation" && k.File == "deviation-limits.json" }) {
		t.Error("kind deviation is not registered with deviation-limits.json; MAP-03 registers it")
	}
}

func TestUnitEvidenceForms(t *testing.T) {
	f := validFixture()
	f.row(&f.ops, opDelivered).Evidence = []Evidence{
		{Path: "docs/research/contract.md", Anchor: "Contract"},
		{Path: "/etc/hosts_test.go", Anchor: "TestAccPing"},
		{Path: "test/server/broken_test.go", Anchor: "TestAccPing"},
	}
	root, dir := f.write(t)
	writeFile(t, root, "test/server/broken_test.go", "package\n")
	got := problems(t, dir, root, listedStub)
	for _, want := range []string{
		`evidence path "docs/research/contract.md" has no evidence form`,
		`evidence path "/etc/hosts_test.go" is not a repository path`,
		"evidence test/server/broken_test.go: does not parse as Go",
	} {
		if !containing(got, want) {
			t.Errorf("no problem contains %q; got:\n%s", want, strings.Join(got, "\n"))
		}
	}

	// A later ticket turns the unit_evidence flag on for a kind; from then a
	// TestUnit function resolves for it, and only for it.
	f = validFixture()
	f.row(&f.ops, opDelivered).Evidence[0].Anchor = "TestUnitPing"
	root, dir = f.write(t)
	Kinds[0].UnitEvidence = true
	t.Cleanup(func() { Kinds[0].UnitEvidence = false })
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Errorf("unit evidence with the flag on: %q", got)
	}
}

func TestUnitLoadProblems(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	if _, found := Load(missing); len(found) != 1 ||
		!strings.Contains(found[0].String(), "gaps.json: the inventory directory cannot be read") {
		t.Errorf("Load of a missing directory: %v", found)
	}

	root, dir := validFixture().write(t)
	if err := os.Remove(filepath.Join(dir, "gaps.json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, inventoryDir+"/changes.json", "{")
	writeFile(t, root, inventoryDir+"/sources/deep/list.json", "[")
	writeFile(t, root, inventoryDir+"/operations.json", "[]\n")
	writeFile(t, root, inventoryDir+"/formats.json", encode(t, validFixture().formats)+"{}\n")
	writeFile(t, root, inventoryDir+"/notes/list.json", "[]\n")
	inv, found := Load(dir)
	var got []string
	for _, p := range found {
		got = append(got, p.String())
	}
	for _, want := range []string{
		"gaps.json: the gap register is missing",
		"changes.json: is not valid JSON",
		"sources/deep/list.json: is not valid JSON",
		"operations.json: does not decode: json: cannot unmarshal array",
		"formats.json: does not decode: data after the JSON value",
		"notes/list.json: unknown file",
	} {
		if !containing(got, want) {
			t.Errorf("no problem contains %q; got:\n%s", want, strings.Join(got, "\n"))
		}
	}
	if _, kept := inv.Files["operation"]; kept {
		t.Error("Load kept a kind file that does not decode")
	}
	if _, kept := inv.Files["format-class"]; kept {
		t.Error("Load kept a kind file with data after its value")
	}

	// A gap register that is not an object is not kept either.
	writeFile(t, root, inventoryDir+"/gaps.json", "[]\n")
	if inv, _ := Load(dir); inv.Gaps.Schema != 0 || len(inv.Gaps.Gaps) != 0 {
		t.Errorf("Load kept a gap register that does not decode: %+v", inv.Gaps)
	}

	if _, err := Canonical("gaps.json", 1); err == nil || !strings.Contains(err.Error(), "gaps.json: no canonical form") {
		t.Errorf("Canonical of a value that is no inventory file: %v", err)
	}
	if got := (Problem{File: "gaps.json", Subject: "GAP-ACC-0001", Message: "m"}).String(); got != "gaps.json: GAP-ACC-0001: m" {
		t.Errorf("Problem.String = %q", got)
	}
	if got := (Problem{File: "gaps.json", Message: "m"}).String(); got != "gaps.json: m" {
		t.Errorf("Problem.String without a subject = %q", got)
	}
}

func TestUnitGenerate(t *testing.T) {
	f := validFixture()
	root, dir := f.write(t)
	output := filepath.Join(root, filepath.FromSlash(gapsMarkdown))

	// Compact, unsorted files are rewritten in canonical form.
	slices.Reverse(f.ops.Rows)
	slices.Reverse(f.gaps.Gaps)
	for name, v := range map[string]any{"gaps.json": f.gaps, "operations.json": f.ops} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, root, inventoryDir+"/"+name, string(data))
	}
	found, err := Generate(dir, output, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Generate is as strict as Check: the unmapped stub row is its one problem.
	if len(found) != 1 || !strings.Contains(found[0].String(), opStub+": runtime stub requires a gap") {
		t.Errorf("Generate problems: %v", found)
	}
	want, _ := validFixture().write(t)
	for _, name := range []string{"gaps.json", "operations.json", "formats.json"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := os.ReadFile(filepath.Join(want, filepath.FromSlash(inventoryDir), name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, canonical) {
			t.Errorf("%s after Generate:\n%s\nwant:\n%s", name, got, canonical)
		}
	}
	inv, loaded := Load(dir)
	if len(loaded) != 0 {
		t.Errorf("Load after Generate: %v", loaded)
	}
	if markdown, err := os.ReadFile(output); err != nil || !bytes.Equal(markdown, Render(inv)) {
		t.Errorf("Generate did not write the rendered Markdown: %v", err)
	}

	// Empty files get [] and {} for their required lists, never null.
	empty := t.TempDir()
	if err := Write(filepath.Join(empty, "inventory"), Inventory{
		Gaps:  GapFile{Schema: 1, Gaps: []Gap{{ID: "GAP-ACC-0001"}}},
		Files: map[string]KindFile{"consumer": {Schema: 1, Kind: "consumer"}},
	}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"gaps.json": "{\n  \"schema\": 1,\n  \"areas\": {},\n  \"gaps\": [\n    {\n      \"id\": \"GAP-ACC-0001\",\n" +
			"      \"title\": \"\",\n      \"current\": \"\",\n      \"contract\": [],\n      \"phase\": \"\",\n" +
			"      \"depends_on\": [],\n      \"acceptance\": {\n        \"path\": \"\",\n        \"anchor\": \"\",\n" +
			"        \"proves\": \"\"\n      },\n      \"status\": \"\"\n    }\n  ]\n}\n",
		"consumers.json": "{\n  \"schema\": 1,\n  \"kind\": \"consumer\",\n  \"rows\": []\n}\n",
	} {
		got, err := os.ReadFile(filepath.Join(empty, "inventory", name))
		if err != nil || string(got) != want {
			t.Errorf("%s: %v\n%s\nwant:\n%s", name, err, got, want)
		}
	}
	if data, err := Canonical("gaps.json", GapFile{Schema: 1}); err != nil ||
		string(data) != "{\n  \"schema\": 1,\n  \"areas\": {},\n  \"gaps\": []\n}\n" {
		t.Errorf("Canonical of an empty register: %v\n%s", err, data)
	}

	// Nothing is rewritten from a partial read.
	writeFile(t, root, inventoryDir+"/extra.json", "{}\n")
	before, err := os.ReadFile(filepath.Join(dir, "gaps.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, inventoryDir+"/gaps.json", string(before)+" ")
	found, err = Generate(dir, output, root, nil)
	if err != nil || len(found) != 1 || !strings.Contains(found[0].String(), "extra.json: unknown file") {
		t.Errorf("Generate with an unknown file: %v, %v", found, err)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "gaps.json")); err != nil || !bytes.HasSuffix(after, []byte(" ")) {
		t.Errorf("Generate rewrote a file after a blocking problem: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "extra.json")); err != nil {
		t.Fatal(err)
	}

	// Failures to write are errors, not problems of the inventory.
	if _, err := Generate(dir, filepath.Join(root, "absent", "gaps.md"), root, nil); err == nil ||
		!strings.Contains(err.Error(), "write the generated Markdown") {
		t.Errorf("Generate into a missing directory: %v", err)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	writeFile(t, filepath.Dir(blocked), "file", "")
	if err := Write(filepath.Join(blocked, "inventory"), inv); err == nil ||
		!strings.Contains(err.Error(), "create the inventory directory") {
		t.Errorf("Write under a file: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "gaps.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "gaps.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, inv); err == nil || !strings.Contains(err.Error(), "write gaps.json") {
		t.Errorf("Write over a directory: %v", err)
	}
}

// parityFinding is a subject of kind parity-exception, and parityRegister a
// deviation register that holds DV-1 alone.
const (
	parityFinding  = "GET /access/api/v1/system/ping :: missing response 403"
	parityRegister = "# Deviations\n\n## Section\n\n| DV-1 | a | b | c | d | e |\n"
)

// inertField returns an inert-field row with the runtime and attributes; a
// delivered one has the fixture's TestUnit evidence, which the kind's
// unit_evidence flag lets resolve, and any other cites the open gap.
func inertField(subject, runtime string, attrs map[string]string) Row {
	r := Row{Subject: subject, Schema: SchemaPresent, Runtime: runtime, Attrs: attrs}
	if runtime == RuntimeDelivered {
		r.Evidence = []Evidence{{Path: goTestPath, Anchor: "TestUnitPing"}}
	} else {
		r.Gap = gapOpen
	}
	return r
}

// consumerRow returns an absent consumer row citing the fixture's open gap.
func consumerRow(subject string, attrs map[string]string) Row {
	return Row{Subject: subject, Schema: SchemaPresent, Runtime: RuntimeAbsent, Gap: gapOpen, Attrs: attrs}
}

// parityRow returns a parity-exception row with the runtime and attributes;
// one that is not delivered cites the fixture's open gap.
func parityRow(runtime string, attrs map[string]string) Row {
	r := Row{Subject: parityFinding, Schema: SchemaDivergent, Runtime: runtime, Attrs: attrs}
	if runtime != RuntimeDelivered {
		r.Gap = gapOpen
	}
	return r
}
