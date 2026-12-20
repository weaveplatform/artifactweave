package capabilityguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	inventory "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	gapA   = "GAP-ACC-0001"
	gapB   = "GAP-ACC-0002"
	rowX   = "GET /x"
	rowKey = "operation GET /x"
	// evidenceDoc exists under the root changeRoot builds.
	evidenceDoc = "docs/implementation/plan.md"
)

// changeInventory is the base of every change-guard case: two gaps, one
// closed, and three operation rows, one delivered.
func changeInventory() inventory.Inventory {
	return inventory.Inventory{
		Gaps: inventory.GapFile{Schema: 1, Areas: map[string]string{"ACC": "Access"}, Gaps: []inventory.Gap{
			{
				ID: gapA, Title: "SCIM", Current: "501", Contract: []string{"https://example.test/scim"}, Phase: "P22",
				DependsOn:  []string{},
				Acceptance: inventory.Acceptance{Path: "test/acceptance/features/scim.feature", Anchor: "A user is provisioned", Proves: "p"},
				Status:     inventory.StatusOpen,
			},
			{
				ID: gapB, Title: "Tokens", Current: "done", Contract: []string{"https://example.test/tokens"}, Phase: "P21",
				DependsOn:  []string{},
				Acceptance: inventory.Acceptance{Path: "test/acceptance/features/tokens.feature", Anchor: "A token is revoked", Proves: "p"},
				Status:     inventory.StatusClosed, ClosedBy: 7,
			},
		}},
		Files: map[string]inventory.KindFile{"operation": {Schema: 1, Kind: "operation", Rows: []inventory.Row{
			{Subject: rowX, Schema: "present", Runtime: inventory.RuntimeStub, Gap: gapA},
			{Subject: "GET /y", Schema: "present", Runtime: inventory.RuntimeDelivered, Evidence: []inventory.Evidence{{Path: "a_test.go", Anchor: "TestAccY"}}},
			{Subject: "GET /z", Schema: "present", Runtime: inventory.RuntimePartial, Gap: gapA},
		}}},
	}
}

// changeRoot is a repository root that holds the evidence file.
func changeRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "implementation"), 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "docs", "implementation"), "plan.md", "# Plan\n")
	return root
}

func gapOf(inv *inventory.Inventory, id string) *inventory.Gap {
	for i := range inv.Gaps.Gaps {
		if inv.Gaps.Gaps[i].ID == id {
			return &inv.Gaps.Gaps[i]
		}
	}
	return nil
}

func rowOf(inv *inventory.Inventory, subject string) *inventory.Row {
	rows := inv.Files["operation"].Rows
	for i := range rows {
		if rows[i].Subject == subject {
			return &rows[i]
		}
	}
	return nil
}

func dropOperation(inv *inventory.Inventory, subject string) {
	file := inv.Files["operation"]
	file.Rows = slices.DeleteFunc(slices.Clone(file.Rows), func(r inventory.Row) bool { return r.Subject == subject })
	inv.Files["operation"] = file
}

func addOperation(inv *inventory.Inventory, row inventory.Row) {
	file := inv.Files["operation"]
	file.Rows = append(slices.Clone(file.Rows), row)
	inv.Files["operation"] = file
}

func record(subject, change, from, to string) Change {
	return Change{Subject: subject, Change: change, From: from, To: to, Reason: "The plan moved it.", Evidence: evidenceDoc}
}

func text(problems []inventory.Problem) []string {
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, p.String())
	}
	return out
}

