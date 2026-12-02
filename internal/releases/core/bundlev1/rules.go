package bundlev1

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// ExcludeProps returns props without the keys any of patterns matches. A
// pattern matches a whole key, and its '*' matches any run of characters,
// none included; every other character stands for itself.
func ExcludeProps(props []model.PropertyValues, patterns []string) []model.PropertyValues {
	if len(patterns) == 0 {
		return props
	}
	out := make([]model.PropertyValues, 0, len(props))
	for _, p := range props {
		if !slices.ContainsFunc(patterns, func(pattern string) bool { return globMatch(pattern, p.Key) }) {
			out = append(out, p)
		}
	}
	return out
}

// globMatch reports whether pattern, in which only '*' is special, matches
// all of s.
func globMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return len(s) >= len(last) && strings.HasSuffix(s, last)
}

// AddProps returns props with added merged in: each added value joins its
// key's values unless the key already holds it, and a key props lacks is
// appended in the order added names it.
func AddProps(props, added []model.PropertyValues) []model.PropertyValues {
	out := kernel.Clone(props)
	for _, a := range added {
		i := slices.IndexFunc(out, func(p model.PropertyValues) bool { return p.Key == a.Key })
		if i < 0 {
			out = append(out, model.PropertyValues{Key: a.Key})
			i = len(out) - 1
		}
		for _, v := range a.Values {
			if !slices.Contains(out[i].Values, v) {
				out[i].Values = append(out[i].Values, v)
			}
		}
	}
	return out
}

// mapping is a compiled path mapping.
type mapping struct {
	input  *regexp.Regexp
	output string
}

// compileMappings compiles each input to match a whole <repo>/<path>. An
// input that is not a regular expression is kernel.ErrInvalid.
func compileMappings(mappings []model.PathMapping) ([]mapping, error) {
	out := make([]mapping, 0, len(mappings))
	for _, m := range mappings {
		re, err := regexp.Compile(`^(?:` + m.Input + `)$`)
		if err != nil {
			return nil, invalidf("mapping input %q is not a valid regular expression", m.Input)
		}
		out = append(out, mapping{input: re, output: m.Output})
	}
	return out, nil
}

// MapPath returns the target of source, a <repo>/<path>: the output of the
// first mapping whose input matches all of source, with $1 to $n replaced
// by its groups, or source itself when none matches. An input that is not
// a regular expression is kernel.ErrInvalid.
func MapPath(source string, mappings []model.PathMapping) (string, error) {
	compiled, err := compileMappings(mappings)
	if err != nil {
		return "", err
	}
	return mapPath(source, compiled), nil
}

func mapPath(source string, mappings []mapping) string {
	for _, m := range mappings {
		if groups := m.input.FindStringSubmatch(source); groups != nil {
			return expand(m.output, groups)
		}
	}
	return source
}

// expand replaces $n in output with groups[n] as Java's Matcher does, which
// Distribution's mappings follow: the group number takes as many digits as
// still name a group, so with two groups "$12" is group 1 then "2", where
// Go's Regexp.Expand would read a group named "12x" out of "$12x" and
// expand it to nothing. A backslash makes the next character literal.
func expand(output string, groups []string) string {
	var b strings.Builder
	for i := 0; i < len(output); i++ {
		c := output[i]
		switch {
		case c == '\\' && i+1 < len(output):
			i++
			b.WriteByte(output[i])
		case c == '$' && i+1 < len(output) && isDigit(output[i+1]) && int(output[i+1]-'0') < len(groups):
			n := int(output[i+1] - '0')
			i++
			for i+1 < len(output) && isDigit(output[i+1]) && n*10+int(output[i+1]-'0') < len(groups) {
				n = n*10 + int(output[i+1]-'0')
				i++
			}
			b.WriteString(groups[n])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// errResultCount is Assemble's refusal of resolved lists that do not pair
// one to one with the queries.
var errResultCount = errors.New("bundlev1: one resolved list per query")

// Assemble freezes the artifact list of a version from the items each of
// spec's queries resolved, resolved[i] being query i's: each item's
// <repo>/<path> is its source, mapped to its target by the query's
// mappings, and its properties lose the keys the spec's and the query's
// exclude patterns match before the query's added properties join them. An
// item two queries select is kept once, as the first selected it. Two
// different sources that map to one target path, or a mapping whose output
// is not a <repo>/<path>, are kernel.ErrInvalid. The list is ordered by
// target path, as the store keeps it. A resolved list of another length
// than the queries' is a caller's fault, which is reported, not indexed past.
func Assemble(spec model.BundleSpec, resolved [][]artifactsapi.BundleItem) ([]model.BundleArtifact, error) {
	if len(resolved) != len(spec.Queries) {
		return nil, fmt.Errorf("%w: %d results for %d queries", errResultCount, len(resolved), len(spec.Queries))
	}
	var out []model.BundleArtifact
	sources := map[string]bool{}
	targets := map[string]string{}
	for i, items := range resolved {
		q := spec.Queries[i]
		mappings, err := compileMappings(q.Mappings)
		if err != nil {
			return nil, err
		}
		excludes := slices.Concat(spec.ExcludePropsPatterns, q.ExcludePropsPatterns)
		for _, item := range items {
			source := item.Repository + "/" + item.Path
			if sources[source] {
				continue
			}
			sources[source] = true
			target := mapPath(source, mappings)
			if repo, path, ok := strings.Cut(target, "/"); !ok || repo == "" || path == "" {
				return nil, invalidf("the mapping of %s gives %q, which is not a repository path",
					source, target)
			}
			if other, ok := targets[target]; ok {
				return nil, invalidf("two artifacts map to target path %s: %s and %s",
					target, other, source)
			}
			targets[target] = source
			out = append(out, model.BundleArtifact{
				SourcePath: source,
				TargetPath: target,
				Checksums:  item.Checksums,
				Size:       item.Size,
				Props:      AddProps(ExcludeProps(propertyValues(item.Properties), excludes), q.AddedProps),
			})
		}
	}
	slices.SortFunc(out, func(x, y model.BundleArtifact) int { return cmp.Compare(x.TargetPath, y.TargetPath) })
	return out, nil
}

// propertyValues lists props by key.
func propertyValues(props map[string][]string) []model.PropertyValues {
	out := make([]model.PropertyValues, 0, len(props))
	for k, v := range props {
		out = append(out, model.PropertyValues{Key: k, Values: slices.Clone(v)})
	}
	slices.SortFunc(out, func(x, y model.PropertyValues) int { return cmp.Compare(x.Key, y.Key) })
	return out
}
