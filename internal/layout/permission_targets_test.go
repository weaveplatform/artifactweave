package layout

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const permissionTargetRule = "a permission target written out from a repository's key and class leaves out " +
	"Withheld, so it would hand out the cached files of a project-scoped remote whose share is gone (#487); " +
	"name the configuration with artifacts/core/port.Target"

// permissionTargetExempt are the artifacts module's files that write a
// target out from something other than a configuration, each with why that
// discloses nothing.
var permissionTargetExempt = map[string]string{
	"internal/artifacts/core/port/target.go":     "port.Target itself",
	"internal/artifacts/core/pull/runtime.go":    "asked before the configuration is opened, whose Withheld it then checks",
	"internal/artifacts/core/removal/removal.go": "asks for Delete alone, which Withheld takes from no one, before the configuration is read",
	"internal/artifacts/core/transfer/source.go": "a content source is a local repository; any other class is refused",
}

// TestUnitPermissionTargetsComeFromTheConfiguration: in the artifacts
// module only port.Target turns a repository into a permission target. A
// target whose class is the constant repo.Local is a repository that is no
// remote, such as a build-info one, and may be written out.
func TestUnitPermissionTargetsComeFromTheConfiguration(t *testing.T) {
	dir := repopath.Root(t)
	used := map[string]bool{}
	err := fs.WalkDir(os.DirFS(dir), "internal/artifacts", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return err
		}
		src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		found, err := writtenTargets(rel, src)
		if len(found) > 0 && permissionTargetExempt[rel] != "" {
			used[rel] = true
			return err
		}
		for _, p := range found {
			t.Error(p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for file := range permissionTargetExempt {
		if !used[file] {
			t.Errorf("unused exemption %s: it writes no target out; remove it", file)
		}
	}
}

// writtenTargets reports each literal of access/api's Repo in file whose
// Class is not the constant repo.Local. An empty literal names no
// repository and is not reported.
func writtenTargets(file string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	imports := importNames(f)
	var problems []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || len(lit.Elts) == 0 {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Repo" {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || imports[x.Name] != modulePath+"/"+root+"/access/api" {
			return true
		}
		if !slices.ContainsFunc(lit.Elts, localClass) {
			problems = append(problems, fset.Position(lit.Pos()).String()+": "+permissionTargetRule)
		}
		return true
	})
	return problems, nil
}

// localClass reports whether e is the element Class: string(repo.Local).
func localClass(e ast.Expr) bool {
	kv, ok := e.(*ast.KeyValueExpr)
	if !ok {
		return false
	}
	key, ok := kv.Key.(*ast.Ident)
	call, isCall := kv.Value.(*ast.CallExpr)
	if !ok || key.Name != "Class" || !isCall || len(call.Args) != 1 {
		return false
	}
	class, ok := call.Args[0].(*ast.SelectorExpr)
	return ok && class.Sel.Name == "Local"
}

// TestUnitPermissionTargetRuleDetectsViolations runs the checker over
// sources that must and must not be flagged.
func TestUnitPermissionTargetRuleDetectsViolations(t *testing.T) {
	const header = `package x

import (
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

`
	for name, c := range map[string]struct {
		src     string
		flagged bool
	}{
		"from a configuration":  {`func f(c repo.Config) accessapi.Repo { return accessapi.Repo{Key: c.Key, Class: string(c.Class)} }`, true},
		"without a class":       {`func f(k string) accessapi.Repo { return accessapi.Repo{Key: k} }`, true},
		"by position":           {`func f(k, c string) accessapi.Repo { return accessapi.Repo{k, c, false} }`, true},
		"a local repository":    {`func f(k string) accessapi.Repo { return accessapi.Repo{Key: k, Class: string(repo.Local)} }`, false},
		"no repository":         {`var none = accessapi.Repo{}`, false},
		"another type's target": {`var c = repo.Config{Key: "a"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			found, err := writtenTargets("x.go", []byte(header+c.src))
			if err != nil {
				t.Fatal(err)
			}
			if flagged := len(found) > 0; flagged != c.flagged {
				t.Fatalf("flagged %v, want %v: %v", flagged, c.flagged, found)
			}
		})
	}
	if _, err := writtenTargets("x.go", []byte("package")); err == nil {
		t.Fatal("an unparsable file passed")
	}
}
