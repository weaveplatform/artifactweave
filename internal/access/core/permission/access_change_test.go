package permission_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// admits is the target union AccessChange compares at both ends of a pair,
// so it must answer as the evaluator does for a file and for a folder above a
// permitted path.
func TestUnitMigrationPermissionUnionMatchesFileAndFolderSemantics(t *testing.T) {
	for _, tc := range []struct {
		name         string
		targets      []model.Target
		path         string
		folder, want bool
	}{
		{"absent grants", nil, "models/demo", false, false},
		{"default include", []model.Target{{}}, "models/demo", false, true},
		{"folder ancestor", []model.Target{{Include: []string{"models/demo/file"}}}, "models/demo", true, true},
		{"file ancestor", []model.Target{{Include: []string{"models/demo/file"}}}, "models/demo", false, false},
		{"excluded file", []model.Target{{Include: []string{"**"}, Exclude: []string{"models/**"}}}, "models/demo", false, false},
		{"empty exclusions are ignored", []model.Target{{Include: []string{"models/**"}, Exclude: []string{"", "  "}}}, "models/demo", false, true},
		{"whitespace is trimmed", []model.Target{{Include: []string{" models/** "}}}, "models/demo", false, true},
		{"empty include uses default", []model.Target{{Include: []string{" "}}}, "models/demo", false, true},
		{"target union", []model.Target{{Include: []string{"other/**"}}, {Include: []string{"models/**"}}}, "models/demo", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := permission.Admits(tc.targets, tc.path, tc.folder, authz.TargetAllows); got != tc.want {
				t.Fatalf("permission applicability: got %v want %v", got, tc.want)
			}
		})
	}
}

// pagedPermissions records each page AccessChange reads, or fails the read.
type pagedPermissions struct {
	permission.PermissionSource
	pages *[]kernel.Page
	err   error
}

func (s pagedPermissions) Permissions() port.PermissionStore {
	return pagedPermissionStore{PermissionStore: s.PermissionSource.Permissions(), s: s}
}

type pagedPermissionStore struct {
	port.PermissionStore
	s pagedPermissions
}

func (p pagedPermissionStore) List(ctx context.Context, page kernel.Page) ([]model.Permission, string, error) {
	*p.s.pages = append(*p.s.pages, page)
	if p.s.err != nil {
		return nil, "", p.s.err
	}
	return p.PermissionStore.List(ctx, page) //nolint:wrapcheck // a pass-through test double
}

// TestUnitAccessChange holds the scan a move across a repository asks for:
// the first permission, by name, whose covering targets admit one end of a
// pair and not the other; the limit, counted before a permission is
// compared; and a store error returned as the store gave it.
func TestUnitAccessChange(t *testing.T) {
	ctx := t.Context()
	pairs := []accessapi.PathPair{{Source: "models/a", Destination: "archive/a", Folder: true}}
	grant := model.Grants{Users: map[string]accessapi.Actions{"ann": accessapi.ActionRead}}
	targets := func(m map[string]model.Target) func(string) model.Permission {
		return func(name string) model.Permission {
			return model.Permission{Name: name, Resources: map[accessapi.ResourceType]model.Resource{
				accessapi.ResourceArtifact: {Actions: grant, Targets: m},
			}}
		}
	}
	same := targets(map[string]model.Target{"hf-local": {}})
	moves := targets(map[string]model.Target{"hf-local": {Include: []string{"models/**"}}})
	for _, c := range []struct {
		name  string
		perms []model.Permission
		limit int
		want  string
		err   error
		lists int
	}{
		{"exactly the limit", []model.Permission{same("a"), same("b"), same("c")}, 3, "", nil, 1},
		{"one past the limit", []model.Permission{same("a"), same("b"), same("c"), same("d")}, 3, "", accessapi.ErrScanLimit, 2},
		{"a change within the limit", []model.Permission{same("a"), same("b"), moves("c"), same("d")}, 3, "c", nil, 1},
		// Counted before it is compared, the permission past the limit
		// refuses the scan although it changes access.
		{"a change past the limit", []model.Permission{same("a"), same("b"), same("c"), moves("d")}, 3, "", accessapi.ErrScanLimit, 2},
		{"the first change by name", []model.Permission{moves("c"), same("a"), moves("b")}, 10, "b", nil, 1},
		{"a special target covering the class", []model.Permission{
			targets(map[string]model.Target{accessapi.TargetAnyLocal: {Include: []string{"models/**"}}})("any-local"),
		}, 10, "any-local", nil, 1},
		{"a special target not covering the class", []model.Permission{
			targets(map[string]model.Target{accessapi.TargetAnyRemote: {Include: []string{"models/**"}}})("any-remote"),
		}, 10, "", nil, 1},
		{"another repository's target", []model.Permission{
			targets(map[string]model.Target{"other-local": {Include: []string{"models/**"}}})("other"),
		}, 10, "", nil, 1},
		{"an exclusion", []model.Permission{
			targets(map[string]model.Target{"hf-local": {Exclude: []string{"archive/**"}}})("excluding"),
		}, 10, "excluding", nil, 1},
		// The union of the covering targets admits both ends.
		{"a union admitting both ends", []model.Permission{targets(map[string]model.Target{
			"hf-local":          {Include: []string{"models/**"}},
			accessapi.TargetAny: {Include: []string{"archive/**"}},
		})("union")}, 10, "", nil, 1},
		{"no artifact section", []model.Permission{{Name: "build", Resources: map[accessapi.ResourceType]model.Resource{
			accessapi.ResourceBuild: {Actions: grant, Targets: map[string]model.Target{"hf-local": {Include: []string{"models/**"}}}},
		}}}, 10, "", nil, 1},
	} {
		st := inmem.New()
		for _, p := range c.perms {
			if err := st.Permissions().Create(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		var pages []kernel.Page
		got, err := permission.AccessChange(ctx, pagedPermissions{PermissionSource: st, pages: &pages},
			"hf-local", "local", pairs, c.limit, authz.TargetAllows)
		if got != c.want || !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
			t.Errorf("%s: AccessChange = %q, %v; want %q, %v", c.name, got, err, c.want, c.err)
		}
		if len(pages) != c.lists || pages[0].Limit != c.limit {
			t.Errorf("%s: read pages %+v, want %d of %d", c.name, pages, c.lists, c.limit)
		}
	}

	// The matcher is the caller's: one that admits nothing sees no change
	// where the evaluator's sees one.
	st := inmem.New()
	if err := st.Permissions().Create(ctx, moves("c")); err != nil {
		t.Fatal(err)
	}
	var pages []kernel.Page
	got, err := permission.AccessChange(ctx, pagedPermissions{PermissionSource: st, pages: &pages},
		"hf-local", "local", pairs, 10, func(model.Target, string, bool) bool { return false })
	if got != "" || err != nil {
		t.Errorf("AccessChange with a matcher admitting nothing = %q, %v", got, err)
	}

	errBoom := errors.New("boom")
	got, err = permission.AccessChange(ctx, pagedPermissions{PermissionSource: st, pages: &pages, err: errBoom},
		"hf-local", "local", pairs, 3, authz.TargetAllows)
	if got != "" || err != errBoom { //nolint:errorlint // the store's error, returned as it is
		t.Errorf("AccessChange with a failing store = %q, %v; want the store's error unwrapped", got, err)
	}
}
