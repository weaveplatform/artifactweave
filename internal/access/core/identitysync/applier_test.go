package identitysync_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identitysync"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const peer = "jfrt@peer-a"

// populate gives db one of each federable entity, related to each other.
func populate(t *testing.T, db *inmem.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, db.Groups().Create(ctx, model.Group{Name: "devs", Description: "developers"}))
	must(t, db.Users().Create(ctx, model.User{
		Name: "alice", Email: "alice@example.com", PasswordHash: hash(t, "pw"),
		Status: model.UserEnabled, Groups: []string{"devs"}, Created: clock,
	}))
	must(t, db.Permissions().Create(ctx, model.Permission{Name: "read", Resources: map[api.ResourceType]model.Resource{
		api.ResourceArtifact: {
			Actions: model.Grants{
				Users:  map[string]api.Actions{"alice": api.ActionRead},
				Groups: map[string]api.Actions{"devs": api.ActionRead},
			},
			Targets: map[string]model.Target{api.TargetAny: {Include: []string{"**"}}},
		},
	}}))
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: "STAGE"}))
	must(t, db.Projects().PutRole(ctx, model.Role{Name: "auditor", Type: model.RoleCustomGlobal, Environments: []string{"STAGE"}}))
	must(t, db.Projects().Create(ctx, model.Project{Key: "web", DisplayName: "Web", StorageQuotaBytes: 1 << 30}))
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{ProjectKey: "web", Name: "QA"}))
	must(t, db.Projects().PutRole(ctx, model.Role{
		ProjectKey: "web", Name: "tester", Type: model.RoleCustom, Environments: []string{"QA", "STAGE"},
	}))
	must(t, db.Projects().PutMember(ctx, model.ProjectMember{
		ProjectKey: "web", Type: model.PrincipalGroup, Name: "devs", Roles: []string{"tester"},
	}))
	tokens, err := token.New(ctx, db, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	if _, err := tokens.Issue(ctx, token.Request{Username: "alice", ProjectKey: "web", ByAdmin: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tokens.EncryptedPassword(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
}

// snapshot is every federable entity of ap's store, as JSON per entity type,
// read a page of one at a time so paging is covered.
func snapshot(t *testing.T, ap identitysync.Applier) map[api.IdentityEntity][]string {
	t.Helper()
	out := map[api.IdentityEntity][]string{}
	for _, e := range api.IdentityEntities() {
		cursor := ""
		for {
			page, next, err := ap.Snapshot(context.Background(), e, cursor, 1)
			must(t, err)
			for _, c := range page {
				wire, err := json.Marshal(c)
				must(t, err)
				out[e] = append(out[e], string(wire))
			}
			if next == "" {
				break
			}
			cursor = next
		}
		slices.Sort(out[e])
	}
	return out
}

// copyAll applies source's snapshot to target, retrying held changes the
// way a stream would after their references arrive.
func copyAll(t *testing.T, source, target identitysync.Applier, override bool) {
	t.Helper()
	ctx := context.Background()
	var queue []api.IdentityChange
	for _, e := range api.IdentityEntities() {
		page, _, err := source.Snapshot(ctx, e, "", kernel.MaxLimit)
		must(t, err)
		queue = append(queue, page...)
	}
	// Reversed, so most changes arrive before what they name and are held.
	slices.Reverse(queue)
	for len(queue) > 0 {
		var held []api.IdentityChange
		for _, c := range queue {
			err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c, Override: override})
			switch {
			case errors.Is(err, api.ErrIdentityPending):
				if !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("pending without ErrNotFound: %v", err)
				}
				held = append(held, c)
			case err != nil:
				t.Fatalf("apply %s %s: %v", c.Entity, c.Key, err)
			}
		}
		if len(held) == len(queue) {
			t.Fatalf("no progress applying %d changes", len(held))
		}
		queue = held
	}
}

