package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// The files the capability inventory's operation rows are joined to. The
// ledger is read as committed and never recomputed here:
// TestAccAPIReliabilityLedger already fails when the committed file is stale.
const (
	capInvDir        = "docs/implementation/capability-inventory"
	capInvLedger     = "docs/research/api-reliability/operations.json"
	capInvCatalogue  = "api/oracle-inventory.json"
	capInvBaseline   = "api/parity-baseline.json"
	capInvKind       = "operation"
	capInvOriginAttr = "origin"
	capInvOracle     = "oracle"
)

// The ledger states of a spec operation, as apiReviewOperation.State spells
// them.
const (
	ledgerImplemented = "implemented"
	ledgerOverride    = "partial: handwritten override of generated operation"
	ledgerNative      = "partial: native dispatch; supported modes follow the contract"
	ledgerLimited     = "partial: handler enforces the contract's limitations"
	ledgerStub        = "stub: 501"
)

// capInvLedgerRow is the part of a ledger row the join reads.
type capInvLedgerRow struct {
	Route       string `json:"route"`
	Spec        string `json:"spec"`
	OperationID string `json:"operation_id"`
	State       string `json:"state"`
	Handler     string `json:"handler"`
}

// capInvSources are the three committed sources and the inventory's rows.
type capInvSources struct {
	ledger []capInvLedgerRow
	// catalogue holds every key of JFrog's catalogue; divergent the keys the
	// parity baseline has findings for, and missing its missing keys.
	catalogue map[string]bool
	divergent map[string]bool
	missing   []string
	inv       capabilityinventory.Inventory
	rows      map[string]capabilityinventory.Row
}

