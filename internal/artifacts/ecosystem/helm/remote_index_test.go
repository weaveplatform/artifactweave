package helm_test

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/helm"
)

func TestUnitCheckIndex(t *testing.T) {
	for body, ok := range map[string]bool{
		"apiVersion: v1\nentries: {}\n":                                   true,
		"apiVersion: v1\nentries:\n  a:\n  - {name: a, version: 1.0.0}\n": true,
		"":                            false,
		"<html>sign in</html>":        false,
		"apiVersion: v1\n":            false,
		"entries: {}\n":               false,
		"apiVersion: v1\nentries: []": false,
	} {
		if err := helm.CheckIndex(strings.NewReader(body), int64(len(body))); (err == nil) != ok {
			t.Errorf("CheckIndex(%q) = %v", body, err)
		}
	}
}
