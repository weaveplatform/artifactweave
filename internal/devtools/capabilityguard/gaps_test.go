package capabilityguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	inventory "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	inventoryDir = "docs/implementation/capability-inventory"
	treeLedger   = "docs/research/api-reliability/operations.json"
	treeBaseline = "api/parity-baseline.json"
)

// tree is the fixture repository GapItems reads: a ledger, a baseline and Go
// source written for this test.
var tree = filepath.Join("testdata", "tree")

func TestUnitGapItemsReadEverySource(t *testing.T) {
	items, err := GapItems(tree)
	if err != nil {
		t.Fatal(err)
	}
	site := []string{inventory.RuntimeRefused, inventory.RuntimeDelivered, inventory.RuntimeBinding}
	want := []Item{
		// The second chi pattern of a stub operation may be a binding to it;
		// a stub pattern of no spec operation, and the operation itself, may
		// not.
		{"stub", "operation", "GET /svc/api/v1/files/*", []string{"stub", "binding"}, treeLedger},
		{"stub", "operation", "GET /svc/api/v1/files/{path}", []string{"stub"}, treeLedger},
		{"stub", "operation", "GET /svc/api/v1/other/*", []string{"stub"}, treeLedger},
		{"stub", "operation", "GET /worker/api/v1/workers", []string{"stub"}, treeLedger},
		{"product refusal", "operation", "GET /xray/*", []string{"refused"}, treeLedger},
		{"product refusal", "operation", "POST /xray/*", []string{"refused"}, treeLedger},
		{"product absence", "operation", "GET /mc/*", []string{"absent"}, treeLedger},
		{"missing route", "operation", "DELETE /mc/api/v1/things/{}", nil, treeBaseline},
		{"parity exception", "parity-exception", "GET /svc/api/v1/things :: missing query parameter projectKey", nil, treeBaseline},
		{"parity exception", "parity-exception", "GET /svc/api/v1/things :: missing response 404", nil, treeBaseline},
		// The helpers' call sites in internal/app; the helpers themselves
		// are on the exclusion table.
		{"refusal site", "refusal", "internal/app/router.go#register", site, "internal/app/router.go:10"},
		{"refusal site", "refusal", "internal/app/router.go#registerStubs", site, "internal/app/router.go:14"},
		// An aliased import, in a method, twice: one item at the first use.
		{"refusal site", "refusal", "internal/svc/handler.go#(*Server).Create", site, "internal/svc/handler.go:14"},
		// A function literal belongs to the function that holds it.
		{"refusal site", "refusal", "internal/svc/handler.go#Mount", site, "internal/svc/handler.go:25"},
		// Two package-level declarations of one file: one item.
		{"refusal site", "refusal", "internal/svc/vars.go#package", site, "internal/svc/vars.go:6"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Errorf("GapItems:\n got %s\nwant %s", describe(items), describe(want))
	}
	for _, it := range items {
		if !slices.ContainsFunc(inventory.Kinds, func(k inventory.Kind) bool {
			return k.Name == it.RowKind && k.Subject.MatchString(it.Subject)
		}) {
			t.Errorf("%s: no registered kind takes this subject", it.Key())
		}
		for _, excluded := range []string{"_test.go", ".gen.go", "internal/platform/gen/", "internal/devtools/", "apierror.go", "other.go"} {
			if strings.Contains(it.Subject, excluded) {
				t.Errorf("%s: %s contributes an item", it.Key(), excluded)
			}
		}
	}

	// The detector itself reports the declaring and forwarding functions;
	// the exclusion table is what takes them out.
	sites, err := refusalSites(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{
		"internal/platform/httpkit/apierror/apierror.go#package",
		"internal/platform/httpkit/apierror/apierror.go#NotSupported",
		"internal/app/router.go#notSupported",
		"internal/app/router.go#handwrittenStub",
	} {
		if !slices.ContainsFunc(sites, func(it Item) bool { return it.Subject == subject }) {
			t.Errorf("the detector does not report %s, so the fixture does not prove its exclusion", subject)
		}
		if _, excluded := notRefusals[subject]; !excluded {
			t.Errorf("%s is not on the exclusion table", subject)
		}
	}
}

func describe(items []Item) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString("\n  " + it.Label + " | " + it.Key() + " | " + strings.Join(it.Runtimes, ",") + " | " + it.Where)
	}
	return b.String()
}

func TestUnitGapItemsReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, root string)
		want   string
	}{
		{"no ledger", func(t *testing.T, root string) { remove(t, root, treeLedger) }, treeLedger},
		{"ledger is not JSON", func(t *testing.T, root string) { put(t, root, treeLedger, "[") }, treeLedger},
		{"empty ledger", func(t *testing.T, root string) { put(t, root, treeLedger, "[]") }, "holds no route"},
		{"no baseline", func(t *testing.T, root string) { remove(t, root, treeBaseline) }, treeBaseline},
		{"no source directory", func(t *testing.T, root string) { remove(t, root, "pkg") }, "pkg: is not a directory of Go source"},
		{"source that does not parse", func(t *testing.T, root string) { put(t, root, "pkg/lib/bad.go", "package") }, "pkg/lib/bad.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.CopyFS(root, os.DirFS(tree)); err != nil {
				t.Fatal(err)
			}
			tc.break_(t, root)
			_, err := GapItems(root)
			if err == nil || !strings.Contains(filepath.ToSlash(err.Error()), tc.want) {
				t.Errorf("GapItems error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func put(t *testing.T, root, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

// The subjects of the synthetic guard set.
const (
	stubRoute    = "GET /worker/api/v1/workers"
	refusedRoute = "GET /xray/*"
	absentRoute  = "GET /mc/*"
	missingRoute = "DELETE /mc/api/v1/things/{}"
	finding      = "GET /svc/api/v1/things :: missing query parameter projectKey"
	siteSubject  = "internal/svc/handler.go#Mount"
	openGap      = "GAP-API-0001"
)

// guardSet is a fully mapped synthetic inventory, its live set and an empty
// list: the valid state each case of TestUnitGapGuardRejects breaks once.
type guardSet struct {
	inv   inventory.Inventory
	items []Item
	lists map[string][]string
}

func validGuardSet() *guardSet {
	row := func(subject, runtime string) inventory.Row {
		return inventory.Row{Subject: subject, Schema: inventory.SchemaPresent, Runtime: runtime, Gap: openGap}
	}
	site := []string{inventory.RuntimeRefused, inventory.RuntimeDelivered, inventory.RuntimeBinding}
	return &guardSet{
		inv: inventory.Inventory{
			Gaps: inventory.GapFile{Schema: 1, Gaps: []inventory.Gap{{ID: openGap, Status: inventory.StatusOpen}}},
			Files: map[string]inventory.KindFile{
				"operation": {Schema: 1, Kind: "operation", Rows: []inventory.Row{
					row(stubRoute, inventory.RuntimeStub),
					row(refusedRoute, inventory.RuntimeRefused),
					row(absentRoute, inventory.RuntimeAbsent),
					row(missingRoute, inventory.RuntimeAbsent),
				}},
				"parity-exception": {Schema: 1, Kind: "parity-exception", Rows: []inventory.Row{
					row(finding, inventory.RuntimePartial),
				}},
				"refusal": {Schema: 1, Kind: "refusal", Rows: []inventory.Row{
					row(siteSubject, inventory.RuntimeRefused),
				}},
			},
		},
		items: []Item{
			{LabelStub, "operation", stubRoute, []string{"stub"}, LedgerPath},
			{LabelProductRefusal, "operation", refusedRoute, []string{"refused"}, LedgerPath},
			{LabelProductAbsence, "operation", absentRoute, []string{"absent"}, LedgerPath},
			{LabelMissingRoute, "operation", missingRoute, nil, BaselinePath},
			{LabelParityException, "parity-exception", finding, nil, BaselinePath},
			{LabelRefusalSite, "refusal", siteSubject, site, "internal/svc/handler.go:25"},
		},
		lists: map[string][]string{ListGaps: {}},
	}
}

// dropRow removes the row; setRow changes it in place.
func (s *guardSet) dropRow(kind, subject string) {
	file := s.inv.Files[kind]
	file.Rows = slices.DeleteFunc(slices.Clone(file.Rows), func(r inventory.Row) bool { return r.Subject == subject })
	s.inv.Files[kind] = file
}

func (s *guardSet) setRow(kind, subject string, change func(*inventory.Row)) {
	for i := range s.inv.Files[kind].Rows {
		if s.inv.Files[kind].Rows[i].Subject == subject {
			change(&s.inv.Files[kind].Rows[i])
		}
	}
}

func (s *guardSet) dropItem(subject string) {
	s.items = slices.DeleteFunc(s.items, func(it Item) bool { return it.Subject == subject })
}

func (s *guardSet) list(keys ...string) { s.lists[ListGaps] = keys }

func TestUnitGapGuardRejects(t *testing.T) {
	runtime := func(value string) func(*inventory.Row) {
		return func(r *inventory.Row) { r.Runtime = value }
	}
	noGap := func(r *inventory.Row) { r.Gap = "" }
	for _, tc := range []struct {
		name   string
		mutate func(*guardSet)
		// want is a fragment of one problem; empty means no problem at all.
		want string
	}{
		{"fully mapped, empty list", func(*guardSet) {}, ""},
		{
			"unmapped stub",
			func(s *guardSet) { s.dropRow("operation", stubRoute) },
			"operations.json: unmapped stub: operation GET /worker/api/v1/workers",
		},
		{
			"unmapped product refusal",
			func(s *guardSet) { s.dropRow("operation", refusedRoute) },
			"unmapped product refusal: operation GET /xray/*",
		},
		{
			"unmapped product absence",
			func(s *guardSet) { s.dropRow("operation", absentRoute) },
			"unmapped product absence: operation GET /mc/*",
		},
		{
			"unmapped missing route",
			func(s *guardSet) { s.dropRow("operation", missingRoute) },
			"unmapped missing route: operation " + missingRoute,
		},
		{
			"unmapped parity exception",
			func(s *guardSet) { s.dropRow("parity-exception", finding) },
			"parity.json: unmapped parity exception: parity-exception " + finding,
		},
		{
			"unmapped refusal site",
			func(s *guardSet) { s.dropRow("refusal", siteSubject) },
			"refusals.json: unmapped refusal site: refusal " + siteSubject + " (internal/svc/handler.go:25)",
		},
		{
			"row is not mapped",
			func(s *guardSet) { s.setRow("operation", stubRoute, noGap) },
			"operation " + stubRoute + " has a row that is not mapped: cite an open gap",
		},
		{
			"row cites a closed gap",
			func(s *guardSet) { s.inv.Gaps.Gaps[0].Status = inventory.StatusClosed },
			"operation " + stubRoute + " has a row that is not mapped: cite an open gap",
		},
		{
			"list key removed while the item has no row",
			func(s *guardSet) {
				s.dropRow("operation", stubRoute)
				s.dropRow("operation", refusedRoute)
				s.list("operation " + refusedRoute)
			},
			"unmapped stub: operation " + stubRoute,
		},
		{
			"stale key: the row is mapped",
			func(s *guardSet) { s.list("operation " + stubRoute) },
			"unmapped-gaps.json: stale unmapped key (mapped): operation " + stubRoute,
		},
		{
			"stale key: no longer a gap",
			func(s *guardSet) {
				s.dropRow("operation", stubRoute)
				s.dropItem(stubRoute)
				s.list("operation " + stubRoute)
			},
			"unmapped-gaps.json: stale unmapped key (no longer a gap): operation " + stubRoute,
		},
		{
			"stub row is delivered",
			func(s *guardSet) {
				s.setRow("operation", stubRoute, func(r *inventory.Row) { r.Runtime, r.Gap = inventory.RuntimeDelivered, "" })
			},
			"operation " + stubRoute + ` is "delivered" but the ledger records stub: 501`,
		},
		{
			"stub row is partial",
			func(s *guardSet) { s.setRow("operation", stubRoute, runtime(inventory.RuntimePartial)) },
			"operation " + stubRoute + ` is "partial" but the ledger records stub: 501`,
		},
		{
			"stub alias row is a binding",
			func(s *guardSet) {
				s.items[0].Runtimes = []string{inventory.RuntimeStub, inventory.RuntimeBinding}
				s.setRow("operation", stubRoute, func(r *inventory.Row) { r.Runtime, r.Gap = inventory.RuntimeBinding, "" })
			},
			"",
		},
		{
			"stub alias row is delivered",
			func(s *guardSet) {
				s.items[0].Runtimes = []string{inventory.RuntimeStub, inventory.RuntimeBinding}
				s.setRow("operation", stubRoute, func(r *inventory.Row) { r.Runtime, r.Gap = inventory.RuntimeDelivered, "" })
			},
			"operation " + stubRoute + ` is "delivered" but the ledger records stub: 501 on a second pattern of a stub operation`,
		},
		{
			"product refusal row is not refused",
			func(s *guardSet) { s.setRow("operation", refusedRoute, runtime(inventory.RuntimeStub)) },
			"operation " + refusedRoute + ` is "stub" but the ledger records a product refusal`,
		},
		{
			"product absence row is not absent",
			func(s *guardSet) { s.setRow("operation", absentRoute, runtime(inventory.RuntimeRefused)) },
			"operation " + absentRoute + ` is "refused" but the ledger records a product absence`,
		},
		{
			"refusal site row is partial",
			func(s *guardSet) { s.setRow("refusal", siteSubject, runtime(inventory.RuntimePartial)) },
			"refusal " + siteSubject + ` is "partial" but internal/svc/handler.go:25 answers 501`,
		},
		{
			"refusal row with no 501 behind it",
			func(s *guardSet) { s.dropItem(siteSubject) },
			"refusals.json: refusal " + siteSubject + ": no 501 in that function; remove the row",
		},
		{
			"parity-exception row the baseline lacks",
			func(s *guardSet) { s.dropItem(finding) },
			"parity.json: parity-exception " + finding + ": not in api/parity-baseline.json; remove the row",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := validGuardSet()
			tc.mutate(s)
			problems := Check(s.inv, s.items, s.lists)
			if tc.want == "" {
				for _, p := range problems {
					t.Errorf("unexpected problem: %s", p)
				}
				return
			}
			if !slices.ContainsFunc(problems, func(p inventory.Problem) bool { return strings.Contains(p.String(), tc.want) }) {
				t.Errorf("no problem contains %q; got %v", tc.want, problems)
			}
		})
	}
}

// A listed item is excused in each of the two unmapped states, and the list
// Unmapped writes is exactly what excuses them.
func TestUnitGapGuardAcceptsListedItems(t *testing.T) {
	s := validGuardSet()
	s.dropRow("operation", stubRoute)
	s.setRow("operation", refusedRoute, func(r *inventory.Row) { r.Gap = "" })
	// A second item for the same row, as a missing route that is also a
	// stub would be, adds no second key.
	s.items = append(s.items, Item{LabelMissingRoute, "operation", stubRoute, nil, BaselinePath})
	keys := Unmapped(s.inv, s.items)
	if want := []string{"operation " + stubRoute, "operation " + refusedRoute}; !slices.Equal(keys, want) {
		t.Fatalf("Unmapped = %q, want %q", keys, want)
	}
	if got := Unmapped(validGuardSet().inv, validGuardSet().items); got == nil || len(got) != 0 {
		t.Errorf("Unmapped of a mapped set = %#v, want an empty, non-nil list", got)
	}
	s.list(keys...)
	for _, p := range Check(s.inv, s.items, s.lists) {
		t.Errorf("unexpected problem with the items listed: %s", p)
	}
	listed := Listed(map[string][]string{ListGaps: keys, "other": {"refusal " + siteSubject}})
	for key, want := range map[[2]string]bool{
		{"operation", stubRoute}:   true,
		{"refusal", siteSubject}:   true,
		{"operation", absentRoute}: false,
		{"refusal", "GET /x"}:      false,
	} {
		if got := listed(key[0], key[1]); got != want {
			t.Errorf("Listed(%q, %q) = %t, want %t", key[0], key[1], got, want)
		}
	}
}

func TestUnitGapGuardPassesOnTheRepository(t *testing.T) {
	root := repopath.Root(t)
	dir := repopath.Path(t, inventoryDir)
	inv, problems := inventory.Load(dir)
	for _, p := range problems {
		t.Errorf("load: %s", p)
	}
	items, err := GapItems(root)
	if err != nil {
		t.Fatal(err)
	}
	lists, err := ReadLists(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range Check(inv, items, lists) {
		t.Error(p)
	}
	// The same inventory must also pass the schema with the lists as its
	// predicate: a listed row is the only one that may lack its gap.
	for _, p := range inventory.Validate(inv, root, Listed(lists)) {
		t.Error(p)
	}

	// A truncated read cannot pass: the live set holds every stub of the
	// ledger, read here apart from the guard.
	var ledger []struct {
		Route string `json:"route"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(repopath.Read(t, LedgerPath), &ledger); err != nil {
		t.Fatal(err)
	}
	stubs := 0
	for _, row := range ledger {
		if row.State != "stub: 501" {
			continue
		}
		stubs++
		if !slices.ContainsFunc(items, func(it Item) bool {
			return it.Label == LabelStub && it.RowKind == "operation" && it.Subject == row.Route
		}) {
			t.Errorf("the live set lacks the stub %s", row.Route)
		}
	}
	if stubs == 0 {
		t.Error("the ledger records no stub: 501, so this test proves nothing")
	}
	for _, label := range []string{
		LabelStub, LabelProductRefusal, LabelProductAbsence, LabelMissingRoute, LabelParityException, LabelRefusalSite,
	} {
		if !slices.ContainsFunc(items, func(it Item) bool { return it.Label == label }) {
			t.Errorf("the live set holds no %s", label)
		}
	}

	// A dead entry of the exclusion table would hide nothing today and the
	// wrong function tomorrow.
	sites, err := refusalSites(root)
	if err != nil {
		t.Fatal(err)
	}
	for subject := range notRefusals {
		if !slices.ContainsFunc(sites, func(it Item) bool { return it.Subject == subject }) {
			t.Errorf("notRefusals names %s, which the detector does not report", subject)
		}
	}
}
