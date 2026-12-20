package capabilityinventory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
)

// operationKind is the kind the operations sync writes.
const operationKind = "operation"

// The sources of the operations sync beside the ledger, as slash-separated
// repository paths.
const (
	// CataloguePath is JFrog's operation catalogue, written by make
	// oracle-inventory.
	CataloguePath = "api/oracle-inventory.json"
	// BaselinePath is the parity baseline.
	BaselinePath = "api/parity-baseline.json"
)

// The attributes of an operation row. A spec row has spec, operation_id and
// ledger_state always, oracle_key only when the catalogue has its key, and
// never origin. An oracle-only row has origin alone: its subject is the
// catalogue key.
const (
	attrSpec        = "spec"
	attrOperationID = "operation_id"
	attrLedgerState = "ledger_state"
	attrOracleKey   = "oracle_key"
	attrOrigin      = "origin"
)

var errEmptySource = errors.New("holds no operation, which a truncated read would look like")

// operationSource is what the operations sync reads: the ledger's rows, the
// keys of the catalogue and the keys the parity baseline has findings for.
type operationSource struct {
	ledger    []ledgerRow
	catalogue map[string]bool
	divergent map[string]bool
}

// loadOperationSources reads the three sources under root. A source that is
// missing or empty is an error: a sync from nothing would write no row and
// look like a pass.
func loadOperationSources(root string) (operationSource, error) {
	src := operationSource{catalogue: map[string]bool{}, divergent: map[string]bool{}}
	if err := readSource(root, LedgerPath, &src.ledger); err != nil {
		return src, err
	}
	var catalogue struct {
		Operations []struct {
			Key string `json:"key"`
		} `json:"operations"`
	}
	if err := readSource(root, CataloguePath, &catalogue); err != nil {
		return src, err
	}
	for _, op := range catalogue.Operations {
		src.catalogue[op.Key] = true
	}
	var baseline struct {
		Divergent map[string][]string `json:"divergent"`
	}
	if err := readSource(root, BaselinePath, &baseline); err != nil {
		return src, err
	}
	for key := range baseline.Divergent {
		src.divergent[key] = true
	}
	switch {
	case len(src.ledger) == 0:
		return src, fmt.Errorf("%s: %w", LedgerPath, errEmptySource)
	case len(src.catalogue) == 0:
		return src, fmt.Errorf("%s: %w", CataloguePath, errEmptySource)
	}
	return src, nil
}

// readSource decodes the file at the slash-separated path rel under root.
// The files belong to other tools, so unknown keys are not a fault here.
func readSource(root, rel string, v any) error {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("%s cannot be read: %w", rel, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s does not decode: %w", rel, err)
	}
	return nil
}

// OracleKey returns the catalogue's form of a ledger route: the method and
// the path with every parameter written {}. The join to the catalogue uses
// it; the join to the ledger never does, so two spec operations that differ
// only in a parameter name stay two rows.
func OracleKey(route string) string {
	method, path, _ := strings.Cut(route, " ")
	return method + " " + specoracle.NormalisePath(path)
}

// syncOperations returns file with a row for every spec operation of the
// ledger and for every catalogue key that no spec declares. On an existing
// row it rewrites schema and the attributes, which the sources determine,
// and nothing a person decides.
func syncOperations(file KindFile, src operationSource) KindFile {
	file.Schema, file.Kind = SchemaVersion, operationKind
	rows := slices.Clone(file.Rows)
	index := make(map[string]int, len(rows))
	for i, r := range rows {
		index[r.Subject] = i
	}
	put := func(r Row) {
		if i, found := index[r.Subject]; found {
			rows[i].Schema, rows[i].Attrs = r.Schema, r.Attrs
			return
		}
		index[r.Subject] = len(rows)
		rows = append(rows, r)
	}
	specKeys := map[string]bool{}
	for _, op := range src.ledger {
		if op.Spec == "" {
			continue
		}
		specKeys[OracleKey(op.Route)] = true
		put(newSpecRow(op, src))
	}
	for _, key := range sortedKeys(src.catalogue) {
		if !specKeys[key] {
			put(Row{
				Subject: key,
				Schema:  SchemaAbsent,
				Runtime: RuntimeAbsent,
				Attrs:   map[string]string{attrOrigin: OriginOracle},
			})
		}
	}
	file.Rows = rows
	return file
}

// newSpecRow is the row of a spec operation with the runtime the sync gives
// a row it creates. The ledger's word makes a row delivered only for the two
// states the ledger resolver accepts; a native dispatcher and a handler with
// a stated limitation start partial with no gap, which the check rejects
// until a reviewer decides the row.
func newSpecRow(op ledgerRow, src operationSource) Row {
	r := Row{
		Subject: op.Route,
		Schema:  SchemaPresent,
		Runtime: RuntimePartial,
		Attrs: map[string]string{
			attrSpec:        op.Spec,
			attrOperationID: op.OperationID,
			attrLedgerState: op.State,
		},
	}
	if key := OracleKey(op.Route); src.catalogue[key] {
		r.Attrs[attrOracleKey] = key
		if src.divergent[key] {
			r.Schema = SchemaDivergent
		}
	}
	switch op.State {
	case LedgerImplemented, LedgerOverride:
		r.Runtime = RuntimeDelivered
		r.Evidence = []Evidence{{Path: LedgerPath, Anchor: op.Route}}
	case LedgerStub:
		r.Runtime = RuntimeStub
	}
	return r
}

// sortedKeys returns the keys of m in order.
func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
