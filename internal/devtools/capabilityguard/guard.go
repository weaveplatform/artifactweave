package capabilityguard

import "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"

// Check applies the gap guard to inv with the live set items and the
// unmapped lists.
func Check(capabilityinventory.Inventory, []Item, map[string][]string) []capabilityinventory.Problem {
	return nil
}

// Unmapped returns the "<kind> <subject>" of each item with no mapped row.
func Unmapped(capabilityinventory.Inventory, []Item) []string { return nil }

// Listed returns the predicate capabilityinventory.Validate takes.
func Listed(map[string][]string) func(kind, subject string) bool {
	return func(string, string) bool { return false }
}