func TestUnitApplierReproducesASnapshotWithoutEcho(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	populate(t, src)
	dst, rec := newStore(t)
	source, target := identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}

	copyAll(t, source, target, false)
	want, got := snapshot(t, source), snapshot(t, target)
	for _, e := range api.IdentityEntities() {
		if !slices.Equal(got[e], want[e]) {
			t.Errorf("%s on the target:\n%q\nwant\n%q", e, got[e], want[e])
		}
	}
	if c := rec.take(); len(c) != 0 {
		t.Fatalf("applied changes were published again: %q", c)
	}
	// Storage stays the target's own.
	if p, err := dst.Projects().Get(ctx, "web"); err != nil || p.StorageQuotaBytes != 0 {
		t.Fatalf("target project = %+v, %v", p, err)
	}
	keys, err := dst.Origins().Keys(ctx, api.IdentityUsers, peer)
	if err != nil || !slices.Equal(keys, []string{"alice"}) {
		t.Fatalf("origin keys = %q, %v", keys, err)
	}
	// Applying the same snapshot again changes nothing.
	copyAll(t, source, target, false)
	if got := snapshot(t, target); !equalSnapshots(got, want) {
		t.Fatal("a second copy changed the target")
	}
}

func equalSnapshots(a, b map[api.IdentityEntity][]string) bool {
	for _, e := range api.IdentityEntities() {
		if !slices.Equal(a[e], b[e]) {
			return false
		}
	}
	return true
}

func TestUnitApplierUpdatesKeepTargetBookkeeping(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	populate(t, src)
	dst, _ := newStore(t)
	source, target := identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}
	copyAll(t, source, target, false)

	must(t, dst.Users().RecordLogin(ctx, "alice", clock))
	must(t, dst.Projects().Update(ctx, model.Project{Key: "web", DisplayName: "Web", StorageQuotaBytes: 42}))
	must(t, dst.Users().Create(ctx, model.User{Name: "local"}))
	must(t, dst.Groups().AddMembers(ctx, "devs", "local"))

	u, err := src.Users().Get(ctx, "alice")
	must(t, err)
	u.Email = "alice@new.example.com"
	must(t, src.Users().Update(ctx, u))
	must(t, src.Groups().Update(ctx, model.Group{Name: "devs", Description: "renamed", Members: []string{"alice"}}))
	must(t, src.Projects().Update(ctx, model.Project{Key: "web", DisplayName: "Website"}))
	copyAll(t, source, target, false)

	got, err := dst.Users().Get(ctx, "alice")
	must(t, err)
	if got.Email != "alice@new.example.com" || !got.LastLoggedIn.Equal(clock) {
		t.Fatalf("user on the target = %+v", got)
	}
	g, err := dst.Groups().Get(ctx, "devs")
	must(t, err)
	if g.Description != "renamed" || !slices.Contains(g.Members, "local") {
		t.Fatalf("group on the target = %+v", g)
	}
	p, err := dst.Projects().Get(ctx, "web")
	must(t, err)
	if p.DisplayName != "Website" || p.StorageQuotaBytes != 42 {
		t.Fatalf("project on the target = %+v", p)
	}
}

func TestUnitApplierRefusesToOverwriteLocalEntities(t *testing.T) {
	ctx := context.Background()
	dst, _ := newStore(t)
	target := identitysync.Applier{Store: dst}
	must(t, dst.Users().Create(ctx, model.User{Name: "bob", Email: "local@example.com", Status: model.UserEnabled}))
	theirs := api.IdentityChange{
		Entity: api.IdentityUsers, Key: "bob", Operation: api.IdentityUpsert,
		Payload: api.IdentityPayload{User: &api.FederatedUser{Name: "bob", Email: "peer@example.com", Status: string(model.UserEnabled)}},
	}
	// The refusal is an answer, not a failure of the caller's transaction.
	err := dst.Tx(ctx, func(ctx context.Context) error {
		err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: theirs})
		if !errors.Is(err, api.ErrIdentityConflict) || !errors.Is(err, kernel.ErrConflict) {
			t.Errorf("conflicting apply = %v", err)
		}
		return nil
	})
	must(t, err)
	if u, _ := dst.Users().Get(ctx, "bob"); u.Email != "local@example.com" {
		t.Fatalf("local user overwritten: %+v", u)
	}
	// Deleting a local entity is no business of a peer's.
	gone := api.IdentityChange{Entity: api.IdentityUsers, Key: "bob", Operation: api.IdentityDelete}
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: gone}))
	if _, err := dst.Users().Get(ctx, "bob"); err != nil {
		t.Fatalf("local user deleted: %v", err)
	}
	// Reconcile leaves it too.
	removed, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: api.IdentityUsers})
	if err != nil || len(removed) != 0 {
		t.Fatalf("Reconcile = %q, %v", removed, err)
	}
	// Override takes it over: it is then the peer's.
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: theirs, Override: true}))
	if u, _ := dst.Users().Get(ctx, "bob"); u.Email != "peer@example.com" {
		t.Fatalf("override left %+v", u)
	}
	if o, err := dst.Origins().Get(ctx, port.IdentityRef{Entity: api.IdentityUsers, Key: "bob"}); err != nil || o != peer {
		t.Fatalf("origin = %q, %v", o, err)
	}
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: gone}))
	if _, err := dst.Users().Get(ctx, "bob"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("peer delete left the user: %v", err)
	}
	if _, err := dst.Origins().Get(ctx, port.IdentityRef{Entity: api.IdentityUsers, Key: "bob"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("origin outlived the user: %v", err)
	}
}

