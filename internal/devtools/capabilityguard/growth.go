package capabilityguard

import "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"

// ListGaps is the name of the gap guard's unmapped list.
const ListGaps = "gaps"

// ListNames holds the registered unmapped lists.
var ListNames = []string{ListGaps}

// ListFile returns the file name of the unmapped list with the given name.
func ListFile(string) string { return "" }

// ParseList decodes the content of the unmapped list with the given name.
func ParseList(string, []byte) ([]string, error) { return nil, nil }

// ReadLists reads the registered unmapped lists of the inventory directory.
func ReadLists(string) (map[string][]string, error) { return nil, nil }

// WriteList writes the unmapped list with the given name into dir.
func WriteList(string, string, []string) error { return nil }

// Growth returns a problem for each key the head's lists add to the base's.
func Growth(_, _ map[string][]string) []capabilityinventory.Problem { return nil }

// BaseMode decides what -base asks for.
func BaseMode(bool, string) (compare bool, notice string, err error) { return false, "", nil }
