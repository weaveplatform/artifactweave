package workers

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
)

// actionMatrix is action_producers.json: P17's action coverage matrix
// (QUA-02, #2268), kept as data so that the capability inventory can read
// it without importing a test. The inventory's worker-actions.json repeats
// its producer for each name, and TestUnitEveryActionHasAProducer keeps the
// two equal.
type actionMatrix struct {
	Actions   []matrixAction `json:"actions"`
	Scenarios []struct {
		Ticket   string `json:"ticket"`
		Feature  string `json:"feature"`
		Scenario string `json:"scenario"`
	} `json:"scenarios"`
}

// matrixAction is one entry of the matrix's actions: a producer test, or
// the phase that will supply the producer.
type matrixAction struct {
	Name   string `json:"name"`
	Ticket string `json:"ticket"`
	File   string `json:"file"`
	Test   string `json:"test"`
	Phase  string `json:"phase"`
}

// receivingPhases are the only names P17 accepts without producing them:
// the runtime-workload event source is P27's and statistics replication is
// P37's (decision 0026, Hook points; EPIC-HOOK out of scope).
var receivingPhases = map[string]string{
	"AFTER_WORKLOAD_STATE_CHANGE":         "P27",
	"AFTER_WORKLOAD_STATE_CHANGE_REQUEST": "P27",
	"BEFORE_STATISTICS_REPLICATION":       "P37",
}

// producerTickets are the tickets whose tests may stand as an action's
// producer: the twelve hook tickets and the two execution tickets that
// raise GENERIC_EVENT and SCHEDULED_EVENT.
var producerTickets = []string{
	"HOOK-01", "HOOK-02", "HOOK-03", "HOOK-04", "HOOK-05", "HOOK-06",
	"HOOK-07", "HOOK-08", "HOOK-09", "HOOK-10", "HOOK-11", "HOOK-12",
	"EXE-02", "EXE-03",
}

// TestUnitEveryActionHasAProducer checks the matrix against the catalogue:
// each of the 47 names the catalogue accepts, the 43 listed and the four
// aliases, maps to exactly one of a producer test or a receiving phase;
// only the two workload-state names name P27 and only
// BEFORE_STATISTICS_REPLICATION P37; each producer test is declared in the
// file named and that file names the action, so a renamed or moved test
// fails here rather than leaving P20 a dead reference; each hook ticket
// names a jf scenario of its feature that exists; and the capability
// inventory's worker-action rows agree with the matrix.
func TestUnitEveryActionHasAProducer(t *testing.T) {
	t.Run("inventory comparison", inventoryProblemCases)

	var m actionMatrix
	if err := json.Unmarshal(repopath.Read(t, "internal/workers/action_producers.json"), &m); err != nil {
		t.Fatal(err)
	}

	var accepted []string
	for _, name := range catalogue.Names() {
		accepted = append(accepted, catalogue.Spellings(name)...)
	}
	slices.Sort(accepted)
	if len(accepted) != 47 {
		t.Fatalf("the catalogue accepts %d names, want 47 (43 listed and 4 aliases)", len(accepted))
	}

	seen := map[string]bool{}
	produced := 0
	for _, a := range m.Actions {
		if seen[a.Name] {
			t.Errorf("%s is in the matrix twice", a.Name)
		}
		seen[a.Name] = true
		if _, ok := catalogue.Canonical(a.Name); !ok {
			t.Errorf("%s is not a catalogue name", a.Name)
			continue
		}
		hasTest := a.Ticket != "" || a.File != "" || a.Test != ""
		if want := receivingPhases[a.Name]; a.Phase != want {
			t.Errorf("%s names phase %q, want %q", a.Name, a.Phase, want)
		}
		switch {
		case a.Phase != "" && hasTest:
			t.Errorf("%s names both a producer test and phase %s", a.Name, a.Phase)
		case a.Phase != "":
		case !slices.Contains(producerTickets, a.Ticket) || a.File == "" || a.Test == "":
			t.Errorf("%s: producer %+v is incomplete or not from a hook or execution ticket", a.Name, a)
		default:
			produced++
			checkProducer(t, a.Name, a.File, a.Test)
		}
	}
	for _, name := range accepted {
		if !seen[name] {
			t.Errorf("%s has neither a producer test nor a receiving phase", name)
		}
	}
	if produced != 44 {
		t.Errorf("%d names have a producer test, want 44", produced)
	}

	hooks := map[string]bool{}
	for _, s := range m.Scenarios {
		hooks[s.Ticket] = true
		feature, err := os.ReadFile(repopath.Path(t, s.Feature))
		if err != nil {
			t.Errorf("%s: %v", s.Ticket, err)
			continue
		}
		text := string(feature)
		// Line by line, trimmed: a Windows checkout ends lines with \r\n.
		found := false
		for line := range strings.Lines(text) {
			line = strings.TrimSpace(line)
			found = found || line == "Scenario: "+s.Scenario || line == "Scenario Outline: "+s.Scenario
		}
		if !found {
			t.Errorf("%s: %s has no scenario %q", s.Ticket, s.Feature, s.Scenario)
		}
		if !strings.Contains(text, "@workers") {
			t.Errorf("%s: %s is not tagged @workers", s.Ticket, s.Feature)
		}
	}
	for _, ticket := range producerTickets {
		if strings.HasPrefix(ticket, "HOOK-") && !hooks[ticket] {
			t.Errorf("%s has no acceptance scenario", ticket)
		}
	}

	var inventory struct {
		Rows []inventoryRow `json:"rows"`
	}
	if err := json.Unmarshal(repopath.Read(t, workerActionsInventory), &inventory); err != nil {
		t.Fatal(err)
	}
	for _, p := range inventoryProblems(accepted, m, inventory.Rows) {
		t.Error(p)
	}
}