func TestUnitApplierHoldsChangesWithMissingReferences(t *testing.T) {
	ctx := context.Background()
	dst, _ := newStore(t)
	target := identitysync.Applier{Store: dst}
	for _, c := range []api.IdentityChange{
		{Entity: api.IdentityUsers, Key: "carol", Payload: api.IdentityPayload{User: &api.FederatedUser{Name: "carol", Groups: []string{"ops"}}}},
		{Entity: api.IdentityPermissions, Key: "p", Payload: api.IdentityPayload{Permission: &api.FederatedPermission{
			Name: "p", Resources: map[api.ResourceType]api.FederatedResource{
				api.ResourceArtifact: {Actions: api.FederatedGrants{Groups: map[string]api.Actions{"ops": api.ActionRead}}},
			},
		}}},
		{Entity: api.IdentityProjects, Key: "web", Payload: api.IdentityPayload{Project: &api.FederatedProject{
			Key: "web", Members: []api.FederatedMember{{Type: string(model.PrincipalUser), Name: "carol"}},
		}}},
		{Entity: api.IdentityProjects, Key: "app", Payload: api.IdentityPayload{Project: &api.FederatedProject{
			Key: "app", Roles: []api.FederatedRole{{Name: "r", Type: string(model.RoleCustom), Environments: []string{"NOPE"}}},
		}}},
		{Entity: api.IdentityEnvironments, Key: api.GlobalRoleKey("g"), Payload: api.IdentityPayload{Role: &api.FederatedRole{
			Name: "g", Type: string(model.RoleCustomGlobal), Environments: []string{"NOPE"},
		}}},
		{Entity: api.IdentityTokens, Key: "t1", Payload: api.IdentityPayload{Token: &api.FederatedToken{
			ID: "t1", Subject: "jfrt@peer-a/users/carol", Scope: "applied-permissions/user",
		}}},
	} {
		c.Operation = api.IdentityUpsert
		err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c})
		if !errors.Is(err, api.ErrIdentityPending) || !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s %s = %v, want pending", c.Entity, c.Key, err)
		}
	}
	if _, err := dst.Users().Get(ctx, "carol"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("held user was written: %v", err)
	}
}

