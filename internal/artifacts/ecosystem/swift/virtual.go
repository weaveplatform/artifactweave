package swift

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
)

// Releases merges the release versions of one package that each member of
// a virtual repository lists into the virtual repository's release list
// (the registry's GET /{scope}/{name}): each version once, from the first
// member in the walk that lists it, which is the member its metadata,
// manifest and archive then come from (decision 0008, R1). The registry
// answers the list as a JSON object keyed by version, so the order is not
// the client's to see.
type Releases struct{}

// Merge returns the union of the parts' versions in the walk's order.
func (Releases) Merge(_ context.Context, parts []virtual.Part[[]string]) ([]string, error) {
	lists := make([][]string, 0, len(parts))
	for _, p := range parts {
		lists = append(lists, p.Doc)
	}
	return virtual.UnionBy(lists, func(version string) string { return version }), nil
}

// Identifiers merges the package identifiers each member of a virtual
// repository names for one repository URL (the registry's GET
// /identifiers?url=): each once, in the walk's order, and at most
// MaxIdentifiers however many members answer.
type Identifiers struct{}

// Merge returns the union of the parts' identifiers in the walk's order.
func (Identifiers) Merge(_ context.Context, parts []virtual.Part[[]string]) ([]string, error) {
	lists := make([][]string, 0, len(parts))
	for _, p := range parts {
		lists = append(lists, p.Doc)
	}
	out := virtual.UnionBy(lists, func(id string) string { return id })
	return out[:min(len(out), MaxIdentifiers)], nil
}
