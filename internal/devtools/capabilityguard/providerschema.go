package capabilityguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/weaveplatform/artifactweave/internal/devtools/capabilityinventory"
)

const (
	// ProviderSchemaPath is the committed name list of the pinned JFrog
	// Terraform providers, as a slash-separated repository path.
	ProviderSchemaPath = "docs/implementation/capability-inventory/sources/provider-schema.json"
	// providerSchemaName is how messages name that file: its path inside the
	// inventory directory.
	providerSchemaName = "sources/provider-schema.json"
	// ScenariosPath holds the Terraform scenarios that apply the providers.
	ScenariosPath = "deploy/artifactweave/terraform"

	regenerate = "run make terraform TERRAFORM_SCHEMA=write"
)

var (
	errProviderVersion  = errors.New("has no version in -provider-versions")
	errProviderMissing  = errors.New("is not in the schema the pinned Terraform printed")
	errProviderVersions = errors.New("is not <provider>=<version>")
	errNamesOrder       = errors.New("names are not sorted and unique")
	errVersionDiffers   = errors.New("differs from the pinned version")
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

// name returns the provider as an inventory subject spells it, such as
// jfrog/artifactory: the source address without its registry host.
func (p Provider) name() string {
	_, name, _ := strings.Cut(p.Source, "/")
	return name
}

// ParseProviderVersions reads the value of -provider-versions,
// "artifactory=<v>,platform=<v>,project=<v>", keyed by provider type.
func ParseProviderVersions(value string) (map[string]string, error) {
	versions := map[string]string{}
	for pair := range strings.SplitSeq(value, ",") {
		name, version, ok := strings.Cut(pair, "=")
		if !ok || name == "" || version == "" {
			return nil, fmt.Errorf("%q %w", pair, errProviderVersions)
		}
		versions[name] = version
	}
	return versions, nil
}

// ReduceProviderSchema reduces what "terraform providers schema -json"
// prints to the name list. versions gives each provider's pinned version by
// its type, the last element of its source address; a provider with no
// version, and a version with no provider, are errors.
func ReduceProviderSchema(schema io.Reader, versions map[string]string) (ProviderSchema, error) {
	type block struct {
		Block struct {
			Deprecated bool `json:"deprecated"`
		} `json:"block"`
	}
	var printed struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas   map[string]block `json:"resource_schemas"`
			DataSourceSchemas map[string]block `json:"data_source_schemas"`
			// Absent from a Terraform that has no ephemeral resources: a
			// missing object is an empty one.
			EphemeralResourceSchemas map[string]block `json:"ephemeral_resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.NewDecoder(schema).Decode(&printed); err != nil {
		return ProviderSchema{}, fmt.Errorf("read the provider schema: %w", err)
	}
	names := func(blocks map[string]block) []ProviderType {
		types := make([]ProviderType, 0, len(blocks))
		for name, b := range blocks {
			types = append(types, ProviderType{Name: name, Deprecated: b.Block.Deprecated})
		}
		slices.SortFunc(types, func(a, b ProviderType) int { return strings.Compare(a.Name, b.Name) })
		return types
	}
	reduced := ProviderSchema{Schema: capabilityinventory.SchemaVersion, Providers: []Provider{}}
	seen := map[string]bool{}
	for source, p := range printed.ProviderSchemas {
		kind := path.Base(source)
		version, pinned := versions[kind]
		if !pinned {
			return ProviderSchema{}, fmt.Errorf("provider %s %w", source, errProviderVersion)
		}
		seen[kind] = true
		provider := Provider{
			Source:      source,
			Version:     version,
			Resources:   names(p.ResourceSchemas),
			DataSources: names(p.DataSourceSchemas),
		}
		if len(p.EphemeralResourceSchemas) != 0 {
			provider.EphemeralResources = names(p.EphemeralResourceSchemas)
		}
		reduced.Providers = append(reduced.Providers, provider)
	}
	for kind := range versions {
		if !seen[kind] {
			return ProviderSchema{}, fmt.Errorf("provider %s %w", kind, errProviderMissing)
		}
	}
	slices.SortFunc(reduced.Providers, func(a, b Provider) int { return strings.Compare(a.Source, b.Source) })
	return reduced, nil
}

// ReadProviderSchema reads the committed name list, strictly: unknown keys
// are rejected, and providers and names are sorted and unique.
func ReadProviderSchema(file string) (ProviderSchema, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return ProviderSchema{}, fmt.Errorf("%s: %w", providerSchemaName, err)
	}
	var schema ProviderSchema
	if err := decodeStrict(data, &schema); err != nil {
		return ProviderSchema{}, fmt.Errorf("%s: %w", providerSchemaName, err)
	}
	if schema.Schema != capabilityinventory.SchemaVersion {
		return ProviderSchema{}, fmt.Errorf("%s: %w", providerSchemaName, errListSchema)
	}
	for i, p := range schema.Providers {
		if i > 0 && schema.Providers[i-1].Source >= p.Source {
			return ProviderSchema{}, fmt.Errorf("%s: providers: %w: %q follows %q", providerSchemaName, errNamesOrder, p.Source, schema.Providers[i-1].Source)
		}
		for _, list := range []struct {
			name  string
			types []ProviderType
		}{{"resources", p.Resources}, {"data_sources", p.DataSources}, {"ephemeral_resources", p.EphemeralResources}} {
			for j, t := range list.types {
				if j > 0 && list.types[j-1].Name >= t.Name {
					return ProviderSchema{}, fmt.Errorf(
						"%s: %s %s: %w: %q follows %q",
						providerSchemaName, p.Source, list.name, errNamesOrder, t.Name, list.types[j-1].Name,
					)
				}
			}
		}
	}
	return schema, nil
}

// CheckVersions returns an error unless the name list holds exactly the
// providers of versions, keyed by provider type, at those versions: the list
// is of the pinned providers or it is stale.
func (s ProviderSchema) CheckVersions(versions map[string]string) error {
	seen := map[string]bool{}
	for _, p := range s.Providers {
		kind := path.Base(p.Source)
		seen[kind] = true
		if want, pinned := versions[kind]; !pinned || want != p.Version {
			return fmt.Errorf("%s: %s version %q %w %q; %s", providerSchemaName, p.Source, p.Version, errVersionDiffers, want, regenerate)
		}
	}
	for kind, want := range versions {
		if !seen[kind] {
			return fmt.Errorf("%s: no provider %s; version \"\" %w %q; %s", providerSchemaName, kind, errVersionDiffers, want, regenerate)
		}
	}
	return nil
}

// WriteProviderSchema writes the name list to file in canonical form,
// creating its directory.
func WriteProviderSchema(file string, schema ProviderSchema) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return fmt.Errorf("create the directory of %s: %w", providerSchemaName, err)
	}
	if err := os.WriteFile(file, canonicalProviderSchema(schema), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", providerSchemaName, err)
	}
	return nil
}

func canonicalProviderSchema(schema ProviderSchema) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetIndent("", "  ")
	// Strings, booleans and an int cannot fail to encode.
	_ = enc.Encode(schema)
	return out.Bytes()
}

// lines writes the name list one fact per line, in an order that is sorted
// whenever the list is, so two lists can be compared by a merge.
func (s ProviderSchema) lines() []string {
	var out []string
	for _, p := range s.Providers {
		out = append(out, p.Source+" "+p.Version)
		for _, list := range []struct {
			kind  string
			types []ProviderType
		}{{"data", p.DataSources}, {"ephemeral", p.EphemeralResources}, {"resource", p.Resources}} {
			for _, t := range list.types {
				line := p.Source + " " + list.kind + " " + t.Name
				if t.Deprecated {
					line += " (deprecated)"
				}
				out = append(out, line)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ProviderSchemaDrift compares the committed name list with the one reduced
// from the pinned providers. It returns nothing when they are equal, and
// otherwise one problem that says how to regenerate the file and holds a
// unified diff of the two, without context lines.
func ProviderSchemaDrift(committed, reduced ProviderSchema) []capabilityinventory.Problem {
	before, after := committed.lines(), reduced.lines()
	var diff []string
	for i, j := 0, 0; i < len(before) || j < len(after); {
		switch {
		case j == len(after) || (i < len(before) && before[i] < after[j]):
			diff = append(diff, "-"+before[i])
			i++
		case i == len(before) || after[j] < before[i]:
			diff = append(diff, "+"+after[j])
			j++
		default:
			i++
			j++
		}
	}
	if len(diff) == 0 {
		return nil
	}
	return []capabilityinventory.Problem{{
		File: "capabilityinventory",
		Message: providerSchemaName + " is stale; " + regenerate + "\n--- " + ProviderSchemaPath +
			"\n+++ the pinned providers\n" + strings.Join(diff, "\n"),
	}}
}

// DeclaredTypes returns the type label of every resource and data block in
// the .tf files below deploy/artifactweave/terraform under root, modules
// included, each with the sorted, slash-separated directories that declare
// it.
func DeclaredTypes(root string) (resources, dataSources map[string][]string, err error) {
	resources, dataSources = map[string][]string{}, map[string][]string{}
	top := filepath.Join(root, filepath.FromSlash(ScenariosPath))
	// The walk only lists the files; they are read after it, outside the
	// callback.
	var files []string
	err = filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// A local init leaves .terraform beside a scenario; what it
			// holds is not a scenario.
			if d.Name() == ".terraform" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".tf") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the scenarios under %s: %w", ScenariosPath, err)
	}
	for _, p := range files {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil, nil, fmt.Errorf("name %s inside the repository: %w", p, err)
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		file, diags := hclsyntax.ParseConfig(src, rel, hcl.Pos{Line: 1, Column: 1})
		if diags.HasErrors() {
			return nil, nil, fmt.Errorf("%s: %w", rel, diags)
		}
		body, _ := file.Body.(*hclsyntax.Body)
		for _, block := range body.Blocks {
			var into map[string][]string
			switch block.Type {
			case "resource":
				into = resources
			case "data":
				into = dataSources
			}
			if into == nil || len(block.Labels) == 0 {
				continue
			}
			if dir := path.Dir(rel); !slices.Contains(into[block.Labels[0]], dir) {
				into[block.Labels[0]] = append(into[block.Labels[0]], dir)
			}
		}
	}
	for _, declared := range []map[string][]string{resources, dataSources} {
		for name := range declared {
			slices.Sort(declared[name])
		}
	}
	return resources, dataSources, nil
}
