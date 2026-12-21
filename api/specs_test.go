package api_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/api"
)

// dialect is the OpenAPI version every document declares (decision 0002,
// "OpenAPI version").
const dialect = "3.1.0"

// TestUnitSpecsDeclareOpenAPI31 holds every info.yaml and every bundled
// document to OpenAPI 3.1.0, and every fragment to the 3.1 form of a
// nullable value.
func TestUnitSpecsDeclareOpenAPI31(t *testing.T) {
	infos, err := filepath.Glob(filepath.Join("src", "*", "info.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) == 0 {
		t.Fatal("no src/*/info.yaml")
	}
	for _, p := range infos {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		checkDialect(t, p, data)
	}
	for _, name := range api.SpecFiles {
		data, err := fs.ReadFile(api.Specs, name)
		if err != nil {
			t.Fatal(err)
		}
		checkDialect(t, name, data)
	}
	// A 3.1 reader ignores nullable without an error, so a fragment written
	// in the 3.0 style would silently stop accepting null: the value must be
	// type: [T, "null"] instead.
	err = filepath.WalkDir("src", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".yaml" {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return err
		}
		for _, line := range nullableKeys(&doc) {
			t.Errorf("%s:%d: nullable is not OpenAPI 3.1; use type: [T, \"null\"]", p, line)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkDialect(t *testing.T, name string, data []byte) {
	t.Helper()
	var head struct {
		OpenAPI string `yaml:"openapi"`
	}
	if err := yaml.Unmarshal(data, &head); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if head.OpenAPI != dialect {
		t.Errorf("%s declares openapi %q, want %q", name, head.OpenAPI, dialect)
	}
}

// nullableKeys returns the line of every mapping key called nullable.
func nullableKeys(n *yaml.Node) []int {
	var lines []int
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "nullable" {
				lines = append(lines, n.Content[i].Line)
			}
		}
	}
	for _, c := range n.Content {
		lines = append(lines, nullableKeys(c)...)
	}
	return lines
}
