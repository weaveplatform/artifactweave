package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

var errFault = errors.New("the store is unavailable")

// everyCall arms a call to fail each time.
const everyCall = -1

// faults fails the calls a test arms: fail maps a call's name, such as
// "Promotions.Create" or "Items.Put", to the one call of it, counted from
// 1, that returns errFault, or to everyCall. calls counts every call, armed
// or not, so a test can arm each call a run makes in turn.
type faults struct {
	fail  map[string]int
	calls map[string]int
}

func newFaults() *faults { return &faults{fail: map[string]int{}, calls: map[string]int{}} }

func (f *faults) hit(call string) error {
	f.calls[call]++
	if at, armed := f.fail[call]; armed && (at == everyCall || f.calls[call] == at) {
		return fmt.Errorf("%s: %w", call, errFault)
	}
	return nil
}

// faultyStore is the memory store behind faults. A transaction of its own
// that fails puts the fake of the artifacts module back as it was, as the
// transaction of the real port's writes would.
type faultyStore struct {
	port.Store
	f     *faults
	items *fakeItems
	depth int
	// onLock, when set, runs before each read for update, in its
	// transaction: what another request does in between. onRead is the
	// same before each plain read of a version.
	onLock, onRead func(ctx context.Context)
	// between, when set, runs once before the next transaction begins:
	// what another request commits first, which a transaction that fails
	// does not take back.
	between func()
}

func (s *faultyStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	if s.depth > 0 {
		return s.Store.Tx(ctx, fn) //nolint:wrapcheck // the callback's own error
	}
	if between := s.between; between != nil {
		s.between = nil
		between()
	}
	undo := s.items.snapshot()
	s.depth++
	err := s.Store.Tx(ctx, fn)
	s.depth--
	if err != nil {
		undo()
	}
	return err //nolint:wrapcheck // as above
}

func (s *faultyStore) Versions() port.VersionStore {
	return faultyVersions{VersionStore: s.Store.Versions(), s: s}
}

func (s *faultyStore) VersionFiles() port.VersionFileStore {
	return faultyFiles{VersionFileStore: s.Store.VersionFiles(), s: s}
}

func (s *faultyStore) Promotions() port.PromotionStore {
	return faultyPromotions{PromotionStore: s.Store.Promotions(), s: s}
}

type faultyVersions struct {
	port.VersionStore
	s *faultyStore
}

func (v faultyVersions) Get(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if v.s.onRead != nil {
		v.s.onRead(ctx)
	}
	if err := v.s.f.hit("Versions.Get"); err != nil {
		return model.Version{}, err
	}
	return v.VersionStore.Get(ctx, k)
}

func (v faultyVersions) GetForUpdate(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if v.s.onLock != nil {
		v.s.onLock(ctx)
	}
	if err := v.s.f.hit("Versions.GetForUpdate"); err != nil {
		return model.Version{}, err
	}
	return v.VersionStore.GetForUpdate(ctx, k)
}

func (v faultyVersions) Update(ctx context.Context, x model.Version) error {
	if err := v.s.f.hit("Versions.Update"); err != nil {
		return err
	}
	return v.VersionStore.Update(ctx, x)
}

func (v faultyVersions) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	if err := v.s.f.hit("Versions.List"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.List(ctx, q)
}

type faultyFiles struct {
	port.VersionFileStore
	s *faultyStore
}

func (f faultyFiles) List(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	if err := f.s.f.hit("VersionFiles.List"); err != nil {
		return nil, 0, err
	}
	return f.VersionFileStore.List(ctx, k, w)
}

type faultyPromotions struct {
	port.PromotionStore
	s *faultyStore
}

func (p faultyPromotions) Create(ctx context.Context, x model.Promotion) error {
	if err := p.s.f.hit("Promotions.Create"); err != nil {
		return err
	}
	return p.PromotionStore.Create(ctx, x)
}

