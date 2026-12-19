package capabilityinventory

// Load reads the inventory directory and returns what it could decode
// together with its problems, so Validate can still run.
func Load(_ string) (Inventory, []Problem) {
	return Inventory{}, nil
}

// Canonical returns the canonical bytes of an inventory file: name is the
// file's name and v its decoded value, a KindFile or a GapFile.
func Canonical(_ string, _ any) ([]byte, error) {
	return nil, nil
}

// Write writes gaps.json and every kind file of inv into dir in canonical
// form.
func Write(_ string, _ Inventory) error {
	return nil
}
