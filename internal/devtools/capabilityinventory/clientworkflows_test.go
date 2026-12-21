package capabilityinventory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// clientCell returns a delivered client-workflow row of the fixture's npm
// type, proved by the scenario of its recipe's evidence file.
func clientCell(subject string) Row {
	return Row{
		Subject:  subject,
		Schema:   SchemaNotApplicable,
		Runtime:  RuntimeDelivered,
		Evidence: []Evidence{{Path: recipePath, Anchor: "A client publishes a package"}},
		Attrs:    map[string]string{"client": "npm", "recipe": npmRecipe},
	}
}

// TestUnitClientWorkflowRules holds the rules C1 to C7 to a valid file and
// to the faults TestUnitValidateRejects does not show.
func TestUnitClientWorkflowRules(t *testing.T) {
	valid := func(f *fixture) {
		f.addRow(clientKind, clientCell("npm/L/publish"))
		f.addRow(clientKind, Row{
			Subject: "npm/V/publish",
			Schema:  SchemaNotApplicable,
			Runtime: RuntimePartial,
			Gap:     gapFormat,
			Attrs:   map[string]string{"client": "npm", "recipe": npmRecipe, "limitation": LimitationRef("npm", npmLimitation)},
		})
		f.addRow(clientKind, Row{
			Subject: "npm/limitation/repeated-publish",
			Schema:  SchemaNotApplicable,
			Runtime: RuntimeRefused,
			Gap:     gapFormat,
			Attrs:   map[string]string{"recipe": npmRecipe, "limitation": LimitationRef("npm", npmLimitation)},
		})
		f.extra[0].ReviewedLimitations = []ReviewedLimitation{{Ref: LimitationRef("npm", npmLimitation), Reason: "A usage note."}}
	}
	f := validFixture()
	valid(f)
	root, dir := f.write(t)
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Fatalf("a valid client-workflow file: %q", got)
	}

	for _, tc := range []struct {
		name   string
		mutate func(f *fixture)
		want   string
	}{
		{
			name: "a recipe attribute naming another type's recipe",
			mutate: func(f *fixture) {
				f.recipes["pypi"] = clientRecipe{}
				f.row(&f.extra[0], "npm/L/publish").Attrs["recipe"] = recipeDir + "/pypi.json"
			},
			want: `npm/L/publish: C2: attribute recipe "docs/client-recipes/src/pypi.json" is not ` + npmRecipe +
				", the recipe source of type npm",
		},
		{
			name: "a recipe attribute for a type with no recipe source",
			mutate: func(f *fixture) {
				f.catalog.Rows = append(f.catalog.Rows, formatRow{Type: "releasebundles", Classes: "L", Client: "jf"})
				f.addRow(clientKind, Row{
					Subject: "releasebundles/L/publish", Schema: SchemaNotApplicable, Runtime: RuntimePartial, Gap: gapFormat,
					Attrs: map[string]string{"client": "jf", "recipe": npmRecipe},
				})
			},
			want: "releasebundles/L/publish: C4: type releasebundles has no recipe source, so the row has no attribute recipe",
		},
		{
			name: "a row of a type the format inventory lacks",
			mutate: func(f *fixture) {
				f.addRow(clientKind, Row{
					Subject: "cargo/limitation/no-virtual", Schema: SchemaNotApplicable, Runtime: RuntimeAbsent, Gap: gapFormat,
				})
			},
			want: "cargo/limitation/no-virtual: C4: type cargo is not in " + FormatInventoryPath,
		},
		{
			name:   "a client attribute that is not the format inventory's",
			mutate: func(f *fixture) { f.row(&f.extra[0], "npm/L/publish").Attrs["client"] = "yarn" },
			want:   `npm/L/publish: C5: a cell row names the format inventory's client "npm" in attribute client`,
		},
		{
			name: "a limitation reference of another type",
			mutate: func(f *fixture) {
				f.row(&f.extra[0], "npm/limitation/repeated-publish").Attrs["limitation"] = LimitationRef("pypi", npmLimitation)
			},
			want: "npm/limitation/repeated-publish: C6: attribute limitation",
		},
		{
			name: "a reviewed limitation that matches no sentence",
			mutate: func(f *fixture) {
				f.extra[0].ReviewedLimitations = append(f.extra[0].ReviewedLimitations, ReviewedLimitation{Ref: "npm#ffffffffffff", Reason: "Gone."})
			},
			want: "client-workflows.json: npm#ffffffffffff: C7: reviewed limitation matches no limitation sentence of a recipe",
		},
		{
			name: "reviewed limitations on a kind that has none",
			mutate: func(f *fixture) {
				f.ops.ReviewedLimitations = []ReviewedLimitation{{Ref: LimitationRef("npm", npmLimitation), Reason: "A usage note."}}
			},
			want: "operations.json: kind operation has no reviewed_limitations",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := validFixture()
			valid(f)
			tc.mutate(f)
			root, dir := f.write(t)
			if got := problems(t, dir, root, listedStub); !containing(got, tc.want) {
				t.Fatalf("no problem contains %q; got:\n%s", tc.want, strings.Join(got, "\n"))
			}
		})
	}

	// Without the format inventory under the root the client rules do not
	// apply, as the format rules do not.
	f = validFixture()
	valid(f)
	f.row(&f.extra[0], "npm/L/publish").Attrs["recipe"] = recipeDir + "/missing.json"
	root, dir = f.write(t)
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(FormatInventoryPath))); err != nil {
		t.Fatal(err)
	}
	if got := problems(t, dir, root, listedStub); containing(got, "C2:") {
		t.Errorf("client rules without the format inventory: %q", got)
	}
}