func TestUnitChangeGuardRequiresARecord(t *testing.T) {
	root := changeRoot(t)
	for _, tc := range []struct {
		name   string
		change func(head *inventory.Inventory)
		want   string
		record Change
	}{
		{
			"a gap's phase differs",
			func(head *inventory.Inventory) { gapOf(head, gapA).Phase = "P24" },
			`gaps.json: GAP-ACC-0001 moved from P22 to P24 without a "moved" record`,
			record(gapA, ChangeMoved, "P22", "P24"),
		},
		{
			"a gap's acceptance test differs",
			func(head *inventory.Inventory) { gapOf(head, gapA).Acceptance.Anchor = "A user is deactivated" },
			`gaps.json: GAP-ACC-0001 changed its acceptance test without a "reaccepted" record`,
			record(
				gapA, ChangeReaccepted,
				"test/acceptance/features/scim.feature#A user is provisioned",
				"test/acceptance/features/scim.feature#A user is deactivated",
			),
		},
		{
			"a gap is reopened",
			func(head *inventory.Inventory) {
				g := gapOf(head, gapB)
				g.Status, g.ClosedBy = inventory.StatusOpen, 0
			},
			`gaps.json: GAP-ACC-0002 was reopened without a "reopened" record`,
			record(gapB, ChangeReopened, "", ""),
		},
		{
			"a row is removed",
			func(head *inventory.Inventory) { dropOperation(head, rowX) },
			`operations.json: operation GET /x was removed without a "removed" record`,
			record(rowKey, ChangeRemoved, "", ""),
		},
		{
			"a row is rehomed",
			func(head *inventory.Inventory) { rowOf(head, rowX).Gap = gapB },
			`operations.json: operation GET /x moved from GAP-ACC-0001 to GAP-ACC-0002 without a "rehomed" record`,
			record(rowKey, ChangeRehomed, gapA, gapB),
		},
		{
			"a row is no longer delivered",
			func(head *inventory.Inventory) {
				r := rowOf(head, "GET /y")
				r.Runtime, r.Gap = inventory.RuntimePartial, gapA
			},
			`operations.json: operation GET /y is no longer delivered, without a "regressed" record`,
			record("operation GET /y", ChangeRegressed, "delivered", "partial"),
		},
		{
			// The second way to explain a removed row: the gap follows the
			// code to the row's new subject.
			"a row is renamed",
			func(head *inventory.Inventory) {
				dropOperation(head, rowX)
				addOperation(head, inventory.Row{Subject: "GET /x2", Schema: "present", Runtime: inventory.RuntimeStub, Gap: gapA})
			},
			`operations.json: operation GET /x was removed without a "removed" record`,
			record(rowKey, ChangeRenamed, "", "operation GET /x2"),
		},
	} {
		base, head := changeInventory(), changeInventory()
		tc.change(&head)
		t.Run(tc.name+"/without a record", func(t *testing.T) {
			if got := text(ChangeProblems(root, base, head, nil, nil)); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("ChangeProblems = %q, want %q", got, []string{tc.want})
			}
		})
		t.Run(tc.name+"/with a record", func(t *testing.T) {
			if got := text(ChangeProblems(root, base, head, nil, []Change{tc.record})); len(got) != 0 {
				t.Errorf("ChangeProblems with %+v = %q, want none", tc.record, got)
			}
		})
	}

	// A record of the right kind with the wrong from or to explains nothing,
	// and a rename must point at a row that is new at the head.
	base, head := changeInventory(), changeInventory()
	gapOf(&head, gapA).Phase = "P24"
	got := text(ChangeProblems(root, base, head, nil, []Change{record(gapA, ChangeMoved, "P22", "P25")}))
	if want := []string{
		"changes.json: record 1 explains no change in this pull request",
		`gaps.json: GAP-ACC-0001 moved from P22 to P24 without a "moved" record`,
	}; !slices.Equal(got, want) {
		t.Errorf("a record with the wrong to: %q, want %q", got, want)
	}
	head = changeInventory()
	dropOperation(&head, rowX)
	for _, to := range []string{"operation GET /y", "operation GET /absent"} {
		got := text(ChangeProblems(root, base, head, nil, []Change{record(rowKey, ChangeRenamed, "", to)}))
		if len(got) != 2 || !strings.Contains(got[1], `was removed without a "removed" record`) {
			t.Errorf("a rename to %s: %q, want the removal reported", to, got)
		}
	}
}

