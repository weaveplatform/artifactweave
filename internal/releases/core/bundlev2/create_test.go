package bundlev2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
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
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

var errFault = errors.New("the store is unavailable")

// everyCall arms a method of a faultyStore to fail each time.
const everyCall = -1

// faultyStore fails the calls a test arms: fail maps a method's name to
// the one call of it, counted from 1, that returns errFault, or to everyCall.
type faultyStore struct {
	port.Store
	fail  map[string]int
	calls map[string]int
	// onLock, when set, runs before each read for update.
	onLock func()
	// onCreate, when set, runs before each create of a version, in its
	// transaction: what another request does in between. onLockIn is the
	// same before each read for update.
	onCreate func(ctx context.Context)
	onLockIn func(ctx context.Context)
}

func (s *faultyStore) hit(method string) error {
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[method]++
	if at, armed := s.fail[method]; armed && (at == everyCall || s.calls[method] == at) {
		return fmt.Errorf("%s: %w", method, errFault)
	}
	return nil
}

func (s *faultyStore) Versions() port.VersionStore {
	return faultyVersions{VersionStore: s.Store.Versions(), s: s}
}

func (s *faultyStore) VersionFiles() port.VersionFileStore {
	return faultyFiles{VersionFileStore: s.Store.VersionFiles(), s: s}
}

func (s *faultyStore) DeletedVersions() port.DeletedVersionStore {
	return faultyDeleted{DeletedVersionStore: s.Store.DeletedVersions(), s: s}
}

// faultyDeleted fails the armed calls of the deleted versions' store, each
// under its method's name after "Deleted".
type faultyDeleted struct {
	port.DeletedVersionStore
	s *faultyStore
}

func (d faultyDeleted) Put(ctx context.Context, x model.DeletedVersion) error {
	if err := d.s.hit("DeletedPut"); err != nil {
		return err
	}
	return d.DeletedVersionStore.Put(ctx, x) //nolint:wrapcheck // the store's own error
}

func (d faultyDeleted) Get(ctx context.Context, k model.VersionKey) (model.DeletedVersion, error) {
	if err := d.s.hit("DeletedGet"); err != nil {
		return model.DeletedVersion{}, err
	}
	return d.DeletedVersionStore.Get(ctx, k) //nolint:wrapcheck // the store's own error
}

func (d faultyDeleted) List(
	ctx context.Context, repository, orderBy string, asc bool, w port.Window,
) ([]model.DeletedVersion, int, error) {
	if err := d.s.hit("DeletedList"); err != nil {
		return nil, 0, err
	}
	return d.DeletedVersionStore.List(ctx, repository, orderBy, asc, w) //nolint:wrapcheck // the store's own error
}

func (d faultyDeleted) Remove(ctx context.Context, k model.VersionKey) error {
	if err := d.s.hit("DeletedRemove"); err != nil {
		return err
	}
	return d.DeletedVersionStore.Remove(ctx, k) //nolint:wrapcheck // the store's own error
}

func (d faultyDeleted) Before(ctx context.Context, t time.Time, limit int) ([]model.DeletedVersion, error) {
	if err := d.s.hit("DeletedBefore"); err != nil {
		return nil, err
	}
	return d.DeletedVersionStore.Before(ctx, t, limit) //nolint:wrapcheck // the store's own error
}

func (d faultyDeleted) ForgetRepository(ctx context.Context, repository string) error {
	if err := d.s.hit("DeletedForget"); err != nil {
		return err
	}
	return d.DeletedVersionStore.ForgetRepository(ctx, repository) //nolint:wrapcheck // the store's own error
}

type faultyVersions struct {
	port.VersionStore
	s *faultyStore
}

func (v faultyVersions) Create(ctx context.Context, x model.Version) error {
	if err := v.s.hit("Create"); err != nil {
		return err
	}
	if v.s.onCreate != nil {
		v.s.onCreate(ctx)
	}
	return v.VersionStore.Create(ctx, x) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) Delete(ctx context.Context, k model.VersionKey) error {
	if err := v.s.hit("Delete"); err != nil {
		return err
	}
	return v.VersionStore.Delete(ctx, k) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) SetProject(ctx context.Context, repository, project string) error {
	if err := v.s.hit("SetProject"); err != nil {
		return err
	}
	return v.VersionStore.SetProject(ctx, repository, project) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) ForgetRepository(ctx context.Context, repository string) error {
	if err := v.s.hit("Forget"); err != nil {
		return err
	}
	return v.VersionStore.ForgetRepository(ctx, repository) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) Get(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if err := v.s.hit("Get"); err != nil {
		return model.Version{}, err
	}
	return v.VersionStore.Get(ctx, k) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) GetForUpdate(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if err := v.s.hit("GetForUpdate"); err != nil {
		return model.Version{}, err
	}
	if v.s.onLock != nil {
		v.s.onLock()
	}
	if v.s.onLockIn != nil {
		v.s.onLockIn(ctx)
	}
	return v.VersionStore.GetForUpdate(ctx, k) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) Update(ctx context.Context, x model.Version) error {
	if err := v.s.hit("Update"); err != nil {
		return err
	}
	return v.VersionStore.Update(ctx, x) //nolint:wrapcheck // the store's own error
}

type faultyFiles struct {
	port.VersionFileStore
	s *faultyStore
}

func (f faultyFiles) Add(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	if err := f.s.hit("Add"); err != nil {
		return err
	}
	return f.VersionFileStore.Add(ctx, k, files) //nolint:wrapcheck // the store's own error
}

func (f faultyFiles) Replace(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	if err := f.s.hit("Replace"); err != nil {
		return err
	}
	return f.VersionFileStore.Replace(ctx, k, files) //nolint:wrapcheck // the store's own error
}

func (f faultyFiles) List(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	if err := f.s.hit("List"); err != nil {
		return nil, 0, err
	}
	return f.VersionFileStore.List(ctx, k, w) //nolint:wrapcheck // the store's own error
}