// capInvRead decodes a committed file. A missing source is a failure, never
// a skip: a join against nothing would pass.
func capInvRead(t *testing.T, root, rel string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

func capInvLoad(t *testing.T) capInvSources {
	t.Helper()
	root := repopath.Root(t)
	src := capInvSources{catalogue: map[string]bool{}, divergent: map[string]bool{}, rows: map[string]capabilityinventory.Row{}}
	capInvRead(t, root, capInvLedger, &src.ledger)
	var catalogue struct {
		Operations []struct {
			Key string `json:"key"`
		} `json:"operations"`
	}
	capInvRead(t, root, capInvCatalogue, &catalogue)
	for _, op := range catalogue.Operations {
		src.catalogue[op.Key] = true
	}
	var baseline struct {
		Missing   []string            `json:"missing"`
		Divergent map[string][]string `json:"divergent"`
	}
	capInvRead(t, root, capInvBaseline, &baseline)
	src.missing = baseline.Missing
	for key := range baseline.Divergent {
		src.divergent[key] = true
	}
	if len(src.ledger) == 0 || len(src.catalogue) == 0 {
		t.Fatalf("the ledger has %d rows and the catalogue %d keys; neither may be empty", len(src.ledger), len(src.catalogue))
	}
	var problems []capabilityinventory.Problem
	src.inv, problems = capabilityinventory.Load(filepath.Join(root, filepath.FromSlash(capInvDir)))
	for _, p := range problems {
		t.Errorf("capability inventory: %s", p)
	}
	for _, r := range src.inv.Files[capInvKind].Rows {
		src.rows[r.Subject] = r
	}
	return src
}

// capInvOracleKey is the catalogue's form of a ledger route: the method and
// the path with every parameter written {}.
func capInvOracleKey(route string) string {
	method, path, _ := strings.Cut(route, " ")
	return method + " " + specoracle.NormalisePath(path)
}

// capInvTestAnchor reports whether the row names a scenario or a test
// function: evidence the ledger's word cannot stand in for.
func capInvTestAnchor(r capabilityinventory.Row) bool {
	return slices.ContainsFunc(r.Evidence, func(e capabilityinventory.Evidence) bool {
		return strings.HasSuffix(e.Path, ".feature") || strings.HasSuffix(e.Path, "_test.go")
	})
}

// capInvRuntimeAllowed is J5 for a spec row: the runtime values a ledger
// state allows, and whether delivered then needs a scenario or test anchor
// because no generated handler vouches for the operation.
func capInvRuntimeAllowed(state string) (allowed []string, anchored bool) {
	switch state {
	case ledgerImplemented, ledgerOverride:
		return []string{capabilityinventory.RuntimeDelivered, capabilityinventory.RuntimePartial}, false
	case ledgerNative:
		return []string{capabilityinventory.RuntimeDelivered, capabilityinventory.RuntimePartial}, true
	case ledgerLimited:
		return []string{capabilityinventory.RuntimePartial}, false
	case ledgerStub:
		return []string{capabilityinventory.RuntimeStub}, false
	}
	return nil, false
}

// The handlers of the block "Products artifactweave does not implement" in
// router.go, as the ledger names them: K2 fixes the runtime of their rows.
const (
	capInvNotSupported = "internal/app.notSupported.func1"
	capInvNotFound     = "internal/app.notFound"
)

// capInvAliases returns, for a ledger row without a spec, the routes of the
// spec operations it is a second chi pattern of: same method, and the row's
// pattern is one of httpkit.ChiPatterns of the spec path with its server
// prefix.
func capInvAliases(ledger []capInvLedgerRow) map[string][]string {
	patterns := map[string][]string{}
	for _, op := range ledger {
		if op.Spec == "" {
			continue
		}
		method, path, _ := strings.Cut(op.Route, " ")
		for _, pattern := range httpkit.ChiPatterns(path) {
			key := method + " " + pattern
			patterns[key] = append(patterns[key], op.Route)
		}
	}
	aliases := map[string][]string{}
	for _, op := range ledger {
		if op.Spec == "" && len(patterns[op.Route]) != 0 {
			aliases[op.Route] = slices.Sorted(slices.Values(patterns[op.Route]))
		}
	}
	return aliases
}

// capInvHandwrittenRow applies K1 to K5 to the row of a ledger row that no
// spec declares. aliases holds the spec operations the route is a second
// pattern of.
func capInvHandwrittenRow(t *testing.T, op capInvLedgerRow, aliases []string, row capabilityinventory.Row) {
	t.Helper()
	for name, want := range map[string]string{"ledger_state": op.State, "handler": op.Handler} {
		if got := row.Attrs[name]; got != want {
			t.Errorf("K1: %s: attrs.%s = %q, the ledger has %q", op.Route, name, got, want)
		}
	}
	fixed := ""
	switch {
	case strings.HasSuffix(op.Handler, capInvNotSupported):
		fixed = capabilityinventory.RuntimeRefused
	case strings.HasSuffix(op.Handler, capInvNotFound):
		fixed = capabilityinventory.RuntimeAbsent
	case op.State == ledgerStub:
		fixed = capabilityinventory.RuntimeStub
	}
	var operations, formats int
	for _, ref := range row.CoveredBy {
		switch kind, _, _ := strings.Cut(ref, " "); kind {
		case capInvKind:
			operations++
		case "format-class":
			formats++
		default:
			t.Errorf("K4: %s: covered_by %q is neither an operation nor a format-class reference", op.Route, ref)
		}
	}
	if operations != 0 && formats != 0 {
		t.Errorf("K4: %s: covered_by mixes operation and format-class references", op.Route)
	}
	switch {
	case len(aliases) != 0:
		// K4 wins over K2: the spec operation's own row states the answer.
		want := make([]string, len(aliases))
		for i, route := range aliases {
			want[i] = capInvKind + " " + route
		}
		if row.Runtime != capabilityinventory.RuntimeBinding || !slices.Equal(row.CoveredBy, want) {
			t.Errorf("K4: %s is a second chi pattern of %v and must be a binding to it, whatever its handler %q; it is %q covered by %v",
				op.Route, aliases, op.Handler, row.Runtime, row.CoveredBy)
		}
	case operations != 0:
		t.Errorf("K4: %s: covered_by %v names an operation this route is not a chi pattern of", op.Route, row.CoveredBy)
	case fixed != "":
		if row.Runtime != fixed {
			t.Errorf("K2: %s: runtime %q, the handler %q in ledger state %q fixes %q", op.Route, row.Runtime, op.Handler, op.State, fixed)
		}
	default:
		allowed := []string{capabilityinventory.RuntimeBinding, capabilityinventory.RuntimeDelivered, capabilityinventory.RuntimePartial}
		if !slices.Contains(allowed, row.Runtime) {
			t.Errorf("K3: %s: runtime %q; a hand-written-only route is %v", op.Route, row.Runtime, allowed)
		}
	}
	if row.Runtime == capabilityinventory.RuntimeDelivered && !capInvTestAnchor(row) {
		t.Errorf("K5: %s: delivered needs a scenario or TestAcc anchor; the ledger does not vouch for a hand-written-only route", op.Route)
	}
	if row.Runtime == capabilityinventory.RuntimePartial && row.Gap == "" {
		t.Errorf("K6: %s is partial and cites no gap", op.Route)
	}
}

// TestAccCapabilityInventoryOperations holds the operation rows of the
// capability inventory to the committed API ledger and to JFrog's catalogue:
// every operation a contract names and every route the router serves has one
// row, the row's runtime never contradicts the ledger, and no row outlives
// its operation.
func TestAccCapabilityInventoryOperations(t *testing.T) {
	src := capInvLoad(t)
	known := map[string]bool{}
	specKeys := map[string]bool{}
	aliases := capInvAliases(src.ledger)
	specified, handwritten := 0, 0
	for _, op := range src.ledger {
		if op.Spec == "" {
			handwritten++
			known[op.Route] = true
			row, found := src.rows[op.Route]
			if !found {
				t.Errorf("K1: %s (%s) is served by the router, declared by no spec, and has no operation row", op.Route, op.Handler)
				continue
			}
			capInvHandwrittenRow(t, op, aliases[op.Route], row)
			continue
		}
		specified++
		known[op.Route] = true
		key := capInvOracleKey(op.Route)
		specKeys[key] = true
		row, found := src.rows[op.Route]
		if !found {
			t.Errorf("J1: %s (%s %s) has no operation row", op.Route, op.Spec, op.OperationID)
			continue
		}
		capInvSpecRow(t, src, op, key, row)
	}
	oracleOnly := 0
	for _, key := range slices.Sorted(mapKeys(src.catalogue)) {
		if specKeys[key] {
			continue
		}
		oracleOnly++
		known[key] = true
		row, found := src.rows[key]
		if !found {
			t.Errorf("J3: catalogue key %s is declared by no spec and has no operation row", key)
			continue
		}
		capInvOracleRow(t, key, row)
	}
	for _, subject := range slices.Sorted(mapKeys(src.rows)) {
		row := src.rows[subject]
		// A research row (INV-10, #2553) holds an operation that JFrog's
		// documentation, release notes or client source show and that
		// neither the ledger nor the catalogue knows.
		if !known[subject] && row.Attrs[capInvOriginAttr] != capabilityinventory.OriginResearch {
			t.Errorf("J6: row %s is neither a route of the ledger, a catalogue key that no spec declares nor a research row", subject)
		}
		if row.Runtime == capabilityinventory.RuntimePartial && row.Gap == "" {
			t.Errorf("J7: %s is partial and cites no gap; a partial row may not rest on the unmapped list", subject)
		}
	}
	capInvStubsAndRefusals(t, src)
	// P1: an operation only the catalogue lists may not rest on the unmapped
	// list: its row names the gap of the product it belongs to.
	for _, key := range src.missing {
		row, found := src.rows[key]
		if !found || row.Attrs["origin"] != capabilityinventory.OriginOracle || row.Gap == "" {
			t.Errorf("P1: %s is missing from every spec; its origin: oracle row cites no gap", key)
		}
	}
	t.Logf("joined %d specified, %d oracle-only and %d hand-written-only operations", specified, oracleOnly, handwritten)
}

// mapKeys returns the keys of m as an iterator slices.Sorted takes.
func mapKeys[V any](m map[string]V) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// capInvSpecRow applies J1, J2, J4 and J5 to the row of one spec operation.
func capInvSpecRow(t *testing.T, src capInvSources, op capInvLedgerRow, key string, row capabilityinventory.Row) {
	t.Helper()
	for name, want := range map[string]string{"spec": op.Spec, "operation_id": op.OperationID, "ledger_state": op.State} {
		if got := row.Attrs[name]; got != want {
			t.Errorf("J1: %s: attrs.%s = %q, the ledger has %q", op.Route, name, got, want)
		}
	}
	if origin, has := row.Attrs[capInvOriginAttr]; has {
		t.Errorf("J1: %s: a spec row carries attrs.origin %q", op.Route, origin)
	}
	got, has := row.Attrs["oracle_key"]
	switch {
	case src.catalogue[key] && got != key:
		t.Errorf("J2: %s: attrs.oracle_key = %q, the catalogue has %q", op.Route, got, key)
	case !src.catalogue[key] && has:
		t.Errorf("J2: %s: attrs.oracle_key = %q, which is not a catalogue key", op.Route, got)
	}
	wantSchema := capabilityinventory.SchemaPresent
	if src.catalogue[key] && src.divergent[key] {
		wantSchema = capabilityinventory.SchemaDivergent
	}
	if row.Schema != wantSchema {
		t.Errorf("J4: %s: schema = %q, want %q", op.Route, row.Schema, wantSchema)
	}
	allowed, anchored := capInvRuntimeAllowed(op.State)
	switch {
	case !slices.Contains(allowed, row.Runtime):
		t.Errorf("J5: %s: runtime %q contradicts the ledger state %q, which allows %v", op.Route, row.Runtime, op.State, allowed)
	case anchored && row.Runtime == capabilityinventory.RuntimeDelivered && !capInvTestAnchor(row):
		t.Errorf("J5: %s: delivered on ledger state %q needs a scenario or TestAcc anchor", op.Route, op.State)
	}
}

// capInvOracleRow applies J3 and J5 to the row of a catalogue key that no
// spec declares.
func capInvOracleRow(t *testing.T, key string, row capabilityinventory.Row) {
	t.Helper()
	if row.Attrs[capInvOriginAttr] != capInvOracle || len(row.Attrs) != 1 {
		t.Errorf("J3: %s: attrs = %v, want only origin = oracle", key, row.Attrs)
	}
	if row.Schema != capabilityinventory.SchemaAbsent {
		t.Errorf("J3: %s: schema = %q, want absent", key, row.Schema)
	}
	switch row.Runtime {
	case capabilityinventory.RuntimeAbsent:
	case capabilityinventory.RuntimeDelivered, capabilityinventory.RuntimePartial:
		if !capInvTestAnchor(row) {
			t.Errorf("J5: %s: an oracle-only row that is %s needs a scenario or TestAcc anchor", key, row.Runtime)
		}
	default:
		t.Errorf("J5: %s: runtime %q; an oracle-only row is absent, or delivered or partial with an anchor", key, row.Runtime)
	}
}

// capInvStubsAndRefusals applies S1 to S3: every place the router answers
// "not implemented" names the gap that owns it.
func capInvStubsAndRefusals(t *testing.T, src capInvSources) {
	t.Helper()
	gaps := map[string]capabilityinventory.Gap{}
	for _, g := range src.inv.Gaps.Gaps {
		gaps[g.ID] = g
	}
	// S1: a retained Distribution operation keeps its receiving phase in
	// distributionRetained, in its spec description and in its gap, and the
	// three agree.
	for _, c := range distributionRetained {
		row := src.rows[c.route]
		gap, found := gaps[row.Gap]
		switch {
		case !found:
			t.Errorf("S1: %s: the row cites no gap that exists; distributionRetained gives it to %s", c.route, c.phase)
		case gap.Phase != c.phase:
			t.Errorf("S1: %s: gap %s is owned by %s, distributionRetained gives it to %s", c.route, gap.ID, gap.Phase, c.phase)
		}
	}
	// S3: the methods of one product prefix share one pattern, and one gap.
	prefixGap := map[string]string{}
	for _, op := range src.ledger {
		row, found := src.rows[op.Route]
		if !found {
			continue
		}
		// S2: a stub may not rest on the unmapped list.
		if row.Runtime == capabilityinventory.RuntimeStub && row.Gap == "" {
			t.Errorf("S2: %s answers the 501 stub and cites no gap", op.Route)
		}
		if op.Spec != "" || (!strings.HasSuffix(op.Handler, capInvNotSupported) && !strings.HasSuffix(op.Handler, capInvNotFound)) {
			continue
		}
		_, pattern, _ := strings.Cut(op.Route, " ")
		if row.Gap == "" {
			t.Errorf("S3: %s is %s and cites no gap", op.Route, row.Runtime)
			continue
		}
		if first, seen := prefixGap[pattern]; seen && first != row.Gap {
			t.Errorf("S3: %s cites %s, another method of %s cites %s", op.Route, row.Gap, pattern, first)
		}
		prefixGap[pattern] = row.Gap
	}
}