func TestUnitChangeGuardNeverAcceptsADeletedGap(t *testing.T) {
	root := changeRoot(t)
	const want = "gaps.json: GAP-ACC-0002 was deleted; a gap is closed, never removed"
	base, head := changeInventory(), changeInventory()
	// The area has fewer gaps at the head than at the base.
	head.Gaps.Gaps = head.Gaps.Gaps[:1]
	for name, log := range map[string][]Change{
		"no record": nil,
		"a record of every kind": {
			record(gapB, ChangeMoved, "P21", "P24"),
			record(gapB, ChangeReopened, "", ""),
			record(gapB, ChangeRemoved, "", ""),
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := text(ChangeProblems(root, base, head, nil, log)); !slices.Contains(got, want) {
				t.Errorf("ChangeProblems = %q, want %q among them", got, want)
			}
		})
	}
	// The reuse the inventory's own checker cannot see: the last gap deleted
	// and its number given to another. The ID is still there, so it shows as
	// a gap whose phase and acceptance test changed.
	t.Run("the number reused", func(t *testing.T) {
		head := changeInventory()
		*gapOf(&head, gapB) = inventory.Gap{
			ID: gapB, Title: "Something else", Phase: "P30", DependsOn: []string{},
			Acceptance: inventory.Acceptance{Path: "test/acceptance/features/other.feature", Anchor: "Another"},
			Status:     inventory.StatusClosed, ClosedBy: 9,
		}
		got := text(ChangeProblems(root, base, head, nil, nil))
		if want := []string{
			`gaps.json: GAP-ACC-0002 changed its acceptance test without a "reaccepted" record`,
			`gaps.json: GAP-ACC-0002 moved from P21 to P30 without a "moved" record`,
		}; !slices.Equal(got, want) {
			t.Errorf("ChangeProblems = %q, want %q", got, want)
		}
	})
}

func TestUnitChangeGuardAllowsSelfExplainingChanges(t *testing.T) {
	root := changeRoot(t)
	for name, change := range map[string]func(head *inventory.Inventory){
		"nothing changed": func(*inventory.Inventory) {},
		"a new row": func(head *inventory.Inventory) {
			addOperation(head, inventory.Row{Subject: "GET /new", Schema: "present", Runtime: inventory.RuntimeStub, Gap: gapA})
		},
		"a new kind file": func(head *inventory.Inventory) {
			head.Files["refusal"] = inventory.KindFile{Schema: 1, Kind: "refusal", Rows: []inventory.Row{{Subject: "a.go#F"}}}
		},
		"a new gap": func(head *inventory.Inventory) {
			head.Gaps.Gaps = append(head.Gaps.Gaps, inventory.Gap{ID: "GAP-ACC-0003", Phase: "P30", Status: inventory.StatusOpen})
		},
		"an edited title":      func(head *inventory.Inventory) { gapOf(head, gapA).Title = "SCIM provisioning" },
		"an edited current":    func(head *inventory.Inventory) { gapOf(head, gapA).Current = "Sixteen operations answer 501." },
		"an edited contract":   func(head *inventory.Inventory) { gapOf(head, gapA).Contract = []string{"https://example.test/v2"} },
		"an edited depends_on": func(head *inventory.Inventory) { gapOf(head, gapA).DependsOn = []string{"P21"} },
		"an edited proves":     func(head *inventory.Inventory) { gapOf(head, gapA).Acceptance.Proves = "Reworded." },
		"an edited note":       func(head *inventory.Inventory) { rowOf(head, rowX).Note = "Reworded." },
		"a row delivered with evidence": func(head *inventory.Inventory) {
			r := rowOf(head, rowX)
			r.Runtime, r.Gap = inventory.RuntimeDelivered, ""
			r.Evidence = []inventory.Evidence{{Path: "a_test.go", Anchor: "TestAccX"}}
		},
		"a row's runtime changes under the same gap": func(head *inventory.Inventory) {
			rowOf(head, rowX).Runtime = inventory.RuntimePartial
		},
		"a gap closed with closed_by": func(head *inventory.Inventory) {
			g := gapOf(head, gapA)
			g.Status, g.ClosedBy = inventory.StatusClosed, 12
		},
	} {
		t.Run(name, func(t *testing.T) {
			base, head := changeInventory(), changeInventory()
			change(&head)
			if got := text(ChangeProblems(root, base, head, nil, nil)); len(got) != 0 {
				t.Errorf("ChangeProblems = %q, want none", got)
			}
		})
	}
}

// logJSON writes records as a canonical changes.json.
func logJSON(records ...string) string {
	if len(records) == 0 {
		return "{\n  \"schema\": 1,\n  \"changes\": []\n}\n"
	}
	return "{\n  \"schema\": 1,\n  \"changes\": [\n    " + strings.Join(records, ",\n    ") + "\n  ]\n}\n"
}

const validRecord = `{
      "subject": "GAP-ACC-0001",
      "change": "moved",
      "from": "P22",
      "to": "P24",
      "reason": "The plan moved it.",
      "evidence": "docs/implementation/plan.md#p24"
    }`

