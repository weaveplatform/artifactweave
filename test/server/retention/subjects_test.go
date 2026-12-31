package retention_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// onEveryStore runs a subject cleanup suite on the reference store, SQLite
// and PostgreSQL, each case on a store of its own.
func onEveryStore(t *testing.T, suite func(*testing.T, func(*testing.T) harness.Store)) {
	t.Helper()
	t.Run("reference", func(t *testing.T) { suite(t, func(*testing.T) harness.Store { return inmem.New() }) })
	keys := storekit.Get[*crypt.Keyring](t)(crypt.New(bytes.Repeat([]byte{7}, 32)))
	sqltest.RunModule(
		t,
		appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			suite(t, func(t *testing.T) harness.Store { return newStore(t) })
		},
		sqltest.WithPostgres(),
		sqltest.WithKeyring(keys),
	)
}

var errSubjectStore = errors.New("injected subject store fault")

// subjectDouble records what the executor asks of a release bundle or build
// owner. Its removal takes effect only when the executor's transaction
// commits: it is registered after the executor's own publication fence, so a
// refused fence or a rolled-back step leaves the subject in place.
type subjectDouble struct {
	mu       sync.Mutex
	live     map[string]model.CleanupSubject
	removed  map[string]int
	kept     map[string][]string
	attempts []string
	pageSize int
	// refuse answers a removal before it takes effect; nil removes.
	refuse func(model.CleanupSubject) error
	// unbound counts removals whose context was not the run's caller.
	unbound int
}

func newSubjectDouble() *subjectDouble {
	return &subjectDouble{live: map[string]model.CleanupSubject{}, removed: map[string]int{}, kept: map[string][]string{}}
}

func subjectKey(s model.CleanupSubject) string {
	return string(s.ItemType) + ":" + s.Name + "/" + s.Version
}

func (d *subjectDouble) add(subjects ...model.CleanupSubject) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range subjects {
		d.live[subjectKey(s)] = s
	}
}

func (d *subjectDouble) change(s model.CleanupSubject, fn func(*model.CleanupSubject)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current := d.live[subjectKey(s)]
	fn(&current)
	d.live[subjectKey(s)] = current
}

func (d *subjectDouble) drop(s model.CleanupSubject) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.live, subjectKey(s))
}

func (d *subjectDouble) present(s model.CleanupSubject) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.live[subjectKey(s)]
	return ok
}

func (d *subjectDouble) removals(s model.CleanupSubject) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.removed[subjectKey(s)]
}

func (d *subjectDouble) attempted() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.attempts)
}

func (d *subjectDouble) Page(_ context.Context, p model.CleanupPolicy, after string, limit int) ([]model.CleanupSubject, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	all := []model.CleanupSubject{}
	for _, s := range d.live {
		if s.ItemType == p.ItemType && (p.ProjectKey == "" || s.ProjectKey == p.ProjectKey) {
			all = append(all, s)
		}
	}
	slices.SortFunc(all, func(a, b model.CleanupSubject) int {
		return cmp.Or(cmp.Compare(a.ProjectKey, b.ProjectKey), cmp.Compare(a.Name, b.Name), a.Created.Compare(b.Created), cmp.Compare(a.Version, b.Version))
	})
	offset := 0
	if after != "" {
		var err error
		if offset, err = strconv.Atoi(after); err != nil {
			return nil, "", fmt.Errorf("subject cursor: %w", kernel.ErrInvalid)
		}
	}
	if d.pageSize > 0 {
		limit = min(limit, d.pageSize)
	}
	end := min(offset+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[min(offset, end):end], next, nil
}

func (d *subjectDouble) Remove(
	ctx context.Context, cred kernel.CredentialReference, _ model.CleanupPolicy, s model.CleanupSubject,
	record func(context.Context, model.CleanupSubject) error,
) error {
	key := subjectKey(s)
	d.mu.Lock()
	d.attempts = append(d.attempts, key)
	if principal, ok := kernel.FromContext(ctx); !ok || principal.Name != cred.Name {
		d.unbound++
	}
	refuse := d.refuse
	current, ok := d.live[key]
	kept := slices.Clone(d.kept[key])
	d.mu.Unlock()
	if refuse != nil {
		if err := refuse(s); err != nil {
			return err
		}
	}
	if !ok {
		return fmt.Errorf("subject %s: %w", key, kernel.ErrNotFound)
	}
	if current.Revision != s.Revision {
		return fmt.Errorf("subject %s changed: %w", key, kernel.ErrConflict)
	}
	s.Kept = kept
	if err := record(ctx, s); err != nil {
		return err
	}
	return tx.BeforeCommit(ctx, func(context.Context) error { //nolint:wrapcheck // the transaction names its refusal
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.live, key)
		d.removed[key]++
		return nil
	})
}