// fakeItems records what is put into the storing repository and the
// folders removed from it. It refuses content in gone as collected, every
// put from the failAt-th on, and every folder removal when folderErr is set.
//
// Content put as bytes is kept under its SHA-256, so that a later put by
// that SHA-256 reads back the same bytes, as the blob store gives them.
// Other content, which only a source ever held, reads back as its SHA-256.
// It joins no transaction: a test that fails one midway puts the fake back
// itself (snapshot), as the port's own writes would have been.
type fakeItems struct {
	// content is the bytes of what was put as bytes, by SHA-256.
	content map[string][]byte
	// held counts the holds on each SHA-256, and sizes is the size the last
	// hold of each gave. The holdAt-th hold fails, and every release when
	// releaseErr is set; propsErr fails every read of properties.
	held                 map[string]int
	sizes                map[string]int64
	holdAt, holds        int
	releaseErr, propsErr error
	put                  map[string]artifactsapi.BundlePut
	order                []string
	removed              []string
	gone                 map[string]bool
	failAt               int
	calls                int
	folderErr            error
	// deleted lists the files removed; deleteErr fails every removal.
	deleted   []string
	deleteErr error
	// openErr fails every Open and the openAt-th one fails; reader, when
	// set, is what Open answers.
	openErr       error
	openAt, opens int
	reader        io.ReadCloser
	// onPut runs after each recorded put, in its transaction.
	onPut func(ctx context.Context, calls int)
}

func (f *fakeItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	f.calls++
	if f.failAt > 0 && f.calls >= f.failAt {
		return errFault
	}
	if p.Content == nil && f.gone[p.SHA256] {
		return fmt.Errorf("%w: %w", kernel.ErrInvalid, artifactsapi.ErrNoContent)
	}
	if f.put == nil {
		f.put = map[string]artifactsapi.BundlePut{}
	}
	if p.Content != nil {
		if f.content == nil {
			f.content = map[string][]byte{}
		}
		sum := sha256.Sum256(p.Content)
		f.content[hex.EncodeToString(sum[:])] = p.Content
	}
	key := p.Repository + "/" + p.Path
	f.put[key] = p
	f.order = append(f.order, key)
	if f.onPut != nil {
		f.onPut(ctx, f.calls)
	}
	return nil
}

// Open reads back what was put: its bytes, the bytes that were once put
// under its SHA-256, or for content only a source held the SHA-256 itself.
func (f *fakeItems) Open(_ context.Context, repository, path string) (io.ReadCloser, error) {
	p, ok := f.put[repository+"/"+path]
	f.opens++
	switch {
	case f.openErr != nil:
		return nil, f.openErr
	case f.openAt > 0 && f.opens == f.openAt:
		return nil, errFault
	case !ok:
		return nil, kernel.ErrNotFound
	case f.reader != nil:
		return f.reader, nil
	case p.Content != nil:
		return io.NopCloser(bytes.NewReader(p.Content)), nil
	}
	if kept, ok := f.content[p.SHA256]; ok {
		return io.NopCloser(bytes.NewReader(kept)), nil
	}
	return io.NopCloser(strings.NewReader(p.SHA256)), nil
}

// Properties is the property set a file was put with; none is an empty map.
func (f *fakeItems) Properties(_ context.Context, repository, path string) (map[string][]string, error) {
	p, ok := f.put[repository+"/"+path]
	switch {
	case f.propsErr != nil:
		return nil, f.propsErr
	case !ok:
		return nil, kernel.ErrNotFound
	}
	out := make(map[string][]string, len(p.Properties))
	for k, values := range p.Properties {
		out[k] = slices.Clone(values)
	}
	return out, nil
}

// SHA256 is the SHA-256 a file was put by; the fake does not hash what was
// put as bytes without one.
func (f *fakeItems) SHA256(_ context.Context, repository, path string) (string, error) {
	p, ok := f.put[repository+"/"+path]
	if !ok {
		return "", kernel.ErrNotFound
	}
	return p.SHA256, nil
}

// SetProperties replaces the property set a file was put with.
func (f *fakeItems) SetProperties(_ context.Context, repository, path string, properties map[string][]string) error {
	p, ok := f.put[repository+"/"+path]
	if !ok {
		return kernel.ErrNotFound
	}
	p.Properties = maps.Clone(properties)
	f.put[repository+"/"+path] = p
	return nil
}

// snapshot returns what puts the fake back as it is now: what the
// transaction of a failed write does to the real port's writes.
func (f *fakeItems) snapshot() func() {
	put, held, removed := maps.Clone(f.put), maps.Clone(f.held), slices.Clone(f.removed)
	return func() { f.put, f.held, f.removed = put, held, removed }
}

// Delete removes a file that was put; nothing at the path is no error, as
// the port says.
func (f *fakeItems) Delete(_ context.Context, repository, path string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.put, repository+"/"+path)
	f.deleted = append(f.deleted, repository+"/"+path)
	return nil
}

func (f *fakeItems) DeleteFolder(_ context.Context, repository, path string) error {
	if f.folderErr != nil {
		return f.folderErr
	}
	folder := repository + "/" + path
	f.removed = append(f.removed, folder)
	maps.DeleteFunc(f.put, func(key string, _ artifactsapi.BundlePut) bool {
		return strings.HasPrefix(key, folder+"/")
	})
	return nil
}

func (f *fakeItems) PruneFolder(context.Context, string, string) error { return nil }

// Hold takes one reference on content, which it refuses without a SHA-256
// and when the content is gone, as the port does.
func (f *fakeItems) Hold(_ context.Context, c artifactsapi.BundleContent) error {
	f.holds++
	switch {
	case f.holdAt > 0 && f.holds == f.holdAt:
		return errFault
	case c.SHA256 == "" || f.gone[c.SHA256]:
		return fmt.Errorf("hold %q: %w", c.SHA256, kernel.ErrInvalid)
	}
	if f.held == nil {
		f.held, f.sizes = map[string]int{}, map[string]int64{}
	}
	f.held[c.SHA256]++
	f.sizes[c.SHA256] = c.Size
	return nil
}

func (f *fakeItems) Release(_ context.Context, sha256 string) error {
	if f.releaseErr != nil {
		return f.releaseErr
	}
	if f.held[sha256]--; f.held[sha256] == 0 {
		delete(f.held, sha256)
	}
	return nil
}

