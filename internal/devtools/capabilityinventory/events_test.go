package capabilityinventory

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// eventKinds are the kinds whose gaps name the producer an accepted name
// is waiting for (INV-09).
var eventKinds = []string{"worker-action", "webhook-event"}

// phaseName is a phase as the plan's headings write it.
var phaseName = regexp.MustCompile(`^P[0-9]+[a-z]?$`)

// buildStatus returns the Status cell of each row of the plan's "Build
// status" table, keyed by the phase that begins the row's first cell.
func buildStatus(plan string) map[string]string {
	status := map[string]string{}
	// A Windows checkout gives the plan CRLF line ends.
	plan = strings.ReplaceAll(plan, "\r\n", "\n")
	_, section, found := strings.Cut(plan, "\n## Build status\n")
	if !found {
		return status
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for line := range strings.Lines(section) {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) < 4 {
			continue
		}
		// The header row's "Phase" is not a phase.
		if phase, _, _ := strings.Cut(strings.TrimSpace(cells[1]), " "); phaseName.MatchString(phase) {
			status[phase] = strings.TrimSpace(cells[2])
		}
	}
	return status
}

// closedEventGaps returns a problem, naming the gap, for each gap an event
// row cites whose owning phase the plan reports as done or qualified, and
// for each worker-action row whose gap has another phase than the row's
// attrs.phase. A gap no phase is open for cannot own the producer: "no
// 'later' item lacks a phase" (plan § P20, exit criteria).
func closedEventGaps(files map[string]KindFile, gaps []Gap, status map[string]string) []string {
	byID := map[string]Gap{}
	for _, g := range gaps {
		byID[g.ID] = g
	}
	var problems []string
	for _, kind := range eventKinds {
		for _, r := range files[kind].Rows {
			g, ok := byID[r.Gap]
			if !ok {
				// No gap, or one Validate reports as unknown.
				continue
			}
			if s := status[g.Phase]; strings.HasPrefix(s, "Done") || strings.HasPrefix(s, "Qualified") {
				problems = append(problems, g.ID+": cited by "+kind+" "+r.Subject+", owned by "+g.Phase+
					", which the plan reports as "+s)
			}
			if kind == "worker-action" && g.Phase != r.Attrs["phase"] {
				problems = append(problems, g.ID+": owned by "+g.Phase+"; worker-action "+r.Subject+
					" names phase "+r.Attrs["phase"])
			}
		}
	}
	slices.Sort(problems)
	return slices.Compact(problems)
}

// TestUnitNoEventGapIsOwnedByAClosedPhase checks the committed event rows,
// then rejects each synthetic case naming its gap.
func TestUnitNoEventGapIsOwnedByAClosedPhase(t *testing.T) {
	t.Run("committed inventory", committedEventGaps)
	closedEventGapCases(t)
}

func committedEventGaps(t *testing.T) {
	inv, found := Load(repopath.Path(t, inventoryDir))
	for _, p := range found {
		t.Error(p)
	}
	for _, kind := range eventKinds {
		if len(inv.Files[kind].Rows) == 0 {
			t.Errorf("the inventory has no %s rows", kind)
		}
	}
	status := buildStatus(string(repopath.Read(t, "docs/implementation/plan.md")))
	if !strings.HasPrefix(status["P16"], "Qualified") || status["P28"] == "" {
		t.Fatalf("the plan's Build status table did not parse: P16 %q, P28 %q", status["P16"], status["P28"])
	}
	for _, p := range closedEventGaps(inv.Files, inv.Gaps.Gaps, status) {
		t.Error(p)
	}
	// P16 built archive and restore and closed without their webhook
	// producer, so the gap is P28's.
	for _, subject := range []string{"artifact_lifecycle/archive", "artifact_lifecycle/restore"} {
		r, ok := inv.Row("webhook-event", subject)
		i := slices.IndexFunc(inv.Gaps.Gaps, func(g Gap) bool { return ok && g.ID == r.Gap })
		if i < 0 || inv.Gaps.Gaps[i].Phase != "P28" {
			t.Errorf("%s: row %t, gap %q is not owned by P28", subject, ok, r.Gap)
		}
	}
}

func closedEventGapCases(t *testing.T) {
	status := buildStatus("# Plan\n\n## Build status\n\n| Phase | Status | Notes |\n|---|---|---|\n" +
		"| P15 Release bundles | Done (2026-12-01) | x |\n" +
		"| P16 Cold storage archive and retention | Qualified on merged main | x |\n" +
		"| P19a Observation-dependent compatibility | Implemented; qualification #1771 pending | x |\n" +
		"| P27 Advanced Security and Curation | Not started | x |\n" +
		"| P37 Advanced replication | Not started | x |\n\n## P0: Foundations\n\n| P99 Not status | Done | x |\n")
	if len(status) != 5 || status["P99"] != "" {
		t.Fatalf("buildStatus = %v", status)
	}
	gap := func(id, phase string) Gap { return Gap{ID: id, Phase: phase} }
	webhook := func(subject, id string) map[string]KindFile {
		return map[string]KindFile{"webhook-event": {Rows: []Row{{Subject: subject, Runtime: RuntimeAbsent, Gap: id}}}}
	}
	worker := func(subject, id, phase string) map[string]KindFile {
		return map[string]KindFile{"worker-action": {Rows: []Row{
			{Subject: subject, Runtime: RuntimeAbsent, Gap: id, Attrs: map[string]string{"phase": phase}},
		}}}
	}
	cases := []struct {
		name  string
		files map[string]KindFile
		gaps  []Gap
		want  string
	}{
		{
			"a gap owned by a qualified phase", webhook("artifact_lifecycle/archive", "GAP-EVENT-0001"),
			[]Gap{gap("GAP-EVENT-0001", "P16")},
			"GAP-EVENT-0001: cited by webhook-event artifact_lifecycle/archive, owned by P16",
		},
		{
			"a gap owned by a done phase", webhook("release_bundle/created", "GAP-EVENT-0002"),
			[]Gap{gap("GAP-EVENT-0002", "P15")},
			"GAP-EVENT-0002: cited by webhook-event release_bundle/created, owned by P15",
		},
		{
			"a worker-action row whose gap has another phase", worker("BEFORE_STATISTICS_REPLICATION", "GAP-EVENT-0003", "P37"),
			[]Gap{gap("GAP-EVENT-0003", "P27")},
			"GAP-EVENT-0003: owned by P27; worker-action BEFORE_STATISTICS_REPLICATION names phase P37",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := closedEventGaps(tc.files, tc.gaps, status)
			if !containing(got, tc.want) {
				t.Fatalf("no problem contains %q; got %q", tc.want, got)
			}
		})
	}
	// Open phases, a matching attrs.phase and a row with no or an unknown
	// gap are no problem.
	files := worker("BEFORE_STATISTICS_REPLICATION", "GAP-EVENT-0001", "P37")
	files["webhook-event"] = KindFile{Rows: []Row{
		{Subject: "artifact/copied", Runtime: RuntimePartial, Gap: "GAP-EVENT-0002"},
		{Subject: "artifact/deployed", Runtime: RuntimeDelivered},
		{Subject: "curation", Runtime: RuntimeAbsent, Gap: "GAP-EVENT-0009"},
	}}
	if got := closedEventGaps(files, []Gap{gap("GAP-EVENT-0001", "P37"), gap("GAP-EVENT-0002", "P19a")}, status); len(got) != 0 {
		t.Errorf("open phases: %q", got)
	}
	if got := buildStatus("# Plan without the table\n"); len(got) != 0 {
		t.Errorf("buildStatus without the section = %v", got)
	}
}
