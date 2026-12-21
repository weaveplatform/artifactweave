package capabilityguard

import (
	"encoding/json"
	"errors"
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

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// The item kinds of the gap guard, as a problem names them.
const (
	LabelStub            = "stub"
	LabelProductRefusal  = "product refusal"
	LabelProductAbsence  = "product absence"
	LabelMissingRoute    = "missing route"
	LabelParityException = "parity exception"
	LabelRefusalSite     = "refusal site"
)

// The inventory kinds whose rows the gap guard asks for. They repeat names of
// capabilityinventory.Kinds; TestUnitGapItemsReadEverySource fails when one is
// not registered there.
const (
	kindOperation       = "operation"
	kindRefusal         = "refusal"
	kindParityException = "parity-exception"
)

// The sources of the gap guard, as slash-separated repository paths.
const (
	// LedgerPath is the API ledger. TestAccAPIReliabilityLedger keeps it
	// equal to what the router serves, which is why the guard may trust it.
	LedgerPath = "docs/research/api-reliability/operations.json"
	// BaselinePath is the parity baseline.
	BaselinePath = "api/parity-baseline.json"
)

const (
	// stubState begins the ledger state of an operation that answers the
	// generated or hand-written 501.
	stubState = "stub"
	// The ledger names a handler "<file>: <function>". These two are the
	// handlers of the block "Products artifactweave does not implement" in
	// internal/app/router.go. The ledger's own state for their rows is
	// "partial", so the handler is the only way to tell them.
	notSupportedHandler = "internal/app.notSupported.func1"
	notFoundHandler     = "internal/app.notFound"

	apierrorImport = "github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	httpImport     = "net/http"
	// appDir is the one package whose helpers answer 501 without naming
	// apierror or the status at the call site.
	appDir = "internal/app"
)

// sourceRoots are the directories whose Go files are production source.
var sourceRoots = []string{"cmd", "internal", "pkg"}

// skippedDirs hold Go files that are not hand-written production code:
// generated servers and clients, where every operation looks like a stub, and
// the developer tools, which name the 501 only to look for it.
var skippedDirs = []string{"internal/platform/gen", "internal/devtools"}

// notRefusals lists the subjects that declare or forward the 501 and are not
// refusals themselves, each with the reason. An entry that matches no subject
// the detector reports fails TestUnitGapGuardPassesOnTheRepository, so a
// renamed helper cannot leave a dead exclusion behind.
var notRefusals = map[string]string{
	"internal/platform/httpkit/apierror/apierror.go#package":      "declares ErrNotImplemented, the variable every use refers to",
	"internal/platform/httpkit/apierror/apierror.go#NotSupported": "the constructor; its callers are the refusals",
	"internal/platform/httpkit/apierror/apierror.go#defaultCode":  "maps the status to the code UNSUPPORTED",
	"internal/app/router.go#notSupported":                         "the helper; its call sites are the items",
	"internal/app/router.go#handwrittenStub":                      "the helper; its call sites are the items",
	// A 501 an upstream sent, or one built for an upstream's failure, is
	// not artifactweave declining anything (INV-03, #2556).
	"internal/artifacts/adapters/http/pkgroute/source.go#SourceError":                "maps a source's unsupported answer to the status",
	"internal/artifacts/adapters/upstream/client.go#(*Client).fetch":                 "reads the status an upstream sent to choose a fallback request",
	"internal/artifacts/core/remote/discovery.go#discoveryMappingError":              "builds the error for an upstream protocol failure",
	"internal/artifacts/ecosystem/docker/remote_probe.go#(*RegistryContent).Missing": "reads the status an upstream registry sent",
}

var (
	errNoRoutes  = errors.New("holds no route, which a truncated read would look like")
	errNotSource = errors.New("is not a directory of Go source")
)

// Item is one place where artifactweave answers "not here", or one unit of a
// surface a guard requires a row for.
type Item struct {
	// Label is the item kind for messages, such as "stub" or "refusal site".
	Label string
	// RowKind is the inventory kind of the row the item needs.
	RowKind string
	// Subject is the row subject alone, without the kind.
	Subject string
	// Runtimes holds the runtime values the row may have; empty means any
	// value the schema allows.
	Runtimes []string
	// Where is the source file and, where there is one, the line, for the
	// message.
	Where string
}

// Key returns "<kind> <subject>", the form of a list key and of Unmapped's
// output. Subjects hold spaces, braces and colons: keys are compared as exact
// strings and never normalised.
func (it Item) Key() string { return it.RowKind + " " + it.Subject }

// GapItems computes the gap guard's live set from the files under root: the
// API ledger, the parity baseline and the hand-written production Go source.
// The items come in the order of the sources: stubs, product refusals and
// product absences in the ledger's order, missing routes in the baseline's,
// parity exceptions by key, and refusal sites by file and position.
func GapItems(root string) ([]Item, error) {
	items, err := ledgerItems(root)
	if err != nil {
		return nil, err
	}
	parity, err := baselineItems(root)
	if err != nil {
		return nil, err
	}
	sites, err := refusalSites(root)
	if err != nil {
		return nil, err
	}
	items = append(items, parity...)
	for _, site := range sites {
		if _, excluded := notRefusals[site.Subject]; !excluded {
			items = append(items, site)
		}
	}
	return items, nil
}

// pathUnder returns the file at the slash-separated path rel under root.
func pathUnder(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }

// readJSON decodes the file at the slash-separated path rel under root.
func readJSON(root, rel string, v any) error {
	data, err := os.ReadFile(pathUnder(root, rel))
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	return nil
}

func ledgerItems(root string) ([]Item, error) {
	var rows []struct {
		Route   string `json:"route"`
		Spec    string `json:"spec"`
		State   string `json:"state"`
		Handler string `json:"handler"`
	}
	if err := readJSON(root, LedgerPath, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: %w", LedgerPath, errNoRoutes)
	}
	// A spec operation in a stub state is also served under its second chi
	// pattern, a ledger row with no spec. That row is a binding to the
	// operation's own row, which stays stub and holds the 501 to a gap.
	stubPatterns := map[string]bool{}
	for _, r := range rows {
		if r.Spec == "" || !strings.HasPrefix(r.State, stubState) {
			continue
		}
		method, path, _ := strings.Cut(r.Route, " ")
		for _, pattern := range httpkit.ChiPatterns(path) {
			stubPatterns[method+" "+pattern+"\x00"+r.State] = true
		}
	}
	var stubs, refusals, absences []Item
	for _, r := range rows {
		item := Item{RowKind: kindOperation, Subject: r.Route, Where: LedgerPath}
		switch {
		case strings.HasPrefix(r.State, stubState):
			item.Label, item.Runtimes = LabelStub, []string{capabilityinventory.RuntimeStub}
			if r.Spec == "" && stubPatterns[r.Route+"\x00"+r.State] {
				item.Runtimes = append(item.Runtimes, capabilityinventory.RuntimeBinding)
			}
			stubs = append(stubs, item)
		case strings.HasSuffix(r.Handler, notSupportedHandler):
			item.Label, item.Runtimes = LabelProductRefusal, []string{capabilityinventory.RuntimeRefused}
			refusals = append(refusals, item)
		case strings.HasSuffix(r.Handler, notFoundHandler):
			item.Label, item.Runtimes = LabelProductAbsence, []string{capabilityinventory.RuntimeAbsent}
			absences = append(absences, item)
		}
	}
	return slices.Concat(stubs, refusals, absences), nil
}

func baselineItems(root string) ([]Item, error) {
	// The baseline is decoded here and not through specoracle.ReadBaseline,
	// which reads a missing file as an empty baseline: for this guard that
	// would be a live set with no parity item, and a pass.
	var baseline struct {
		Missing   []string            `json:"missing"`
		Divergent map[string][]string `json:"divergent"`
	}
	if err := readJSON(root, BaselinePath, &baseline); err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(baseline.Missing)+len(baseline.Divergent))
	for _, key := range baseline.Missing {
		items = append(items, Item{Label: LabelMissingRoute, RowKind: kindOperation, Subject: key, Where: BaselinePath})
	}
	keys := make([]string, 0, len(baseline.Divergent))
	for key := range baseline.Divergent {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		for _, finding := range baseline.Divergent[key] {
			items = append(items, Item{
				Label:   LabelParityException,
				RowKind: kindParityException,
				Subject: key + " :: " + finding,
				Where:   BaselinePath,
			})
		}
	}
	return items, nil
}