// subjectFixture adds release bundle and build policy services and a
// recording Subjects double to the package executor fixture, whose package
// policy and files stay untouched by every subject run.
type subjectFixture struct {
	*cleanupExecutorFixture
	subjects        *subjectDouble
	bundles, builds cleanup.Service
}

func newSubjectFixture(t *testing.T, db harness.Store) *subjectFixture {
	t.Helper()
	f := &subjectFixture{cleanupExecutorFixture: newCleanupExecutorFixture(t, db), subjects: newSubjectDouble()}
	f.projectRoles(t)
	f.bundles, f.builds = f.service(model.CleanupReleaseBundle), f.service(model.CleanupBuild)
	f.executor.Subjects = map[model.CleanupItemType]cleanup.Subjects{model.CleanupReleaseBundle: f.subjects, model.CleanupBuild: f.subjects}
	return f
}

// projectRoles rebuilds the fixture's module over an access module that reads
// project repositories, as the application does. The package fixture's has
// none, and project roles then grant nothing: a project administrator would be
// refused before any revocation, for the wrong reason.
func (f *subjectFixture) projectRoles(t *testing.T) {
	t.Helper()
	store, ok := f.db.(retention.Store)
	if !ok {
		t.Fatal("subject fixture has no retention store")
	}
	repositories := repos.NewProjectRepositoryLookup(f.db)
	access := accesstest.Over(t, f.db, accesstest.WithProjectRepositories(repos.NewProjectRepositoryReader(f.db))).API()
	f.module = storekit.Get[*retention.Module](t)(retention.New(retention.Deps{
		Store: store, Access: access, Repositories: repositories,
		PackageIndex: f.artifacts.PackageIndex, ItemRemoval: f.artifacts.ItemRemoval,
	}))
	f.policies = f.module.Policies()
	f.policies.Now = func() time.Time { return f.now }
	f.executor = storekit.Get[cleanup.Executor](t)(f.module.Executor())
	f.executor.Policies = f.policies
}

// service stands in for the criteria check CLN-01b and CLN-02 supply: a
// policy must name at least one bundle or build of its own type.
func (f *subjectFixture) service(itemType model.CleanupItemType) cleanup.Service {
	s := f.module.PoliciesOf(itemType)
	s.Now = func() time.Time { return f.now }
	s.Criteria = func(_ context.Context, p *model.CleanupPolicy) error {
		targets := p.Criteria.Bundles
		if itemType == model.CleanupBuild {
			targets = p.Criteria.Builds
		}
		if len(targets) == 0 {
			return fmt.Errorf("the policy names no %s: %w", itemType, kernel.ErrInvalid)
		}
		return nil
	}
	return s
}

func (f *subjectFixture) of(itemType model.CleanupItemType) cleanup.Service {
	if itemType == model.CleanupBuild {
		return f.builds
	}
	return f.bundles
}

// subject is a stored release bundle version or build run old enough for
// every policy below to select.
func (f *subjectFixture) subject(itemType model.CleanupItemType, name, version string, bytes int64) model.CleanupSubject {
	repository := "release-bundles-v2"
	if itemType == model.CleanupBuild {
		repository = "artifactory-build-info"
	}
	return model.CleanupSubject{
		ItemType: itemType, Repository: repository, Name: name, Version: version, Created: f.now.AddDate(-1, 0, 0),
		Revision: name + "-" + version + "-r1", Files: 1, Bytes: bytes,
	}
}

// policy names every subject called app-* of its type, older than 30 days.
func subjectPolicy(key string, itemType model.CleanupItemType, project string) model.CleanupPolicy {
	p := model.CleanupPolicy{Key: key, ProjectKey: project, Description: "old " + string(itemType), DurationMinutes: 1}
	p.Criteria.CreatedBeforeInDays = 30
	targets := []model.CleanupTarget{{Name: "app-*", ProjectKey: project}}
	if itemType == model.CleanupBuild {
		p.Criteria.Builds = targets
	} else {
		p.Criteria.Bundles = targets
	}
	return p
}

// enabled creates and enables a policy as the fixture's administrator.
func (f *subjectFixture) enabled(t *testing.T, key string, itemType model.CleanupItemType) model.CleanupPolicy {
	t.Helper()
	s := f.of(itemType)
	storekit.Get[model.CleanupPolicy](t)(s.Create(f.caller, key, subjectPolicy(key, itemType, "")))
	storekit.Must(t, s.Enable(f.caller, key, true))
	return storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, key))
}