func TestUnitApplierRejectsMalformedChanges(t *testing.T) {
	ctx := context.Background()
	dst, _ := newStore(t)
	target := identitysync.Applier{Store: dst}
	user := &api.FederatedUser{Name: "dan"}
	for name, a := range map[string]api.IdentityApply{
		"no origin":        {Change: api.IdentityChange{Entity: api.IdentityUsers, Key: "dan", Operation: api.IdentityUpsert, Payload: api.IdentityPayload{User: user}}},
		"unknown entity":   {Origin: peer, Change: api.IdentityChange{Entity: "repos", Key: "dan", Operation: api.IdentityUpsert}},
		"no key":           {Origin: peer, Change: api.IdentityChange{Entity: api.IdentityUsers, Operation: api.IdentityDelete}},
		"bad environments": {Origin: peer, Change: api.IdentityChange{Entity: api.IdentityEnvironments, Key: "x", Operation: api.IdentityDelete}},
		"bad operation":    {Origin: peer, Change: api.IdentityChange{Entity: api.IdentityUsers, Key: "dan", Operation: "patch"}},
		"other key":        {Origin: peer, Change: api.IdentityChange{Entity: api.IdentityUsers, Key: "eve", Operation: api.IdentityUpsert, Payload: api.IdentityPayload{User: user}}},
		"wrong payload":    {Origin: peer, Change: api.IdentityChange{Entity: api.IdentityGroups, Key: "dan", Operation: api.IdentityUpsert, Payload: api.IdentityPayload{User: user}}},
		"two payloads": {Origin: peer, Change: api.IdentityChange{
			Entity: api.IdentityUsers, Key: "dan", Operation: api.IdentityUpsert,
			Payload: api.IdentityPayload{User: user, Group: &api.FederatedGroup{Name: "dan"}},
		}},
	} {
		if err := target.Apply(ctx, a); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := target.Reconcile(ctx, api.IdentityReconcile{Entity: api.IdentityUsers}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("Reconcile without an origin: %v", err)
	}
	if _, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: "repos"}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("Reconcile of an unknown entity: %v", err)
	}
	if _, _, err := target.Snapshot(ctx, "repos", "", 0); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("Snapshot of an unknown entity: %v", err)
	}
}

func TestUnitApplierSyncsProjectsAndTokens(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	populate(t, src)
	dst, _ := newStore(t)
	source, target := identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}
	copyAll(t, source, target, false)

	projects := src.Projects()
	must(t, projects.DeleteMember(ctx, "web", model.PrincipalGroup, "devs"))
	must(t, projects.DeleteRole(ctx, "web", "tester"))
	must(t, projects.DeleteEnvironment(ctx, "web", "QA"))
	must(t, projects.CreateEnvironment(ctx, model.Environment{ProjectKey: "web", Name: "UAT"}))
	must(t, projects.PutRole(ctx, model.Role{ProjectKey: "web", Name: "viewer", Type: model.RoleCustom, Environments: []string{"UAT"}}))
	must(t, projects.PutMember(ctx, model.ProjectMember{ProjectKey: "web", Type: model.PrincipalUser, Name: "alice", Roles: []string{"viewer"}}))
	copyAll(t, source, target, false)
	if got, want := snapshot(t, target), snapshot(t, source); !equalSnapshots(got, want) {
		t.Fatalf("project sync:\n%q\nwant\n%q", got[api.IdentityProjects], want[api.IdentityProjects])
	}

	// A token record that changed on the peer replaces this instance's,
	// keeping when it was last used here.
	page, _, err := source.Snapshot(ctx, api.IdentityTokens, "", 0)
	must(t, err)
	if len(page) != 1 {
		t.Fatalf("tokens = %d, want the unpurposed one", len(page))
	}
	c := page[0]
	must(t, dst.Tokens().Touch(ctx, c.Key, clock))
	c.Payload.Token.Description = "changed"
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c}))
	got, err := dst.Tokens().Get(ctx, c.Key)
	must(t, err)
	if got.Description != "changed" || !got.LastUsed.Equal(clock) {
		t.Fatalf("token on the target = %+v", got)
	}

	bad := []api.IdentityChange{
		{Entity: api.IdentityProjects, Key: "x", Payload: api.IdentityPayload{Project: &api.FederatedProject{
			Key: "x", Members: []api.FederatedMember{{Type: "robot", Name: "r"}},
		}}},
		{Entity: api.IdentityTokens, Key: "t2", Payload: api.IdentityPayload{Token: &api.FederatedToken{
			ID: "t2", Subject: "not a subject", Scope: "applied-permissions/user",
		}}},
	}
	for _, c := range bad {
		c.Operation = api.IdentityUpsert
		if err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c}); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s %s = %v, want ErrInvalid", c.Entity, c.Key, err)
		}
	}
}