// refusalSites returns one item for each top-level function or method, and
// one per file for its package-level var and const declarations, that names
// the 501 in hand-written production Go source under root. The exclusion
// table notRefusals is not applied here.
func refusalSites(root string) ([]Item, error) {
	var items []Item
	for _, top := range sourceRoots {
		dir := filepath.Join(root, top)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			// A missing source directory would shrink the live set without a
			// word, so it is an error and not zero items.
			return nil, fmt.Errorf("%s: %w", top, errNotSource)
		}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return fmt.Errorf("name %s inside the repository: %w", p, err)
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				// Go ignores testdata, and so does this scan: a fixture is
				// not something the server answers.
				if d.Name() == "testdata" || slices.Contains(skippedDirs, rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || strings.HasSuffix(rel, ".gen.go") {
				return nil
			}
			sites, err := fileSites(p, rel)
			if err != nil {
				return err
			}
			items = append(items, sites...)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan %s for refusals: %w", top, err)
		}
	}
	return items, nil
}

// fileSites returns the refusal sites of one Go file, in declaration order.
func fileSites(file, rel string) ([]Item, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	m := matcher{inApp: path.Dir(rel) == appDir}
	for _, imp := range parsed.Imports {
		// The import path decides, not the name the file gives it, so an
		// aliased import still counts.
		switch p, _ := strconv.Unquote(imp.Path.Value); p {
		case apierrorImport:
			m.apierror = localName(imp, "apierror")
		case httpImport:
			m.http = localName(imp, "http")
		}
	}
	var items []Item
	seen := map[string]bool{}
	for _, decl := range parsed.Decls {
		var name string
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name = funcName(d)
		case *ast.GenDecl:
			if d.Tok != token.VAR && d.Tok != token.CONST {
				continue
			}
			name = "package"
		}
		pos := m.find(decl)
		// A subject names a function, not a line: a second 501 in it, or a
		// second init, is the same site.
		if !pos.IsValid() || seen[name] {
			continue
		}
		seen[name] = true
		items = append(items, Item{
			Label:   LabelRefusalSite,
			RowKind: kindRefusal,
			Subject: rel + "#" + name,
			Runtimes: []string{
				capabilityinventory.RuntimeRefused,
				capabilityinventory.RuntimeDelivered,
				capabilityinventory.RuntimeBinding,
			},
			Where: rel + ":" + strconv.Itoa(fset.Position(pos).Line),
		})
	}
	return items, nil
}