// fakeSources answers the source reads from what a test lists: files by
// "<repository>/<path>", queries by their text, builds by
// "<project>|<repository>|<name>/<number>", packages by
// "<repository>:<name>/<version>" and what a manifest links by the
// manifest's "<repository>/<path>". A repository in refused is no source;
// fileErr and queryErr fail every read of theirs, and an entry of buildErrs,
// packageErrs or linkedErrs the read with its key.
type fakeSources struct {
	files             map[string]artifactsapi.BundleSource
	queries           map[string][]artifactsapi.BundleSource
	refused           map[string]bool
	fileErr, queryErr error

	builds      map[string]artifactsapi.BundleBuild
	buildErrs   map[string]error
	packages    map[string]artifactsapi.BundlePackage
	packageErrs map[string]error
	linked      map[string][]artifactsapi.BundleSource
	linkedErrs  map[string]error
	// asked lists the builds read, with what was asked of each.
	asked []string
}

func (f *fakeSources) Build(
	_ context.Context, project, repository, name, number string, started time.Time, dependencies bool,
) (artifactsapi.BundleBuild, error) {
	key := project + "|" + repository + "|" + name + "/" + number
	f.asked = append(f.asked, fmt.Sprintf("%s started=%d dependencies=%t", key, started.UnixMilli(), dependencies))
	if err := f.buildErrs[key]; err != nil {
		return artifactsapi.BundleBuild{}, err
	}
	b, ok := f.builds[key]
	if !ok {
		return artifactsapi.BundleBuild{}, fmt.Errorf("build %s: %w", key, kernel.ErrNotFound)
	}
	return b, nil
}

func (f *fakeSources) Package(
	_ context.Context, repository, packageType, name, version string,
) (artifactsapi.BundlePackage, error) {
	key := repository + ":" + name + "/" + version
	if err := f.packageErrs[key]; err != nil {
		return artifactsapi.BundlePackage{}, err
	}
	p, ok := f.packages[key]
	if !ok {
		return artifactsapi.BundlePackage{}, fmt.Errorf("package %s: %w", key, kernel.ErrNotFound)
	}
	if len(p.Files) > 0 && string(p.Files[0].PackageType) != packageType {
		return artifactsapi.BundlePackage{}, &artifactsapi.PackageTypeError{Type: p.Files[0].PackageType}
	}
	return p, nil
}

func (f *fakeSources) ManifestFiles(
	_ context.Context, manifest artifactsapi.BundleSource,
) ([]artifactsapi.BundleSource, error) {
	key := manifest.Repository + "/" + manifest.Path
	if err := f.linkedErrs[key]; err != nil {
		return nil, err
	}
	return f.linked[key], nil
}

func (f *fakeSources) File(_ context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	switch {
	case f.fileErr != nil:
		return artifactsapi.BundleSource{}, f.fileErr
	case f.refused[repository]:
		return artifactsapi.BundleSource{}, fmt.Errorf("%s is no source: %w", repository, kernel.ErrInvalid)
	}
	file, ok := f.files[repository+"/"+path]
	if !ok {
		return artifactsapi.BundleSource{}, fmt.Errorf("%s:%s: %w", repository, path, kernel.ErrNotFound)
	}
	return file, nil
}

func (f *fakeSources) Query(_ context.Context, aql string) ([]artifactsapi.BundleSource, error) {
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	return f.queries[aql], nil
}

// source is a file of a generic local repository, created at the minute
// given.
func source(repository, path, sha string, minute int) artifactsapi.BundleSource {
	return artifactsapi.BundleSource{
		BundleItem: artifactsapi.BundleItem{
			Repository: repository, Path: path, Size: int64(len(sha)),
			Checksums: kernel.Checksums{SHA256: sha},
		},
		PackageType: repo.Generic, Class: repo.Local,
		Created: time.Date(2026, 12, 30, 12, minute, 0, 0, time.UTC),
	}
}

// fakeStoring answers Ensure and Find with the storing repository of the
// project asked for, or with the errors a test sets, and counts the
// creates Ensure would have made.
type fakeStoring struct {
	ensureErr, findErr error
	ensured            int
}

func (f *fakeStoring) Ensure(_ context.Context, project string) (repo.Config, error) {
	if f.ensureErr != nil {
		return repo.Config{}, f.ensureErr
	}
	f.ensured++
	return repo.Config{
		Key: repo.StoringRepositoryKey(project), Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: project,
	}, nil
}

func (f *fakeStoring) Find(_ context.Context, project string) (repo.Config, error) {
	if f.findErr != nil {
		return repo.Config{}, f.findErr
	}
	return repo.Config{
		Key: repo.StoringRepositoryKey(project), Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: project,
	}, nil
}

// fakeRepositories reads repository configurations from a map.
type fakeRepositories struct {
	configs map[string]repo.Config
	err     error
}

func (f fakeRepositories) Get(_ context.Context, key string) (repo.Config, error) {
	if f.err != nil {
		return repo.Config{}, f.err
	}
	c, ok := f.configs[key]
	if !ok {
		return repo.Config{}, kernel.ErrNotFound
	}
	return c, nil
}

// fakeWork records the items a create queues.
type fakeWork struct {
	kinds, keys, payloads []string
	err                   error
}

func (f *fakeWork) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	if f.err != nil {
		return f.err
	}
	f.kinds, f.keys, f.payloads = append(f.kinds, kind), append(f.keys, key), append(f.payloads, string(payload))
	return nil
}

// createWorld is a Service over a memory store that can be armed to fail,
// fakes of the artifacts module's ports, and the key pairs of an access
// module, with an authority that allows everything until a test refuses.
type createWorld struct {
	svc     Service
	store   *faultyStore
	items   *fakeItems
	sources *fakeSources
	storing *fakeStoring
	work    *fakeWork
	decider *accessapitest.Decider
	access  world
}

var (
	createdAt = time.Date(2026, 12, 30, 19, 24, 33, 91_000_000, time.UTC)
	// deletedAt is the world's clock for a delete.
	deletedAt = createdAt.Add(48 * time.Hour)
)