func TestUnitApplierReconcileRemovesWhatThePeerNoLongerHas(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	populate(t, src)
	dst, _ := newStore(t)
	source, target := identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}
	copyAll(t, source, target, false)

	// Dependants first, as a stream reconciling in reverse order would.
	steps := []struct {
		entity api.IdentityEntity
		keep   []string
		want   []string
	}{
		{api.IdentityTokens, nil, nil},
		{api.IdentityProjects, nil, []string{"web"}},
		{api.IdentityPermissions, []string{"read"}, nil},
		{api.IdentityPermissions, nil, []string{"read"}},
		{api.IdentityUsers, nil, []string{"alice"}},
		{api.IdentityGroups, nil, []string{"devs"}},
		{api.IdentityEnvironments, nil, []string{api.EnvironmentKey("STAGE"), api.GlobalRoleKey("auditor")}},
	}
	tokens, err := dst.Origins().Keys(ctx, api.IdentityTokens, peer)
	must(t, err)
	steps[0].want = tokens
	for _, s := range steps {
		removed, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: s.entity, Keep: s.keep})
		slices.Sort(removed)
		if err != nil || !slices.Equal(removed, s.want) {
			t.Fatalf("Reconcile %s = %q, %v, want %q", s.entity, removed, err, s.want)
		}
	}
	for _, e := range api.IdentityEntities() {
		page, _, err := target.Snapshot(ctx, e, "", 0)
		must(t, err)
		if e != api.IdentityTokens && len(page) != 0 {
			t.Errorf("%s left after reconcile: %d", e, len(page))
		}
	}
}

// A federated token record must name its origin: the target verifies the
// JWT with the origin's imported key only for a record of that origin
// (AFED-02), so a record applied without it would never authenticate.
func TestUnitApplierRecordsTheTokenOrigin(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	populate(t, src)
	dst, _ := newStore(t)
	source, target := identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}
	copyAll(t, source, target, false)
	page, _, err := source.Snapshot(ctx, api.IdentityTokens, "", 0)
	must(t, err)
	if len(page) != 1 {
		t.Fatalf("tokens = %d, want 1", len(page))
	}
	c := page[0]
	got, err := dst.Tokens().Get(ctx, c.Key)
	must(t, err)
	if got.Origin != peer {
		t.Fatalf("applied token origin = %q, want %q", got.Origin, peer)
	}
	keys, err := target.Keys(ctx, peer, api.IdentityTokens)
	must(t, err)
	if !slices.Equal(keys, []string{c.Key}) {
		t.Fatalf("Keys(tokens) = %q, want %q", keys, c.Key)
	}

	// An equal record another origin owns becomes the overriding origin's.
	const other = "jfrt@peer-b"
	must(t, target.Apply(ctx, api.IdentityApply{Origin: other, Change: c}))
	if got, _ := dst.Tokens().Get(ctx, c.Key); got.Origin != peer {
		t.Fatalf("an equal change without override moved the token to %q", got.Origin)
	}
	must(t, target.Apply(ctx, api.IdentityApply{Origin: other, Change: c, Override: true}))
	if got, _ := dst.Tokens().Get(ctx, c.Key); got.Origin != other {
		t.Fatalf("an overriding equal change left the token's origin %q", got.Origin)
	}
	if keys, _ := target.Keys(ctx, other, api.IdentityTokens); !slices.Equal(keys, []string{c.Key}) {
		t.Fatalf("Keys(tokens) of the overriding origin = %q", keys)
	}
	if _, err := target.Keys(ctx, peer, "robots"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Keys of an unknown entity = %v, want ErrInvalid", err)
	}
}

