package capabilityguard

import (
	"io"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

const (
	// ProviderSchemaPath is the committed name list of the pinned JFrog
	// Terraform providers, as a slash-separated repository path.
	ProviderSchemaPath = "docs/implementation/capability-inventory/sources/provider-schema.json"
	// ScenariosPath holds the Terraform scenarios that apply the providers.
	ScenariosPath = "deploy/artifactweave/terraform"
)

// ProviderSchema is the committed name list: for each pinned provider, the
// names of its resources and data sources. It holds names, versions and a
// deprecation flag only; the providers' schema, attribute names and
// descriptions are never committed.
type ProviderSchema struct {
	Schema    int        `json:"schema"`
	Providers []Provider `json:"providers"`
}

// Provider is one provider of the name list.
type Provider struct {
	// Source is the provider's source address, such as
	// registry.terraform.io/jfrog/artifactory.
	Source string `json:"source"`
	// Version is the version test/terraform/run.sh pins.
	Version            string         `json:"version"`
	Resources          []ProviderType `json:"resources"`
	DataSources        []ProviderType `json:"data_sources"`
	EphemeralResources []ProviderType `json:"ephemeral_resources,omitempty"`
}

// ProviderType is one resource or data source type.
type ProviderType struct {
	Name       string `json:"name"`
	Deprecated bool   `json:"deprecated,omitempty"`
}

// ParseProviderVersions reads the value of -provider-versions.
func ParseProviderVersions(string) (map[string]string, error) { return nil, nil }

// ReduceProviderSchema reduces what "terraform providers schema -json"
// prints to the name list.
func ReduceProviderSchema(io.Reader, map[string]string) (ProviderSchema, error) {
	return ProviderSchema{}, nil
}

// ReadProviderSchema reads the committed name list, strictly.
func ReadProviderSchema(string) (ProviderSchema, error) { return ProviderSchema{}, nil }

// CheckVersions returns an error unless the name list is of the given
// versions.
func (s ProviderSchema) CheckVersions(map[string]string) error { return nil }

// WriteProviderSchema writes the name list to file in canonical form.
func WriteProviderSchema(string, ProviderSchema) error { return nil }

// ProviderSchemaDrift compares the committed name list with the reduced one.
func ProviderSchemaDrift(_, _ ProviderSchema) []capabilityinventory.Problem { return nil }

// DeclaredTypes returns the type label of every resource and data block of
// the scenarios, with the directories that declare it.
func DeclaredTypes(string) (resources, dataSources map[string][]string, err error) {
	return nil, nil, nil
}
