package capabilityguard

import "github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"

// ListClients is the name of the client guard's unmapped list.
const ListClients = "clients"

// The item kinds of the client guard, as a problem names them.
const (
	LabelProviderResource   = "provider resource"
	LabelProviderDataSource = "provider data source"
	LabelClientOperation    = "client operation"
)

// The sources of the client guard, as slash-separated repository paths.
const (
	// FormatInventoryPath is the package format inventory.
	FormatInventoryPath = "docs/implementation/package-format-inventory.json"
	// RecipesPath holds one client recipe per package type.
	RecipesPath = "docs/client-recipes/src"
)

// FormatRow is what the guard reads of one row of the format inventory.
type FormatRow struct {
	Type string `json:"type"`
	// Classes holds the registered class letters, from LRVF.
	Classes string `json:"classes"`
}

// Recipe is what the guard reads of one client recipe: the classes it claims
// for each of the two operations.
type Recipe struct {
	Publish, Install string
}

// ClientSources holds what the client guard reads: the committed provider
// name list, the types the scenarios declare, the format inventory and the
// client recipes.
type ClientSources struct {
	Schema ProviderSchema
	// Resources and DataSources are DeclaredTypes' results.
	Resources, DataSources map[string][]string
	Formats                []FormatRow
	// Recipes is keyed by package type; a type with no recipe has no entry.
	Recipes map[string]Recipe
}

// ReadClientSources reads the client guard's sources under root.
func ReadClientSources(string) (ClientSources, error) { return ClientSources{}, nil }

// ClientItems computes the client guard's live set from the files under
// root.
func ClientItems(string) ([]Item, error) { return nil, nil }

// Items returns the live set of the sources.
func (s ClientSources) Items() []Item { return nil }

// CheckClients applies the client guard to inv.
func CheckClients(capabilityinventory.Inventory, ClientSources, map[string][]string) []capabilityinventory.Problem {
	return nil
}

// managed reports whether a type a scenario declares belongs to one of the
// name list's providers.
func managed(string, ProviderSchema) bool { return false }