func (p faultyPromotions) Get(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	if err := p.s.f.hit("Promotions.Get"); err != nil {
		return model.Promotion{}, err
	}
	return p.PromotionStore.Get(ctx, k, created)
}

func (p faultyPromotions) Update(ctx context.Context, x model.Promotion) error {
	if err := p.s.f.hit("Promotions.Update"); err != nil {
		return err
	}
	return p.PromotionStore.Update(ctx, x)
}

func (p faultyPromotions) List(ctx context.Context, q port.PromotionQuery) ([]model.Promotion, int, error) {
	if err := p.s.f.hit("Promotions.List"); err != nil {
		return nil, 0, err
	}
	return p.PromotionStore.List(ctx, q)
}

func (p faultyPromotions) Latest(ctx context.Context, k model.VersionKey) (model.Promotion, error) {
	if err := p.s.f.hit("Promotions.Latest"); err != nil {
		return model.Promotion{}, err
	}
	return p.PromotionStore.Latest(ctx, k)
}

func (p faultyPromotions) AddFiles(ctx context.Context, k model.VersionKey, created time.Time, files []model.PromotedFile) error {
	if err := p.s.f.hit("Promotions.AddFiles"); err != nil {
		return err
	}
	return p.PromotionStore.AddFiles(ctx, k, created, files)
}

func (p faultyPromotions) Files(
	ctx context.Context, k model.VersionKey, created time.Time, w port.Window,
) ([]model.PromotedFile, int, error) {
	if err := p.s.f.hit("Promotions.Files"); err != nil {
		return nil, 0, err
	}
	return p.PromotionStore.Files(ctx, k, created, w)
}

func (p faultyPromotions) Protecting(ctx context.Context, repository, path string) ([]model.Promotion, error) {
	if err := p.s.f.hit("Promotions.Protecting"); err != nil {
		return nil, err
	}
	return p.PromotionStore.Protecting(ctx, repository, path)
}

func (p faultyPromotions) At(ctx context.Context, repository, path string) ([]model.PromotionFile, error) {
	if err := p.s.f.hit("Promotions.At"); err != nil {
		return nil, err
	}
	return p.PromotionStore.At(ctx, repository, path)
}

func (p faultyPromotions) Delete(ctx context.Context, k model.VersionKey, created time.Time) error {
	if err := p.s.f.hit("Promotions.Delete"); err != nil {
		return err
	}
	return p.PromotionStore.Delete(ctx, k, created)
}

func (p faultyPromotions) DropMoved(ctx context.Context, k model.VersionKey, by time.Time) error {
	if err := p.s.f.hit("Promotions.DropMoved"); err != nil {
		return err
	}
	return p.PromotionStore.DropMoved(ctx, k, by)
}

func (p faultyPromotions) ProtectingBelow(
	ctx context.Context, repository, folder, after string,
) (model.Promotion, model.PromotedFile, bool, error) {
	if err := p.s.f.hit("Promotions.ProtectingBelow"); err != nil {
		return model.Promotion{}, model.PromotedFile{}, false, err
	}
	return p.PromotionStore.ProtectingBelow(ctx, repository, folder, after)
}

func (p faultyPromotions) DropFiles(ctx context.Context, k model.VersionKey, created time.Time) error {
	if err := p.s.f.hit("Promotions.DropFiles"); err != nil {
		return err
	}
	return p.PromotionStore.DropFiles(ctx, k, created)
}

func (p faultyPromotions) MarkMoved(ctx context.Context, k model.VersionKey, created, by time.Time) error {
	if err := p.s.f.hit("Promotions.MarkMoved"); err != nil {
		return err
	}
	return p.PromotionStore.MarkMoved(ctx, k, created, by)
}

func (p faultyPromotions) MarkOverwritten(
	ctx context.Context, repository, path string, k model.VersionKey, created time.Time,
) error {
	if err := p.s.f.hit("Promotions.MarkOverwritten"); err != nil {
		return err
	}
	return p.PromotionStore.MarkOverwritten(ctx, repository, path, k, created)
}