func TestUnitChangeRecordsHaveAValidForm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ChangesFile)
	// The directory holds neither an inventory nor the evidence file: the
	// form check looks at neither.
	write(t, dir, ChangesFile, logJSON(validRecord, validRecord))
	changes, problems := ReadChanges(path)
	if len(problems) != 0 || len(changes) != 2 || changes[1] != (Change{
		Subject: gapA, Change: ChangeMoved, From: "P22", To: "P24",
		Reason: "The plan moved it.", Evidence: "docs/implementation/plan.md#p24",
	}) {
		t.Fatalf("ReadChanges of a valid log = %+v, %q", changes, text(problems))
	}

	mutate := func(old, replacement string) string { return strings.Replace(validRecord, old, replacement, 1) }
	for _, tc := range []struct{ name, content, want string }{
		{"not JSON", "{", "changes.json: does not decode: "},
		{"unknown top-level key", `{"schema": 1, "changes": [], "why": 1}`, `changes.json: does not decode: json: unknown field "why"`},
		{"trailing data", logJSON() + "{}", "changes.json: does not decode: data after the JSON value"},
		{"wrong schema", strings.Replace(logJSON(), `"schema": 1`, `"schema": 2`, 1), "changes.json: schema must be 1"},
		{"not canonical", `{"schema": 1, "changes": []}`, "changes.json: is not in canonical form"},
		{
			"unknown key in a record",
			logJSON(validRecord, mutate(`"from"`, `"pr": 12, "from"`)),
			`changes.json: record 2: does not decode: json: unknown field "pr"`,
		},
		{"empty reason", logJSON(mutate(`"The plan moved it."`, `" "`)), "changes.json: record 1: reason is empty"},
		{"empty evidence", logJSON(mutate(`"docs/implementation/plan.md#p24"`, `""`)), "changes.json: record 1: evidence is empty"},
		{
			"evidence outside the repository",
			logJSON(mutate(`docs/implementation/plan.md#p24`, `../plan.md`)),
			`changes.json: record 1: evidence "../plan.md" is not a repository path`,
		},
		{"unknown change", logJSON(mutate(`"moved"`, `"deleted"`)), `changes.json: record 1: unknown change "deleted"`},
		{
			"subject is neither a gap nor a row",
			logJSON(mutate(`"GAP-ACC-0001"`, `"route GET /x"`)),
			`changes.json: record 1: subject "route GET /x" is neither a gap ID nor "<kind> <subject>" of a registered kind`,
		},
		{
			"a gap change on a row",
			logJSON(mutate(`"GAP-ACC-0001"`, `"operation GET /x"`)),
			`changes.json: record 1: a "moved" record's subject is a gap ID, not "operation GET /x"`,
		},
		{
			"a row change on a gap",
			logJSON(mutate(`"moved"`, `"rehomed"`)),
			`changes.json: record 1: a "rehomed" record's subject is a row's "<kind> <subject>", not "GAP-ACC-0001"`,
		},
		{"from absent where required", logJSON(mutate("\"from\": \"P22\",\n      ", "")), `changes.json: record 1: a "moved" record requires from`},
		{"to absent where required", logJSON(mutate("\"to\": \"P24\",\n      ", "")), `changes.json: record 1: a "moved" record requires to`},
		{
			"from present where omitted",
			logJSON(mutate(`"moved"`, `"reopened"`)),
			`changes.json: record 1: a "reopened" record carries no from`,
		},
		{
			"to present where omitted",
			logJSON(mutate(`"moved"`, `"reopened"`)),
			`changes.json: record 1: a "reopened" record carries no to`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, ChangesFile, tc.content)
			_, problems := ReadChanges(path)
			if !slices.ContainsFunc(text(problems), func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Errorf("ReadChanges = %q, want a problem containing %q", text(problems), tc.want)
			}
		})
	}
	if _, problems := ReadChanges(filepath.Join(dir, "absent.json")); len(problems) != 1 ||
		!strings.HasPrefix(problems[0].String(), "changes.json: cannot be read: ") || strings.Contains(problems[0].String(), dir) {
		t.Errorf("ReadChanges of a missing file = %q", text(problems))
	}
}

