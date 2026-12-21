package repo

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// inertFieldsPath is the inventory file whose repository rows say, for every
// field of Config, whether anything acts on it.
const inertFieldsPath = "docs/implementation/capability-inventory/inert-fields.json"

// repoDir is this package: a reader here only shapes the stored document or
// its reads, which is not an effect.
const repoDir = "internal/artifacts/api/repo/"

// inertRow is the part of an inert-fields.json row the check reads. The
// test decodes the file itself: an api package's test may not import the
// inventory library.
type inertRow struct {
	Subject string            `json:"subject"`
	Runtime string            `json:"runtime"`
	Attrs   map[string]string `json:"attrs"`
}

// inventoriedField is one name of the field universe: its JSON path, dotted
// for a nested field, and the Go name a reader selects.
type inventoriedField struct {
	path, goName string
}

// configFieldUniverse returns every field a repository document can carry:
// each JSON name of Config but "-", and the leaf fields of the nested
// objects as dotted paths. A nested type that decodes itself, FlexBool, is a
// value and not an object.
func configFieldUniverse() []inventoriedField {
	var out []inventoriedField
	var walk func(t reflect.Type, prefix string)
	walk = func(t reflect.Type, prefix string) {
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			ft := f.Type
			for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			path := prefix + name
			if prefix == "" {
				out = append(out, inventoriedField{path, f.Name})
			}
			nested := ft.Kind() == reflect.Struct && !reflect.PointerTo(ft).Implements(reflect.TypeFor[json.Unmarshaler]())
			if !nested {
				if prefix != "" {
					out = append(out, inventoriedField{path, f.Name})
				}
				continue
			}
			walk(ft, path+".")
		}
	}
	walk(reflect.TypeFor[Config](), "")
	return out
}

// The repository row forms: repository/<field path>, optionally scoped
// @<class> or @<class>/<package type>.
var classNames = []string{string(Local), string(Remote), string(Virtual), string(Federated)}

// inventoryProblems checks the repository rows against the field universe.
// root is the repository root that a reader's file is read from.
func inventoryProblems(fields []inventoriedField, rows []inertRow, root string) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	byPath := map[string]inventoriedField{}
	for _, f := range fields {
		byPath[f.path] = f
	}
	base := map[string]int{}
	for _, r := range rows {
		item, ok := strings.CutPrefix(r.Subject, "repository/")
		if !ok {
			continue
		}
		name, scope, scoped := strings.Cut(item, "@")
		field, known := byPath[name]
		if !known {
			report("%s: %s is not a field of repo.Config", r.Subject, name)
			continue
		}
		if scoped {
			class, typ, typed := strings.Cut(scope, "/")
			if !slices.Contains(classNames, class) {
				report("%s: scope class %q is not local, remote, virtual or federated", r.Subject, class)
			}
			if typed && !slices.Contains(packageTypes, PackageType(typ)) {
				report("%s: scope package type %q is not a registered package type", r.Subject, typ)
			}
			continue
		}
		base[name]++
		if r.Runtime == "delivered" {
			if problem := readerProblem(field, r, root); problem != "" {
				report("%s: %s", r.Subject, problem)
			}
		}
	}
	for _, f := range fields {
		switch base[f.path] {
		case 1:
		case 0:
			report("repository/%s: field %s has no row in %s", f.path, f.path, inertFieldsPath)
		default:
			report("repository/%s: field %s has %d base rows", f.path, f.path, base[f.path])
		}
	}
	return problems
}

// readerProblem checks a delivered row's reader: <Go file>#<symbol>. A field
// the code derives names the deriving function, which may be in this
// package. Any other reader lies outside it, and the symbol selects the
// field's Go name or holds its JSON name as a string. The check is weak on
// purpose: it stops a row naming a reader that was renamed or deleted, and
// the row's evidence is the behavioural proof.
func readerProblem(f inventoriedField, r inertRow, root string) string {
	reader := r.Attrs["reader"]
	file, symbol, ok := strings.Cut(reader, "#")
	if !ok || !strings.HasSuffix(file, ".go") || symbol == "" {
		return fmt.Sprintf("reader %q is not <Go file>#<symbol>", reader)
	}
	derived := r.Attrs["disposition"] == "derived"
	if !derived && strings.HasPrefix(file, repoDir) {
		return fmt.Sprintf("reader %s is in the repo package, whose reads and defaults are not an effect", file)
	}
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		return fmt.Sprintf("reader file %s cannot be read", file)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Sprintf("reader file %s does not parse", file)
	}
	decl := declaration(parsed, symbol)
	if decl == nil {
		return fmt.Sprintf("reader file %s does not declare %s", file, symbol)
	}
	if derived {
		return ""
	}
	jsonName := f.path[strings.LastIndex(f.path, ".")+1:]
	found := false
	ast.Inspect(decl, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			found = found || x.Sel.Name == f.goName
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok {
				found = found || id.Name == f.goName
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				s, err := strconv.Unquote(x.Value)
				found = found || (err == nil && s == jsonName)
			}
		}
		return !found
	})
	if !found {
		return fmt.Sprintf("reader %s does not select .%s or name %q", reader, f.goName, jsonName)
	}
	return ""
}

