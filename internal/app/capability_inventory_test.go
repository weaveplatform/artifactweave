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

// TestAccCapabilityInventoryOperations holds the operation rows of the
// capability inventory to the committed API ledger and to JFrog's catalogue:
// every operation a contract names has one row, the row's runtime never
// contradicts the ledger, and no row outlives its operation.
func TestAccCapabilityInventoryOperations(t *testing.T) {
	src := capInvLoad(t)
	known := map[string]bool{}
	specKeys := map[string]bool{}
	specified := 0
	for _, op := range src.ledger {
		if op.Spec == "" {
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
		if !known[subject] {
			t.Errorf("J6: row %s is neither a spec operation of the ledger nor a catalogue key that no spec declares", subject)
		}
		if row.Runtime == capabilityinventory.RuntimePartial && row.Gap == "" {
			t.Errorf("J7: %s is partial and cites no gap; a partial row may not rest on the unmapped list", subject)
		}
	}
	t.Logf("joined %d specified and %d oracle-only operations", specified, oracleOnly)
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
