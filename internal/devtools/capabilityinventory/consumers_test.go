package capabilityinventory

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// nonRESTContractsPath is CAT-04's list of the contracts REST parity cannot
// see: GraphQL fields, MCP tools, plugin execution points and variables.
const nonRESTContractsPath = "api/nonrest-contracts.json"

// consumerKinds are the contract kinds that have a consumer row each; the
// services, types and toolsets only group or describe them.
var consumerKinds = []string{"graphql-field", "mcp-tool", "plugin-point", "plugin-variable"}

type nonRESTContract struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Group  string   `json:"group"`
	Name   string   `json:"name"`
	Phases []string `json:"phases"`
}

func nonRESTContracts(t *testing.T) []nonRESTContract {
	t.Helper()
	var file struct {
		Contracts []nonRESTContract `json:"contracts"`
	}
	if err := json.Unmarshal(repopath.Read(t, nonRESTContractsPath), &file); err != nil {
		t.Fatalf("%s: %v", nonRESTContractsPath, err)
	}
	return file.Contracts
}

// committedInventory loads the committed inventory and fails on any load
// problem, so a check below never runs over a half-read file.
func committedInventory(t *testing.T) Inventory {
	t.Helper()
	inv, problems := Load(repopath.Path(t, inventoryDir))
	for _, p := range problems {
		t.Error(p)
	}
	if t.Failed() {
		t.FailNow()
	}
	return inv
}

func gapsByID(inv Inventory) map[string]Gap {
	out := map[string]Gap{}
	for _, g := range inv.Gaps.Gaps {
		out[g.ID] = g
	}
	return out
}

