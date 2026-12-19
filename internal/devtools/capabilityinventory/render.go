package capabilityinventory

// Render returns the review surface of inv as Markdown.
func Render(_ Inventory) []byte {
	return nil
}

// Check is the strict command path: Load, Validate with a listed that
// accepts nothing, and the comparison of the Markdown at output with Render.
func Check(_, _, _ string) []Problem {
	return nil
}

// Generate rewrites the inventory files of dir in canonical form and writes
// the Markdown to output, then returns Validate's problems.
func Generate(_, _, _ string) ([]Problem, error) {
	return nil, nil
}

// NextID returns the next free gap ID of the area.
func NextID(_ Inventory, _ string) (string, error) {
	return "", nil
}