// TestUnitApplierKeepsBuiltinUsersLocal checks that the seeded admin and
// anonymous users never leave an instance and are never replaced on one:
// each instance's administrator has its own password.
func TestUnitApplierKeepsBuiltinUsersLocal(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	dst, _ := newStore(t)
	for _, db := range []*inmem.Store{src, dst} {
		for _, name := range []string{"admin", "anonymous"} {
			must(t, db.Users().Create(ctx, model.User{Name: name, Email: name + "@" + "local", Status: model.UserEnabled}))
		}
	}
	populate(t, src)
	page, _, err := identitysync.Applier{Store: src}.Snapshot(ctx, api.IdentityUsers, "", 0)
	must(t, err)
	for _, c := range page {
		if api.BuiltinUser(c.Key) {
			t.Fatalf("the snapshot lists the built-in user %q", c.Key)
		}
	}
	for _, name := range []string{"admin", "Anonymous"} {
		c, federable, err := identitysync.State(ctx, src, port.IdentityRef{Entity: api.IdentityUsers, Key: name})
		must(t, err)
		if federable {
			t.Fatalf("the built-in user %q is federable: %+v", name, c)
		}
	}
	target := identitysync.Applier{Store: dst}
	for _, op := range []api.IdentityChange{
		{
			Entity: api.IdentityUsers, Key: "admin", Operation: api.IdentityUpsert,
			Payload: api.IdentityPayload{User: &api.FederatedUser{Name: "admin", Email: "source@example.com", Admin: true}},
		},
		{Entity: api.IdentityUsers, Key: "anonymous", Operation: api.IdentityDelete},
	} {
		must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: op, Override: true}))
	}
	if u, err := dst.Users().Get(ctx, "admin"); err != nil || u.Email != "admin@local" {
		t.Fatalf("the target's admin = %+v, %v; want its own", u, err)
	}
	if _, err := dst.Users().Get(ctx, "anonymous"); err != nil {
		t.Fatalf("the target's anonymous user: %v", err)
	}
	if keys, _ := target.Keys(ctx, peer, api.IdentityUsers); len(keys) != 0 {
		t.Fatalf("users recorded as the source's: %v", keys)
	}
}

// seedRepositories is the one repository write authn.SeedHashed makes.
type seedRepositories struct {
	artifactsapi.Repositories
	db *inmem.Store
}

func (r seedRepositories) Create(ctx context.Context, c repo.Config) error {
	return r.db.Repos().Create(ctx, c) //nolint:wrapcheck // test double
}

// TestUnitApplierTakesEqualSeededPermissionsQuietly is #2048: each instance
// seeds Anything and Any Remote at its own time, and a target held the
// source's as conflicts that never cleared.
func TestUnitApplierTakesEqualSeededPermissionsQuietly(t *testing.T) {
	ctx := context.Background()
	src, _ := newStore(t)
	dst, _ := newStore(t)
	for db, at := range map[*inmem.Store]time.Time{src: clock, dst: clock.Add(time.Hour)} {
		if _, err := authn.SeedHashed(ctx, db, seedRepositories{db: db}, hash(t, "pw"), at); err != nil {
			t.Fatal(err)
		}
	}
	target := identitysync.Applier{Store: dst}
	changes := map[string]api.IdentityChange{}
	for _, name := range []string{authn.AnythingPermission, authn.AnyRemotePermission} {
		c, federable, err := identitysync.State(ctx, src, port.IdentityRef{Entity: api.IdentityPermissions, Key: name})
		must(t, err)
		if !federable {
			t.Fatalf("the seeded permission %q is not federable", name)
		}
		changes[name] = c
		must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: c}))
		if p, err := dst.Permissions().Get(ctx, name); err != nil || !p.Created.Equal(clock.Add(time.Hour)) {
			t.Fatalf("the target's %q = %+v, %v; want its own", name, p, err)
		}
	}
	// Taken quietly, not taken over: it stays the target's own, as an equal
	// entity of another origin does.
	if keys, _ := target.Keys(ctx, peer, api.IdentityPermissions); len(keys) != 0 {
		t.Fatalf("permissions recorded as the source's: %v", keys)
	}

	// A seed an administrator changed on the source still conflicts.
	changed := changes[authn.AnythingPermission]
	p := *changed.Payload.Permission
	p.Resources = map[api.ResourceType]api.FederatedResource{api.ResourceArtifact: {
		Actions: api.FederatedGrants{Groups: map[string]api.Actions{authn.ReadersGroup: api.ActionRead | api.ActionWrite}},
		Targets: p.Resources[api.ResourceArtifact].Targets,
	}}
	changed.Payload.Permission = &p
	err := target.Apply(ctx, api.IdentityApply{Origin: peer, Change: changed})
	if !errors.Is(err, api.ErrIdentityConflict) || !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("a changed seed = %v, want a conflict", err)
	}

	// Override still replaces an equal seed with the source's, times included.
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: changes[authn.AnyRemotePermission], Override: true}))
	if p, err := dst.Permissions().Get(ctx, authn.AnyRemotePermission); err != nil || !p.Created.Equal(clock) {
		t.Fatalf("override left %+v, %v; want the source's", p, err)
	}
	if keys, _ := target.Keys(ctx, peer, api.IdentityPermissions); !slices.Equal(keys, []string{authn.AnyRemotePermission}) {
		t.Fatalf("permissions recorded as the source's: %v", keys)
	}
}

