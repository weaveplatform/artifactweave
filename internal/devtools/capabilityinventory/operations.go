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
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// operationKind is the kind the operations sync writes.
const operationKind = "operation"

// consumerKind is the kind of the consumers REST parity cannot see.
const consumerKind = "consumer"

// workerActionKind is the kind a consumer row's replacement names.
const workerActionKind = "worker-action"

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
	attrHandler     = "handler"
)

// The attributes of a research row and of a hand-off answer. source_class
// is the class of the source that shows the operation exists; handoff the
// decision that handed it to P20; applicability whether the latest 7.x
// serves it and applicability_evidence the class of that answer;
// replacement and question go with superseded and not-established.
const (
	attrSourceClass           = "source_class"
	attrHandoff               = "handoff"
	attrApplicability         = "applicability"
	attrApplicabilityEvidence = "applicability_evidence"
	attrReplacement           = "replacement"
	attrQuestion              = "question"
)

// answerAttrs are the attributes of a hand-off answer, which a person writes
// and the operations sync keeps on the row of a route no spec declares.
var answerAttrs = []string{attrHandoff, attrApplicability, attrApplicabilityEvidence, attrReplacement, attrQuestion}

// sourceClasses are the evidence classes of docs/research/README.md.
var sourceClasses = []string{"S", "D", "KB", "J", "I"}

// The handlers of the products artifactweave does not implement, as the
// ledger names them: a route one of them serves is refused, or absent.
const (
	handlerNotSupported = "internal/app.notSupported.func1"
	handlerNotFound     = "internal/app.notFound"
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

// syncOperations returns file with a row for every route of the ledger and
// for every catalogue key that no spec declares. On an existing row of a
// spec operation or a catalogue key it rewrites schema and the attributes,
// which the sources determine, and nothing a person decides. On an existing
// row of a route no spec declares it rewrites the two attributes only: that
// row's schema is a person's decision, since no machine contract says
// whether JFrog documents the route.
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
	aliases := specAliases(src.ledger)
	for _, op := range src.ledger {
		if op.Spec == "" {
			attrs := map[string]string{attrLedgerState: op.State, attrHandler: op.Handler}
			if i, found := index[op.Route]; found {
				// A hand-off answer on the route is a person's decision,
				// like its runtime: the ledger knows nothing of it.
				for _, name := range answerAttrs {
					if value, has := rows[i].Attrs[name]; has {
						attrs[name] = value
					}
				}
				rows[i].Attrs = attrs
				continue
			}
			put(newHandwrittenRow(op, aliases[op.Route], attrs))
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
// a row it creates. The ledger's two served states start delivered with no
// evidence, which the check rejects until the row cites the test that holds
// the operation's status rows: the ledger records what the router mounts,
// not what it answers. A native dispatcher and a handler with a stated
// limitation start partial with no gap, which the check rejects until a
// reviewer decides the row.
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
	case LedgerStub:
		r.Runtime = RuntimeStub
	}
	return r
}

// specAliases returns, for each ledger route that no spec declares, the
// routes of the spec operations it is a second chi pattern of: the same
// method, and the route's pattern is one of httpkit.ChiPatterns of the spec
// path. The router registers a trailing parameter twice, so one spec
// operation appears in the ledger under a second pattern with no spec.
func specAliases(ledger []ledgerRow) map[string][]string {
	patterns := map[string][]string{}
	for _, op := range ledger {
		if op.Spec == "" {
			continue
		}
		method, path, _ := strings.Cut(op.Route, " ")
		for _, pattern := range httpkit.ChiPatterns(path) {
			patterns[method+" "+pattern] = append(patterns[method+" "+pattern], op.Route)
		}
	}
	aliases := map[string][]string{}
	for _, op := range ledger {
		if routes := patterns[op.Route]; op.Spec == "" && len(routes) != 0 {
			aliases[op.Route] = slices.Sorted(slices.Values(routes))
		}
	}
	return aliases
}

// newHandwrittenRow is the row the sync creates for a route that no spec
// declares. The defaults are tried in this order: a binding to the spec
// operations the route is a second pattern of; refused or absent where the
// handler is one of the two that answer for a product artifactweave lacks;
// stub for any other route in the stub state; otherwise partial with no gap,
// which the check rejects until a reviewer decides the pattern.
func newHandwrittenRow(op ledgerRow, aliases []string, attrs map[string]string) Row {
	r := Row{Subject: op.Route, Schema: SchemaNotApplicable, Runtime: RuntimePartial, Attrs: attrs}
	switch {
	case len(aliases) != 0:
		r.Runtime = RuntimeBinding
		for _, route := range aliases {
			r.CoveredBy = append(r.CoveredBy, operationKind+" "+route)
		}
	case strings.HasSuffix(op.Handler, handlerNotSupported):
		r.Runtime = RuntimeRefused
	case strings.HasSuffix(op.Handler, handlerNotFound):
		r.Runtime = RuntimeAbsent
	case op.State == LedgerStub:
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