// lease takes the admitted run's queued work, as one worker would.
func (f *subjectFixture) lease(t *testing.T, r model.CleanupRun, holder string) (work.WorkItem, func(context.Context) error) {
	t.Helper()
	w, taken, err := f.db.WorkQueue().LeaseKey(f.ctx, cleanup.WorkKind, strconv.FormatInt(r.ID, 10), work.WorkLease{Holder: holder, Now: f.now, Until: f.now.Add(time.Hour)})
	storekit.Must(t, err)
	if !taken {
		t.Fatal("subject run was not durably queued")
	}
	return w, func(ctx context.Context) error {
		_, err := f.db.WorkQueue().GuardLease(ctx, w.Kind, w.Key, w.Generation)
		return err //nolint:wrapcheck // the queue names its lost lease
	}
}

// admit starts a manual run and leases it.
func (f *subjectFixture) admit(t *testing.T, key string, itemType model.CleanupItemType, dry bool) (model.CleanupRun, work.WorkItem, func(context.Context) error) {
	t.Helper()
	r := storekit.Get[model.CleanupRun](t)(f.of(itemType).ManualRun(f.caller, key, dry))
	w, fence := f.lease(t, r, "subject-worker")
	return r, w, fence
}

// removing steps a run until it has listed its subjects and removed n of them.
func (f *subjectFixture) removing(t *testing.T, r model.CleanupRun, fence func(context.Context) error, n int64) {
	t.Helper()
	for range 100 {
		p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, r.ID))
		current := f.run(t, r)
		if p.Phase == model.CleanupRemoving && current.CleanedItems == n {
			return
		}
		_, err := f.executor.Step(f.ctx, r.ID, fence)
		storekit.Must(t, err)
	}
	t.Fatal("subject run never reached its removal step")
}

func (f *subjectFixture) run(t *testing.T, r model.CleanupRun) model.CleanupRun {
	t.Helper()
	return storekit.Get[model.CleanupRun](t)(f.db.Cleanup().Run(f.ctx, r.ID))
}

func (f *subjectFixture) entries(t *testing.T, r model.CleanupRun) []model.CleanupEntry {
	t.Helper()
	rows, next, err := f.db.Cleanup().Entries(f.ctx, retport.CleanupEntryQuery{RunID: r.ID}, kernel.Page{Limit: 100})
	storekit.Must(t, err)
	if next != "" {
		t.Fatal("subject run has more entries than one page")
	}
	return rows
}

// outcomes lists each entry's subject name, state and reason in position order.
func (f *subjectFixture) outcomes(t *testing.T, r model.CleanupRun) []string {
	t.Helper()
	out := []string{}
	for _, e := range f.entries(t, r) {
		if e.Kind != model.CleanupSubjectEntry || e.Subject == nil {
			t.Fatalf("subject run wrote a %s entry", e.Kind)
		}
		out = append(out, e.Subject.Name+" "+string(e.State)+" "+e.Reason)
	}
	return out
}

// packageUntouched proves a subject run left the package fixture alone.
func (f *subjectFixture) packageUntouched(t *testing.T) {
	t.Helper()
	f.preserved(t)
	if f.subjects.unbound != 0 {
		t.Fatal("a subject was removed outside its run's caller")
	}
}

// projectAdmin makes cleanup-owner the administrator of project alpha and
// returns that caller and the step that takes the role away again.
func (f *subjectFixture) projectAdmin(t *testing.T) (context.Context, func()) {
	t.Helper()
	w := policyWorld{t: t, store: f.db, h: f.handler}
	storekit.Must(t, f.db.Users().Create(f.ctx, accesstest.User{Name: "cleanup-owner", PasswordHash: support.CheapHash}))
	w.request(http.MethodPost, "/access/api/v1/projects", "admin", `{"project_key":"alpha","display_name":"alpha"}`, http.StatusCreated)
	w.request(http.MethodPut, "/access/api/v1/projects/alpha/users/cleanup-owner", "admin", `{"roles":["Project Admin"]}`, http.StatusOK)
	access := accesstest.Over(t, f.db).API()
	principal := storekit.Get[kernel.Principal](t)(access.Authenticator.Basic(f.ctx, "cleanup-owner", "pw"))
	revoke := func() {
		t.Helper()
		w.request(http.MethodDelete, "/access/api/v1/projects/alpha/users/cleanup-owner", "admin", "", http.StatusNoContent)
	}
	return kernel.WithPrincipal(f.ctx, principal), revoke
}
