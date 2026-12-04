package archive

import (
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestUnitArchiveFormRejectsMalformedConversions(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want string
	}{
		"unknown_key":          {`{"typo":true}`, "typo"},
		"unknown_nested_key":   {`{"includedRepositories":{"values":["repo"],"mode":"AND"}}`, "includedRepositories.mode"},
		"case_sensitive_keys":  {`{"IncludedRepositories":{"values":["repo"]}}`, "IncludedRepositories"},
		"duplicate_criterion":  {`{"includedRepositories":{"values":["one"]},"includedRepositories":{"values":["two"]}}`, "duplicate key"},
		"invalid_name_pattern": {`{"includedNamePatterns":{"values":["pkg/file"]}}`, "invalid name pattern"},
		"invalid_path_pattern": {`{"excludedPathPatterns":{"values":["pkg/../file"]}}`, "invalid path segment"},
		"invalid_operator":     {`{"excludedRepositories":{"values":["repo"],"operator":"NOT"}}`, "operator"},
		"invalid_age":          {`{"lastDownloadedBeforeInDays":-1}`, "invalid age"},
		"overflowing_age":      {`{"deployedBeforeInDays":106752}`, "invalid age"},
		"malformed_json":       {`{"deployedBeforeInDays":0}{}`, "single JSON object"},
		"null_property_value":  {`{"includedProperties":{"properties":{"stage":[null]}}}`, "requires at least one"},
		"inexact_ant_pattern":  {`{"includedPathPatterns":{"values":["**/releases-*"]}}`, "represented exactly"},
	} {
		t.Run(name, func(t *testing.T) {
			query, err := ConvertForm([]byte(tc.raw))
			if query != "" || !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("conversion = %q, %v; want invalid with %q", query, err, tc.want)
			}
		})
	}
}

func TestUnitArchiveFormPreviewAppliesAntPathGroups(t *testing.T) {
	const raw = `{
		"includedPathPatterns":{"operator":"OR","values":["**/releases-*","snapshots/"]},
		"excludedPathPatterns":{"operator":"AND","values":["**/test/**","**/releases-private"]}
	}`
	form, err := parseForm([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		".":                            false,
		"some/releases-public":         true,
		"releases-public/deeper":       false,
		"nested/test/releases-public":  true,
		"nested/test/releases-private": false,
		"snapshots":                    true,
		"snapshots/releases-private":   true,
	} {
		t.Run(path, func(t *testing.T) {
			if got := form.matchPath(path); got != want {
				t.Fatalf("match = %t, want %t", got, want)
			}
		})
	}
}
