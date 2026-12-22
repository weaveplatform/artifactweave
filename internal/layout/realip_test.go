package layout

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// chiMiddleware is chi's middleware package, whose RealIP rewrites a
// request's RemoteAddr from X-Real-IP, True-Client-IP or X-Forwarded-For.
// HTTP SSO trusts the raw TCP peer (decision 10): with RealIP anywhere in
// the chain, any client could name a trusted proxy's address as its own and
// assert any user. The repository's own platform/httpkit/middleware, which
// the router imports as middleware, is another package and is not matched.
const chiMiddleware = "github.com/go-chi/chi/v5/middleware"

const realIPRule = "chi's middleware.RealIP lets a client choose its own peer address, " +
	"which HTTP SSO trusts; trust only Request.RemoteAddr"

// TestUnitNoRealIP: no non-test Go file under internal/ or cmd/ uses chi's
// middleware.RealIP.
func TestUnitNoRealIP(t *testing.T) {
	dir := repopath.Root(t)
	var problems []string
	for _, walkRoot := range []string{"internal", "cmd"} {
		err := fs.WalkDir(os.DirFS(dir), walkRoot, func(rel string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && repopath.SkipDir(dir, filepath.Join(dir, filepath.FromSlash(rel)), d):
				return fs.SkipDir
			case d.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go"):
				return nil
			}
			src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			found, err := realIPUses(rel, src)
			problems = append(problems, found...)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// TestUnitNoRealIPDetects runs the checker over sources that must and must
// not be flagged.
func TestUnitNoRealIPDetects(t *testing.T) {
	for _, c := range []struct {
		name, src string
		flagged   bool
	}{
		{"chi RealIP", `package x

import (
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func f(r chi.Router) { r.Use(middleware.RealIP) }
`, true},
		{"chi RealIP under another name", `package x

import chimw "github.com/go-chi/chi/v5/middleware"

var h = chimw.RealIP
`, true},
		{"chi middleware without RealIP", `package x

import "github.com/go-chi/chi/v5/middleware"

var h = middleware.RequestID
`, false},
		{"the repository's middleware and a local RealIP", `package x

import "github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"

func RealIP() {}

var h, g = middleware.RequestID, RealIP
`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			found, err := realIPUses("x.go", []byte(c.src))
			if err != nil {
				t.Fatal(err)
			}
			if flagged := len(found) > 0; flagged != c.flagged {
				t.Fatalf("flagged %v, want %v: %v", flagged, c.flagged, found)
			}
			if c.flagged && !strings.Contains(found[0], realIPRule) {
				t.Fatalf("the problem does not give the rule: %s", found[0])
			}
		})
	}
	if _, err := realIPUses("x.go", []byte("package")); err == nil {
		t.Fatal("an unparsable file passed")
	}
}

// realIPUses reports each selector RealIP on a name that file imports chi's
// middleware under.
func realIPUses(file string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var names []string
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || p != chiMiddleware {
			continue
		}
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names = append(names, name)
	}
	var problems []string
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "RealIP" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && slices.Contains(names, id.Name) {
			problems = append(problems, fmt.Sprintf("%s: uses %s.RealIP; %s", fset.Position(sel.Pos()), id.Name, realIPRule))
		}
		return true
	})
	return problems, nil
}