// inventoryRow is a row of a capability inventory kind file, with the
// fields this check reads. It is decoded here, not through
// internal/devtools/capabilityinventory, because a module imports nothing
// outside the shared tiers (internal/layout, row 16); that package's checker
// owns the file's full schema.
type inventoryRow struct {
	Subject  string              `json:"subject"`
	Runtime  string              `json:"runtime"`
	Gap      string              `json:"gap"`
	Evidence []inventoryEvidence `json:"evidence"`
	Attrs    map[string]string   `json:"attrs"`
}

// inventoryEvidence is one evidence entry of an inventory row.
type inventoryEvidence struct {
	Path   string `json:"path"`
	Anchor string `json:"anchor"`
}

// The runtime values the check compares, as the inventory schema spells
// them.
const (
	runtimeDelivered = "delivered"
	runtimeAbsent    = "absent"
)

// workerActionsInventory is the capability inventory's worker-action file,
// which repeats the matrix's producer for each accepted name.
const workerActionsInventory = "docs/implementation/capability-inventory/worker-actions.json"

// inventoryProblems compares the inventory's worker-action rows with the
// accepted names and the matrix: one row per accepted name; a produced name
// delivered, with the matrix's file and test as its only evidence and its
// ticket and that ticket's jf scenario as attributes; a phase-owned name
// absent, naming its receiving phase. Each problem names the action.
func inventoryProblems(accepted []string, m actionMatrix, rows []inventoryRow) []string {
	scenarios := map[string]string{}
	for _, s := range m.Scenarios {
		scenarios[s.Ticket] = s.Scenario
	}
	byName := map[string]inventoryRow{}
	var problems []string
	for _, r := range rows {
		if _, dup := byName[r.Subject]; dup {
			problems = append(problems, r.Subject+": two rows in "+workerActionsInventory)
		}
		byName[r.Subject] = r
		if !slices.Contains(accepted, r.Subject) {
			problems = append(problems, r.Subject+": has a row in "+workerActionsInventory+" and the catalogue does not accept it")
		}
	}
	for _, name := range accepted {
		r, ok := byName[name]
		if !ok {
			problems = append(problems, name+": the catalogue accepts it and "+workerActionsInventory+" has no row")
			continue
		}
		i := slices.IndexFunc(m.Actions, func(a matrixAction) bool { return a.Name == name })
		if i < 0 {
			// The matrix checks above report a name it lacks.
			continue
		}
		a := m.Actions[i]
		if a.Phase != "" {
			if r.Runtime != runtimeAbsent || r.Attrs["phase"] != receivingPhases[name] {
				problems = append(problems, fmt.Sprintf("%s: row is %s with phase %q, want absent with phase %q",
					name, r.Runtime, r.Attrs["phase"], receivingPhases[name]))
			}
			continue
		}
		want := []inventoryEvidence{{Path: a.File, Anchor: a.Test}}
		if r.Runtime != runtimeDelivered || !slices.Equal(r.Evidence, want) {
			problems = append(problems, fmt.Sprintf("%s: row is %s with evidence %v, want delivered with %v",
				name, r.Runtime, r.Evidence, want))
		}
		if r.Attrs["ticket"] != a.Ticket || r.Attrs["scenario"] != scenarios[a.Ticket] {
			problems = append(problems, fmt.Sprintf("%s: row names ticket %q and scenario %q, want %q and %q",
				name, r.Attrs["ticket"], r.Attrs["scenario"], a.Ticket, scenarios[a.Ticket]))
		}
	}
	slices.Sort(problems)
	return problems
}