// held is one file the fake of the artifacts module holds.
type held struct {
	sha   string
	props map[string][]string
}

// fakeItems is the five calls of artifactsapi.BundleItems a promotion and
// its removal make, over a map of "<repository>/<path>". A call of another method is
// a nil dereference, which is what a test of this package should get.
type fakeItems struct {
	artifactsapi.BundleItems
	f     *faults
	files map[string]held
	// puts, deleted and pruned are the paths put and removed and the
	// folders pruned, in order, of the transactions that were not undone.
	puts, deleted, pruned []string
	// gone are the SHA-256 of content the blob store no longer holds.
	gone map[string]bool
	// refuse, when set, is what every Put answers.
	refuse error
	// before, when set, runs before each Put ("Put") and Delete ("Delete")
	// with the transaction of the call, and its error is the call's.
	before func(ctx context.Context, op, repository, path string) error
}

func (f *fakeItems) snapshot() func() {
	files, puts, deleted, pruned := maps.Clone(f.files), slices.Clone(f.puts), slices.Clone(f.deleted), slices.Clone(f.pruned)
	return func() { f.files, f.puts, f.deleted, f.pruned = files, puts, deleted, pruned }
}

// PruneFolder records the folder. The fake keeps files alone, so there is
// no folder to remove.
func (f *fakeItems) PruneFolder(_ context.Context, repository, path string) error {
	if err := f.f.hit("Items.PruneFolder"); err != nil {
		return err
	}
	f.pruned = append(f.pruned, repository+"/"+path)
	return nil
}

func (f *fakeItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	if err := f.f.hit("Items.Put"); err != nil {
		return err
	}
	if f.before != nil {
		if err := f.before(ctx, "Put", p.Repository, p.Path); err != nil {
			return err
		}
	}
	switch {
	case f.refuse != nil:
		return f.refuse
	case f.gone[p.SHA256]:
		return fmt.Errorf("%w: %w", kernel.ErrInvalid, artifactsapi.ErrNoContent)
	}
	at := p.Repository + "/" + p.Path
	f.files[at] = held{sha: p.SHA256, props: maps.Clone(p.Properties)}
	f.puts = append(f.puts, at)
	return nil
}

func (f *fakeItems) SHA256(_ context.Context, repository, path string) (string, error) {
	if err := f.f.hit("Items.SHA256"); err != nil {
		return "", err
	}
	file, ok := f.files[repository+"/"+path]
	if !ok {
		return "", kernel.ErrNotFound
	}
	return file.sha, nil
}

func (f *fakeItems) SetProperties(_ context.Context, repository, path string, properties map[string][]string) error {
	if err := f.f.hit("Items.SetProperties"); err != nil {
		return err
	}
	file, ok := f.files[repository+"/"+path]
	if !ok {
		return kernel.ErrNotFound
	}
	file.props = maps.Clone(properties)
	f.files[repository+"/"+path] = file
	return nil
}

func (f *fakeItems) Delete(ctx context.Context, repository, path string) error {
	if err := f.f.hit("Items.Delete"); err != nil {
		return err
	}
	if f.before != nil {
		if err := f.before(ctx, "Delete", repository, path); err != nil {
			return err
		}
	}
	delete(f.files, repository+"/"+path)
	f.deleted = append(f.deleted, repository+"/"+path)
	return nil
}

// fakeStages answers the lifecycle of each project it lists, "" being the
// global one; another project is unknown. Only Lifecycle is called.
type fakeStages struct {
	accessapi.Stages
	f          *faults
	lifecycles map[string]accessapi.Lifecycle
}

func (s *fakeStages) Lifecycle(_ context.Context, project string) (accessapi.Lifecycle, error) {
	if err := s.f.hit("Stages.Lifecycle"); err != nil {
		return accessapi.Lifecycle{}, err
	}
	lc, ok := s.lifecycles[project]
	if !ok {
		return accessapi.Lifecycle{}, kernel.ErrNotFound
	}
	return lc, nil
}

