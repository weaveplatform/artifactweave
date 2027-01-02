package oidc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/oidc"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// patternCase is one mapping exchanged against patternClaims: the user and
// scope it issues, or the error it fails with.
type patternCase struct {
	name        string
	spec        oidc.TokenSpec
	user, scope string
	err         error
}

// patternClaims holds a claim for each example on the page ("Dynamic
// Mapping", "Advanced Dynamic Mappings" and "Add a Resource Scope to an
// Identity Mapping") and the values that try to break out of a pattern.
func patternClaims() map[string]any {
	many := make([]any, 101)
	for i := range many {
		many[i] = fmt.Sprint("g", i)
	}
	return map[string]any{
		"actor":       "octocat",
		"jfactor":     "jfuser-f12jf",
		"short":       "user",
		"mail":        "username@jfrog.com",
		"jfmail":      "jfuserid30@jfrog.com",
		"gitmail":     "gituserid30@jforg.com",
		"email":       "nick.v.goose@jfrog.com",
		"mac":         "Si-for-abced_mac",
		"data":        "team-project",
		"groups":      []any{"dev", "ops"},
		"n":           float64(7),
		"flag":        true,
		"path":        "a/b",
		"dollar":      "$1",
		"tab":         "a\tb",
		"newline":     "a\nb",
		"quote":       `a" applied-permissions/admin applied-permissions/groups:"b`,
		"object":      map[string]any{"k": "v"},
		"long":        strings.Repeat("a", 1025),
		"almost":      strings.Repeat("a", 1000),
		"many":        many,
		"jfrog_scope": "my-docker-repo",
		"full_scope":  "artifact:test-docker-local/image/1.0/**:r",
		"repo":        "jfrog-docker-prod",
		"image_path":  "docker-prod/viewer/1.2",
		"dotted":      "my.docker.repo",
		"email_path":  "team.a@company.com/docker-prod",
		"repos":       []any{"a-local", "b-local"},
		"wildcard":    "artifact:*:r",
		"glob_repo":   "artifact:docker-*/**:r",
		"system":      "system:metrics:r",
		"two_entries": "artifact:a/**:r applied-permissions/admin",
		"spaced":      "a b",
		"nested_path": "repo/path",
		"build":       "build:artifactory-build-info/**:r",
		"bad_scope":   "artifact:a/**:q",
	}
}