// inventoryProblemCases runs inventoryProblems over synthetic input: the
// agreeing input has no problem, and each case returns one naming the
// action.
func inventoryProblemCases(t *testing.T) {
	var m actionMatrix
	if err := json.Unmarshal([]byte(`{
		"actions": [
			{"name": "AFTER_CREATE", "ticket": "HOOK-02", "file": "internal/app/a_test.go", "test": "TestAccA"},
			{"name": "GENERIC_EVENT", "ticket": "EXE-02", "file": "internal/app/g_test.go", "test": "TestAccG"},
			{"name": "BEFORE_STATISTICS_REPLICATION", "phase": "P37"}
		],
		"scenarios": [{"ticket": "HOOK-02", "feature": "f.feature", "scenario": "an AFTER_CREATE worker runs"}]
	}`), &m); err != nil {
		t.Fatal(err)
	}
	accepted := []string{"AFTER_CREATE", "BEFORE_STATISTICS_REPLICATION", "GENERIC_EVENT"}
	rows := func() []inventoryRow {
		return []inventoryRow{
			{
				Subject: "AFTER_CREATE", Runtime: runtimeDelivered,
				Evidence: []inventoryEvidence{{Path: "internal/app/a_test.go", Anchor: "TestAccA"}},
				Attrs:    map[string]string{"ticket": "HOOK-02", "scenario": "an AFTER_CREATE worker runs"},
			},
			{
				Subject: "BEFORE_STATISTICS_REPLICATION", Runtime: runtimeAbsent,
				Gap: "GAP-EVENT-0002", Attrs: map[string]string{"phase": "P37"},
			},
			{
				Subject: "GENERIC_EVENT", Runtime: runtimeDelivered,
				Evidence: []inventoryEvidence{{Path: "internal/app/g_test.go", Anchor: "TestAccG"}},
				Attrs:    map[string]string{"ticket": "EXE-02"},
			},
		}
	}
	if got := inventoryProblems(accepted, m, rows()); len(got) != 0 {
		t.Fatalf("agreeing input: %q", got)
	}
	cases := []struct {
		name     string
		accepted []string
		rows     func() []inventoryRow
		want     string
	}{
		{
			name:     "an accepted name with no row",
			accepted: append(slices.Clone(accepted), "AFTER_MOVE"),
			rows:     rows,
			want:     "AFTER_MOVE: the catalogue accepts it",
		},
		{
			name:     "a row for a name that is not accepted",
			accepted: accepted,
			rows: func() []inventoryRow {
				return append(rows(), inventoryRow{Subject: "AFTER_NOTHING", Runtime: runtimeAbsent})
			},
			want: "AFTER_NOTHING: has a row",
		},
		{
			name:     "a produced row whose evidence differs from the matrix",
			accepted: accepted,
			rows: func() []inventoryRow {
				r := rows()
				r[0].Evidence = []inventoryEvidence{{Path: "internal/app/a_test.go", Anchor: "TestAccB"}}
				return r
			},
			want: "AFTER_CREATE: row is delivered with evidence",
		},
		{
			name:     "a produced row naming another ticket",
			accepted: accepted,
			rows: func() []inventoryRow {
				r := rows()
				r[2].Attrs["scenario"] = "a scenario EXE-02 does not have"
				return r
			},
			want: "GENERIC_EVENT: row names ticket",
		},
		{
			name:     "a phase-owned row naming another phase",
			accepted: accepted,
			rows: func() []inventoryRow {
				r := rows()
				r[1].Attrs["phase"] = "P27"
				return r
			},
			want: "BEFORE_STATISTICS_REPLICATION: row is absent with phase \"P27\"",
		},
		{
			name:     "two rows for one name",
			accepted: accepted,
			rows:     func() []inventoryRow { return append(rows(), rows()[1]) },
			want:     "BEFORE_STATISTICS_REPLICATION: two rows",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inventoryProblems(tc.accepted, m, tc.rows())
			if !slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, tc.want) }) {
				t.Fatalf("no problem starts %q; got %q", tc.want, got)
			}
		})
	}
}

// checkProducer fails unless file declares the test function and names
// the action as a whole word: a test that never names the action cannot be
// the one that proves it.
func checkProducer(t *testing.T, action, file, test string) {
	t.Helper()
	path := repopath.Path(t, file)
	src, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: %v", action, err)
		return
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Errorf("%s: %v", action, err)
		return
	}
	declared := slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
		fn, ok := d.(*ast.FuncDecl)
		return ok && fn.Recv == nil && fn.Name.Name == test
	})
	if !declared {
		t.Errorf("%s: %s declares no %s", action, file, test)
	}
	if !regexp.MustCompile(`\b` + action + `\b`).Match(src) {
		t.Errorf("%s: %s never names the action", action, file)
	}
}