func newCreateWorld(t *testing.T) *createWorld {
	t.Helper()
	w := &createWorld{
		store: &faultyStore{Store: relinmem.New(memtx.New()), fail: map[string]int{}},
		items: &fakeItems{}, storing: &fakeStoring{}, work: &fakeWork{},
		decider: &accessapitest.Decider{Admin: true},
		access:  newWorld(t),
		sources: &fakeSources{
			files: map[string]artifactsapi.BundleSource{
				"libs-local/app/a.txt":  source("libs-local", "app/a.txt", "sha-a", 1),
				"libs-local/app/b.txt":  source("libs-local", "app/b.txt", "sha-b", 2),
				"libs-local/x/f.txt":    source("libs-local", "x/f.txt", "sha-one", 3),
				"other-local/x/f.txt":   source("other-local", "x/f.txt", "sha-two", 4),
				"third-local/x/f.txt":   source("third-local", "x/f.txt", "sha-two", 4),
				"libs-local/props.txt":  withProperties(source("libs-local", "props.txt", "sha-p", 5)),
				"other-local/app/a.txt": source("other-local", "app/a.txt", "sha-a", 0),
			},
			queries: map[string][]artifactsapi.BundleSource{},
			refused: map[string]bool{"up": true},
		},
	}
	w.svc = Service{
		Store: w.store,
		Authority: authority.Authority{
			Authenticator: &accessapitest.Authenticator{},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return w.decider, nil
			}},
		},
		Signer:  w.access.signer,
		Sources: w.sources, Items: w.items, Storing: w.storing, Work: w.work,
		Snapshot:   Snapshotter{Store: w.store, Items: w.items},
		Deleter:    Deleter{Store: w.store, Items: w.items, Work: w.work, Now: func() time.Time { return deletedAt }},
		InstanceID: "jfrt@unit",
		Now:        func() time.Time { return createdAt },
	}
	return w
}

func withProperties(f artifactsapi.BundleSource) artifactsapi.BundleSource {
	f.Properties = map[string][]string{"z": {"last"}, "a": {"first", "second"}}
	return f
}

// caller is a request context of the user alice.
func caller(t *testing.T) context.Context {
	t.Helper()
	return accessapi.WithCaller(t.Context(), kernel.Principal{Name: "alice"}, &accessapitest.Decider{Admin: true})
}

func bundleKey(version string) model.VersionKey {
	return model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: version}
}

// artifacts is a request for version from the named files.
func artifacts(version string, paths ...string) CreateRequest {
	item := SourceItem{Type: TypeArtifacts}
	for _, p := range paths {
		item.Artifacts = append(item.Artifacts, SourceArtifact{Path: p})
	}
	return CreateRequest{Key: bundleKey(version), Items: []SourceItem{item}, FailFast: true}
}

// wantFault fails unless err is a fault that no client is told about.
func wantFault(t *testing.T, step string, err error) {
	t.Helper()
	var typed *apierror.Error
	if err == nil || errors.As(err, &typed) {
		t.Fatalf("%s: %v, want a fault", step, err)
	}
}

func (w *createWorld) version(t *testing.T, k model.VersionKey) model.Version {
	t.Helper()
	v, err := w.store.Store.Versions().Get(t.Context(), k)
	if err != nil {
		t.Fatalf("version %s: %v", k, err)
	}
	return v
}

func (w *createWorld) absent(t *testing.T, step string, k model.VersionKey) {
	t.Helper()
	if _, err := w.store.Store.Versions().Get(t.Context(), k); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("%s: version %s is recorded (%v)", step, k, err)
	}
}