// TestUnitClientCellsLeaveTheUnmappedList holds the committed unmapped list
// of the client guard to no client-workflow key: every publish and install
// cell has a mapped row in client-workflows.json.
func TestUnitClientCellsLeaveTheUnmappedList(t *testing.T) {
	data, err := os.ReadFile(repopath.Path(t, inventoryDir+"/unmapped-clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Keys []string `json:"keys"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	for _, key := range list.Keys {
		if strings.HasPrefix(key, clientKind+" ") {
			t.Errorf("unmapped-clients.json lists %q; give the cell a row in client-workflows.json", key)
		}
	}
}

// TestUnitEveryRecipeLimitationIsReviewed requires each limitation sentence
// of every client recipe to be the limitation attribute of a client-workflow
// row (a gap) or the ref of a reviewed_limitations entry (no gap), so a new
// or edited sentence fails until it is reviewed.
func TestUnitEveryRecipeLimitationIsReviewed(t *testing.T) {
	src, found, problem := loadFormats(repopath.Root(t))
	if !found || problem != "" {
		t.Fatalf("format sources: found %t, %s", found, problem)
	}
	inv, loaded := Load(repopath.Path(t, inventoryDir))
	if len(loaded) != 0 {
		t.Fatalf("Load: %v", loaded)
	}
	file := inv.Files[clientKind]
	reviewed := map[string]bool{}
	for _, r := range file.Rows {
		if ref := r.Attrs["limitation"]; ref != "" {
			reviewed[ref] = true
		}
	}
	for _, e := range file.ReviewedLimitations {
		reviewed[e.Ref] = true
	}
	n := 0
	for _, row := range src.rows {
		for _, sentence := range src.recipes[row.Type].Limitations {
			n++
			if ref := LimitationRef(row.Type, sentence); !reviewed[ref] {
				t.Errorf("%s (%s/%s.json): %q is neither a row's limitation nor a reviewed limitation",
					ref, recipeDir, row.Type, sentence)
			}
		}
	}
	t.Logf("limitations=%d", n)
	if n == 0 || !slices.ContainsFunc(src.rows, func(r formatRow) bool { return len(src.recipes[r.Type].Limitations) != 0 }) {
		t.Fatal("no recipe has a limitation sentence; the recipe reader is wrong")
	}
}
