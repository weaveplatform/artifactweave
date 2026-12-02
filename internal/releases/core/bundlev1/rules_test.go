package bundlev1

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// A mapping matches the whole <repo>/<path>; the first that matches wins,
// its output expands $n as Java does, and an unmatched path keeps its
// source.
func TestUnitMapPath(t *testing.T) {
	maps := []model.PathMapping{
		{Input: `libs/(.*)/(.*)\.jar`, Output: `prod/$2/$1.jar`},
		{Input: `libs/(.*)`, Output: `other/$1`},
		{Input: `docs/(a)(b)`, Output: `d/$12-$21-$3-\$1-$0`},
	}
	for _, c := range []struct{ source, want string }{
		{"libs/com/app.jar", "prod/app/com.jar"},
		{"libs/com/app.pom", "other/com/app.pom"},
		// The input must match all of the path, not a part of it.
		{"x/libs/a", "x/libs/a"},
		// Group 1 then "2"; group 2 then "1"; a missing group and an
		// escaped dollar stay literal; $0 is the whole match.
		{"docs/ab", "d/a2-b1-$3-$1-docs/ab"},
	} {
		got, err := MapPath(c.source, maps)
		if err != nil || got != c.want {
			t.Errorf("MapPath(%q) = %q, %v; want %q", c.source, got, err, c.want)
		}
	}
	if got, err := MapPath("a/b", nil); err != nil || got != "a/b" {
		t.Errorf("without mappings: %q, %v", got, err)
	}
	if _, err := MapPath("a/b", []model.PathMapping{{Input: "(", Output: "x"}}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("an invalid input: %v", err)
	}
}

// An exclude pattern matches a whole key, with '*' for any run.
func TestUnitExcludeProps(t *testing.T) {
	props := []model.PropertyValues{
		{Key: "build.name"}, {Key: "build.number"}, {Key: "secret"}, {Key: "keep"}, {Key: "a.b.c"},
	}
	got := ExcludeProps(props, []string{"build.*", "sec*t", "a*b*c", "kee"})
	if want := []model.PropertyValues{{Key: "keep"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("ExcludeProps = %v, want %v", got, want)
	}
	if got := ExcludeProps(props, nil); !reflect.DeepEqual(got, props) {
		t.Errorf("without patterns: %v", got)
	}
	for _, c := range []struct {
		pattern, key string
		want         bool
	}{
		{"*", "", true},
		{"a*", "a", true},
		{"*a", "ba", true},
		{"a*a", "a", false},
		{"a*b*c", "abxc", true},
		{"a*b*c", "acb", false},
		{"a*b", "ab-c", false},
	} {
		if got := globMatch(c.pattern, c.key); got != c.want {
			t.Errorf("globMatch(%q, %q) = %t", c.pattern, c.key, got)
		}
	}
}

// Added values join their key's without repeating one; a new key is
// appended.
func TestUnitAddProps(t *testing.T) {
	props := []model.PropertyValues{{Key: "a", Values: []string{"1"}}}
	got := AddProps(props, []model.PropertyValues{
		{Key: "a", Values: []string{"1", "2"}}, {Key: "b", Values: []string{"x"}}, {Key: "c"},
	})
	want := []model.PropertyValues{
		{Key: "a", Values: []string{"1", "2"}}, {Key: "b", Values: []string{"x"}}, {Key: "c"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AddProps = %v, want %v", got, want)
	}
	if props[0].Values[0] != "1" || len(props[0].Values) != 1 {
		t.Errorf("AddProps changed its input: %v", props)
	}
}

func item(repo, path, sha string, props map[string][]string) artifactsapi.BundleItem {
	return artifactsapi.BundleItem{
		Repository: repo, Path: path, Checksums: kernel.Checksums{SHA256: sha}, Size: 3, Properties: props,
	}
}

// Assemble maps, filters and adds per query, keeps an item two queries
// select once as the first had it, and orders the list by target path.
func TestUnitAssemble(t *testing.T) {
	spec := model.BundleSpec{
		ExcludePropsPatterns: []string{"build.*"},
		Queries: []model.BundleQuery{
			{
				AQL:                  "q1",
				Mappings:             []model.PathMapping{{Input: "libs/(.*)", Output: "prod/$1"}},
				AddedProps:           []model.PropertyValues{{Key: "release", Values: []string{"1.0"}}},
				ExcludePropsPatterns: []string{"tmp"},
			},
			{AQL: "q2", AddedProps: []model.PropertyValues{{Key: "second", Values: []string{"y"}}}},
		},
	}
	got, err := Assemble(spec, [][]artifactsapi.BundleItem{
		{item("libs", "b.jar", "b", map[string][]string{"build.name": {"x"}, "tmp": {"t"}, "k": {"v"}})},
		{item("libs", "b.jar", "b", nil), item("docs", "a.txt", "a", nil)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.BundleArtifact{
		{
			SourcePath: "docs/a.txt", TargetPath: "docs/a.txt", Checksums: kernel.Checksums{SHA256: "a"}, Size: 3,
			Props: []model.PropertyValues{{Key: "second", Values: []string{"y"}}},
		},
		{
			SourcePath: "libs/b.jar", TargetPath: "prod/b.jar", Checksums: kernel.Checksums{SHA256: "b"}, Size: 3,
			Props: []model.PropertyValues{{Key: "k", Values: []string{"v"}}, {Key: "release", Values: []string{"1.0"}}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Assemble =\n%+v\nwant\n%+v", got, want)
	}
}

// Two sources mapped to one target, a mapping to no repository path, and an
// invalid mapping are refused.
func TestUnitAssembleRefusals(t *testing.T) {
	flat := []model.PathMapping{{Input: "(.*)/(.*)", Output: "prod/$2"}}
	for name, c := range map[string]struct {
		mappings []model.PathMapping
		want     string
	}{
		"clash":     {flat, "two artifacts map to target path prod/f"},
		"no path":   {[]model.PathMapping{{Input: ".*", Output: "prod"}}, "is not a repository path"},
		"no repo":   {[]model.PathMapping{{Input: ".*", Output: "/f"}}, "is not a repository path"},
		"bad input": {[]model.PathMapping{{Input: "[", Output: "x"}}, "not a valid regular expression"},
	} {
		spec := model.BundleSpec{Queries: []model.BundleQuery{{AQL: "q", Mappings: c.mappings}}}
		_, err := Assemble(spec, [][]artifactsapi.BundleItem{{item("a", "f", "1", nil), item("b", "f", "2", nil)}})
		if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	spec := model.BundleSpec{Queries: []model.BundleQuery{{AQL: "q"}, {AQL: "r"}}}
	if _, err := Assemble(spec, [][]artifactsapi.BundleItem{{item("a", "f", "1", nil)}}); err == nil ||
		errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("one result for two queries: %v", err)
	}
}