func (w *createWorld) files(t *testing.T, k model.VersionKey) []model.VersionFile {
	t.Helper()
	files, _, err := w.store.Store.VersionFiles().List(t.Context(), k, port.Window{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestUnitBundleV2CreateRecords: a create records the version STARTED with
// its key name, the digest of its envelope, its files in subject order and
// the caller's name; stores the envelope at the manifest path; queues one
// snapshot item keyed by the version; and copies nothing. With Wait it
// copies the files and answers the version COMPLETED. The envelope
// verifies and carries the request's sources.
func TestUnitBundleV2CreateRecords(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	in := artifacts("1.0.0", "libs-local/app/b.txt", "/libs-local/app/a.txt")
	in.Tag = "rc"
	v, err := w.svc.Create(ctx, in)
	must(t, err)
	stored := w.version(t, in.Key)
	if v.Status != model.VersionStarted || stored.Status != model.VersionStarted || stored.KeyName != model.DefaultKeyName ||
		stored.ManifestSHA256 == "" || stored.CreatedBy != "alice" || stored.Tag != "rc" || stored.ServiceID != "jfrt@unit" ||
		!stored.Created.Equal(createdAt) || stored.ArtifactCount != 2 || stored.Origin != model.BundleSource {
		t.Fatalf("recorded %+v, answered %+v", stored, v)
	}
	files := w.files(t, in.Key)
	if len(files) != 2 || files[0].Path != "app/b.txt" || files[1].Path != "app/a.txt" || files[0].Position != 0 ||
		files[1].Position != 1 || files[0].SourceRepository != "libs-local" || files[0].SHA256 != "sha-b" ||
		files[0].PackageType != "generic" || files[0].Role != RoleStandalone || !slices.Equal(files[1].SourceIDs, []int{1}) {
		t.Fatalf("files %+v", files)
	}
	manifest := "release-bundles-v2/app/1.0.0/release-bundle.json.evd"
	if !slices.Equal(w.items.order, []string{manifest}) || w.items.put[manifest].SHA256 != "" {
		t.Fatalf("put %q", w.items.order)
	}
	if !slices.Equal(w.work.kinds, []string{SnapshotKind}) || !slices.Equal(w.work.keys, []string{"release-bundles-v2/app/1.0.0"}) ||
		w.work.payloads[0] != `{"repository":"release-bundles-v2","name":"app","version":"1.0.0"}` {
		t.Fatalf("queued %q %q %q", w.work.kinds, w.work.keys, w.work.payloads)
	}
	st, err := ParseStatement(open(t, w.items.put[manifest].Content).payload)
	must(t, err)
	if len(st.Subject) != 2 || st.Subject[0].URI != "artifacts/generic/app/b.txt" || st.Predicate.CreatedBy != "alice" ||
		st.Predicate.Timestamp != "2026-12-30T19:24:33.091Z" || len(st.Predicate.Sources) != 1 ||
		st.Predicate.Sources[0].Type != SourceArtifacts ||
		!slices.Equal(st.Predicate.Sources[0].Artifacts, []string{"libs-local/app/b.txt", "libs-local/app/a.txt"}) {
		t.Fatalf("statement %+v", st)
	}

	wait := artifacts("2.0.0", "libs-local/app/a.txt")
	wait.Wait = true
	v, err = w.svc.Create(ctx, wait)
	must(t, err)
	if v.Status != model.VersionCompleted || w.items.put["release-bundles-v2/app/2.0.0/artifacts/generic/app/a.txt"].SHA256 != "sha-a" {
		t.Fatalf("a waited create answered %+v and put %q", v, w.items.order)
	}
	if got, err := w.svc.Version(ctx, wait.Key); err != nil || got.Status != model.VersionCompleted {
		t.Fatalf("Version = %+v, %v", got, err)
	}
	_, err = w.svc.Version(ctx, bundleKey("9"))
	wantRefusal(t, "an unknown version", err, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 9")
}

// TestUnitBundleV2CreateOrder: the refusals come in the order a client can
// observe. An unknown key pair is refused before anything is read; an
// existing version before the storing repository is created or a source
// read; a storing repository that cannot be had before a source is read. A
// source failure is recorded FAILED with its texts and no file, envelope or
// digest, and then blocks the version with 409.
func TestUnitBundleV2CreateOrder(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)

	in := artifacts("1.0.0", "libs-local/none.txt")
	in.KeyName = "nope"
	_, err := w.svc.Create(ctx, in)
	wantRefusal(t, "an unknown key pair", err, http.StatusNotFound, "Key-pair nope not found")
	w.absent(t, "an unknown key pair", in.Key)
	if w.storing.ensured != 0 {
		t.Fatal("an unknown key pair reached the storing repository")
	}

	_, err = w.svc.Create(ctx, artifacts("1.0.0", "libs-local/none.txt"))
	wantRefusal(t, "a missing file", err, http.StatusNotFound, "Release Bundle source artifact not found: libs-local:none.txt")
	failed := w.version(t, bundleKey("1.0.0"))
	if failed.Status != model.VersionFailed || !slices.Equal(failed.Messages, []string{"Release Bundle source artifact not found: libs-local:none.txt"}) ||
		failed.ManifestSHA256 != "" || failed.KeyName != "" || len(w.files(t, failed.Key)) != 0 || len(w.items.order) != 0 || len(w.work.keys) != 0 {
		t.Fatalf("the failed version is %+v, put %q, queued %q", failed, w.items.order, w.work.keys)
	}

	ensured := w.storing.ensured
	w.sources.fileErr = errFault
	_, err = w.svc.Create(ctx, artifacts("1.0.0", "libs-local/app/a.txt"))
	wantRefusal(t, "a failed version", err, http.StatusConflict, "Release Bundle version already exists: release-bundles-v2/app/1.0.0")
	if w.storing.ensured != ensured {
		t.Fatal("an existing version reached the storing repository")
	}

	for name, c := range map[string]struct {
		err    error
		status int
		text   string
	}{
		"an unknown project": {kernel.ErrNotFound, http.StatusNotFound, "Project 'alpha' does not exist"},
		"a key held by another repository": {
			kernel.ErrConflict, http.StatusConflict, "Repository alpha-release-bundles-v2 exists and cannot store this Release Bundle",
		},
	} {
		w.storing.ensureErr = c.err
		in := artifacts("3.0.0", "libs-local/app/a.txt")
		in.Project, in.Key.Repository = "alpha", "alpha-release-bundles-v2"
		_, err = w.svc.Create(ctx, in)
		wantRefusal(t, name, err, c.status, c.text)
		w.absent(t, name, in.Key)
	}
	w.storing.ensureErr = errFault
	_, err = w.svc.Create(ctx, artifacts("3.0.0", "libs-local/app/a.txt"))
	wantFault(t, "a storing repository that cannot be read", err)
}

// flakyKeys fails every read of a key pair from the from-th on.
type flakyKeys struct {
	accessapi.Keys
	from, calls int
}

func (k *flakyKeys) Keypair(ctx context.Context, name string) (accessapi.Keypair, error) {
	k.calls++
	if k.calls >= k.from {
		return accessapi.Keypair{}, errFault
	}
	return k.Keys.Keypair(ctx, name) //nolint:wrapcheck // the access module's own error
}

// TestUnitBundleV2CreateFaults: a fault of the store, of the items port,
// of the queue, of a key pair read or of a source read at any step is a
// fault, not a refusal, and leaves no version; a caller whose permission
// went between the request and the write is refused, for the version and
// for the FAILED record alike; and a version recorded meanwhile answers
// 409 from both writes. A waited create whose copy fails answers the fault
// and leaves the version STARTED for the queue.
func TestUnitBundleV2CreateFaults(t *testing.T) {
	good := func() CreateRequest { return artifacts("1.0.0", "libs-local/app/a.txt") }
	bad := func() CreateRequest { return artifacts("1.0.0", "libs-local/none.txt") }
	keysFailFrom := func(from int) func(w *createWorld) {
		return func(w *createWorld) { w.svc.Signer.Keys = &flakyKeys{Keys: w.svc.Signer.Keys, from: from} }
	}
	for name, c := range map[string]struct {
		arm     func(w *createWorld)
		request func() CreateRequest
		// status is 0 for a fault.
		status int
	}{
		"the version read fails":          {func(w *createWorld) { w.store.fail["Get"] = 1 }, good, 0},
		"a source read fails":             {func(w *createWorld) { w.sources.fileErr = errFault }, good, 0},
		"the version write fails":         {func(w *createWorld) { w.store.fail["Create"] = 1 }, good, 0},
		"the files' write fails":          {func(w *createWorld) { w.store.fail["Add"] = 1 }, good, 0},
		"the envelope's write fails":      {func(w *createWorld) { w.items.failAt = 1 }, good, 0},
		"the queue fails":                 {func(w *createWorld) { w.work.err = errFault }, good, 0},
		"the FAILED write fails":          {func(w *createWorld) { w.store.fail["Create"] = 1 }, bad, 0},
		"the key pair's first read fails": {keysFailFrom(1), good, 0},
		"the key pair's read to prepare":  {keysFailFrom(2), good, 0},
		"the key pair's read to seal":     {keysFailFrom(3), good, 0},
		"the permission went":             {func(w *createWorld) { w.decider.Admin = false }, good, http.StatusForbidden},
		"the permission went, FAILED":     {func(w *createWorld) { w.decider.Admin = false }, bad, http.StatusForbidden},
	} {
		w := newCreateWorld(t)
		// The default pair exists, so that each read of it is one call.
		_, err := w.access.signer.Prepare(t.Context(), "")
		must(t, err)
		c.arm(w)
		in := c.request()
		_, err = w.svc.Create(caller(t), in)
		if c.status == 0 {
			wantFault(t, name, err)
		} else {
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != c.status {
				t.Fatalf("%s: %v, want %d", name, err, c.status)
			}
		}
		w.absent(t, name, in.Key)
		if len(w.work.keys) != 0 {
			t.Fatalf("%s: queued %q", name, w.work.keys)
		}
	}

	// A version recorded between the read and the write.
	const exists = "Release Bundle version already exists: release-bundles-v2/app/1.0.0"
	for name, in := range map[string]CreateRequest{"the version": good(), "the FAILED record": bad()} {
		w := newCreateWorld(t)
		raced := false
		// Every read of a source runs after the create's own read of the
		// version, and before either of its writes.
		w.svc.Sources = racingSources{BundleSources: w.sources, race: func() {
			if !raced {
				raced = true
				must(t, w.store.Store.Versions().Create(t.Context(), model.Version{Key: in.Key, Status: model.VersionCompleted}))
			}
		}}
		_, err := w.svc.Create(caller(t), in)
		wantRefusal(t, name+" recorded meanwhile", err, http.StatusConflict, exists)
		if v := w.version(t, in.Key); v.Status != model.VersionCompleted || len(w.items.order) != 0 || len(w.work.keys) != 0 {
			t.Fatalf("%s: the winner's version is now %+v; the loser put %q and queued %q", name, v, w.items.order, w.work.keys)
		}
	}

	w := newCreateWorld(t)
	w.items.failAt = 2
	in := good()
	in.Wait = true
	_, err := w.svc.Create(caller(t), in)
	wantFault(t, "a waited create whose copy fails", err)
	if v := w.version(t, in.Key); v.Status != model.VersionStarted || len(w.work.keys) != 1 {
		t.Fatalf("after a failed copy the version is %+v, queued %q", v, w.work.keys)
	}
}

// racingSources runs race before each read of a file.
type racingSources struct {
	artifactsapi.BundleSources
	race func()
}

func (r racingSources) File(ctx context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	r.race()
	return r.BundleSources.File(ctx, repository, path) //nolint:wrapcheck // the fake's own error
}

// TestUnitBundleV2CreateDryRun: a dry run answers what a create would and
// writes nothing: no record, not even a FAILED one, no file, no work item,
// no storing repository and no key pair. A storing repository or a project
// that does not exist is no error to it; a fault of the read is.
func TestUnitBundleV2CreateDryRun(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	nothing := func(step string, k model.VersionKey) {
		t.Helper()
		w.absent(t, step, k)
		if w.storing.ensured != 0 || len(w.items.order) != 0 || len(w.work.keys) != 0 || len(w.access.pairs(t)) != 0 {
			t.Fatalf("%s: ensured %d, put %q, queued %q, %d key pairs",
				step, w.storing.ensured, w.items.order, w.work.keys, len(w.access.pairs(t)))
		}
	}
	in := artifacts("1.0.0", "libs-local/app/a.txt")
	in.DryRun, in.Wait = true, true
	v, err := w.svc.Create(ctx, in)
	must(t, err)
	if v.Key != in.Key || !v.Created.Equal(createdAt) {
		t.Fatalf("a dry run answered %+v", v)
	}
	nothing("a dry run", in.Key)

	w.storing.findErr = kernel.ErrNotFound
	in.Project, in.Key.Repository = "alpha", "alpha-release-bundles-v2"
	v, err = w.svc.Create(ctx, in)
	if err != nil || v.ProjectKey != "alpha" {
		t.Fatalf("a dry run without the storing repository = %+v, %v", v, err)
	}
	nothing("a dry run without the storing repository", in.Key)
	w.storing.findErr = errFault
	_, err = w.svc.Create(ctx, in)
	wantFault(t, "a dry run whose repository read fails", err)
	w.storing.findErr = nil

	missing := artifacts("1.0.0", "libs-local/none.txt")
	missing.DryRun = true
	_, err = w.svc.Create(ctx, missing)
	wantRefusal(t, "a dry run of a missing file", err, http.StatusNotFound, "Release Bundle source artifact not found: libs-local:none.txt")
	nothing("a dry run of a missing file", missing.Key)

	// A repository key that is not the project's, and is not there.
	named := artifacts("1.0.0", "libs-local/app/a.txt")
	named.DryRun, named.Key.Repository = true, "beta-release-bundles-v2"
	if _, err = w.svc.Create(ctx, named); err != nil {
		t.Fatalf("a dry run for a repository key that is not there: %v", err)
	}
	nothing("a dry run for a repository key", named.Key)
}

// TestUnitBundleV2CreateNamedRepository: a repository_key that is not the
// request's project's names a storing repository that must exist: it is
// used with its own project, and never created. One that is missing, is no
// storing repository or cannot be looked up is 404; a fault of the read is
// a fault.
func TestUnitBundleV2CreateNamedRepository(t *testing.T) {
	const key = "beta-release-bundles-v2"
	request := func() CreateRequest {
		in := artifacts("1.0.0", "libs-local/app/a.txt")
		in.Key.Repository = key
		return in
	}
	const missing = "Release Bundles repository beta-release-bundles-v2 not found"
	for name, repositories := range map[string]RepositoryReader{
		"no reader":                    nil,
		"no such repository":           fakeRepositories{},
		"a generic repository":         fakeRepositories{configs: map[string]repo.Config{key: {Key: key, Class: repo.Local, PackageType: repo.Generic}}},
		"a virtual of release bundles": fakeRepositories{configs: map[string]repo.Config{key: {Key: key, Class: repo.Virtual, PackageType: repo.ReleaseBundles}}},
	} {
		w := newCreateWorld(t)
		w.svc.Repositories = repositories
		_, err := w.svc.Create(caller(t), request())
		wantRefusal(t, name, err, http.StatusNotFound, missing)
		w.absent(t, name, request().Key)
	}
	w := newCreateWorld(t)
	w.svc.Repositories = fakeRepositories{err: errFault}
	_, err := w.svc.Create(caller(t), request())
	wantFault(t, "a repository read that fails", err)

	w = newCreateWorld(t)
	w.svc.Repositories = fakeRepositories{configs: map[string]repo.Config{
		key: {Key: key, Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: "beta"},
	}}
	v, err := w.svc.Create(caller(t), request())
	must(t, err)
	if v.ProjectKey != "beta" || w.storing.ensured != 0 || w.version(t, v.Key).ProjectKey != "beta" {
		t.Fatalf("created %+v, ensured %d", v, w.storing.ensured)
	}
	if !slices.Equal(w.items.order, []string{key + "/app/1.0.0/release-bundle.json.evd"}) {
		t.Fatalf("put %q", w.items.order)
	}
}

// TestUnitBundleV2Resolve: the sources become files in the order they were
// named, each with its repository's package type, its source's id and its
// properties ordered by key. Every failure has its captured status and
// text; fail_fast=false answers one entry for each under the first one's
// status, except that a named file that is not there is answered alone; a
// fault of a read is no failure of a source.
func TestUnitBundleV2Resolve(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	w.sources.queries["all"] = []artifactsapi.BundleSource{
		w.sources.files["libs-local/app/b.txt"], w.sources.files["libs-local/app/a.txt"],
	}
	cached := source("up-cache", "c.txt", "sha-c", 1)
	cached.Class = repo.Remote
	w.sources.queries["cached"] = []artifactsapi.BundleSource{w.sources.files["libs-local/app/a.txt"], cached}
	stored := source("release-bundles-v2", "app/1/artifacts/generic/a.txt", "sha-a", 1)
	stored.PackageType = repo.ReleaseBundles
	w.sources.queries["stored"] = []artifactsapi.BundleSource{stored}

	resolve := func(failFast bool, items ...SourceItem) ([]string, []Source, error) {
		files, sources, err := w.svc.Resolve(ctx, SourceRequest{Key: bundleKey("1"), Items: items, FailFast: failFast, FirstID: 1})
		out := make([]string, 0, len(files))
		for i, f := range files {
			if f.Position != i {
				t.Fatalf("file %d has position %d", i, f.Position)
			}
			out = append(out, f.SourceRepository+"/"+f.Path)
		}
		return out, sources, err
	}
	named := func(paths ...string) SourceItem {
		return artifacts("1", paths...).Items[0]
	}

	files, sources, err := resolve(true, named("libs-local/app/b.txt", "libs-local/props.txt", "libs-local/app/b.txt"))
	must(t, err)
	if !slices.Equal(files, []string{"libs-local/app/b.txt", "libs-local/props.txt"}) || len(sources) != 1 || sources[0].ID != 1 {
		t.Fatalf("files %q, sources %+v", files, sources)
	}
	got, _, err := w.svc.Resolve(ctx, SourceRequest{Items: []SourceItem{named("libs-local/props.txt")}, FirstID: 4})
	must(t, err)
	if props := got[0].Properties; len(props) != 2 || props[0].Key != "a" || props[1].Key != "z" ||
		!slices.Equal(props[0].Values, []string{"first", "second"}) || !slices.Equal(got[0].SourceIDs, []int{4}) {
		t.Fatalf("file %+v", got[0])
	}

	files, sources, err = resolve(true, SourceItem{Type: TypeAQL, AQL: "all"})
	must(t, err)
	if !slices.Equal(files, []string{"libs-local/app/b.txt", "libs-local/app/a.txt"}) || sources[0].Type != SourceAQL || sources[0].AQL != "all" {
		t.Fatalf("files %q, sources %+v", files, sources)
	}

	sha := func(path, sha string) SourceItem {
		return SourceItem{Type: TypeArtifacts, Artifacts: []SourceArtifact{{Path: path, SHA256: sha}}}
	}
	if _, _, err = resolve(true, sha("libs-local/app/a.txt", "SHA-A")); err != nil {
		t.Fatalf("a SHA-256 in upper case: %v", err)
	}
	for name, c := range map[string]struct {
		item   SourceItem
		status int
		text   string
	}{
		"a missing file":        {named("libs-local/none.txt"), 404, "Release Bundle source artifact not found: libs-local:none.txt"},
		"a repository alone":    {named("libs-local"), 404, "Release Bundle source artifact not found: libs-local:"},
		"another SHA-256":       {sha("libs-local/app/a.txt", "sha-b"), 400, "Invalid source artifact: libs-local/app/a.txt; mismatched checksums"},
		"a remote repository":   {named("up/x.txt"), 400, "Invalid source artifact: up/x.txt; only local and federated repositories can be a source"},
		"no artifact":           {named(), 404, "Source artifacts not found"},
		"a query of nothing":    {SourceItem{Type: TypeAQL, AQL: "nothing"}, 404, "Source artifacts not found"},
		"a query of a cache":    {SourceItem{Type: TypeAQL, AQL: "cached"}, 400, "Invalid source artifact: up-cache/c.txt; only local and federated repositories can be a source"},
		"a query of a bundle":   {SourceItem{Type: TypeAQL, AQL: "stored"}, 400, "Invalid source artifact: release-bundles-v2/app/1/artifacts/generic/a.txt; only local and federated repositories can be a source"},
		"two failures, at once": {named("libs-local/none.txt", "up/x.txt"), 404, "Release Bundle source artifact not found: libs-local:none.txt"},
	} {
		_, _, err := resolve(true, c.item)
		wantRefusal(t, name, err, c.status, c.text)
		var failure *SourceFailure
		if !errors.As(err, &failure) || !slices.Equal(failure.Messages, []string{c.text}) || failure.Error() == "" {
			t.Fatalf("%s: %v is no source failure with its text", name, err)
		}
	}

	// Without fail_fast each failure is an entry of the answer, and the
	// version would keep them as one message, each with its status.
	const (
		remote   = "Invalid source artifact: up/x.txt; only local and federated repositories can be a source"
		mismatch = "Invalid source artifact: libs-local/app/a.txt; mismatched checksums"
		nothing  = "Source artifacts not found"
		noFile   = "Release Bundle source artifact not found: libs-local:none.txt"
	)
	_, _, err = resolve(false, named("up/x.txt", "libs-local/app/a.txt"), sha("libs-local/app/a.txt", "sha-b"), SourceItem{Type: TypeAQL, AQL: "nothing"})
	wantFailures(t, "every failure", err, "[400] "+remote+"; [400] "+mismatch+"; [404] "+nothing,
		entry{400, remote}, entry{400, mismatch}, entry{404, nothing})
	_, _, err = resolve(true, named("up/x.txt"), SourceItem{Type: TypeAQL, AQL: "nothing"})
	wantFailures(t, "the first failure", err, remote, entry{400, remote})
	// A named file that is not there ends the check and is answered alone,
	// whatever failed before it and whatever fail_fast says.
	for _, failFast := range []bool{false, true} {
		_, _, err = resolve(failFast, named("libs-local/none.txt", "up/x.txt"), SourceItem{Type: TypeAQL, AQL: "nothing"})
		wantFailures(t, "a missing file first", err, noFile, entry{404, noFile})
	}
	_, _, err = resolve(false, named("up/x.txt", "libs-local/none.txt", "libs-local/gone.txt"), SourceItem{Type: TypeAQL, AQL: "nothing"})
	wantFailures(t, "a missing file after another failure", err, noFile, entry{404, noFile})

	w.sources.queryErr = fmt.Errorf("the query is not one: %w", kernel.ErrInvalid)
	_, _, err = resolve(true, SourceItem{Type: TypeAQL, AQL: "all"})
	wantRefusal(t, "a query the engine refuses", err, 400, "Invalid AQL query for Release Bundle creation")
	w.sources.queryErr = errFault
	_, _, err = resolve(true, SourceItem{Type: TypeAQL, AQL: "all"})
	wantFault(t, "a query that fails", err)
	w.sources.fileErr = errFault
	_, _, err = resolve(false, named("libs-local/app/a.txt"))
	wantFault(t, "a file read that fails", err)
}

// TestUnitBundleV2ResolveCollisions: of two files of one package type and
// path from two repositories the one created later is kept, where it was
// itself named; of two created at the same instant, the one named later.
// Equal content changes nothing. With manual the collision is a
// failure naming the kept repository first, once for each pair under
// fail_fast=false and once in all under fail_fast. Files of another
// package type do not collide.
func TestUnitBundleV2ResolveCollisions(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	npm := source("npm-local", "x/f.txt", "sha-npm", 9)
	npm.PackageType = repo.NPM
	w.sources.files["npm-local/x/f.txt"] = npm
	resolve := func(manual, failFast bool, paths ...string) ([]string, error) {
		files, _, err := w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("1"), Items: artifacts("1", paths...).Items, Manual: manual, FailFast: failFast, FirstID: 1,
		})
		out := make([]string, 0, len(files))
		for _, f := range files {
			out = append(out, f.SourceRepository+"/"+f.Path+" "+f.SHA256)
		}
		return out, err
	}
	const (
		later   = "other-local/x/f.txt"
		earlier = "libs-local/x/f.txt"
		tied    = "third-local/x/f.txt"
	)
	for name, c := range map[string]struct {
		paths []string
		want  []string
	}{
		"the later one named first":       {[]string{later, "libs-local/app/a.txt", earlier}, []string{later + " sha-two", "libs-local/app/a.txt sha-a"}},
		"the later one named second":      {[]string{earlier, "libs-local/app/a.txt", later}, []string{"libs-local/app/a.txt sha-a", later + " sha-two"}},
		"a tie keeps the one named later": {[]string{later, tied}, []string{tied + " sha-two"}},
		"a tie, the other way":            {[]string{tied, later}, []string{later + " sha-two"}},
		"equal content":                   {[]string{"libs-local/app/a.txt", "other-local/app/a.txt"}, []string{"libs-local/app/a.txt sha-a"}},
		"another package type":            {[]string{earlier, "npm-local/x/f.txt"}, []string{earlier + " sha-one", "npm-local/x/f.txt sha-npm"}},
		"three repositories":              {[]string{earlier, later, tied}, []string{tied + " sha-two"}},
	} {
		for _, failFast := range []bool{true, false} {
			got, err := resolve(false, failFast, c.paths...)
			if err != nil || !slices.Equal(got, c.want) {
				t.Fatalf("%s (fail_fast=%t): %q, %v, want %q", name, failFast, got, err, c.want)
			}
		}
	}

	const conflict = "Conflicting source artifacts: multiple source repositories for the same package type and path: "
	for name, paths := range map[string][]string{"named later": {earlier, later}, "named first": {later, earlier}} {
		_, err := resolve(true, true, paths...)
		wantRefusal(t, "manual, the kept one "+name, err, 400, conflict+"other-local/x/f.txt vs libs-local/x/f.txt")
	}
	_, err := resolve(true, true, "libs-local/app/a.txt", "other-local/app/a.txt")
	wantRefusal(t, "manual, equal content", err, 400, conflict+"libs-local/app/a.txt vs other-local/app/a.txt")
	_, err = resolve(true, false, earlier, later, "libs-local/app/a.txt", "other-local/app/a.txt")
	const first, second = conflict + "other-local/x/f.txt vs libs-local/x/f.txt", conflict + "libs-local/app/a.txt vs other-local/app/a.txt"
	wantFailures(t, "manual, every collision", err, "[400] "+first+"; [400] "+second, entry{400, first}, entry{400, second})
	_, err = resolve(true, true, earlier, later, "libs-local/app/a.txt", "other-local/app/a.txt")
	wantRefusal(t, "manual, the first collision", err, 400, conflict+"other-local/x/f.txt vs libs-local/x/f.txt")
	if got, err := resolve(true, true, earlier, earlier, "npm-local/x/f.txt"); err != nil || len(got) != 2 {
		t.Fatalf("manual without a collision: %q, %v", got, err)
	}
}
