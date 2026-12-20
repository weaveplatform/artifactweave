package capabilityguard

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fixtureSchema is the name list of the fixture providers: what the reducer
// makes of testdata/provider-schema-input.json and what the fixture tree
// commits.
func fixtureSchema() ProviderSchema {
	return ProviderSchema{Schema: 1, Providers: []Provider{
		{
			Source:  "registry.terraform.io/jfrog/artifactory",
			Version: "1.2.3",
			Resources: []ProviderType{
				{Name: "artifactory_local_npm_repository"},
				{Name: "artifactory_old_thing", Deprecated: true},
			},
			DataSources: []ProviderType{{Name: "artifactory_file"}},
		},
		{
			Source:             "registry.terraform.io/jfrog/platform",
			Version:            "4.5.6",
			Resources:          []ProviderType{{Name: "platform_scim_user"}},
			DataSources:        []ProviderType{},
			EphemeralResources: []ProviderType{{Name: "platform_token"}},
		},
	}}
}

var fixtureVersions = map[string]string{"artifactory": "1.2.3", "platform": "4.5.6"}

func reduceFixture(t *testing.T, versions map[string]string) (ProviderSchema, error) {
	t.Helper()
	input, err := os.Open(filepath.Join("testdata", "provider-schema-input.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	return ReduceProviderSchema(input, versions)
}

func TestUnitProviderSchemaReduces(t *testing.T) {
	reduced, err := reduceFixture(t, fixtureVersions)
	if err != nil {
		t.Fatal(err)
	}
	if want := fixtureSchema(); !reflect.DeepEqual(reduced, want) {
		t.Errorf("ReduceProviderSchema:\n got %+v\nwant %+v", reduced, want)
	}
	// Names, versions and the deprecation flag only: nothing of the
	// providers' attributes or descriptions reaches the committed file.
	path := filepath.Join(t.TempDir(), "sources", "provider-schema.json")
	if err := WriteProviderSchema(path, reduced); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"FIXTURE", "fixture_attribute", "description", "attributes", "block"} {
		if strings.Contains(string(written), text) {
			t.Errorf("the name list holds %q:\n%s", text, written)
		}
	}
	committed, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(ProviderSchemaPath)))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != string(committed) {
		t.Errorf("WriteProviderSchema wrote\n%s\nwant the fixture tree's file\n%s", written, committed)
	}
	read, err := ReadProviderSchema(path)
	if err != nil || !reflect.DeepEqual(read, reduced) {
		t.Errorf("ReadProviderSchema of what was written = %+v, %v", read, err)
	}

	for name, tc := range map[string]struct {
		versions map[string]string
		want     string
	}{
		"a provider with no version": {
			map[string]string{"artifactory": "1.2.3"},
			"provider registry.terraform.io/jfrog/platform has no version in -provider-versions",
		},
		"a version with no provider": {
			map[string]string{"artifactory": "1.2.3", "platform": "4.5.6", "project": "7.8.9"},
			"provider project is not in the schema the pinned Terraform printed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := reduceFixture(t, tc.versions); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReduceProviderSchema error = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := ReduceProviderSchema(strings.NewReader("{"), fixtureVersions); err == nil ||
		!strings.Contains(err.Error(), "read the provider schema") {
		t.Errorf("ReduceProviderSchema of a broken document = %v", err)
	}
	if err := WriteProviderSchema(filepath.Join(path, "below-a-file.json"), reduced); err == nil {
		t.Error("WriteProviderSchema below a file succeeded")
	}
	if err := WriteProviderSchema(filepath.Dir(path), reduced); err == nil {
		t.Error("WriteProviderSchema over a directory succeeded")
	}

	versions, err := ParseProviderVersions("artifactory=1.2.3,platform=4.5.6")
	if err != nil || !reflect.DeepEqual(versions, fixtureVersions) {
		t.Errorf("ParseProviderVersions = %v, %v", versions, err)
	}
	for _, bad := range []string{"", "artifactory", "artifactory=", "=1.2.3", "artifactory=1.2.3,"} {
		if _, err := ParseProviderVersions(bad); err == nil || !strings.Contains(err.Error(), "is not <provider>=<version>") {
			t.Errorf("ParseProviderVersions(%q) = %v", bad, err)
		}
	}
}

func TestUnitProviderSchemaFileIsStrict(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-schema.json")
	valid, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(ProviderSchemaPath)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"unknown key", `"version": "1.2.3",`, `"version": "1.2.3", "description": "x",`, `unknown field "description"`},
		{"unknown key of a name", `"deprecated": true`, `"deprecated": true, "attributes": []`, `unknown field "attributes"`},
		{"wrong schema", `"schema": 1`, `"schema": 2`, "schema must be 1"},
		{
			"unsorted names", `"name": "artifactory_local_npm_repository"`, `"name": "artifactory_zz"`,
			`registry.terraform.io/jfrog/artifactory resources: names are not sorted and unique: "artifactory_old_thing" follows "artifactory_zz"`,
		},
		{
			"duplicate names", `"name": "artifactory_local_npm_repository"`, `"name": "artifactory_old_thing"`,
			`names are not sorted and unique: "artifactory_old_thing" follows "artifactory_old_thing"`,
		},
		{
			"unsorted providers", `registry.terraform.io/jfrog/artifactory`, `registry.terraform.io/jfrog/zz`,
			`providers: names are not sorted and unique`,
		},
		{"trailing data", "]\n}\n", "]\n}\n{}\n", "data after the JSON value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := strings.Replace(string(valid), tc.old, tc.replacement, 1)
			if content == string(valid) {
				t.Fatalf("the fixture lacks %q", tc.old)
			}
			write(t, dir, "provider-schema.json", content)
			if _, err := ReadProviderSchema(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadProviderSchema error = %v, want one containing %q", err, tc.want)
			}
		})
	}
	if _, err := ReadProviderSchema(filepath.Join(dir, "absent.json")); err == nil ||
		!strings.HasPrefix(err.Error(), "sources/provider-schema.json: ") || strings.Contains(err.Error(), dir) {
		t.Errorf("ReadProviderSchema of a missing file = %v", err)
	}

	// The list is of the pinned versions, or it is stale.
	schema := fixtureSchema()
	if err := schema.CheckVersions(fixtureVersions); err != nil {
		t.Errorf("CheckVersions with the versions of the list = %v", err)
	}
	for name, tc := range map[string]struct {
		versions map[string]string
		want     string
	}{
		"another version": {
			map[string]string{"artifactory": "1.2.4", "platform": "4.5.6"},
			`registry.terraform.io/jfrog/artifactory version "1.2.3" differs from the pinned version "1.2.4"; run make terraform TERRAFORM_SCHEMA=write`,
		},
		"a provider that is not pinned": {
			map[string]string{"artifactory": "1.2.3"},
			`registry.terraform.io/jfrog/platform version "4.5.6" differs from the pinned version ""`,
		},
		"a pinned provider the list lacks": {
			map[string]string{"artifactory": "1.2.3", "platform": "4.5.6", "project": "7.8.9"},
			`no provider project; version "" differs from the pinned version "7.8.9"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := schema.CheckVersions(tc.versions); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CheckVersions error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestUnitProviderSchemaDrift(t *testing.T) {
	committed := fixtureSchema()
	if problems := ProviderSchemaDrift(committed, fixtureSchema()); len(problems) != 0 {
		t.Errorf("ProviderSchemaDrift of equal lists = %q", text(problems))
	}
	// The pinned providers gained one name and lost another, as after a
	// bump.
	reduced := fixtureSchema()
	reduced.Providers[0].Resources = []ProviderType{
		{Name: "artifactory_local_npm_repository"},
		{Name: "artifactory_new_thing"},
	}
	reduced.Providers[0].Version = "1.3.0"
	problems := ProviderSchemaDrift(committed, reduced)
	if len(problems) != 1 {
		t.Fatalf("ProviderSchemaDrift = %q, want one problem", text(problems))
	}
	got := problems[0].String()
	for _, want := range []string{
		"sources/provider-schema.json is stale; run make terraform TERRAFORM_SCHEMA=write",
		"--- docs/implementation/capability-inventory/sources/provider-schema.json",
		"+++ the pinned providers",
		"-registry.terraform.io/jfrog/artifactory 1.2.3",
		"+registry.terraform.io/jfrog/artifactory 1.3.0",
		"+registry.terraform.io/jfrog/artifactory resource artifactory_new_thing",
		"-registry.terraform.io/jfrog/artifactory resource artifactory_old_thing (deprecated)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the drift problem lacks %q:\n%s", want, got)
		}
	}
	for _, unchanged := range []string{"artifactory_local_npm_repository", "platform_scim_user", "artifactory_file"} {
		if strings.Contains(got, unchanged) {
			t.Errorf("the diff names the unchanged %s:\n%s", unchanged, got)
		}
	}
	// A list with nothing committed is all additions, and the reverse.
	if problems := ProviderSchemaDrift(ProviderSchema{}, committed); len(problems) != 1 || strings.Contains(problems[0].Message, "\n-registry") {
		t.Errorf("drift from an empty list = %q", text(problems))
	}
	if problems := ProviderSchemaDrift(committed, ProviderSchema{}); len(problems) != 1 || strings.Contains(problems[0].Message, "\n+registry") {
		t.Errorf("drift to an empty list = %q", text(problems))
	}
}

func TestUnitDeclaredTypes(t *testing.T) {
	resources, dataSources, err := DeclaredTypes(tree)
	if err != nil {
		t.Fatal(err)
	}
	const scenarios = "deploy/artifactweave/terraform/"
	if want := map[string][]string{
		// Declared twice in two scenarios; each directory once, sorted.
		"artifactory_local_npm_repository": {scenarios + "scenario-a", scenarios + "scenario-b"},
		"null_resource":                    {scenarios + "scenario-a"},
	}; !reflect.DeepEqual(resources, want) {
		t.Errorf("resources = %v, want %v", resources, want)
	}
	// A module is a .tf file below the scenario; what init leaves in
	// .terraform is not.
	if want := map[string][]string{"artifactory_file": {scenarios + "scenario-a/modules/files"}}; !reflect.DeepEqual(dataSources, want) {
		t.Errorf("data sources = %v, want %v", dataSources, want)
	}

	root := t.TempDir()
	if _, _, err := DeclaredTypes(root); err == nil || !strings.Contains(err.Error(), "read the scenarios under deploy/artifactweave/terraform") {
		t.Errorf("DeclaredTypes with no scenario tree = %v", err)
	}
	dir := filepath.Join(root, filepath.FromSlash(ScenariosPath), "broken")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.tf", "resource \"a\" {\n")
	if _, _, err := DeclaredTypes(root); err == nil ||
		!strings.Contains(filepath.ToSlash(err.Error()), "deploy/artifactweave/terraform/broken/main.tf") {
		t.Errorf("DeclaredTypes of a file that does not parse = %v", err)
	}
	write(t, dir, "main.tf", "resource {}\nlocals {}\n")
	if resources, _, err := DeclaredTypes(root); err != nil || len(resources) != 0 {
		t.Errorf("DeclaredTypes of a block with no label = %v, %v", resources, err)
	}
	if !slices.Contains(ListNames, ListClients) {
		t.Error("the clients list is not registered")
	}
}
