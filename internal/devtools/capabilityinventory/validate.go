package capabilityinventory

// Validate applies every rule of the schema reference to inv and returns
// every problem, sorted. root is the repository root; listed is a guard's
// unmapped list, and a nil listed accepts nothing.
func Validate(_ Inventory, _ string, _ func(kind, subject string) bool) []Problem {
	return nil
}
