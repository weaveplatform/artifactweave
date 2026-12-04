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
		"unknown_key":                {`{"typo":true}`, "typo"},
		"unknown_nested_key":         {`{"includedRepositories":{"values":["repo"],"mode":"AND"}}`, "includedRepositories.mode"},
		"case_sensitive_keys":        {`{"IncludedRepositories":{"values":["repo"]}}`, "IncludedRepositories"},
		"duplicate_criterion":        {`{"includedRepositories":{"values":["one"]},"includedRepositories":{"values":["two"]}}`, "duplicate key"},
		"invalid_name_pattern":       {`{"includedNamePatterns":{"values":["pkg/file"]}}`, "invalid name pattern"},
		"invalid_path_pattern":       {`{"excludedPathPatterns":{"values":["pkg/../file"]}}`, "invalid path segment"},
		"invalid_operator":           {`{"excludedRepositories":{"values":["repo"],"operator":"NOT"}}`, "operator"},
		"invalid_age":                {`{"lastDownloadedBeforeInDays":-1}`, "invalid age"},
		"overflowing_age":            {`{"deployedBeforeInDays":106752}`, "invalid age"},
		"malformed_json":             {`{"deployedBeforeInDays":0}{}`, "single JSON object"},
		"null_property_value":        {`{"includedProperties":{"properties":{"stage":[null]}}}`, "requires at least one"},
		"invalid_utf8":               {"\xff", "UTF-8"},
		"nonobject":                  {`[]`, "JSON object"},
		"truncated_key":              {`{"incomplete`, "unexpected EOF"},
		"truncated_value":            {`{"includedRepositories":`, "EOF"},
		"missing_closing_brace":      {`{"deployedBeforeInDays":0`, "unexpected end"},
		"nonobject_criterion":        {`{"includedRepositories":[]}`, "JSON object"},
		"missing_values":             {`{"includedNamePatterns":{"operator":"OR"}}`, "requires values"},
		"nonarray_values":            {`{"includedRepositories":{"values":"libs"}}`, "array of strings"},
		"invalid_repository_key":     {`{"includedRepositories":{"values":["repo*"]}}`, "invalid repository key"},
		"invalid_empty_path_segment": {`{"includedPathPatterns":{"values":["a//b"]}}`, "invalid path pattern"},
		"nonobject_properties":       {`{"includedProperties":{"properties":[]}}`, "JSON object"},
		"invalid_property_key":       {`{"includedProperties":{"properties":{"*":["v"]}}}`, "invalid property key"},
		"invalid_property_value":     {`{"includedProperties":{"properties":{"stage":["\u0000"]}}}`, "invalid property value"},
		"unexpressible_segment_glob": {`{"includedPathPatterns":{"values":["**/a/*/b"]}}`, "represented exactly"},
		"combinatorial_path_pattern": {`{"includedPathPatterns":{"values":["**/a/**/b/**/c/**/d/**/e/**/f/**/g/**/h"]}}`, "conversion limits"},
		"query_length_limit":         {`{"includedNamePatterns":{"values":["` + strings.Repeat("a", 6000) + `"]}}`, "query length limit"},
		"inexact_ant_pattern":        {`{"includedPathPatterns":{"values":["**/releases-*"]}}`, "represented exactly"},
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

func TestUnitArchiveFormConvertsExactAntAndExclusionGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want []string
	}{
		"repo_names_properties_and_ages": {
			raw: `{"includedRepositories":{"values":["libs"]},"excludedRepositories":{"values":["scratch","remote"]},
				"includedNamePatterns":{"values":["*.jar","readme"]},"excludedNamePatterns":{"values":["*-sources.jar"]},
				"includedProperties":{"properties":{"state":["done","ready"]}},
				"excludedProperties":{"operator":"AND","properties":{"pin":["keep"],"tier":["gold"]}},
				"deployedBeforeInDays":14,"lastDownloadedBeforeInDays":0}`,
			want: []string{
				`{"repo":{"$eq":"libs"}}`, `{"$and":[{"repo":{"$ne":"scratch"}},{"repo":{"$ne":"remote"}}]}`,
				`{"$or":[{"name":{"$match":"*.jar"}},{"name":{"$eq":"readme"}}]}`, `{"name":{"$nmatch":"*-sources.jar"}}`,
				`{"$or":[{"@state":{"$eq":"done"}},{"@state":{"$eq":"ready"}}]}`,
				`{"$or":[{"$and":[{"@pin":{"$ne":"keep"}}]},{"$and":[{"@tier":{"$ne":"gold"}}]}]}`,
				`{"created":{"$before":"14d"}}`, `{"$or":[{"stat.downloaded":{"$before":"0d"}},{"stat.downloaded":{"$eq":null}}]}`,
			},
		},
		"literal_fixed_depth_and_globstar": {
			raw: `{"includedPathPatterns":{"values":["/libs","stage/?","**/**/released","releases/","**"]}}`,
			want: []string{
				`{"path":{"$eq":"libs"}}`,
				`{"$and":[{"path":{"$match":"stage/?"}},{"depth":{"$eq":3}}]}`,
				`{"$or":[{"path":{"$eq":"released"}},{"path":{"$match":"*/released"}}]}`,
				`{"$or":[{"path":{"$eq":"releases"}},{"path":{"$match":"releases/*"}}]}`,
				`{"path":{"$match":"*"}}`,
			},
		},
		"exclude_paths_at_any_depth": {
			raw: `{"excludedPathPatterns":{"values":["**/*","libs/**/private"]}}`,
			want: []string{
				`{"depth":{"$eq":1}}`,
				`{"$and":[{"path":{"$ne":"libs/private"}},{"path":{"$nmatch":"libs/*/private"}}]}`,
			},
		},
		"empty_criteria_do_not_restrict": {
			raw:  `{"includedProperties":{"properties":{}},"excludedPathPatterns":{"values":[]},"includedRepositories":{"values":[]}}`,
			want: []string{`items.find({"$and":[{"type":{"$eq":"file"}}]})`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ConvertForm([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			for _, clause := range tc.want {
				if !strings.Contains(got, clause) {
					t.Errorf("query %s is missing clause %s", got, clause)
				}
			}
		})
	}
}