// localName returns the name a file refers to an import by, empty for a
// blank or dot import, which a selector cannot name.
func localName(imp *ast.ImportSpec, fallback string) string {
	switch {
	case imp.Name == nil:
		return fallback
	case imp.Name.Name == "_" || imp.Name.Name == ".":
		return ""
	}
	return imp.Name.Name
}

// funcName writes a function as the refusal kind's subject does: Func, or
// (Recv).Method with the receiver's star and without its type parameters.
func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	star := ""
	expr := d.Recv.List[0].Type
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			star, expr = "*", t.X
			continue
		case *ast.IndexExpr:
			expr = t.X
			continue
		case *ast.IndexListExpr:
			expr = t.X
			continue
		case *ast.Ident:
			return "(" + star + t.Name + ")." + d.Name.Name
		}
		return "(" + star + ")." + d.Name.Name
	}
}

// matcher finds a file's references to the 501.
type matcher struct {
	// apierror and http are the names the file imports the two packages by;
	// empty when it does not.
	apierror, http string
	// inApp says the file is in internal/app, where the helpers notSupported
	// and handwrittenStub answer 501 for the caller.
	inApp bool
}

// find returns the position of the first reference under node, or
// token.NoPos.
func (m matcher) find(node ast.Node) token.Pos {
	found := token.NoPos
	ast.Inspect(node, func(n ast.Node) bool {
		if found.IsValid() {
			return false
		}
		switch e := n.(type) {
		case *ast.SelectorExpr:
			pkg, ok := e.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch {
			case m.apierror != "" && pkg.Name == m.apierror && (e.Sel.Name == "ErrNotImplemented" || e.Sel.Name == "NotSupported"),
				m.http != "" && pkg.Name == m.http && e.Sel.Name == "StatusNotImplemented":
				found = e.Pos()
			}
		case *ast.CallExpr:
			if fn, ok := e.Fun.(*ast.Ident); ok && m.inApp && (fn.Name == "notSupported" || fn.Name == "handwrittenStub") {
				found = e.Pos()
			}
		}
		return !found.IsValid()
	})
	return found
}
