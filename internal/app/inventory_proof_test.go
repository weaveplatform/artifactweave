package app

import (
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/gen/operations"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// inventoryOperation is the part of an operation row of the capability
// inventory the proof join reads.
type inventoryOperation struct {
	subject, runtime string
	// spec is attrs.spec, set on a row of a spec operation; origin is
	// attrs.origin, "oracle" on a row only JFrog's catalogue lists.
	spec, origin string
	evidence     []capabilityinventory.Evidence
}

// inventoryOperationRows loads every operation row of the inventory.
func inventoryOperationRows(t *testing.T) []inventoryOperation {
	t.Helper()
	inv, problems := capabilityinventory.Load(filepath.Join(repopath.Root(t), filepath.FromSlash(capInvDir)))
	for _, p := range problems {
		t.Errorf("capability inventory: %s", p)
	}
	var rows []inventoryOperation
	for _, r := range inv.Files[capInvKind].Rows {
		rows = append(rows, inventoryOperation{
			subject: r.Subject, runtime: r.Runtime,
			spec: r.Attrs["spec"], origin: r.Attrs[capInvOriginAttr], evidence: r.Evidence,
		})
	}
	if len(rows) == 0 {
		t.Fatal("the inventory has no operation row")
	}
	return rows
}

// operationProof is what the registries of the server's guards prove, by
// "METHOD pattern".
type operationProof struct {
	// table holds the spec operations of operations.Table, and native
	// those with x-native-protocol: true.
	table, native map[string]bool
	// served holds implemented and implementedHandwritten.
	served map[string]bool
	// statuses holds the statuses the status table's rows expect for a
	// route; a route a format suite's table covers is present with none.
	statuses map[string][]int
	// answers501 holds the operations a guard proves answer 501: the
	// generated stubs TestAccUnimplementedOperationsAnswer501 calls, the
	// handwrittenStub routes and the peer operations that answer 501 in
	// TestAccPeerOperationsSignedBetweenInstances.
	answers501 map[string]bool
}

// buildOperationProof reads the registries once.
func buildOperationProof(t *testing.T) operationProof {
	t.Helper()
	proof := operationProof{
		table: map[string]bool{}, native: map[string]bool{},
		served:     routeUnion(implemented, implementedHandwritten),
		statuses:   map[string][]int{},
		answers501: map[string]bool{},
	}
	spec := specOperationIndex(t)
	for _, op := range operations.Table {
		key := op.Method + " " + op.Pattern
		proof.table[key] = true
		if so, ok := spec[key]; ok && so.op.Extensions["x-native-protocol"] == true {
			proof.native[key] = true
		}
		if !op.Handwritten && op.Service != "peer" && !implemented[key] {
			proof.answers501[key] = true
		}
	}
	for key := range stubbedHandwritten(t) {
		proof.answers501[key] = true
	}
	for _, call := range peerSignedCalls(t) {
		if call.status == http.StatusNotImplemented {
			proof.answers501[call.method+" "+peerPrefix+call.so.path] = true
		}
	}
	// The format suites under test/server/artifacts hold these routes' rows
	// (TestAccStatusTableCoversImplemented).
	for route := range routeUnion(
		support.NuGetRoutes(), support.NPMRoutes(), support.GoRoutes(), support.MavenRoutes(),
		support.PyPIRoutes(), support.HelmRoutes(), support.TerraformRoutes(),
		support.TerraformBackendRoutes(), support.DockerRoutes(),
	) {
		proof.statuses[route] = nil
	}
	for _, c := range statusTable() {
		proof.statuses[c.route] = append(proof.statuses[c.route], c.expected)
	}
	return proof
}

// clone copies p's maps, so a case can change one without the others.
func (p operationProof) clone() operationProof {
	return operationProof{
		table: maps.Clone(p.table), native: maps.Clone(p.native), served: maps.Clone(p.served),
		statuses: maps.Clone(p.statuses), answers501: maps.Clone(p.answers501),
	}
}

// proofCounts are the classes of the log line: n spec rows, of which p
// proved, s stub refusals, r other refusals and d deferred to API-02; o
// oracle-only rows and h rows without a spec operation, not joined.
type proofCounts struct {
	n, p, s, r, d, o, h int
	refusals            []string
}

// proveOperations joins the inventory's operation rows to the proof and
// returns every problem, each naming its row's "METHOD pattern".
func proveOperations(rows []inventoryOperation, proof operationProof) []string {
	_, problems := joinOperations(rows, proof)
	return problems
}

func joinOperations(rows []inventoryOperation, proof operationProof) (proofCounts, []string) {
	var c proofCounts
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	subjects := map[string]bool{}
	specRows := map[string]int{}
	for _, r := range rows {
		subjects[r.subject] = true
		for _, e := range r.evidence {
			if e.Path == capInvLedger {
				fail("%s: evidence cites the API ledger; cite the test that holds its status rows", r.subject)
			}
		}
		switch {
		case r.origin == capInvOracle:
			c.o++
			continue
		case r.spec == "":
			c.h++
			continue
		}
		c.n++
		specRows[r.subject]++
		if !proof.table[r.subject] {
			fail("%s: spec row names no operation of operations.Table", r.subject)
		}
		served, refusal := proof.served[r.subject], false
		_, rowed := proof.statuses[r.subject]
		for _, status := range proof.statuses[r.subject] {
			refusal = refusal || status >= http.StatusBadRequest
		}
		switch {
		case proof.native[r.subject]:
			c.d++
		case r.runtime == capabilityinventory.RuntimeDelivered || r.runtime == capabilityinventory.RuntimePartial:
			c.p++
			switch {
			case !served:
				fail("%s: runtime %s, but it is in neither implemented nor implementedHandwritten", r.subject, r.runtime)
			case !rowed:
				fail("%s: runtime %s, but the status table has no row for it", r.subject, r.runtime)
			}
		case r.runtime == capabilityinventory.RuntimeStub:
			c.s++
			switch {
			case served:
				fail("%s: runtime stub, but it is in implemented or implementedHandwritten", r.subject)
			case !proof.answers501[r.subject]:
				fail("%s: runtime stub, but no guard proves it answers 501", r.subject)
			}
		case r.runtime == capabilityinventory.RuntimeRefused || r.runtime == capabilityinventory.RuntimeAbsent:
			c.r++
			c.refusals = append(c.refusals, r.subject)
			if !refusal {
				fail("%s: runtime %s, but no status row expects its refusal", r.subject, r.runtime)
			}
		default:
			fail("%s: runtime %q is not a state of a spec operation", r.subject, r.runtime)
		}
	}
	for key := range proof.table {
		if specRows[key] != 1 {
			fail("%s: operations.Table operation has %d spec rows, want 1", key, specRows[key])
		}
	}
	proved := routeUnion(proof.served, proof.answers501)
	for route := range proof.statuses {
		proved[route] = true
	}
	// A proved route with no spec operation is API-02's to join (class h).
	for _, route := range slices.Sorted(maps.Keys(proved)) {
		if proof.table[route] && !subjects[route] {
			fail("%s: proved by a guard, but the inventory has no operation row for it", route)
		}
	}
	slices.Sort(problems)
	return c, problems
}

// TestAccInventoryOperationsHaveProof joins every operation row of the
// capability inventory to the registries the server's guards prove: a
// served spec operation to its status rows, a stub to its proven 501, a
// refusal to the row expecting it. A spec row the join cannot prove fails,
// as does a proved route with no row and a row whose evidence is the API
// ledger, which says what the router mounts, not what it answers.
func TestAccInventoryOperationsHaveProof(t *testing.T) {
	rows := inventoryOperationRows(t)
	c, problems := joinOperations(rows, buildOperationProof(t))
	for _, p := range problems {
		t.Error(p)
	}
	if c.p+c.s+c.r+c.d != c.n {
		t.Errorf("the classes add up to %d, not the %d spec rows", c.p+c.s+c.r+c.d, c.n)
	}
	for _, subject := range c.refusals {
		t.Logf("refusal: %s", subject)
	}
	t.Logf("inventory operations: %d spec rows = %d proved + %d stub refusals + %d other refusals"+
		" + %d deferred to API-02; not joined: %d oracle-only, %d without a spec operation",
		c.n, c.p, c.s, c.r, c.d, c.o, c.h)
}

// TestAccInventoryProofRejectsRemovedMapping runs the join over mutated
// copies of the rows and the proof: each loses one mapping, and the join
// must name the operation it lost.
func TestAccInventoryProofRejectsRemovedMapping(t *testing.T) {
	rows := inventoryOperationRows(t)
	proof := buildOperationProof(t)
	if problems := proveOperations(rows, proof); len(problems) != 0 {
		t.Fatalf("the unmutated join fails: %v", problems)
	}
	pick := func(match func(inventoryOperation) bool) (int, inventoryOperation) {
		for i, r := range rows {
			if r.spec != "" && !proof.native[r.subject] && match(r) {
				return i, r
			}
		}
		t.Fatal("no row to mutate")
		return 0, inventoryOperation{}
	}
	delivered := func(r inventoryOperation) bool {
		return r.runtime == capabilityinventory.RuntimeDelivered && implemented[r.subject]
	}
	stub := func(r inventoryOperation) bool { return r.runtime == capabilityinventory.RuntimeStub }
	cases := []struct {
		name   string
		mutate func() ([]inventoryOperation, operationProof, string)
	}{
		{"a row removed", func() ([]inventoryOperation, operationProof, string) {
			i, r := pick(delivered)
			return slices.Delete(slices.Clone(rows), i, i+1), proof, r.subject
		}},
		{"a served operation's status rows removed", func() ([]inventoryOperation, operationProof, string) {
			_, r := pick(delivered)
			p := proof.clone()
			delete(p.statuses, r.subject)
			return rows, p, r.subject
		}},
		{"a stub row for an implemented operation", func() ([]inventoryOperation, operationProof, string) {
			i, r := pick(delivered)
			mutated := slices.Clone(rows)
			mutated[i].runtime = capabilityinventory.RuntimeStub
			return mutated, proof, r.subject
		}},
		{"a delivered row for an operation that answers 501", func() ([]inventoryOperation, operationProof, string) {
			i, r := pick(stub)
			mutated := slices.Clone(rows)
			mutated[i].runtime = capabilityinventory.RuntimeDelivered
			return mutated, proof, r.subject
		}},
		{"a row citing the API ledger", func() ([]inventoryOperation, operationProof, string) {
			i, r := pick(delivered)
			mutated := slices.Clone(rows)
			mutated[i].evidence = []capabilityinventory.Evidence{{Path: capInvLedger, Anchor: r.subject}}
			return mutated, proof, r.subject
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated, p, subject := tc.mutate()
			problems := proveOperations(mutated, p)
			if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, subject) }) {
				t.Errorf("no problem names %s: %v", subject, problems)
			}
			for _, s := range problems {
				if strings.Contains(s, subject) {
					t.Logf("%s", s)
				}
			}
		})
	}
}