// TestUnitApplierKeepsLocalMFA: MFA is instance-local (research 44, XR-24):
// a peer's status never overwrites the receiver's, a user the receiver
// creates starts at NONE, and no enrolment travels.
func TestUnitApplierKeepsLocalMFA(t *testing.T) {
	ctx := context.Background()
	dst := inmem.New()
	target := identitysync.Applier{Store: dst}
	theirs := func(mfa string) api.IdentityChange {
		return api.IdentityChange{
			Entity: api.IdentityUsers, Key: "alice", Operation: api.IdentityUpsert,
			Payload: api.IdentityPayload{User: &api.FederatedUser{
				Name: "alice", Email: "alice@example.com", Status: string(model.UserEnabled), MFA: mfa, Realm: model.RealmInternal,
			}},
		}
	}
	t.Run("new_user_none", func(t *testing.T) {
		must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: theirs(string(model.MFAVerify))}))
		u, err := dst.Users().Get(ctx, "alice")
		must(t, err)
		if u.MFA != model.MFANone {
			t.Fatalf("created with %q, want NONE", u.MFA)
		}
		if _, err := dst.MFA().Get(ctx, "alice"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("an enrolment arrived: %v", err)
		}
	})
	must(t, dst.MFA().Put(ctx, model.MFAEnrolment{User: "alice", Secret: []byte("local"), Confirmed: true, LastStep: 7}))
	u, err := dst.Users().Get(ctx, "alice")
	must(t, err)
	u.MFA = model.MFAVerify
	must(t, dst.Users().Update(ctx, u))
	must(t, target.Apply(ctx, api.IdentityApply{Origin: peer, Change: theirs(string(model.MFANone)), Override: true}))
	if u, err = dst.Users().Get(ctx, "alice"); err != nil || u.MFA != model.MFAVerify {
		t.Fatalf("status after a peer's update = %q, %v", u.MFA, err)
	}
	if e, err := dst.MFA().Get(ctx, "alice"); err != nil || string(e.Secret) != "local" || e.LastStep != 7 {
		t.Fatalf("enrolment after a peer's update = %+v, %v", e, err)
	}
}

// TestUnitApplyUserExternalID: a user's SCIM identifier travels with the user
// and is taken as sent, and so is a user who has no email.
func TestUnitApplyUserExternalID(t *testing.T) {
	ctx := context.Background()
	src, dst := inmem.New(), inmem.New()
	u := model.User{Name: "bob", Status: model.UserEnabled, Realm: model.RealmInternal, InternalPasswordDisabled: true, ExternalID: "ext-1"}
	must(t, src.Users().Create(ctx, u))
	for _, want := range []string{"ext-1", "ext-2", ""} {
		u.ExternalID = want
		must(t, src.Users().Update(ctx, u))
		c, federable, err := identitysync.State(ctx, src, port.IdentityRef{Entity: api.IdentityUsers, Key: "bob"})
		must(t, err)
		if !federable || c.Payload.User.ExternalID != want {
			t.Fatalf("sent with %q, want %q", c.Payload.User.ExternalID, want)
		}
		must(t, identitysync.Applier{Store: dst}.Apply(ctx, api.IdentityApply{Origin: peer, Change: c}))
		if got, err := dst.Users().Get(ctx, "bob"); err != nil || got.ExternalID != want || got.Email != "" {
			t.Fatalf("applied %+v, %v; want externalId %q and no email", got, err, want)
		}
	}
}

