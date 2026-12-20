package capabilityguard

import (
	"cmp"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

// Check applies the gap guard to inv: items is the live set (GapItems) and
// lists the unmapped lists by name (ReadLists), of which the guard reads its
// own, ListGaps. Every item needs a mapped row or a key on the list; a row's
// runtime must be one the item allows; a key whose item is mapped, or is no
// longer live and has no row, is stale; and a refusal or parity-exception row
// with no item behind it must go. It returns every problem, sorted as the
// inventory's own are.
func Check(inv capabilityinventory.Inventory, items []Item, lists map[string][]string) []capabilityinventory.Problem {
	problems := checkItems(inv, items, ListGaps, lists[ListGaps], gapContradiction)
	live := map[string]bool{}
	for _, it := range items {
		live[it.Key()] = true
	}
	for _, rule := range []struct{ kind, message string }{
		{kindRefusal, "no 501 in that function; remove the row"},
		{kindParityException, "not in " + BaselinePath + "; remove the row"},
	} {
		for _, r := range inv.Files[rule.kind].Rows {
			if key := rule.kind + " " + r.Subject; !live[key] {
				problems = append(problems, capabilityinventory.Problem{
					File:    kindFile(rule.kind),
					Message: key + ": " + rule.message,
				})
			}
		}
	}
	return sorted(problems)
}

// gapContradiction says what a gap item's source records, for the problem of
// a row whose runtime it contradicts.
func gapContradiction(it Item) string {
	switch it.Label {
	case LabelStub:
		if slices.Contains(it.Runtimes, capabilityinventory.RuntimeBinding) {
			return "the ledger records stub: 501 on a second pattern of a stub operation; the row is stub or binding"
		}
		return "the ledger records stub: 501"
	case LabelProductRefusal:
		return "the ledger records a product refusal; the row is refused"
	case LabelProductAbsence:
		return "the ledger records a product absence; the row is absent"
	}
	return it.Where + " answers 501; the row is " + strings.Join(it.Runtimes, ", ")
}

// checkItems applies the rules every guard shares to one live set and its
// list: list is the list's name and keys its content. contradiction says, for
// an item whose row has a runtime outside Item.Runtimes, what the source
// records instead.
func checkItems(
	inv capabilityinventory.Inventory,
	items []Item,
	list string,
	keys []string,
	contradiction func(Item) string,
) []capabilityinventory.Problem {
	var problems []capabilityinventory.Problem
	report := func(file, message string) {
		problems = append(problems, capabilityinventory.Problem{File: file, Message: message})
	}
	listed := map[string]bool{}
	for _, key := range keys {
		listed[key] = true
	}
	live := map[string]bool{}
	for _, it := range items {
		key := it.Key()
		live[key] = true
		row, found := inv.Row(it.RowKind, it.Subject)
		switch {
		case !found:
			if !listed[key] {
				report(kindFile(it.RowKind), "unmapped "+it.Label+": "+key+" ("+it.Where+")")
			}
			continue
		case !row.Mapped(inv.Gaps) && !listed[key]:
			report(kindFile(it.RowKind), key+" has a row that is not mapped: cite an open gap")
		}
		if len(it.Runtimes) != 0 && !slices.Contains(it.Runtimes, row.Runtime) {
			report(kindFile(it.RowKind), key+" is \""+row.Runtime+"\" but "+contradiction(it))
		}
	}
	for _, key := range keys {
		kind, subject, _ := strings.Cut(key, " ")
		row, found := inv.Row(kind, subject)
		switch {
		case found && row.Mapped(inv.Gaps):
			report(ListFile(list), "stale unmapped key (mapped): "+key)
		case !found && !live[key]:
			report(ListFile(list), "stale unmapped key (no longer a gap): "+key)
		}
	}
	return problems
}

// Unmapped returns the "<kind> <subject>" of each item that has no row, or
// whose row is not mapped, sorted and without repeats: the content of the
// guard's unmapped list.
func Unmapped(inv capabilityinventory.Inventory, items []Item) []string {
	keys := []string{}
	for _, it := range items {
		if row, found := inv.Row(it.RowKind, it.Subject); !found || !row.Mapped(inv.Gaps) {
			keys = append(keys, it.Key())
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// Listed returns the predicate capabilityinventory.Validate takes: true for a
// key on any of the lists.
func Listed(lists map[string][]string) func(kind, subject string) bool {
	keys := map[string]bool{}
	for _, list := range lists {
		for _, key := range list {
			keys[key] = true
		}
	}
	return func(kind, subject string) bool { return keys[kind+" "+subject] }
}

// kindFile returns the file of an inventory kind, where a problem about a
// row of that kind is reported.
func kindFile(kind string) string {
	for _, k := range capabilityinventory.Kinds {
		if k.Name == kind {
			return k.File
		}
	}
	return kind
}

// sorted orders problems by file, subject and message, the inventory's own
// order, and drops repeats: two items may ask for the same row.
func sorted(problems []capabilityinventory.Problem) []capabilityinventory.Problem {
	slices.SortFunc(problems, func(a, b capabilityinventory.Problem) int {
		return cmp.Or(
			strings.Compare(a.File, b.File),
			strings.Compare(a.Subject, b.Subject),
			strings.Compare(a.Message, b.Message),
		)
	})
	return slices.Compact(problems)
}
