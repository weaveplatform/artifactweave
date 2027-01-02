package pypi_test

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
)

// Captured on 7.184.0: pypi.org's files are cached without the packages/
// their URL starts with, and another upstream's at the whole path.
func TestUnitCachePaths(t *testing.T) {
	for raw, want := range map[string][]string{
		"https://files.pythonhosted.org/packages/56/43/ab/b.whl": {"56/43/ab/b.whl", "packages/56/43/ab/b.whl"},
		"https://files.pythonhosted.org/other/b.whl":             {"other/b.whl"},
		"https://files.example/packages/a/b.whl":                 {"packages/a/b.whl"},
		"https://files.example/files/ab/demo-1.0.0.tar.gz":       {"files/ab/demo-1.0.0.tar.gz"},
		"https://files.example/a%0Ab.whl":                        nil,
		"https://files.example/a//b.whl":                         nil,
		"https://files.example":                                  nil,
		"https://%":                                              nil,
	} {
		if got := pypi.CachePaths(raw); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}