// contractProblems ties the consumer rows to the contracts: one row per
// contract of a consumer kind, none for a contract the file lacks, and a
// cited gap owned by one of the contract's phases unless the row moves the
// proof to another phase with proof_phase.
func contractProblems(contracts []nonRESTContract, rows []Row, gaps map[string]Gap) []string {
	var problems []string
	byID := map[string]nonRESTContract{}
	for _, c := range contracts {
		if slices.Contains(consumerKinds, c.Kind) {
			byID[c.ID] = c
		}
	}
	seen := map[string]int{}
	for _, r := range rows {
		kind, _, _ := strings.Cut(r.Subject, "/")
		if !slices.Contains(consumerKinds, kind) {
			continue
		}
		seen[r.Subject]++
		c, ok := byID[r.Subject]
		if !ok {
			problems = append(problems, r.Subject+": no contract of "+nonRESTContractsPath+" has this id")
			continue
		}
		if g, cited := gaps[r.Gap]; r.Gap != "" && cited && r.Attrs["proof_phase"] == "" && !slices.Contains(c.Phases, g.Phase) {
			problems = append(problems, fmt.Sprintf("%s: gap %s is owned by %s, not one of the contract's phases %v",
				r.Subject, r.Gap, g.Phase, c.Phases))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		switch seen[id] {
		case 1:
		case 0:
			problems = append(problems, id+": contract has no row")
		default:
			problems = append(problems, fmt.Sprintf("%s: contract has %d rows", id, seen[id]))
		}
	}
	return problems
}

func TestUnitNonRESTContractsHaveRows(t *testing.T) {
	contracts := nonRESTContracts(t)
	inv := committedInventory(t)
	for _, p := range contractProblems(contracts, inv.Files[consumerKind].Rows, gapsByID(inv)) {
		t.Error(p)
	}
	counts := map[string]int{}
	for _, c := range contracts {
		counts[c.Kind]++
	}
	t.Logf("graphql=%d mcp=%d plugin_points=%d plugin_variables=%d",
		counts["graphql-field"], counts["mcp-tool"], counts["plugin-point"], counts["plugin-variable"])
}

// mcpProblems applies the MCP call rule: every tool lists its calls, each
// naming an operation row or a graphql-field consumer row, or written
// undocumented <description> for an endpoint JFrog does not publish; a tool
// is delivered only when every call is a delivered operation and a test runs
// the tool, partial (owned by P41, proof_phase P41) when every call is
// delivered and nothing runs the tool, and absent (owned by P40) otherwise.
// An undocumented call has no row to be served by, so it always makes the
// tool absent; it is named apart so the reason survives a later reading.
func mcpProblems(consumers, operations []Row, gaps map[string]Gap) []string {
	var problems []string
	ops := map[string]Row{}
	for _, o := range operations {
		ops[o.Subject] = o
	}
	fields := map[string]bool{}
	for _, r := range consumers {
		if strings.HasPrefix(r.Subject, "graphql-field/") {
			fields[r.Subject] = true
		}
	}
	for _, r := range consumers {
		tool := strings.HasPrefix(r.Subject, "mcp-tool/")
		if !tool {
			if _, has := r.Attrs["proof_phase"]; has {
				problems = append(problems, r.Subject+": proof_phase is for a partial mcp-tool row only")
			}
			continue
		}
		calls := r.Attrs["calls"]
		if calls == "" {
			problems = append(problems, r.Subject+": an mcp-tool row lists its calls")
			continue
		}
		served, undocumented := true, false
		for call := range strings.SplitSeq(calls, "; ") {
			kind, subject, _ := strings.Cut(call, " ")
			switch {
			case kind == "operation":
				o, ok := ops[subject]
				if !ok {
					problems = append(problems, fmt.Sprintf("%s: call %q names no operation row", r.Subject, call))
					served = false
				} else if o.Runtime != RuntimeDelivered {
					served = false
				}
			case kind == "consumer" && fields[subject]:
				served = false
			case kind == "undocumented" && subject != "":
				served, undocumented = false, true
			default:
				problems = append(problems, fmt.Sprintf("%s: call %q names no operation row or graphql-field row", r.Subject, call))
				served = false
			}
		}
		if undocumented && r.Runtime != RuntimeAbsent {
			problems = append(problems, fmt.Sprintf("%s: an undocumented call makes a tool absent, not %s", r.Subject, r.Runtime))
		}
		want := RuntimeAbsent
		switch {
		case served && len(r.Evidence) > 0:
			want = RuntimeDelivered
		case served:
			want = RuntimePartial
		}
		if r.Runtime != want {
			problems = append(problems, fmt.Sprintf("%s: runtime is %s; its calls make it %s", r.Subject, r.Runtime, want))
		}
		phase := gaps[r.Gap].Phase
		switch r.Runtime {
		case RuntimeAbsent:
			if phase != "P40" {
				problems = append(problems, fmt.Sprintf("%s: an absent tool's gap is owned by P40, not %s", r.Subject, phase))
			}
		case RuntimePartial:
			if phase != "P41" {
				problems = append(problems, fmt.Sprintf("%s: a partial tool's gap is owned by P41, not %s", r.Subject, phase))
			}
			if r.Attrs["proof_phase"] != "P41" {
				problems = append(problems, r.Subject+": a partial tool sets proof_phase P41")
			}
		}
		if _, has := r.Attrs["proof_phase"]; has && r.Runtime != RuntimePartial {
			problems = append(problems, r.Subject+": proof_phase is for a partial mcp-tool row only")
		}
	}
	return problems
}

func TestUnitMCPCallsResolve(t *testing.T) {
	t.Run("rejects", func(t *testing.T) {
		gaps := map[string]Gap{"GAP-NONREST-0001": {Phase: "P40"}, "GAP-NONREST-0002": {Phase: "P41"}}
		ops := []Row{
			{Subject: "GET /artifactory/api/repositories", Runtime: RuntimeDelivered},
			{Subject: "GET /xray/api/v1/summary", Runtime: RuntimeStub},
		}
		tool := func(runtime, gap, calls string, evidence bool) Row {
			r := Row{Subject: "mcp-tool/x/tool", Runtime: runtime, Gap: gap, Attrs: map[string]string{"calls": calls}}
			if runtime == RuntimePartial {
				r.Attrs["proof_phase"] = "P41"
			}
			if evidence {
				r.Evidence = []Evidence{{Path: "test/server/mcp_test.go", Anchor: "TestAccTool"}}
			}
			return r
		}
		for name, tc := range map[string]struct {
			rows []Row
			want string
		}{
			"a call that names no row": {
				rows: []Row{tool(RuntimeAbsent, "GAP-NONREST-0001", "operation GET /nowhere", false)},
				want: `mcp-tool/x/tool: call "operation GET /nowhere" names no operation row`,
			},
			"an undocumented call on a partial tool": {
				rows: []Row{tool(RuntimePartial, "GAP-NONREST-0002", "operation GET /artifactory/api/repositories; "+
					"undocumented none (a hosted knowledge base)", false)},
				want: "mcp-tool/x/tool: an undocumented call makes a tool absent, not partial",
			},
			"an undocumented call on a delivered tool": {
				rows: []Row{tool(RuntimeDelivered, "", "undocumented GET request-log search", true)},
				want: "mcp-tool/x/tool: an undocumented call makes a tool absent, not delivered",
			},
			"a delivered tool calling a stub": {
				rows: []Row{tool(RuntimeDelivered, "", "operation GET /xray/api/v1/summary", true)},
				want: "mcp-tool/x/tool: runtime is delivered; its calls make it absent",
			},
			"an absent tool owned by P41": {
				rows: []Row{tool(RuntimeAbsent, "GAP-NONREST-0002", "operation GET /xray/api/v1/summary", false)},
				want: "mcp-tool/x/tool: an absent tool's gap is owned by P40, not P41",
			},
			"a partial tool owned by P40": {
				rows: []Row{tool(RuntimePartial, "GAP-NONREST-0001", "operation GET /artifactory/api/repositories", false)},
				want: "mcp-tool/x/tool: a partial tool's gap is owned by P41, not P40",
			},
			"proof_phase on a graphql-field row": {
				rows: []Row{{
					Subject: "graphql-field/x/f", Runtime: RuntimeAbsent, Gap: "GAP-NONREST-0001",
					Attrs: map[string]string{"proof_phase": "P41"},
				}},
				want: "graphql-field/x/f: proof_phase is for a partial mcp-tool row only",
			},
		} {
			t.Run(name, func(t *testing.T) {
				if got := mcpProblems(tc.rows, ops, gaps); !slices.Contains(got, tc.want) {
					t.Errorf("problems %q do not contain %q", got, tc.want)
				}
			})
		}
	})
	inv := committedInventory(t)
	rows := inv.Files[consumerKind].Rows
	if !slices.ContainsFunc(rows, func(r Row) bool { return strings.HasPrefix(r.Subject, "mcp-tool/") }) {
		t.Error("consumers.json has no mcp-tool row, so no call was checked")
	}
	for _, p := range mcpProblems(rows, inv.Files[operationKind].Rows, gapsByID(inv)) {
		t.Error(p)
	}
}

// uiRoute says whether a ledger route is a UI route: under /ui/, or under
// a product prefix's /ui/ (/artifactory/ui/).
func uiRoute(route string) bool {
	_, path, _ := strings.Cut(route, " ")
	return strings.HasPrefix(path, "/ui/") || strings.Contains(path, "/ui/")
}

func TestUnitUIRoutesHaveRows(t *testing.T) {
	var ledger []struct {
		Route string `json:"route"`
	}
	if err := json.Unmarshal(repopath.Read(t, LedgerPath), &ledger); err != nil {
		t.Fatal(err)
	}
	inv := committedInventory(t)
	rows := map[string]Row{}
	for _, r := range inv.Files[consumerKind].Rows {
		if strings.HasPrefix(r.Subject, "ui/") {
			rows[r.Subject] = r
		}
	}
	listed := map[string]bool{}
	for _, l := range ledger {
		if !uiRoute(l.Route) {
			continue
		}
		listed["ui/"+l.Route] = true
		if _, ok := rows["ui/"+l.Route]; !ok {
			t.Errorf("ui/%s: the ledger lists the route and it has no row", l.Route)
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(rows)) {
		r := rows[subject]
		if listed[subject] {
			continue
		}
		if r.Runtime != RuntimeAbsent || r.Attrs["caller"] == "" {
			t.Errorf("%s: a route the ledger lacks is absent and names its caller", subject)
		}
	}
	if _, ok := rows["ui/GET /ui/"]; !ok {
		t.Error("ui/GET /ui/: the console's entry route has no row")
	}
	t.Logf("ledger_ui_routes=%d", len(listed))
}

// placeholderStatus is the phase list of a doc.go Status line written as
// internal/layout checks it.
var placeholderStatus = regexp.MustCompile(`(?m)^// Placeholder: implemented by (P\d+(?:, P\d+)*)\.$`)

// nonRESTPackages finds the packages the consumer rows map: every doc.go at
// or under internal/gateway, and every package directory named graphql
// under internal/, with the phases of its placeholder Status line (nil for
// a package that is not a placeholder).
func nonRESTPackages(t *testing.T, root string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "doc.go" {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		pkg := filepath.ToSlash(rel)
		if pkg != "internal/gateway" && !strings.HasPrefix(pkg, "internal/gateway/") && filepath.Base(pkg) != "graphql" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[pkg] = nil
		if m := placeholderStatus.FindSubmatch(body); m != nil {
			out[pkg] = strings.Split(string(m[1]), ", ")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// placeholderProblems holds each placeholder package to the rows that name
// it: at least one row does, and the phases its Status line lists are the
// owners of the gaps those rows cite.
func placeholderProblems(packages map[string][]string, rows []Row, gaps map[string]Gap) []string {
	var problems []string
	for _, pkg := range slices.Sorted(maps.Keys(packages)) {
		status := packages[pkg]
		if status == nil {
			continue
		}
		owners := map[string]bool{}
		named := false
		for _, r := range rows {
			p := r.Attrs["package"]
			if p != pkg && !strings.HasPrefix(p, pkg+"/") {
				continue
			}
			named = true
			if g, ok := gaps[r.Gap]; ok {
				owners[g.Phase] = true
			}
		}
		if !named {
			problems = append(problems, pkg+": a placeholder package that no consumer row names")
			continue
		}
		want := slices.Sorted(maps.Keys(owners))
		if !slices.Equal(slices.Sorted(slices.Values(status)), want) {
			problems = append(problems, fmt.Sprintf("%s: Status lists %s; the gaps its rows cite are owned by %s",
				pkg, strings.Join(status, ", "), strings.Join(want, ", ")))
		}
	}
	return problems
}

func TestUnitNonRESTPlaceholdersAgree(t *testing.T) {
	t.Run("rejects", func(t *testing.T) {
		gaps := map[string]Gap{"GAP-NONREST-0001": {Phase: "P26"}, "GAP-NONREST-0002": {Phase: "P38"}}
		row := func(pkg, gap string) Row {
			return Row{Subject: "graphql-field/x/" + gap, Gap: gap, Attrs: map[string]string{"package": pkg}}
		}
		for name, tc := range map[string]struct {
			packages map[string][]string
			rows     []Row
			want     string
		}{
			"a placeholder package no row names": {
				packages: map[string][]string{"internal/gateway/console": {"P39"}},
				want:     "internal/gateway/console: a placeholder package that no consumer row names",
			},
			"a P38 gap on onemodel whose Status lacks P38": {
				packages: map[string][]string{"internal/gateway/onemodel": {"P26"}},
				rows:     []Row{row("internal/gateway/onemodel", "GAP-NONREST-0001"), row("internal/gateway/onemodel", "GAP-NONREST-0002")},
				want:     "internal/gateway/onemodel: Status lists P26; the gaps its rows cite are owned by P26, P38",
			},
			"a Status phase no cited gap has": {
				packages: map[string][]string{"internal/gateway": {"P26", "P39"}},
				rows:     []Row{row("internal/gateway/onemodel", "GAP-NONREST-0001")},
				want:     "internal/gateway: Status lists P26, P39; the gaps its rows cite are owned by P26",
			},
		} {
			t.Run(name, func(t *testing.T) {
				if got := placeholderProblems(tc.packages, tc.rows, gaps); !slices.Contains(got, tc.want) {
					t.Errorf("problems %q do not contain %q", got, tc.want)
				}
			})
		}
	})
	root := repopath.Root(t)
	packages := nonRESTPackages(t, root)
	inv := committedInventory(t)
	for _, p := range placeholderProblems(packages, inv.Files[consumerKind].Rows, gapsByID(inv)) {
		t.Error(p)
	}
	for _, pkg := range slices.Sorted(maps.Keys(packages)) {
		t.Logf("%s: %s", pkg, strings.Join(packages[pkg], ", "))
	}
}