// TestUnitApplyKeepsClearedSignInPending: the sign-in mark travels with the
// user (P22 owner decision 55). A receiver stores it for a user it creates,
// takes a clearing from the source, and never sets a cleared mark again,
// whatever a peer sends.
func TestUnitApplyKeepsClearedSignInPending(t *testing.T) {
	ctx := context.Background()
	theirs := func(name string, pending bool) api.IdentityApply {
		return api.IdentityApply{Origin: peer, Change: api.IdentityChange{
			Entity: api.IdentityUsers, Key: name, Operation: api.IdentityUpsert,
			Payload: api.IdentityPayload{User: &api.FederatedUser{
				Name: name, Email: name + "@example.com", Status: string(model.UserEnabled), Realm: model.RealmInternal,
				InternalPasswordDisabled: true, SignInPending: pending,
			}},
		}}
	}
	pending := func(t *testing.T, db *inmem.Store, name string) bool {
		t.Helper()
		u, err := db.Users().Get(ctx, name)
		must(t, err)
		return u.SignInPending
	}
	t.Run("the_source_sends_the_mark", func(t *testing.T) {
		src := inmem.New()
		must(t, src.Users().Create(ctx, model.User{Name: "bob", Status: model.UserEnabled, SignInPending: true}))
		must(t, src.Users().Create(ctx, model.User{Name: "carol", Status: model.UserEnabled}))
		for name, want := range map[string]bool{"bob": true, "carol": false} {
			c, federable, err := identitysync.State(ctx, src, port.IdentityRef{Entity: api.IdentityUsers, Key: name})
			must(t, err)
			if !federable || c.Payload.User.SignInPending != want {
				t.Fatalf("%s is sent with SignInPending %v, want %v", name, c.Payload.User.SignInPending, want)
			}
		}
	})
	t.Run("created_as_sent", func(t *testing.T) {
		dst := inmem.New()
		target := identitysync.Applier{Store: dst}
		must(t, target.Apply(ctx, theirs("bob", true)))
		must(t, target.Apply(ctx, theirs("carol", false)))
		if !pending(t, dst, "bob") || pending(t, dst, "carol") {
			t.Fatal("a created user's mark is not the one the source sent")
		}
	})
	t.Run("cleared_by_the_source", func(t *testing.T) {
		dst := inmem.New()
		target := identitysync.Applier{Store: dst}
		must(t, target.Apply(ctx, theirs("bob", true)))
		must(t, target.Apply(ctx, theirs("bob", false)))
		if pending(t, dst, "bob") {
			t.Fatal("the source's first sign-in did not clear the mark here")
		}
	})
	t.Run("cleared_here_stays_cleared", func(t *testing.T) {
		dst := inmem.New()
		target := identitysync.Applier{Store: dst}
		must(t, target.Apply(ctx, theirs("bob", true)))
		// The first sign-in on this instance, under its own setting.
		u, err := dst.Users().Get(ctx, "bob")
		must(t, err)
		u.SignInPending = false
		must(t, dst.Users().Update(ctx, u))
		// The source has not learned of it and publishes another change.
		again := theirs("bob", true)
		again.Change.Payload.User.Email = "bob@new.example.com"
		must(t, target.Apply(ctx, again))
		got, err := dst.Users().Get(ctx, "bob")
		must(t, err)
		if got.SignInPending || got.Email != "bob@new.example.com" {
			t.Fatalf("after the source's later change = %+v", got)
		}
		// Not through an override either, nor a reconcile's repeat.
		again.Override = true
		must(t, target.Apply(ctx, again))
		must(t, target.Apply(ctx, again))
		if pending(t, dst, "bob") {
			t.Fatal("an override set a cleared mark again")
		}
	})
	t.Run("never_set_on_a_user_never_marked", func(t *testing.T) {
		dst := inmem.New()
		target := identitysync.Applier{Store: dst}
		must(t, target.Apply(ctx, theirs("carol", false)))
		must(t, target.Apply(ctx, theirs("carol", true)))
		if pending(t, dst, "carol") {
			t.Fatal("a peer marked a user that was never pending here")
		}
	})
}
