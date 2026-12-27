package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"testing"
)

// contractBudgetMinutes is the accept-go -timeout the adapter's package was
// measured under. The -timeout has been raised since for test/server/access
// (#2731, #2750), and a bound that followed it would accept the slow store
// factory this test exists to refuse: 900s is only 60% of 25 minutes.
const contractBudgetMinutes = 15

// acceptGoTimeout finds the -timeout of the accept-go target's TestAcc run,
// the deadline each package of "Go acceptance tests (Linux packages)" has.
var acceptGoTimeout = regexp.MustCompile(`(?m)^accept-go:[^\n]*\n(?:\t[^\n]*\n)*?\t\$\(GO\) test -timeout=(\d+)m [^\n]*-run '\$\(ACC_RUN\)'`)

// TestUnitPostgresAdapterContractWithinItsTimeout: the PostgreSQL adapter's
// TestAccContract is nearly all of internal/app/adapters/sql/postgres's time
// (184.1s of 196.3s locally), and that time follows how its store factory
// gets a database. The factory's sqltest helper is read from the source and
// its measured worst case on the packages job must stay at most 75% of
// contractBudgetMinutes, or of the accept-go -timeout if that is ever lower,
// so a slow runner still finishes.
//
// ScratchDSN gives every one of the contract's 222 top-level cases, and the
// subtests that ask for a store of their own, an empty schema that Open
// migrates through all 78 PostgreSQL migrations: 0.70s a store against the
// shared server, the least any case took was 0.43s. The package took 666.9s
// on #2586 (job 156253564340) and timed out at 900.257s on #2587 (job
// 156292190663) (#2588).
//
// Template migrates one database and gives each store a copy of it, 0.08s a
// store. The seven slowest cases took 7.74s locally where they had taken
// 41.99s, 18%; 18% of the timed-out run is the projection below until the
// pull request's own run measures it.
func TestUnitPostgresAdapterContractWithinItsTimeout(t *testing.T) {
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := acceptGoTimeout.FindSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile's accept-go target has no go test -timeout=<n>m run of $(ACC_RUN)")
	}
	minutes, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	minutes = min(minutes, contractBudgetMinutes)
	timeout := float64(minutes * 60)
	// Worst case seconds on the packages job by the helper the factory calls.
	worst := map[string]float64{
		"ScratchDSN": 900.257, // timed out, so at least this
		"Template":   123.202, // #2589 job 156368616943
	}
	helpers := contractStoreHelpers(t, "../../internal/app/adapters/sql/postgres/postgres_test.go")
	var known []string
	for _, h := range helpers {
		if _, ok := worst[h]; ok {
			known = append(known, h)
		}
	}
	if len(known) != 1 {
		t.Fatalf("TestAccContract calls sqltest helpers %v, want exactly one of the measured ones; "+
			"measure the package on the packages job and record its worst case", helpers)
	}
	got := worst[known[0]]
	if got > 0.75*timeout {
		t.Errorf("TestAccContract's stores come from sqltest.%s: worst case %.1fs is %.0f%% of its %dm budget, want at most 75%%",
			known[0], got, 100*got/timeout, minutes)
	}
}

// contractStoreHelpers returns the names of the platform sqltest functions
// that TestAccContract in path calls, sorted.
func contractStoreHelpers(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	alias := ""
	for _, imp := range f.Imports {
		if imp.Path.Value == `"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"` && imp.Name != nil {
			alias = imp.Name.Name
		}
	}
	if alias == "" {
		alias = "sqltest"
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "TestAccContract" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, isIdent := sel.X.(*ast.Ident); isIdent && id.Name == alias && !slices.Contains(names, sel.Sel.Name) {
				names = append(names, sel.Sel.Name)
			}
			return true
		})
	}
	if names == nil {
		t.Fatalf("%s has no TestAccContract calling the platform sqltest package", path)
	}
	slices.Sort(names)
	return names
}