type fakeRepositories struct {
	f       *faults
	configs []repo.Config
}

func (r *fakeRepositories) List(context.Context, artifactsapi.RepoFilter) ([]repo.Config, error) {
	if err := r.f.hit("Repositories.List"); err != nil {
		return nil, err
	}
	return slices.Clone(r.configs), nil
}

// fakeWork records the keys of the items a promotion queues.
type fakeWork struct {
	f           *faults
	kinds, keys []string
}

func (w *fakeWork) Enqueue(_ context.Context, kind, key string, _ []byte) error {
	if err := w.f.hit("Work.Enqueue"); err != nil {
		return err
	}
	w.kinds, w.keys = append(w.kinds, kind), append(w.keys, key)
	return nil
}

// fakeKeys holds key pairs by name. It creates none: a Signer over it has
// no Ensurer, so the default pair is there only when a test stores it.
type fakeKeys struct {
	pairs map[string]accessapi.Keypair
}

func (k fakeKeys) Keypair(_ context.Context, name string) (accessapi.Keypair, error) {
	pair, ok := k.pairs[name]
	if !ok {
		return accessapi.Keypair{}, kernel.ErrNotFound
	}
	return pair, nil
}

func (fakeKeys) Certificate(context.Context, string) (accessapi.Certificate, error) {
	return accessapi.Certificate{}, kernel.ErrNotFound
}

// fakeFinalizer makes a draft STARTED, as bundlev2.Service.Finalize leaves
// it, and answers bundlev2.ErrNotDraft for a version that is none.
type fakeFinalizer struct {
	store    port.Store
	err      error
	keyNames []string
}

func (f *fakeFinalizer) Finalize(ctx context.Context, k model.VersionKey, keyName string) (model.Version, error) {
	if f.err != nil {
		return model.Version{}, f.err
	}
	v, err := f.store.Versions().GetForUpdate(ctx, k)
	if err != nil {
		return model.Version{}, err //nolint:wrapcheck // the fake's own store
	}
	if !v.Draft() {
		return model.Version{}, bundlev2.ErrNotDraft
	}
	f.keyNames = append(f.keyNames, keyName)
	v.Status = model.VersionStarted
	if err := f.store.Versions().Update(ctx, v); err != nil {
		return model.Version{}, err //nolint:wrapcheck // as above
	}
	return v, nil
}

// fakeSnapshot ends the copy of a STARTED version: COMPLETED, or FAILED
// with message when it is set, which it reports as the copy does, with an
// error no retry clears. err, when set, is what every run answers, idle
// makes a run change nothing, and drop makes it delete the version, as a
// delete beside the copy does.
type fakeSnapshot struct {
	store   port.Store
	err     error
	message string
	failed  bool
	idle    bool
	drop    bool
	runs    int
}

func (s *fakeSnapshot) Run(ctx context.Context, k model.VersionKey) error {
	s.runs++
	if s.err != nil || s.idle {
		return s.err
	}
	if s.drop {
		return s.store.Versions().Delete(ctx, k) //nolint:wrapcheck // the fake's own store
	}
	v, err := s.store.Versions().Get(ctx, k)
	if err != nil || v.Status != model.VersionStarted {
		return err //nolint:wrapcheck // the fake's own store
	}
	v.Status = model.VersionCompleted
	if s.failed {
		v.Status = model.VersionFailed
		if s.message != "" {
			v.Messages = []string{s.message}
		}
	}
	if err := s.store.Versions().Update(ctx, v); err != nil {
		return err //nolint:wrapcheck // as above
	}
	if s.failed {
		return fmt.Errorf("%w: the copy failed", work.ErrPermanent)
	}
	return nil
}

const (
	storing = model.DefaultRepository
	// shaOther is content no version of the world lists.
	shaOther = "sha-other"
)

