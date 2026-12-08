package repos

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// attributeSeparator joins a nested member's name to its object's, as
// JFrog's changeAttributes join "packageTypeConfig»maxUniqueTags".
const attributeSeparator = "»"

// The configuration members that hold a credential: their values never
// reach a worker, only that they changed (artifactsapi.MaskedValue).
const (
	passwordAttribute = "password"
	headersAttribute  = "customHttpHeaders"
)

// ChangeAttributes lists what an update of stored to updated changes, as
// BEFORE_REPO_UPDATE's and AFTER_REPO_UPDATE's changeAttributes give it:
// each changed member of the configuration an administrator's read answers
// (repo.Full), nested objects flattened, with its values as text, sorted by
// name. The names and values are the repositories API's JSON, not JFrog's
// internal configuration model, which artifactweave does not have [I]. A
// changed password reads "***" on each side that holds one, as does a
// change to a sensitive custom header's value, so no credential is ever
// listed. Nil when nothing changes.
func ChangeAttributes(stored, updated repo.Config) []artifactsapi.RepoChangeAttribute {
	before, after := attributes(stored), attributes(updated)
	union := maps.Clone(before)
	maps.Copy(union, after)
	names := slices.Sorted(maps.Keys(union))
	var out []artifactsapi.RepoChangeAttribute
	for _, name := range names {
		switch name {
		case passwordAttribute:
			// Full leaves a stored password out; the raw values decide.
			continue
		case headersAttribute:
			if !headersChanged(stored, updated) {
				continue
			}
			if equal(before[name], after[name]) {
				// Only a sensitive value changed, which the read masks.
				out = append(out, artifactsapi.RepoChangeAttribute{
					AttributeName: name, OldValue: masked("x"), NewValue: masked("x"),
				})
				continue
			}
		}
		if !equal(before[name], after[name]) {
			out = append(out, artifactsapi.RepoChangeAttribute{
				AttributeName: name, OldValue: before[name], NewValue: after[name],
			})
		}
	}
	if stored.Password != updated.Password {
		out = append(out, artifactsapi.RepoChangeAttribute{
			AttributeName: passwordAttribute, OldValue: masked(stored.Password), NewValue: masked(updated.Password),
		})
		slices.SortFunc(out, func(a, b artifactsapi.RepoChangeAttribute) int {
			return strings.Compare(a.AttributeName, b.AttributeName)
		})
	}
	return out
}

// masked is a credential's value in a change: "***" when it holds one,
// null when it does not.
func masked(v string) *string {
	if v == "" {
		return nil
	}
	s := artifactsapi.MaskedValue
	return &s
}

func equal(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// headersChanged reports whether the custom headers differ, sensitive
// values included.
func headersChanged(a, b repo.Config) bool {
	return !slices.Equal(a.CustomHTTPHeaders, b.CustomHTTPHeaders)
}

// attributes flattens c's administrator read into member names and their
// values as text: a string as itself, null as nil, any other value as its
// JSON. A configuration that does not encode lists nothing, which cannot
// happen for one the store holds.
func attributes(c repo.Config) map[string]*string {
	raw, err := json.Marshal(repo.Full(c))
	if err != nil {
		return map[string]*string{}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return map[string]*string{}
	}
	out := map[string]*string{}
	flatten(out, "", doc)
	return out
}

func flatten(out map[string]*string, prefix string, doc map[string]json.RawMessage) {
	for name, value := range doc {
		if prefix != "" {
			name = prefix + attributeSeparator + name
		}
		trimmed := bytes.TrimSpace(value)
		switch {
		case bytes.Equal(trimmed, []byte("null")):
			out[name] = nil
		case len(trimmed) > 0 && trimmed[0] == '{':
			var nested map[string]json.RawMessage
			if json.Unmarshal(trimmed, &nested) == nil {
				flatten(out, name, nested)
				continue
			}
			fallthrough
		case len(trimmed) > 0 && trimmed[0] == '"':
			var s string
			if json.Unmarshal(trimmed, &s) == nil {
				out[name] = &s
				continue
			}
			fallthrough
		default:
			var compact bytes.Buffer
			if json.Compact(&compact, trimmed) != nil {
				compact.Reset()
				compact.Write(trimmed)
			}
			s := compact.String()
			out[name] = &s
		}
	}
}
