package capabilityinventory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// devID builds a DV ID at run time, so that no literal in this file is one
// the reference walk of another checkout would have to resolve.
func devID(n int) string { return "DV-" + strconv.Itoa(1000 + n)[1:] }

func readDeviations(t *testing.T, data []byte) DeviationFile {
	t.Helper()
	f, err := decodeDeviations(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func problemTexts(problems []Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = p.String()
	}
	return out
}

func TestUnitDeviationRegisterAgrees(t *testing.T) {
	reg := readRegister(repopath.Read(t, RegisterPath))
	f := readDeviations(t, repopath.Read(t, inventoryDir+"/"+DeviationsFile))
	if len(reg.Live) == 0 {
		t.Fatalf("%s has no register rows", RegisterPath)
	}
	for _, p := range registerProblems(reg, f) {
		t.Error(p)
	}
	t.Logf("live=%d retired=%d next_id=%d", len(reg.Live), len(reg.Retired), f.NextID)
}

func TestUnitDeviationReferencesResolve(t *testing.T) {
	reg := readRegister(repopath.Read(t, RegisterPath))
	for _, p := range referenceProblems(repopath.Root(t), reg.known()) {
		t.Error(p)
	}
}

func TestUnitDeviationLimitsHaveDisposition(t *testing.T) {
	f := readDeviations(t, repopath.Read(t, inventoryDir+"/"+DeviationsFile))
	inv, found := Load(repopath.Path(t, inventoryDir))
	for _, p := range found {
		t.Error(p)
	}
	for _, p := range dispositionProblems(f, inv) {
		t.Error(p)
	}
	// The rows the register's opening and the roadmap already owned, and the
	// model replacement row (MAP-03, step 4).
	want := map[int]string{
		3: DispositionReplacement, 9: "P28", 19: "P37", 62: "P28", 84: "P28",
		88: "P28", 111: "P28", 121: "P28", 204: "P28",
	}
	phase := map[string]string{}
	for _, g := range inv.Gaps.Gaps {
		phase[g.ID] = g.Phase
	}
	for n, disposition := range want {
		i := slices.IndexFunc(f.Rows, func(r DeviationRow) bool { return r.ID == devID(n) })
		if i < 0 {
			t.Errorf("%s has no classification", devID(n))
			continue
		}
		r := f.Rows[i]
		got := r.Disposition
		if r.Disposition == DispositionGap {
			got = phase[r.Gap]
		}
		if r.LimitsCapability == nil || !*r.LimitsCapability || got != disposition {
			t.Errorf("%s: limits %v, disposition %q (%s), want true and %s", r.ID, r.LimitsCapability, r.Disposition, got, disposition)
		}
	}
}

// deviationRepo copies the committed register and inventory into a new
// repository root and returns the root and the inventory directory.
func deviationRepo(t *testing.T) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	writeFile(t, root, RegisterPath, string(repopath.Read(t, RegisterPath)))
	entries, err := os.ReadDir(repopath.Path(t, inventoryDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			writeFile(t, root, inventoryDir+"/"+e.Name(), string(repopath.Read(t, inventoryDir+"/"+e.Name())))
		}
	}
	return root, filepath.Join(root, filepath.FromSlash(inventoryDir))
}

// registerLine returns the register's row line for id.
func registerLine(t *testing.T, root, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(RegisterPath)))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if strings.HasPrefix(line, "| "+id+" |") && strings.Count(line, " | ") == registerCells-1 {
			return line
		}
	}
	t.Fatalf("the register has no row %s", id)
	return ""
}

// rewriteDeviations decodes the copy's deviations.json, changes it and
// writes it back in canonical form.
func rewriteDeviations(t *testing.T, dir string, change func(f *DeviationFile)) {
	t.Helper()
	path := filepath.Join(dir, DeviationsFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := readDeviations(t, data)
	change(&f)
	if err := os.WriteFile(path, canonicalDeviations(f), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnitDeviationCheckRejects(t *testing.T) {
	root, dir := deviationRepo(t)
	if got := CheckDeviations(dir, root); len(got) != 0 {
		t.Fatalf("the committed register has problems:\n%s", strings.Join(problemTexts(got), "\n"))
	}
	first, second, retired, limited := devID(1), devID(2), devID(213), devID(9)
	cases := []struct {
		name   string
		mutate func(t *testing.T, root, dir string) string
	}{
		{"duplicate-id", func(t *testing.T, root, _ string) string {
			line := registerLine(t, root, first)
			edit(t, root, RegisterPath, line, line+line)
			return first
		}},
		{"five-cells", func(t *testing.T, root, _ string) string {
			line := registerLine(t, root, second)
			cells := strings.Split(strings.TrimSuffix(line, " |\n"), " | ")
			edit(t, root, RegisterPath, line, strings.Join(cells[:len(cells)-1], " | ")+" |\n")
			return second
		}},
		{"retired-reused", func(t *testing.T, root, _ string) string {
			line := registerLine(t, root, first)
			edit(t, root, RegisterPath, line, line+"| "+retired+" | a | b | c | d | e |\n")
			return retired
		}},
		{"skipped-reused", func(t *testing.T, root, dir string) string {
			f := readDeviations(t, repopath.Read(t, inventoryDir+"/"+DeviationsFile))
			id := devID(f.Skipped[0][0])
			line := registerLine(t, root, first)
			edit(t, root, RegisterPath, line, line+"| "+id+" | a | b | c | d | e |\n")
			no := false
			rewriteDeviations(t, dir, func(f *DeviationFile) {
				f.Rows = append(f.Rows, DeviationRow{ID: id, Section: "Data model", LimitsCapability: &no, Reason: "r"})
			})
			return id
		}},
		{"row-without-json", func(t *testing.T, root, _ string) string {
			f := readDeviations(t, repopath.Read(t, inventoryDir+"/"+DeviationsFile))
			id := devID(f.NextID)
			line := registerLine(t, root, first)
			edit(t, root, RegisterPath, line, line+"| "+id+" | a | b | c | d | e |\n")
			return id
		}},
		{"unknown-reference", func(t *testing.T, root, _ string) string {
			id := "DV-" + "999"
			writeFile(t, root, "docs/notes.md", "See "+id+".\n")
			return id
		}},
		{"limit-without-disposition", func(t *testing.T, _, dir string) string {
			rewriteDeviations(t, dir, func(f *DeviationFile) {
				i := slices.IndexFunc(f.Rows, func(r DeviationRow) bool { return r.ID == limited })
				f.Rows[i].Disposition = ""
			})
			return limited
		}},
		{"limit-without-row", func(t *testing.T, _, dir string) string {
			path := filepath.Join(dir, "deviation-limits.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var file KindFile
			if err := json.Unmarshal(data, &file); err != nil {
				t.Fatal(err)
			}
			file.Rows = slices.DeleteFunc(file.Rows, func(r Row) bool { return r.Subject == limited })
			writeFile(t, dir, "deviation-limits.json", encode(t, file))
			return limited
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := deviationRepo(t)
			id := tc.mutate(t, root, dir)
			got := CheckDeviations(dir, root)
			if !slices.ContainsFunc(got, func(p Problem) bool { return p.Subject == id && p.File != "" }) {
				t.Fatalf("no problem names %s; got:\n%s", id, strings.Join(problemTexts(got), "\n"))
			}
		})
	}
}