// world is a Service and its Promoter over a memory store and fakes that
// can be armed to fail, with the version app/1.0.0 COMPLETED over three
// generic files of libs-local.
//
// The global lifecycle is DEV, QA, STAGING and then PROD. dev-a and dev-b
// take generic files at DEV, qa-a at QA and prod-a at PROD; STAGING has no
// repository. Also assigned to DEV and never a target: dev-npm, of another
// package type, a remote, a repository of release bundles, one of
// build-info, and alpha-dev, which belongs to the project alpha, whose
// lifecycle is DEV and then PROD.
type world struct {
	t       *testing.T
	svc     Service
	db      *memtx.Store
	f       *faults
	store   *faultyStore
	items   *fakeItems
	stages  *fakeStages
	repos   *fakeRepositories
	work    *fakeWork
	keys    fakeKeys
	fin     *fakeFinalizer
	snap    *fakeSnapshot
	asked   *accessapitest.Decider
	current *accessapitest.Decider
	// decideErr, when set, fails the authority's read of the caller as it
	// is now.
	decideErr error
	clock     time.Time
	key       model.VersionKey
	// seeded are the files a test put at a target itself.
	seeded map[string]bool
}

var promotedAt = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

func newWorld(t *testing.T) *world {
	t.Helper()
	db, f := memtx.New(), newFaults()
	items := &fakeItems{f: f, files: map[string]held{}, gone: map[string]bool{}}
	raw := relinmem.New(db)
	admin := &accessapitest.Decider{Admin: true}
	w := &world{
		t: t, db: db, f: f, items: items,
		store: &faultyStore{Store: raw, f: f, items: items},
		stages: &fakeStages{f: f, lifecycles: map[string]accessapi.Lifecycle{
			"":      {ReleaseStage: "PROD", PromoteStages: []string{"DEV", "QA", "STAGING"}},
			"alpha": {ProjectKey: "alpha", ReleaseStage: "PROD", PromoteStages: []string{"DEV"}},
		}},
		work: &fakeWork{f: f}, keys: fakeKeys{pairs: map[string]accessapi.Keypair{}},
		fin: &fakeFinalizer{store: raw}, snap: &fakeSnapshot{store: raw},
		asked: admin, current: admin, clock: promotedAt,
		key:    model.VersionKey{Repository: storing, Name: "app", Version: "1.0.0"},
		seeded: map[string]bool{},
	}
	local := func(key string, pt repo.PackageType, stage string) repo.Config {
		return repo.Config{Key: key, Class: repo.Local, PackageType: pt, Environments: []string{stage}}
	}
	w.repos = &fakeRepositories{f: f, configs: []repo.Config{
		local("dev-a", repo.Generic, "DEV"),
		{Key: "dev-b", Class: repo.Federated, PackageType: repo.Generic, Environments: []string{"QA-old", "DEV"}},
		local("dev-npm", repo.NPM, "DEV"),
		{Key: "dev-remote", Class: repo.Remote, PackageType: repo.Generic, Environments: []string{"DEV"}},
		local("dev-bundles", repo.ReleaseBundles, "DEV"),
		local("dev-builds", repo.BuildInfo, "DEV"),
		{Key: "alpha-dev", Class: repo.Local, PackageType: repo.Generic, Environments: []string{"DEV"}, ProjectKey: "alpha"},
		local("qa-a", repo.Generic, "QA"),
		local("prod-a", repo.Generic, "PROD"),
	}}
	promoter := Promoter{
		Store: w.store, Items: items, Stages: w.stages, Repositories: w.repos, Snapshot: w.snap, Batch: 2,
	}
	w.svc = Service{
		Store: w.store, Items: items, Stages: w.stages, Repositories: w.repos,
		Authority: authority.Authority{
			Authenticator: &accessapitest.Authenticator{},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return w.current, w.decideErr
			}},
		},
		Signer:    bundlev2.Signer{Keys: w.keys, InTx: db.InTx},
		Finalizer: w.fin, Work: w.work, Promoter: promoter,
		InstanceID: "jfrt@unit",
		Now:        func() time.Time { return w.clock },
	}
	w.version(w.key, model.VersionCompleted, "", 0, 1, 2)
	return w
}

