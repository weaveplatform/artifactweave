package workers

import (
	"encoding/json"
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
// (QUA-02, #2268), kept as data; TestUnitEveryActionHasAProducer
// holds it to the catalogue.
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
// fails here rather than leaving a dead reference; and each hook ticket
// names a jf scenario of its feature that exists.
func TestUnitEveryActionHasAProducer(t *testing.T) {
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