// declaration returns the top-level function or method the symbol names:
// Func, or (Recv).Method with the receiver's type name.
func declaration(file *ast.File, symbol string) *ast.FuncDecl {
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			t := fn.Recv.List[0].Type
			if star, ok := t.(*ast.StarExpr); ok {
				t = star.X
			}
			if index, ok := t.(*ast.IndexExpr); ok {
				t = index.X
			}
			if id, ok := t.(*ast.Ident); ok {
				name = "(" + id.Name + ")." + name
			}
		}
		if name == symbol {
			return fn
		}
	}
	return nil
}

// TestUnitEveryConfigFieldIsInventoried holds the repository rows of the
// capability inventory to Config: a field cannot be added without a row
// that says whether anything acts on it, and a delivered row names a reader
// outside this package.
func TestUnitEveryConfigFieldIsInventoried(t *testing.T) {
	t.Run("rejects", testInventoryRejects)
	var file struct {
		Rows []inertRow `json:"rows"`
	}
	if err := json.Unmarshal(repopath.Read(t, inertFieldsPath), &file); err != nil {
		t.Fatalf("%s: %v", inertFieldsPath, err)
	}
	fields := configFieldUniverse()
	for _, p := range inventoryProblems(fields, file.Rows, repopath.Root(t)) {
		t.Error(p)
	}
	var delivered, inert, scoped int
	for _, r := range file.Rows {
		item, ok := strings.CutPrefix(r.Subject, "repository/")
		switch {
		case !ok:
		case strings.Contains(item, "@"):
			scoped++
		case r.Runtime == "delivered":
			delivered++
		default:
			inert++
		}
	}
	t.Logf("fields=%d delivered=%d inert_base=%d scoped=%d", len(fields), delivered, inert, scoped)
	if len(fields) != 155 {
		t.Errorf("%d fields, want 155: a change to Config's nested objects changes this count", len(fields))
	}
}

// testInventoryRejects runs the check over synthetic input: each case must
// be a problem that names its item.
func testInventoryRejects(t *testing.T) {
	root := t.TempDir()
	reader := "internal/artifacts/core/remote/reader.go"
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(filepath.Dir(reader))), 0o750); err != nil {
		t.Fatal(err)
	}
	src := "package remote\n\nfunc fresh(c Config) bool { return c.Offline != nil }\n\nfunc other() {}\n"
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(reader)), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	fields := []inventoriedField{{"offline", "Offline"}}
	good := []inertRow{{
		Subject: "repository/offline", Runtime: "delivered",
		Attrs: map[string]string{"reader": reader + "#fresh"},
	}}
	if got := inventoryProblems(fields, good, root); len(got) != 0 {
		t.Fatalf("a complete inventory has problems: %q", got)
	}
	for _, tc := range []struct {
		name   string
		fields []inventoriedField
		rows   func() []inertRow
		want   string
	}{
		{
			name:   "a field with no row",
			fields: append(slices.Clone(fields), inventoriedField{"hardFail", "HardFail"}),
			rows:   func() []inertRow { return good },
			want:   "field hardFail has no row",
		},
		{
			name: "a row for a name that is not a field",
			rows: func() []inertRow {
				return append(slices.Clone(good), inertRow{Subject: "repository/softFail", Runtime: "inert"})
			},
			want: "repository/softFail: softFail is not a field",
		},
		{
			name: "a reader that does not select the field",
			rows: func() []inertRow {
				return []inertRow{{Subject: "repository/offline", Runtime: "delivered", Attrs: map[string]string{"reader": reader + "#other"}}}
			},
			want: "does not select .Offline",
		},
		{
			name: "a reader symbol the file does not declare",
			rows: func() []inertRow {
				return []inertRow{{Subject: "repository/offline", Runtime: "delivered", Attrs: map[string]string{"reader": reader + "#stale"}}}
			},
			want: "does not declare stale",
		},
		{
			name: "a scoped row with an unknown class",
			rows: func() []inertRow {
				return append(slices.Clone(good), inertRow{Subject: "repository/offline@edge/docker", Runtime: "inert"})
			},
			want: `repository/offline@edge/docker: scope class "edge"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.fields
			if in == nil {
				in = fields
			}
			got := inventoryProblems(in, tc.rows(), root)
			if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("no problem contains %q; got %q", tc.want, got)
			}
		})
	}
}
