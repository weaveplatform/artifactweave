package identitysync_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

var (
	cheap = authn.HashParams{MemoryKiB: 64, Time: 1, Threads: 1}
	clock = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
)

// recorder is an IdentityFeed that keeps every change, or fails with err.
type recorder struct {
	mu      sync.Mutex
	changes []api.IdentityChange
	err     error
}

func (r *recorder) IdentityChanged(_ context.Context, c api.IdentityChange) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.changes = append(r.changes, c)
	return nil
}

// take returns the changes so far as "operation entity key" and forgets
// them.
func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.changes))
	for _, c := range r.changes {
		out = append(out, fmt.Sprintf("%s %s %s", c.Operation, c.Entity, c.Key))
	}
	r.changes = nil
	return out
}

func (r *recorder) all() []api.IdentityChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.changes)
}

// newStore returns a composite in-memory store with a recorder bound.
func newStore(t *testing.T) (*inmem.Store, *recorder) {
	t.Helper()
	db := inmem.New()
	if err := db.Instance().Init(t.Context(), instance.InstanceIdentity{
		InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	db.SetIdentityFeed(rec)
	return db, rec
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hash(t *testing.T, password string) []byte {
	t.Helper()
	h, err := authn.HashPasswordWith(cheap, password)
	must(t, err)
	return h
}

func TestUnitStoreWritesPublishEachChangedEntityOnce(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	users, groups, projects := db.Users(), db.Groups(), db.Projects()
	must(t, groups.Create(ctx, model.Group{Name: "devs"}))
	must(t, users.Create(ctx, model.User{Name: "alice", Status: model.UserEnabled}))
	must(t, users.Create(ctx, model.User{Name: "bob", Status: model.UserEnabled}))
	rec.take()

	for _, tc := range []struct {
		name  string
		write func(context.Context) error
		want  []string
	}{
		{"user created", func(ctx context.Context) error {
			return users.Create(ctx, model.User{Name: "carol", Groups: []string{"devs"}})
		}, []string{"upsert users carol"}},
		{"user updated twice in one transaction", func(ctx context.Context) error {
			return db.Tx(ctx, func(ctx context.Context) error {
				u, err := users.Get(ctx, "carol")
				if err != nil {
					return err
				}
				u.Email = "carol@example.com"
				if err := users.Update(ctx, u); err != nil {
					return err
				}
				u.Admin = true
				return users.Update(ctx, u)
			})
		}, []string{"upsert users carol"}},
		{"group created with members", func(ctx context.Context) error {
			return groups.Create(ctx, model.Group{Name: "ops", Members: []string{"alice"}})
		}, []string{"upsert groups ops", "upsert users alice"}},
		{"group members replaced", func(ctx context.Context) error {
			return groups.Update(ctx, model.Group{Name: "ops", Members: []string{"bob"}})
		}, []string{"upsert groups ops", "upsert users alice", "upsert users bob"}},
		{"member added and an existing one again", func(ctx context.Context) error {
			return groups.AddMembers(ctx, "ops", "alice", "bob")
		}, []string{"upsert users alice"}},
		{"member removed and a non-member", func(ctx context.Context) error {
			return groups.RemoveMembers(ctx, "ops", "alice", "carol")
		}, []string{"upsert users alice"}},
		{"group deleted, deletes first", func(ctx context.Context) error {
			return groups.Delete(ctx, "ops")
		}, []string{"delete groups ops", "upsert users bob"}},
		{"login bookkeeping", func(ctx context.Context) error {
			if err := users.RecordLogin(ctx, "alice", clock); err != nil {
				return err
			}
			_, err := users.RecordFailedLogin(ctx, "alice", 3)
			return err
		}, nil},
		{"failed login that locks", func(ctx context.Context) error {
			_, err := users.RecordFailedLoginResult(ctx, "bob", 1)
			return err
		}, []string{"upsert users bob"}},
		{"unlock", func(ctx context.Context) error { return users.Unlock(ctx) }, []string{"upsert users bob"}},
		{"user deleted", func(ctx context.Context) error { return users.Delete(ctx, "carol") }, []string{"delete users carol"}},
		{"permission created, updated, deleted", func(ctx context.Context) error {
			p := model.Permission{Name: "read", Resources: map[api.ResourceType]model.Resource{}}
			if err := db.Permissions().Create(ctx, p); err != nil {
				return err
			}
			if err := db.Permissions().Update(ctx, p); err != nil {
				return err
			}
			return db.Permissions().Delete(ctx, "read")
		}, []string{"upsert permissions read", "upsert permissions read", "delete permissions read"}},
		{"project with its roles, environments and members", func(ctx context.Context) error {
			return db.Tx(ctx, func(ctx context.Context) error {
				if err := projects.Create(ctx, model.Project{Key: "web"}); err != nil {
					return err
				}
				if err := projects.CreateEnvironment(ctx, model.Environment{ProjectKey: "web", Name: "QA"}); err != nil {
					return err
				}
				if err := projects.PutRole(ctx, model.Role{ProjectKey: "web", Name: "dev", Type: model.RoleCustom}); err != nil {
					return err
				}
				return projects.PutMember(ctx, model.ProjectMember{ProjectKey: "web", Type: model.PrincipalUser, Name: "alice"})
			})
		}, []string{"upsert projects web"}},
		{"repository assignment and storage stay local", func(ctx context.Context) error {
			if err := projects.PutAssignment(ctx, model.RepositoryAssignment{RepoKey: "web-libs", ProjectKey: "web"}); err != nil {
				return err
			}
			return projects.DeleteAssignment(ctx, "web-libs")
		}, nil},
		{"global environment and role", func(ctx context.Context) error {
			if err := projects.CreateEnvironment(ctx, model.Environment{Name: "STAGE"}); err != nil {
				return err
			}
			return projects.PutRole(ctx, model.Role{Name: "auditor", Type: model.RoleCustomGlobal, Environments: []string{"STAGE"}})
		}, []string{"upsert environments environment:STAGE", "upsert environments role:auditor"}},
		{"global environment renamed", func(ctx context.Context) error {
			return projects.RenameEnvironment(ctx, "", "STAGE", "UAT")
		}, []string{"delete environments environment:STAGE", "upsert environments environment:UAT", "upsert environments role:auditor"}},
		{"global role and environment deleted", func(ctx context.Context) error {
			if err := projects.DeleteRole(ctx, "", "auditor"); err != nil {
				return err
			}
			return projects.DeleteEnvironment(ctx, "", "UAT")
		}, []string{"delete environments role:auditor", "delete environments environment:UAT"}},
		{"project deleted", func(ctx context.Context) error { return projects.Delete(ctx, "web") }, []string{"delete projects web"}},
	} {
		if err := tc.write(ctx); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := rec.take(); !slices.Equal(got, tc.want) {
			t.Errorf("%s published %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUnitTokenWritesPublishRecordsAlone(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	must(t, db.Users().Create(ctx, model.User{Name: "alice", Status: model.UserEnabled}))
	tokens, err := token.New(ctx, db, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	rec.take()

	issued, err := tokens.Issue(ctx, token.Request{Username: "alice", Refreshable: true, IncludeReference: true})
	must(t, err)
	if got, want := rec.take(), []string{"upsert tokens " + issued.Record.ID}; !slices.Equal(got, want) {
		t.Fatalf("issue published %q, want %q", got, want)
	}
	// The encrypted password is this instance's stand-in for a credential
	// and never travels, nor does recording a token's use.
	if _, err := tokens.EncryptedPassword(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	must(t, db.Tokens().Touch(ctx, issued.Record.ID, clock))
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("purposed token and touch published %q", got)
	}
	must(t, tokens.Revoke(ctx, issued.Record.ID))
	if got, want := rec.take(), []string{"delete tokens " + issued.Record.ID}; !slices.Equal(got, want) {
		t.Fatalf("revoke published %q, want %q", got, want)
	}
	short := time.Minute
	expiring, err := tokens.Issue(ctx, token.Request{Username: "alice", ExpiresIn: &short, ForceRevocable: true})
	must(t, err)
	rec.take()
	if n, err := db.Tokens().DeleteExpired(ctx, clock.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("DeleteExpired = %d, %v", n, err)
	}
	if got, want := rec.take(), []string{"delete tokens " + expiring.Record.ID}; !slices.Equal(got, want) {
		t.Fatalf("expiry published %q, want %q", got, want)
	}
}

func TestUnitServiceWritePublishesOnce(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	svc := &identity.Service{Store: db, Hash: cheap, Now: func() time.Time { return clock }}
	must(t, svc.CreateGroup(ctx, model.Group{Name: "devs"}, nil))
	rec.take()
	// One call writes the user and then its memberships: one change.
	if _, err := svc.PutUser(ctx, model.User{Name: "dana", Email: "d@example.com", Groups: []string{"devs"}}, "Secret123!"); err != nil {
		t.Fatal(err)
	}
	if got, want := rec.take(), []string{"upsert users dana"}; !slices.Equal(got, want) {
		t.Fatalf("PutUser published %q, want %q", got, want)
	}
	must(t, svc.DeleteUser(ctx, "dana"))
	if got, want := rec.take(), []string{"delete users dana"}; !slices.Equal(got, want) {
		t.Fatalf("DeleteUser published %q, want %q", got, want)
	}
}

func TestUnitRolledBackWritePublishesNothing(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	boom := errors.New("boom")
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := db.Users().Create(ctx, model.User{Name: "erin"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v", err)
	}
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("rolled-back write published %q", got)
	}
	// A feed that fails rolls the write back.
	rec.err = boom
	if err := db.Users().Create(ctx, model.User{Name: "erin"}); !errors.Is(err, boom) {
		t.Fatalf("Create with a failing feed = %v", err)
	}
	if _, err := db.Users().Get(ctx, "erin"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("user after the feed failed: %v", err)
	}
}

func TestUnitNoFeedPublishesNothing(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	db.SetIdentityFeed(nil)
	must(t, db.Users().Create(ctx, model.User{Name: "frank"}))
	db.SetIdentityFeed(rec)
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("a write without a feed reached a later one: %q", got)
	}
	if db.IdentityFeed() != rec {
		t.Fatal("IdentityFeed does not return the bound feed")
	}
}

// secretFields are JSON name parts no payload field may have: a payload
// carries a user's PHC hash, never a credential that authenticates as it
// stands. Flags such as password_expired are not credentials.
var secretFields = []string{"secret", "private", "passphrase", "jwt", "access_token", "refresh_token", "reference_token"}

func TestUnitPayloadsCarryNoSecrets(t *testing.T) {
	ctx := context.Background()
	db, rec := newStore(t)
	const password = "Plaintext-Passw0rd"
	must(t, db.Groups().Create(ctx, model.Group{Name: "devs"}))
	must(t, db.Users().Create(ctx, model.User{
		Name: "alice", PasswordHash: hash(t, password), Status: model.UserEnabled, Groups: []string{"devs"},
	}))
	must(t, db.Permissions().Create(ctx, model.Permission{Name: "read", Resources: map[api.ResourceType]model.Resource{
		api.ResourceArtifact: {
			Actions: model.Grants{Users: map[string]api.Actions{"alice": api.ActionRead}},
			Targets: map[string]model.Target{api.TargetAny: {Include: []string{"**"}}},
		},
	}}))
	must(t, db.Projects().Create(ctx, model.Project{Key: "web", StorageQuotaBytes: 1 << 30}))
	must(t, db.Projects().CreateEnvironment(ctx, model.Environment{Name: "STAGE"}))
	must(t, db.Projects().PutRole(ctx, model.Role{Name: "auditor", Type: model.RoleCustomGlobal}))
	tokens, err := token.New(ctx, db, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	issued, err := tokens.Issue(ctx, token.Request{Username: "alice", Refreshable: true, IncludeReference: true})
	must(t, err)
	encrypted, err := tokens.EncryptedPassword(ctx, "alice")
	must(t, err)
	keys, err := db.Keys().SigningKeys(ctx)
	must(t, err)

	forbidden := []string{password, issued.AccessToken, issued.RefreshToken, issued.ReferenceToken, encrypted}
	for _, k := range keys {
		forbidden = append(forbidden, k.PrivateKey)
	}
	seen := map[api.IdentityEntity]bool{}
	for _, c := range rec.all() {
		seen[c.Entity] = true
		wire, err := json.Marshal(c)
		must(t, err)
		for _, secret := range forbidden {
			if secret != "" && strings.Contains(string(wire), secret) {
				t.Errorf("%s %s payload holds a secret: %s", c.Entity, c.Key, wire)
			}
		}
		if c.Entity == api.IdentityUsers && !strings.Contains(string(wire), `"password_hash":"$argon2id$`) {
			t.Errorf("user payload lacks the PHC hash: %s", wire)
		}
		if c.Entity == api.IdentityProjects && strings.Contains(string(wire), "quota") {
			t.Errorf("project payload holds storage: %s", wire)
		}
	}
	for _, e := range api.IdentityEntities() {
		if !seen[e] {
			t.Errorf("no %s change was published", e)
		}
	}
	checkFields(t, reflect.TypeFor[api.IdentityChange](), map[reflect.Type]bool{})
}

// checkFields fails for a field of typ, or of a type it holds, whose name
// or JSON name is a secret's, other than the user's password hash.
func checkFields(t *testing.T, typ reflect.Type, seen map[reflect.Type]bool) {
	t.Helper()
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || seen[typ] || typ.PkgPath() != reflect.TypeFor[api.IdentityChange]().PkgPath() {
		return
	}
	seen[typ] = true
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if (name == "password" || name == "token") && f.Type.Kind() != reflect.Pointer {
			t.Errorf("%s.%s may hold a credential", typ.Name(), f.Name)
		}
		for _, s := range secretFields {
			if strings.Contains(name, s) {
				t.Errorf("%s.%s may hold a secret", typ.Name(), f.Name)
			}
		}
		checkFields(t, f.Type, seen)
	}
}