func TestUnitChangeGuardChecksNewRecordsOnly(t *testing.T) {
	root := changeRoot(t)
	base, head := changeInventory(), changeInventory()
	gapOf(&head, gapA).Phase = "P24"
	moved := record(gapA, ChangeMoved, "P22", "P24")

	// New records: one explains the change; one explains nothing; one names
	// evidence that does not exist.
	unexplained := record(gapB, ChangeReopened, "", "")
	noEvidence := record(gapA, ChangeMoved, "P22", "P24")
	noEvidence.Evidence = "docs/absent.md#section"
	got := text(ChangeProblems(root, base, head, nil, []Change{moved, unexplained, noEvidence}))
	if want := []string{
		"changes.json: record 2 explains no change in this pull request",
		"changes.json: record 3: evidence path docs/absent.md does not exist",
	}; !slices.Equal(got, want) {
		t.Errorf("new records: %q, want %q", got, want)
	}

	// The same three records already at the base: the change they once
	// explained is no longer between base and head, and the evidence file
	// has since been renamed. Neither is reported.
	log := []Change{moved, unexplained, noEvidence}
	if got := text(ChangeProblems(t.TempDir(), head, head, log, log)); len(got) != 0 {
		t.Errorf("records already at the base: %q, want none", got)
	}
	// An old record does not explain a new change either.
	if got := text(ChangeProblems(root, base, head, log, log)); !slices.Equal(got, []string{
		`gaps.json: GAP-ACC-0001 moved from P22 to P24 without a "moved" record`,
	}) {
		t.Errorf("an old record against a new change: %q", got)
	}
}

func TestUnitChangeRecordsAreAppendOnly(t *testing.T) {
	root := changeRoot(t)
	inv := changeInventory()
	first, second := record(gapA, ChangeMoved, "P20", "P22"), record(rowKey, ChangeRehomed, gapB, gapA)
	baseLog := []Change{first, second}
	edited := first
	edited.Reason = "Another reason."
	for _, tc := range []struct {
		name string
		head []Change
		want []string
	}{
		{"unchanged", []Change{first, second}, nil},
		{"removed", []Change{first}, []string{"changes.json: record 2 was removed or edited"}},
		{"emptied", nil, []string{
			"changes.json: record 1 was removed or edited",
			"changes.json: record 2 was removed or edited",
		}},
		{"edited", []Change{edited, second}, []string{"changes.json: record 1 was removed or edited"}},
		{"reordered", []Change{second, first}, []string{
			"changes.json: record 1 was removed or edited",
			"changes.json: record 2 was removed or edited",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := text(ChangeProblems(root, inv, inv, baseLog, tc.head)); !slices.Equal(got, tc.want) {
				t.Errorf("ChangeProblems = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnitChangeGuardSkipsWithoutABase(t *testing.T) {
	root := changeRoot(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ChangesFile)
	// A log with a form fault, and a head that differs from the base in a
	// way that needs a record.
	write(t, dir, ChangesFile, logJSON(strings.Replace(validRecord, `"The plan moved it."`, `""`, 1)))
	base, head := changeInventory(), changeInventory()
	dropOperation(&head, rowX)
	form := []string{"changes.json: record 1: reason is empty"}

	for name, flag := range map[string]struct {
		given bool
		value string
	}{"flag absent": {false, ""}, "empty value": {true, ""}} {
		t.Run(name, func(t *testing.T) {
			compare, _, err := BaseMode(flag.given, flag.value)
			if err != nil || compare {
				t.Fatalf("BaseMode = %t, %v", compare, err)
			}
			if got := text(CheckChanges(compare, root, path, base, head, nil)); !slices.Equal(got, form) {
				t.Errorf("CheckChanges without a base = %q, want only %q", got, form)
			}
		})
	}
	compare, _, _ := BaseMode(true, "0123abc")
	got := text(CheckChanges(compare, root, path, base, head, nil))
	if want := []string{
		"changes.json: record 1 explains no change in this pull request",
		form[0],
		`operations.json: operation GET /x was removed without a "removed" record`,
	}; !slices.Equal(got, want) {
		t.Errorf("CheckChanges with a base = %q, want %q", got, want)
	}
}

func TestUnitChangeGuardPassesOnTheRepository(t *testing.T) {
	changes, problems := ReadChanges(repopath.Path(t, inventoryDir+"/"+ChangesFile))
	for _, p := range problems {
		t.Error(p)
	}
	// Every committed record names evidence that still parses as a path;
	// whether it exists was checked in the pull request that added it.
	for i, c := range changes {
		if _, known := changeForms[c.Change]; !known {
			t.Errorf("record %d has the unknown change %q", i+1, c.Change)
		}
	}
}