// file is the i-th file every version of the world can list: app/f<i>.txt
// of libs-local with the content sha<i> and two properties.
func file(i int) model.VersionFile {
	return model.VersionFile{
		PackageType: "generic", Path: fmt.Sprintf("app/f%d.txt", i), SourceRepository: "libs-local",
		SHA256: fmt.Sprintf("sha%d", i), Size: 1, Role: "STANDALONE", SourceIDs: []int{1}, Position: i,
		Properties: []model.Property{
			{Key: "build.name", Values: []string{"app"}},
			{Key: "k", Values: []string{fmt.Sprint(i)}},
		},
	}
}

// version records k with status over the files numbered, in project.
func (w *world) version(k model.VersionKey, status model.VersionStatus, project string, numbers ...int) {
	w.t.Helper()
	ctx := w.t.Context()
	must(w.t, w.store.Store.Versions().Create(ctx, model.Version{
		Key: k, ProjectKey: project, Origin: model.BundleSource, Status: status, KeyName: model.DefaultKeyName,
		Created: promotedAt.Add(-time.Hour), Updated: promotedAt.Add(-time.Hour), ArtifactCount: len(numbers),
		ReleaseStatus: model.PreRelease,
	}))
	files := make([]model.VersionFile, 0, len(numbers))
	for _, i := range numbers {
		files = append(files, file(i))
	}
	must(w.t, w.store.Store.VersionFiles().Add(ctx, k, files))
}

// other is the version of the bundle name with the world's three files.
func (w *world) other(name string) model.VersionKey {
	w.t.Helper()
	k := model.VersionKey{Repository: storing, Name: name, Version: "1.0.0"}
	w.version(k, model.VersionCompleted, "", 0, 1, 2)
	return k
}

// seed puts content at a target path as something other than a promotion.
func (w *world) seed(at, sha string, props map[string][]string) {
	w.items.files[at] = held{sha: sha, props: props}
	w.seeded[at] = true
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// ctx is a request of alice, admitted with the decider w.asked.
func (w *world) ctx() context.Context {
	return accessapi.WithCaller(w.t.Context(), kernel.Principal{Name: "alice"}, w.asked)
}

// to is a request that waits for a copy of the world's version to stage.
func (w *world) to(stage string) PromoteRequest {
	return PromoteRequest{Key: w.key, Stage: stage, Operation: model.PromotionCopy, Sync: true}
}

// promoted promotes r at the next second of the world's clock and fails
// the test unless it ends COMPLETED.
func (w *world) promoted(step string, r PromoteRequest) model.Promotion {
	w.t.Helper()
	w.clock = w.clock.Add(time.Second)
	p, err := w.svc.Promote(w.ctx(), r)
	if err != nil || p.Status != model.PromotionCompleted {
		w.t.Fatalf("%s: %+v, %v", step, p, err)
	}
	return p
}

// handle runs the work item of key as the queue does before its last
// attempt.
func (w *world) handle(key string) error {
	return w.svc.Promoter.Handle(w.t.Context(), work.WorkItem{Kind: PromoteKind, Key: key})
}

func (w *world) recorded(k model.VersionKey, created time.Time) model.Promotion {
	w.t.Helper()
	p, err := w.store.Store.Promotions().Get(w.t.Context(), k, created)
	must(w.t, err)
	return p
}

// promotions is every promotion of k, newest first.
func (w *world) promotions(k model.VersionKey) []model.Promotion {
	w.t.Helper()
	list, _, err := w.store.Store.Promotions().List(w.t.Context(), port.PromotionQuery{
		Repository: k.Repository, Name: k.Name, Version: k.Version, Window: port.Window{Limit: 1000},
	})
	must(w.t, err)
	return list
}

// rows is every file the promotion lists, marked ones included.
func (w *world) rows(k model.VersionKey, created time.Time) []model.PromotedFile {
	w.t.Helper()
	rows, _, err := w.store.Store.Promotions().Files(w.t.Context(), k, created, port.Window{Limit: 1000})
	must(w.t, err)
	return rows
}

func (w *world) stored(k model.VersionKey) model.Version {
	w.t.Helper()
	v, err := w.store.Store.Versions().Get(w.t.Context(), k)
	must(w.t, err)
	return v
}

// tree is what the targets hold: "<repository>/<path> <sha256>", in order.
func (w *world) tree() []string {
	out := make([]string, 0, len(w.items.files))
	for at, f := range w.items.files {
		out = append(out, at+" "+f.sha)
	}
	slices.Sort(out)
	return out
}

// at is "<repository>/app/f<i>.txt sha<i>" for each number: what tree
// lists for the world's files placed in repository.
func at(repository string, numbers ...int) []string {
	out := make([]string, 0, len(numbers))
	for _, i := range numbers {
		out = append(out, fmt.Sprintf("%s/app/f%d.txt sha%d", repository, i, i))
	}
	return out
}

// holding is a decider that holds, on every release bundle, the actions
// given, and everything on every artifact.
func holding(bundle accessapi.Actions) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, _ accessapi.Repo, _ string, want accessapi.Actions) bool {
			return rt != accessapi.ResourceReleaseBundle || want&^bundle == 0
		},
	}
}