func runPatternCases(t *testing.T, cases []patternCase) {
	t.Helper()
	w := newWorld(t)
	ctx := context.Background()
	raw := w.mint(t, patternClaims())
	for i, c := range cases {
		name := fmt.Sprint("p", i)
		if _, err := w.svc.CreateMapping(ctx, "ci", mapping(name, c.spec, nil)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := w.exchange(raw, func(r *oidc.ExchangeRequest) { r.MappingName = name })
		switch {
		case c.err != nil:
			if !errors.Is(err, c.err) {
				t.Errorf("%s: %v, want %v", c.name, err, c.err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.user != "" && got.Username != c.user:
			t.Errorf("%s: user %q, want %q", c.name, got.Username, c.user)
		case got.Record.Scope.String() != c.scope:
			t.Errorf("%s: scope %q, want %q", c.name, got.Record.Scope.String(), c.scope)
		}
	}
}

func userPattern(p string) oidc.TokenSpec { return oidc.TokenSpec{UsernamePattern: ptr(p)} }

// TestUnitPatterns runs the page's dynamic mapping examples (IDZ-61, IDZ-62):
// the template is matched against the claim, its place a capture group, and
// a claim that does not match fails the request.
func TestUnitPatterns(t *testing.T) {
	const user = "applied-permissions/user"
	runPatternCases(t, []patternCase{
		{"claim", userPattern("{{actor}}"), "octocat", user, nil},
		{"spaces", userPattern("{{ actor }}"), "octocat", user, nil},
		{"suffix", userPattern("{{actor}} | $0@Jfrog.com"), "octocat@Jfrog.com", user, nil},
		{"capture between literals", userPattern("jf{{jfactor}}jf|$1"), "user-f12", user, nil},
		{"prefix and suffix", userPattern("{{short}} | hub$0jfrog"), "hubuserjfrog", user, nil},
		{"group in the template", userPattern("({{mail}}) @jfrog.com|$1"), "username", user, nil},
		{
			"verified mail",
			userPattern("jf{{jfmail}}jfrog.com|$0"),
			"jfuserid30@jfrog.com",
			user,
			nil,
		},
		{
			"mail that does not start with jf",
			userPattern("jf{{gitmail}}jfrog.com|$0"),
			"",
			"",
			oidc.ErrNoMatch,
		},
		{"template alone verifies", userPattern("jf{{jfactor}}"), "jfuser-f12jf", user, nil},
		{"template alone refuses", userPattern("ci-{{actor}}"), "", "", oidc.ErrNoMatch},
		{
			"regex then replacement then operator",
			userPattern(`{{email}} | ^([^@]+)@jfrog\.com$ | $1_com | op:replaceAll(".","-")`),
			"nick-v-goose_com", user, nil,
		},
		{
			"operator then regex",
			userPattern(
				`{{mac}} | op:replaceAll("-","_") | ^([^_]+)_([^_]+)_([^_]+)_mac$ | $1_$2_$3_artifactory_cicd`,
			),
			"Si_for_abced_artifactory_cicd",
			user,
			nil,
		},
		{
			"operators between regex and replacement",
			userPattern(
				`{{data}} | ^([^-]+)-([^-]+)$ | op:replaceFirst("a","A") | op:replaceLast("t","T") | $1_$2`,
			),
			"teAm_projecT",
			user,
			nil,
		},
		{
			"replaceLast without a match",
			userPattern(`{{actor}} | op:replaceLast("z","Z")`),
			"octocat",
			user,
			nil,
		},
		{
			"named group",
			userPattern("{{actor}} | ^(?P<head>..)(.*)$ | ${head}-${2}"),
			"oc-tocat",
			user,
			nil,
		},
		{
			"group that took no part",
			userPattern("{{actor}} | ^(x)?(.*)$ | $1$2"),
			"octocat",
			user,
			nil,
		},
		{"escaped dollar", userPattern(`{{actor}} | \$$0`), "$octocat", user, nil},
		{"number", userPattern("{{n}}"), "7", user, nil},
		{"boolean", userPattern("{{flag}} | ci-$0"), "ci-true", user, nil},
		{
			"expression three times",
			userPattern("{{actor}} | ^(.)(.*)$ | $2$1 | $0x"),
			"ctocatox",
			user,
			nil,
		},
		{"missing claim", userPattern("{{nope}}"), "", "", oidc.ErrNoMatch},
		{"regex mismatch", userPattern("{{actor}} | ^x(.*)$ | $1"), "", "", oidc.ErrNoMatch},
		{
			"replacement mismatch",
			userPattern(`{{actor}} | ^(o)(.*)$ | op:replaceAll("o","x") | $1`),
			"",
			"",
			oidc.ErrNoMatch,
		},
		{"several names", userPattern("{{groups}}"), "", "", oidc.ErrNoMatch},
		{"empty name", userPattern("{{actor}} | ^(x)?.*$ | $1"), "", "", oidc.ErrNoMatch},
		{"object claim", userPattern("{{object}}"), "", "", oidc.ErrNoMatch},
		{"slash in a name", userPattern("{{path}}"), "", "", oidc.ErrInvalid},
		{"control character", userPattern("{{tab}}"), "", "", oidc.ErrInvalid},
		{"newline", userPattern("{{newline}}"), "", "", oidc.ErrNoMatch},
		// A claim is only ever input: a $ in it is never expanded.
		{"dollar in a claim", userPattern("{{dollar}} | x$0"), "x$1", user, nil},
		{"claim too long", userPattern("{{long}}"), "", "", oidc.ErrNoMatch},
		{
			"operator grows too long",
			userPattern(`{{almost}} | op:replaceAll("a","aa")`),
			"",
			"",
			oidc.ErrNoMatch,
		},
		{"replacement grows too long", userPattern("{{almost}} | $0$0"), "", "", oidc.ErrNoMatch},
	})
}

// TestUnitGroupPatterns: a groups pattern applies to every group the claim
// lists, and a group name a claim supplies cannot change the scope's
// meaning.
func TestUnitGroupPatterns(t *testing.T) {
	groups := func(p string) oidc.TokenSpec { return oidc.TokenSpec{GroupsPattern: ptr(p)} }
	runPatternCases(t, []patternCase{
		{
			"every group",
			groups("{{groups}} | $0-jfrog"),
			"",
			"applied-permissions/groups:dev-jfrog,ops-jfrog",
			nil,
		},
		{"empty groups", groups("{{groups}} | ^(z)?.*$ | $1"), "", "", oidc.ErrNoMatch},
		{"group regex mismatch", groups("{{groups}} | ^z$ | $0"), "", "", oidc.ErrNoMatch},
		{"missing group claim", groups("{{nope}}"), "", "", oidc.ErrNoMatch},
		{"too many groups", groups("{{many}}"), "", "", oidc.ErrNoMatch},
		{"quote in a group", groups("{{quote}}"), "", "", oidc.ErrInvalid},
		{"control character in a group", groups("{{tab}}"), "", "", oidc.ErrInvalid},
		// Each name fits, but together they exceed the scope's length limit.
		{
			"scope too long",
			groups("{{groups}} | $0" + strings.Repeat("x", 300)),
			"",
			"",
			oidc.ErrInvalid,
		},
	})
}

func TestUnitGroupsPatternsValidation(t *testing.T) {
	w := newWorld(t)
	limit := "{{a}} | " + strings.Repeat("界", 2048-len("{{a}} | "))
	list := []string{limit}
	for i := range 9 {
		list = append(list, fmt.Sprintf("  {{group%d}} ", i))
	}
	spec := oidc.TokenSpec{GroupsPattern: ptr(" "), GroupsPatterns: list}
	created, err := w.svc.CreateMapping(t.Context(), "ci", mapping("groups", spec, nil))
	if err != nil || created.TokenSpec.GroupsPattern != nil ||
		!slices.Equal(created.TokenSpec.GroupsPatterns, list) || *spec.GroupsPattern != " " {
		t.Fatalf("create with ten patterns = %+v, %v", created.TokenSpec, err)
	}
	for _, tc := range []struct {
		name string
		spec oidc.TokenSpec
		want string
	}{
		{"count", oidc.TokenSpec{GroupsPatterns: append(slices.Clone(list), "{{extra}}")}, "at most 10 patterns, got 11"},
		{"length", oidc.TokenSpec{GroupsPatterns: []string{limit + "界"}}, "groups_patterns[0]"},
		{"blank", oidc.TokenSpec{GroupsPatterns: []string{"{{a}}", " \t "}}, "groups_patterns[1]"},
		{"duplicate", oidc.TokenSpec{GroupsPatterns: []string{"{{a}}", " {{a}} "}}, "groups_patterns[1]"},
		{"both", oidc.TokenSpec{GroupsPattern: ptr("{{a}}"), GroupsPatterns: []string{"{{a}}"}}, "cannot be combined"},
		{"static", oidc.TokenSpec{Scope: ptr("applied-permissions/groups:a"), GroupsPatterns: list}, "groups scope"},
		{"admin", oidc.TokenSpec{Username: ptr("admin"), Scope: ptr("applied-permissions/admin"), GroupsPatterns: list}, "admin scope"},
		{"omitted", oidc.TokenSpec{Username: ptr("old-client")}, "groups_patterns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := w.svc.UpdateMapping(t.Context(), "ci", "groups", mapping("groups", tc.spec, nil))
			if !errors.Is(err, oidc.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("update error = %v, want invalid with %q", err, tc.want)
			}
		})
	}
	stored, err := w.svc.Mapping(t.Context(), "ci", "groups")
	if err != nil || !slices.Equal(stored.TokenSpec.GroupsPatterns, list) {
		t.Fatalf("mapping after refused updates = %+v, %v", stored, err)
	}
}

func TestUnitGroupsPatternsExchange(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	spec := oidc.TokenSpec{GroupsPatterns: []string{"{{groups}}", "{{actor}} | $0-ci"}}
	if _, err := w.svc.CreateMapping(ctx, "ci", mapping("groups", spec, nil)); err != nil {
		t.Fatal(err)
	}
	// The read path may encounter both fields after a manual edit. A save
	// through the mapping API would reject this combination.
	docs := w.db.Configs()
	doc, err := docs.Get(ctx, configdoc.ConfigOIDCMapping, "ci/groups")
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Mapping oidc.Mapping `json:"mapping"`
		Created int64        `json:"created"`
	}
	if err := json.Unmarshal(doc.Document, &stored); err != nil {
		t.Fatal(err)
	}
	stored.Mapping.TokenSpec.GroupsPattern = ptr("{{missing}}")
	doc.Document, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := docs.Put(ctx, doc); err != nil {
		t.Fatal(err)
	}
	raw := w.mint(t, patternClaims())
	got, err := w.exchange(raw)
	if err != nil || got.Record.Scope.String() != "applied-permissions/groups:dev,ops,octocat-ci" {
		t.Fatalf("merged scope = %s, %v", got.Record.Scope.String(), err)
	}
	for _, pattern := range []string{
		"no claim reference", "{{missing}}", "{{object}}", "{{groups}} | ^(z)?.*$ | $1",
		"{{tab}}", "{{groups}} | $0" + strings.Repeat("x", 300),
	} {
		spec.GroupsPatterns = []string{"{{groups}}", pattern}
		if _, err := w.svc.UpdateMapping(ctx, "ci", "groups", mapping("groups", spec, nil)); err != nil {
			t.Fatal(err)
		}
		got, err := w.exchange(raw)
		if err == nil || !strings.Contains(err.Error(), "groups_patterns[1]") || got.AccessToken != "" {
			t.Fatalf("%q: token returned = %t, error = %v", pattern, got.AccessToken != "", err)
		}
	}
}

// TestUnitUserScope: a mapping that resolves a user name issues
// applied-permissions/user beside its other scopes, so the token also acts
// through the auto-join groups, except with a project roles scope (IDZ-59).
func TestUnitUserScope(t *testing.T) {
	const groups = "applied-permissions/groups:ci"
	runPatternCases(t, []patternCase{
		{"user only", oidc.TokenSpec{Username: ptr("u")}, "u", "applied-permissions/user", nil},
		{
			"user and groups",
			oidc.TokenSpec{Username: ptr("u"), Scope: ptr(groups)},
			"u", groups + " applied-permissions/user", nil,
		},
		{
			"user pattern and groups",
			oidc.TokenSpec{UsernamePattern: ptr("{{actor}}"), Scope: ptr(groups)},
			"octocat", groups + " applied-permissions/user", nil,
		},
		{
			"user pattern and groups pattern",
			oidc.TokenSpec{UsernamePattern: ptr("{{actor}}"), GroupsPattern: ptr("{{groups}}")},
			"octocat", "applied-permissions/groups:dev,ops applied-permissions/user", nil,
		},
		{
			"user and groups pattern",
			oidc.TokenSpec{Username: ptr("u"), GroupsPattern: ptr("{{groups}}")},
			"u", "applied-permissions/groups:dev,ops applied-permissions/user", nil,
		},
		{
			"explicit user scope",
			oidc.TokenSpec{Username: ptr("u"), Scope: ptr("applied-permissions/user " + groups)},
			"u", "applied-permissions/user " + groups, nil,
		},
		{
			"project roles",
			oidc.TokenSpec{
				UsernamePattern: ptr("{{actor}}"),
				Scope:           ptr(`applied-permissions/roles:p1:"Developer"`),
			},
			"octocat",
			"applied-permissions/roles:p1:Developer",
			nil,
		},
		{
			"admin",
			oidc.TokenSpec{Username: ptr("u"), Scope: ptr("applied-permissions/admin")},
			"u", "applied-permissions/admin", nil,
		},
		{"groups only", oidc.TokenSpec{Scope: ptr(groups)}, "oidc-ci-p8", groups, nil},
	})
}

// TestUnitResourcePatterns runs the page's Resource Scope examples (IDZ-63): the
// value becomes one artifact entry for one named repository, a bare
// repository key reading the whole repository, and anything broader or of
// another kind fails the request.
func TestUnitResourcePatterns(t *testing.T) {
	resource := func(p string) oidc.TokenSpec {
		return oidc.TokenSpec{Username: ptr("ci"), ResourceScopePattern: ptr(p)}
	}
	const user = " applied-permissions/user"
	runPatternCases(t, []patternCase{
		{
			"bare repository",
			resource("{{jfrog_scope}}"),
			"ci",
			"artifact:my-docker-repo/**:r" + user,
			nil,
		},
		{
			"full scope",
			resource("{{full_scope}}"),
			"ci",
			"artifact:test-docker-local/image/1.0/**:r" + user,
			nil,
		},
		{"rewrite", resource("jfrog-{{repo}}|$1"), "ci", "artifact:docker-prod/**:r" + user, nil},
		{
			"regex",
			resource("{{image_path}} | ^([^/]+)/.*$ | $1"),
			"ci",
			"artifact:docker-prod/**:r" + user,
			nil,
		},
		{
			"operator",
			resource(`{{dotted}} | op:replaceAll(".","-") | $1`),
			"ci",
			"artifact:my-docker-repo/**:r" + user,
			nil,
		},
		{
			"operator and regex",
			resource(`{{email_path}} | op:replaceAll(".","-") | ^([^@]+)@.*$ | $1`),
			"ci",
			"artifact:team-a/**:r" + user,
			nil,
		},
		{
			"list",
			resource("{{repos}}"),
			"ci",
			"artifact:a-local/**:r artifact:b-local/**:r" + user,
			nil,
		},
		{
			"groups and a synthetic subject",
			oidc.TokenSpec{
				Scope:                ptr("applied-permissions/groups:ci"),
				ResourceScopePattern: ptr("{{jfrog_scope}}"),
			},
			"oidc-ci-p7",
			"applied-permissions/groups:ci artifact:my-docker-repo/**:r",
			nil,
		},
		{"every repository", resource("{{wildcard}}"), "", "", oidc.ErrInvalid},
		{"repository wildcard", resource("{{glob_repo}}"), "", "", oidc.ErrInvalid},
		{"system scope", resource("{{system}}"), "", "", oidc.ErrInvalid},
		{"build scope", resource("{{build}}"), "", "", oidc.ErrInvalid},
		{"two entries", resource("{{two_entries}}"), "", "", oidc.ErrInvalid},
		{"space", resource("{{spaced}}"), "", "", oidc.ErrInvalid},
		{"path without a scope", resource("{{nested_path}}"), "", "", oidc.ErrInvalid},
		{"bad actions", resource("{{bad_scope}}"), "", "", oidc.ErrInvalid},
		{"quote", resource("{{quote}}"), "", "", oidc.ErrInvalid},
		{"missing claim", resource("{{nope}}"), "", "", oidc.ErrNoMatch},
	})
}

// TestUnitStoredResourceLimit: a mapping stored with the limit's earlier name
// alone still narrows its tokens and reads back under JFrog's name, a stored
// mapping carries both names, and a request with the earlier one is refused.
func TestUnitStoredResourceLimit(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	spec := oidc.TokenSpec{Username: ptr("ci"), ResourceScopePattern: ptr("{{jfrog_scope}}")}
	created, err := w.svc.CreateMapping(ctx, "ci", mapping("limited", spec, nil))
	if err != nil || created.TokenSpec.OldResourcePattern != nil {
		t.Fatalf("created = %+v, %v", created.TokenSpec, err)
	}
	docs := w.db.Configs()
	doc, err := docs.Get(ctx, configdoc.ConfigOIDCMapping, "ci/limited")
	if err != nil {
		t.Fatal(err)
	}
	const jfrog, earlier = `"resource_scope_pattern":"{{jfrog_scope}}"`, `"resource_pattern":"{{jfrog_scope}}"`
	if s := string(doc.Document); !strings.Contains(s, jfrog) || !strings.Contains(s, earlier) {
		t.Fatalf("stored document = %s", s)
	}
	doc.Document = []byte(strings.Replace(string(doc.Document), jfrog+",", "", 1))
	if strings.Contains(string(doc.Document), jfrog) {
		t.Fatalf("earlier document = %s", doc.Document)
	}
	if err := docs.Put(ctx, doc); err != nil {
		t.Fatal(err)
	}
	back, err := w.svc.Mapping(ctx, "ci", "limited")
	if err != nil || back.TokenSpec.OldResourcePattern != nil ||
		back.TokenSpec.ResourceScopePattern == nil ||
		*back.TokenSpec.ResourceScopePattern != "{{jfrog_scope}}" {
		t.Fatalf("read back = %+v, %v", back.TokenSpec, err)
	}
	got, err := w.exchange(w.mint(t, patternClaims()))
	if want := "artifact:my-docker-repo/**:r applied-permissions/user"; err != nil ||
		got.Record.Scope.String() != want {
		t.Fatalf("scope = %s, %v; want %s", got.Record.Scope.String(), err, want)
	}

	old := oidc.TokenSpec{Username: ptr("ci"), OldResourcePattern: ptr("{{jfrog_scope}}")}
	if _, err := w.svc.CreateMapping(ctx, "ci", mapping("old", old, nil)); !errors.Is(err, oidc.ErrInvalid) {
		t.Errorf("create with the earlier name: %v", err)
	}
	if _, err := w.svc.UpdateMapping(ctx, "ci", "limited", mapping("limited", old, nil)); !errors.Is(err, oidc.ErrInvalid) {
		t.Errorf("update with the earlier name: %v", err)
	}
}
