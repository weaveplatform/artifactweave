package descriptor

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	// inertFieldsPath holds a row per descriptor section and per field of
	// an applied section, beside the repository field rows.
	inertFieldsPath = "docs/implementation/capability-inventory/inert-fields.json"
	// descriptorSchemaPath is the names of JFrog's descriptor: the XSD's
	// top-level elements and the YAML pages' sections, and the fields of
	// each section this package applies.
	descriptorSchemaPath = "docs/implementation/capability-inventory/sources/descriptor-schema.json"
	// packageDir is where a delivered row's reader and evidence live.
	packageDir = "internal/configuration/core/descriptor/"
)

// descriptorSchema is sources/descriptor-schema.json. The test decodes it
// itself: a core package's test may not import the inventory library.
type descriptorSchema struct {
	Source    []string `json:"source"`
	Namespace string   `json:"namespace"`
	Retrieved string   `json:"retrieved"`
	Sections  []struct {
		Name   string `json:"name"`
		XSD    bool   `json:"xsd"`
		YAML   bool   `json:"yaml"`
		Fields []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"fields,omitempty"`
	} `json:"sections"`
}

type evidence struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}

type inventoryRow struct {
	Subject  string            `json:"subject"`
	Runtime  string            `json:"runtime"`
	Evidence []evidence        `json:"evidence"`
	Attrs    map[string]string `json:"attrs"`
}

// repositorySection says whether a section's entries are repositories,
// whose fields the JSON API shares.
func repositorySection(name string) bool {
	for _, s := range repoSections {
		if s.name == name {
			return true
		}
	}
	return false
}

// sharedField says whether a repository section's field is the JSON API's
// own, spelled as the JSON API spells it: its row is then the
// repository/<field> row of the repository field inventory. A renamed
// field, a block the descriptor nests where the JSON API is flat, and a
// child element the JSON API has no field for are the descriptor's own.
func sharedField(field string, rows map[string]inventoryRow) bool {
	top, _, nested := strings.Cut(field, ".")
	if _, renamedField := renamed[top]; renamedField {
		return false
	}
	if _, block := blocks[top]; block && nested {
		return false
	}
	if _, isJSON := jsonFields[top]; !isJSON {
		return false
	}
	if !nested {
		return true
	}
	// A nested object of the JSON API, such as contentSynchronisation, has
	// rows for its leaves; an inner level is shared when a leaf below it is.
	for subject := range rows {
		if subject == "repository/"+field || strings.HasPrefix(subject, "repository/"+field+".") {
			return true
		}
	}
	return false
}

// sourceOf is a section's or a field's source flag as a row's
// attrs.source spells it.
func sourceOf(xsd, yaml bool) string {
	switch {
	case xsd && yaml:
		return "both"
	case xsd:
		return "xsd"
	default:
		return "yaml"
	}
}

// descriptorProblems compares the sections and fields JFrog's descriptor
// defines with the parser's applied list and the inventory rows: one row
// per section, delivered exactly when applied; one row per field of an
// applied section that the repository rows do not already hold.
func descriptorProblems(applied []string, schema descriptorSchema, rows map[string]inventoryRow, root string) []string {
	var problems []string
	defined := map[string]bool{}
	expected := map[string]bool{}
	for _, s := range schema.Sections {
		defined[s.Name] = true
		subject := "descriptor/" + s.Name
		expected[subject] = true
		r, ok := rows[subject]
		switch {
		case !ok:
			problems = append(problems, subject+": section has no row")
			continue
		case slices.Contains(applied, s.Name) && r.Runtime != "delivered":
			problems = append(problems, fmt.Sprintf("%s: applied, but the row is %s", subject, r.Runtime))
		case !slices.Contains(applied, s.Name) && r.Runtime != "refused":
			problems = append(problems, fmt.Sprintf("%s: not applied, but the row is %s", subject, r.Runtime))
		}
		if got, want := r.Attrs["source"], sourceOf(s.XSD, s.YAML); got != want {
			problems = append(problems, fmt.Sprintf("%s: source is %q, the schema file says %q", subject, got, want))
		}
		problems = append(problems, deliveredProblem(subject, s.Name, r, root)...)
		if !slices.Contains(applied, s.Name) {
			continue
		}
		for _, f := range s.Fields {
			if repositorySection(s.Name) && sharedField(f.Name, rows) {
				if _, ok := rows["repository/"+f.Name]; !ok && !strings.Contains(f.Name, ".") {
					problems = append(problems, fmt.Sprintf("%s.%s: repository/%s has no row", subject, f.Name, f.Name))
				}
				continue
			}
			fs := subject + "." + f.Name
			expected[fs] = true
			fr, ok := rows[fs]
			if !ok {
				problems = append(problems, fs+": field has no row")
				continue
			}
			if !slices.Contains([]string{"delivered", "refused", "inert"}, fr.Runtime) {
				problems = append(problems, fmt.Sprintf("%s: runtime %s is not delivered, refused or inert", fs, fr.Runtime))
			}
			if fr.Attrs["source"] != f.Source {
				problems = append(problems, fmt.Sprintf("%s: source is %q, the schema file says %q", fs, fr.Attrs["source"], f.Source))
			}
			last := f.Name[strings.LastIndex(f.Name, ".")+1:]
			problems = append(problems, deliveredProblem(fs, last, fr, root)...)
		}
	}
	for _, name := range applied {
		if !defined[name] {
			problems = append(problems, "descriptor/"+name+": applied, but JFrog's descriptor does not define the section")
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(rows)) {
		if strings.HasPrefix(subject, "descriptor/") && !expected[subject] {
			problems = append(problems, subject+": row names no section or field of the schema file")
		}
	}
	return problems
}

// deliveredProblem checks a delivered row's reader, a symbol a file of this
// package declares, and its evidence, a test of this package whose file
// names the field.
func deliveredProblem(subject, name string, r inventoryRow, root string) []string {
	if r.Runtime != "delivered" {
		return nil
	}
	var problems []string
	file, symbol, _ := strings.Cut(r.Attrs["reader"], "#")
	if !strings.HasPrefix(file, packageDir) || strings.Contains(strings.TrimPrefix(file, packageDir), "/") {
		problems = append(problems, fmt.Sprintf("%s: reader %q is not a file of %s", subject, r.Attrs["reader"], packageDir))
	} else if !declares(filepath.Join(root, file), symbol) {
		problems = append(problems, fmt.Sprintf("%s: reader %s does not declare %s", subject, file, symbol))
	}
	named := false
	for _, e := range r.Evidence {
		if !strings.HasPrefix(e.Path, packageDir) || !strings.HasSuffix(e.Path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, e.Path))
		if err == nil && strings.Contains(string(src), name) && declares(filepath.Join(root, e.Path), e.Anchor) {
			named = true
		}
	}
	if !named {
		problems = append(problems, fmt.Sprintf("%s: no evidence is a test of %s whose file names %s", subject, packageDir, name))
	}
	return problems
}

// declares says whether the Go file declares symbol: a function, a method
// written (Recv).Method, or a package-level type, variable or constant.
func declares(path, symbol string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				t := d.Recv.List[0].Type
				if s, ok := t.(*ast.StarExpr); ok {
					t = s.X
				}
				if id, ok := t.(*ast.Ident); ok {
					name = "(" + id.Name + ")." + name
				}
			}
			if name == symbol {
				return true
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					if s.Name.Name == symbol {
						return true
					}
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.Name == symbol {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// documentedFields are the fields documentedKeys sets, per section: the
// keys under each entry, nested blocks dotted. They come from JFrog's YAML
// page rather than from the schema file, so they are a floor the file's
// field lists must reach.
func documentedFields(t *testing.T) map[string][]string {
	t.Helper()
	var doc map[string]map[string]map[string]any
	if err := yaml.Unmarshal([]byte(documentedKeys), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	var walk func(section, prefix string, m map[string]any)
	walk = func(section, prefix string, m map[string]any) {
		for k, v := range m {
			out[section] = append(out[section], prefix+k)
			if sub, ok := v.(map[string]any); ok {
				walk(section, prefix+k+".", sub)
			}
		}
	}
	for section, entries := range doc {
		for _, entry := range entries {
			walk(section, "", entry)
		}
	}
	return out
}

// documentedProblems names each documented field the schema file does not
// list under its section.
func documentedProblems(documented map[string][]string, schema descriptorSchema) []string {
	var problems []string
	for _, section := range slices.Sorted(maps.Keys(documented)) {
		listed := map[string]bool{}
		for _, s := range schema.Sections {
			if s.Name == section {
				for _, f := range s.Fields {
					listed[f.Name] = true
				}
			}
		}
		for _, f := range slices.Sorted(slices.Values(documented[section])) {
			if !listed[f] {
				problems = append(problems, fmt.Sprintf("%s.%s: documented, but the schema file does not list it", section, f))
			}
		}
	}
	return problems
}

// TestUnitEveryDescriptorSectionAndFieldIsInventoried holds the parser's
// applied list and the inventory's descriptor rows to JFrog's descriptor:
// a section applied without its row changing, or a row without its
// section, fails here.
func TestUnitEveryDescriptorSectionAndFieldIsInventoried(t *testing.T) {
	t.Run("rejects", testDescriptorInventoryRejects)
	root := repopath.Root(t)
	var schema descriptorSchema
	decode(t, root, descriptorSchemaPath, &schema)
	var file struct {
		Rows []inventoryRow `json:"rows"`
	}
	decode(t, root, inertFieldsPath, &file)
	rows := map[string]inventoryRow{}
	for _, r := range file.Rows {
		rows[r.Subject] = r
	}
	for _, p := range descriptorProblems(applied, schema, rows, root) {
		t.Error(p)
	}
	for _, p := range documentedProblems(documentedFields(t), schema) {
		t.Error(p)
	}
	counts := map[string]int{}
	for subject, r := range rows {
		if !strings.HasPrefix(subject, "descriptor/") {
			continue
		}
		kind := "field"
		if !strings.Contains(subject, ".") {
			kind = "section"
		}
		counts[kind]++
		counts[kind+" "+r.Runtime]++
	}
	t.Logf("sections=%d applied=%d refused=%d", len(schema.Sections), counts["section delivered"], counts["section refused"])
	t.Logf("fields=%d delivered=%d refused=%d inert=%d",
		counts["field"], counts["field delivered"], counts["field refused"], counts["field inert"])
}

func decode(t *testing.T, root, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func testDescriptorInventoryRejects(t *testing.T) {
	root := repopath.Root(t)
	schema := descriptorSchema{}
	if err := json.Unmarshal([]byte(`{"sections": [
		{"name": "gcConfig", "xsd": true, "yaml": true, "fields": [{"name": "cronExp", "source": "both"}]},
		{"name": "xrayConfig", "xsd": true, "yaml": true}
	]}`), &schema); err != nil {
		t.Fatal(err)
	}
	reader := map[string]string{"source": "both", "reader": packageDir + "storage.go#parseStorage"}
	proof := []evidence{{Path: packageDir + "storage_test.go", Anchor: "TestUnitStorageParse"}}
	good := func() map[string]inventoryRow {
		return map[string]inventoryRow{
			"descriptor/gcConfig":         {Subject: "descriptor/gcConfig", Runtime: "delivered", Attrs: reader, Evidence: proof},
			"descriptor/gcConfig.cronExp": {Subject: "descriptor/gcConfig.cronExp", Runtime: "delivered", Attrs: reader, Evidence: proof},
			"descriptor/xrayConfig":       {Subject: "descriptor/xrayConfig", Runtime: "refused", Attrs: map[string]string{"source": "both"}},
		}
	}
	if p := descriptorProblems([]string{"gcConfig"}, schema, good(), root); len(p) != 0 {
		t.Fatalf("the good input has problems: %v", p)
	}
	for name, tc := range map[string]struct {
		applied []string
		rows    func(map[string]inventoryRow)
		want    string
	}{
		"a section appended to applied": {
			applied: []string{"gcConfig", "xrayConfig"},
			want:    "descriptor/xrayConfig: applied, but the row is refused",
		},
		"an applied section's row marked refused": {
			rows: func(r map[string]inventoryRow) {
				row := r["descriptor/gcConfig"]
				row.Runtime = "refused"
				r["descriptor/gcConfig"] = row
			},
			want: "descriptor/gcConfig: applied, but the row is refused",
		},
		"a row for a section the schema file lacks": {
			rows: func(r map[string]inventoryRow) {
				r["descriptor/dateFormatX"] = inventoryRow{Subject: "descriptor/dateFormatX", Runtime: "refused"}
			},
			want: "descriptor/dateFormatX: row names no section or field of the schema file",
		},
		"a field of an applied section with no row": {
			rows: func(r map[string]inventoryRow) { delete(r, "descriptor/gcConfig.cronExp") },
			want: "descriptor/gcConfig.cronExp: field has no row",
		},
	} {
		t.Run(name, func(t *testing.T) {
			applied := []string{"gcConfig"}
			if tc.applied != nil {
				applied = tc.applied
			}
			rows := good()
			if tc.rows != nil {
				tc.rows(rows)
			}
			got := descriptorProblems(applied, schema, rows, root)
			if !slices.Contains(got, tc.want) {
				t.Errorf("problems %q do not contain %q", got, tc.want)
			}
		})
	}
}