// without is a decider that holds everything but action on the artifacts
// of repository.
func without(repository string, action accessapi.Actions) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, r accessapi.Repo, _ string, want accessapi.Actions) bool {
			return rt != accessapi.ResourceArtifact || r.Key != repository || want&action == 0
		},
	}
}

// nowhere is a caller who lacks action on every repository.
func nowhere(action accessapi.Actions) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, _ accessapi.Repo, _ string, want accessapi.Actions) bool {
			return rt != accessapi.ResourceArtifact || want&action == 0
		},
	}
}

// wantAnswer fails unless err is the answer status with text.
func wantAnswer(t *testing.T, step string, err error, status int, text string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || typed.Message != text {
		t.Fatalf("%s: %v, want %d %q", step, err, status, text)
	}
}

// wantFault fails unless err is a fault that no client is told about.
func wantFault(t *testing.T, step string, err error) {
	t.Helper()
	var typed *apierror.Error
	if err == nil || errors.As(err, &typed) {
		t.Fatalf("%s: %v, want a fault", step, err)
	}
}

// settled fails unless the world is as a promotion must leave it once its
// work has ended: no promotion is STARTED, every file a live promotion
// still holds is at its path with the content the promotion lists, and a
// target holds nothing but such files and the ones the test put there.
func (w *world) settled(step string, keys ...model.VersionKey) {
	w.t.Helper()
	listed := map[string]bool{}
	for _, k := range keys {
		for _, p := range w.promotions(k) {
			if p.Status == model.PromotionStarted {
				w.t.Fatalf("%s: the promotion of %s to %s is still STARTED", step, k, p.Stage)
			}
			for _, row := range w.rows(k, p.Created) {
				if !p.Status.Live() || !row.Holds() {
					continue
				}
				at := row.Repository + "/" + row.Path
				if got := w.items.files[at].sha; got != row.SHA256 {
					w.t.Fatalf("%s: %s holds %q, and the promotion of %s to %s lists %q", step, at, got, k, p.Stage, row.SHA256)
				}
				listed[at] = true
			}
		}
	}
	for at := range w.items.files {
		if !listed[at] && !w.seeded[at] && !strings.HasPrefix(at, "libs-local/") {
			w.t.Fatalf("%s: %s is left at a target and no promotion lists it", step, at)
		}
	}
}

func windowOf(limit int) port.Window { return port.Window{Limit: limit} }

func windowAt(offset, limit int) port.Window { return port.Window{Offset: offset, Limit: limit} }

// workItem is the item of key, on its last attempt when final.
func workItem(key string, final bool) work.WorkItem {
	return work.WorkItem{Kind: PromoteKind, Key: key, FinalAttempt: final}
}
