package releases

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// failingConfig is a store whose retention configuration cannot be read.
type failingConfig struct{ *inmem.Store }

type failingBundles struct{ port.BundleStore }

var errConfig = errors.New("configuration unreadable")

func (failingConfig) Bundles() port.BundleStore { return failingBundles{} }

func (failingBundles) RetentionConfig(context.Context) (model.BundleRetentionConfig, error) {
	return model.BundleRetentionConfig{}, errConfig
}

// TestUnitScheduleHandlersRunRetention: the module supplies the retention
// run under its schedule kind; disabled, a run deletes nothing, and a
// failure reaches the scheduler.
func TestUnitScheduleHandlersRunRetention(t *testing.T) {
	db := inmem.New()
	m, err := New(t.Context(), Deps{Store: db})
	if err != nil {
		t.Fatal(err)
	}
	run := m.ScheduleHandlers()[retention.ScheduleKind]
	if run == nil {
		t.Fatal("no retention handler")
	}
	if err := run(t.Context(), schedule.Trigger{}); err != nil {
		t.Fatal(err)
	}
	if _, rb, _ := m.HTTP(); rb.Retention == nil {
		t.Fatal("retention not served")
	}
	m, err = New(t.Context(), Deps{Store: failingConfig{db}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ScheduleHandlers()[retention.ScheduleKind](t.Context(), schedule.Trigger{}); !errors.Is(err, errConfig) {
		t.Fatalf("a failed run = %v", err)
	}
}

// nothingStore is a Store whose every call panics, because its embedded
// Store is nil: New over it succeeding shows construction does no I/O.
type nothingStore struct{ Store }

func TestUnitNewRefusesNilStoreAndDoesNoIO(t *testing.T) {
	if _, err := New(t.Context(), Deps{}); !errors.Is(err, errNoStore) {
		t.Fatalf("New without a store = %v", err)
	}
	m, err := New(t.Context(), Deps{Store: nothingStore{}, InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd"})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.API()
	distributionAPI, releaseBundles, lifecycleAPI := m.HTTP()
	if distributionAPI == nil || distributionAPI.System == nil || releaseBundles == nil || lifecycleAPI == nil {
		t.Fatalf("HTTP() = %v, %v, %v", distributionAPI, releaseBundles, lifecycleAPI)
	}
	if got := distributionAPI.System.ServiceID(); got != "jfds@01234567-89ab-4cde-8f01-23456789abcd" {
		t.Fatalf("service id %q", got)
	}
	// Without access contracts the security operations and the authoriser
	// fall back: 501, and administrators alone.
	if s := distributionAPI.Security; s.Permissions != nil || s.Tokens != nil || s.Identity != nil {
		t.Fatalf("security without access = %+v", s)
	}
	if m.Authoriser().Permissions != nil {
		t.Fatal("authoriser without access has permissions")
	}

	tokens := &accessapitest.Tokens{}
	m, err = New(t.Context(), Deps{Store: nothingStore{}, Access: accessapi.API{Tokens: tokens}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := m.HTTP(); d.Security.Tokens != tokens {
		t.Fatalf("security = %+v, want access's tokens", d.Security)
	}
	// Without bundle query resolution the versions answer 501; with it they
	// are served over the same store.
	if distributionAPI.Bundles != nil {
		t.Fatal("versions served without bundle query resolution")
	}
	m, err = New(t.Context(), Deps{Store: nothingStore{}, BundleQueries: noQueries{}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := m.HTTP(); d.Bundles == nil || d.Bundles.Queries == nil {
		t.Fatalf("versions not served: %+v", d.Bundles)
	}
	// Without bundle content writes the Artifactory view answers 501; with
	// them it is served over the store and its work queue.
	if releaseBundles.View != nil {
		t.Fatal("the view served without bundle content writes")
	}
	m, err = New(t.Context(), Deps{Store: queueStore{}, BundleItems: noItems{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, r, _ := m.HTTP(); r.View == nil || r.View.Items == nil || r.View.Store == nil {
		t.Fatalf("view not served: %+v", r.View)
	}
}

// queueStore is nothingStore with a work queue to hand out.
type queueStore struct{ nothingStore }

func (queueStore) WorkQueue() work.WorkQueue { return nil }

type noItems struct{ artifactsapi.BundleItems }

// noEdges is an edge listing with none, and a push that is never made.
type noEdges struct{ fedapi.DistributionPeers }

type noPush struct{}

func (noPush) Push(context.Context, string, []fedapi.PublicKey) error { return nil }

// TestUnitModuleSigningKeys: without BundleKeys the key operations answer
// 501 and without TrustedKeys there is no verifier; with them the key
// service and the verifier are access's, and the key service propagates
// over federation's edges and push.
func TestUnitModuleSigningKeys(t *testing.T) {
	m, err := New(t.Context(), Deps{Store: nothingStore{}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := m.HTTP(); d.Keys != nil || m.Verifier() != nil {
		t.Fatalf("keys served without a store: %+v, %v", d.Keys, m.Verifier())
	}
	access := accesstest.New(t).API()
	edges, push := noEdges{}, noPush{}
	m, err = New(t.Context(), Deps{
		Store: nothingStore{}, BundleKeys: access.BundleSigningKeys, TrustedKeys: access.TrustedKeys,
		DistributionPeers: edges, TrustedKeyPush: push,
	})
	if err != nil {
		t.Fatal(err)
	}
	d, _, _ := m.HTTP()
	p, ok := d.Keys.Propagator.(signing.EdgePropagator)
	if d.Keys == nil || d.Keys.Store != access.BundleSigningKeys || !ok || p.Keys != access.BundleSigningKeys ||
		p.Edges != edges || p.Push != push || p.Log == nil {
		t.Fatalf("keys = %+v", d.Keys)
	}
	if m.Verifier() != access.TrustedKeys {
		t.Fatal("verifier is not access's trusted keys")
	}
}

// workStore is a work.Store that is never asked for anything here:
// constructing a queue and registering a handler do no I/O.
type workStore struct{ work.Store }

func (workStore) WorkQueue() work.WorkQueue { return nil }

// TestUnitModuleSigning: the version service signs only with the keys,
// the repositories and the queue; RegisterWork needs a queue and
// BundleItems, and registers the store kind once.
func TestUnitModuleSigning(t *testing.T) {
	m, err := New(t.Context(), Deps{Store: nothingStore{}, BundleQueries: noQueries{}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := m.HTTP(); d.Bundles.CanSign() {
		t.Fatal("versions sign without keys, repositories and a queue")
	}
	if err := m.RegisterWork(nil); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("RegisterWork without a queue = %v", err)
	}
	queue, err := work.New(workStore{}, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(queue); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("RegisterWork without BundleItems = %v", err)
	}
	access := accesstest.New(t).API()
	m, err = New(t.Context(), Deps{
		Store: queueStore{}, BundleQueries: noQueries{}, BundleKeys: access.BundleSigningKeys,
		Repositories: noRepositories{}, BundleItems: noItems{}, Work: queue,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, _ := m.HTTP(); !d.Bundles.CanSign() {
		t.Fatal("versions cannot sign")
	}
	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(queue); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("second RegisterWork = %v", err)
	}
}

type noRepositories struct{ artifactsapi.Repositories }

// TestUnitModuleReceives: the module receives distributed versions only
// with the artifacts module's Repositories and BundleItems and the work
// queue; then API().Distribution is bound and RegisterWork registers the
// completion's handler beside the store kind's. Without them nothing is
// bound and only the store kind is registered.
func TestUnitModuleReceives(t *testing.T) {
	db := inmem.New()
	m, err := New(t.Context(), Deps{Store: db, BundleItems: noItems{}})
	if err != nil {
		t.Fatal(err)
	}
	if m.API().Distribution != nil {
		t.Fatal("receiving bound without its dependencies")
	}
	queue, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.RunDue(t.Context(), distribution.ReceiveKind); !errors.Is(err, work.ErrNoHandler) {
		t.Fatalf("receiving registered without its dependencies: %v", err)
	}
	queue, err = work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	access := accesstest.New(t).API()
	deps := Deps{
		Store: db, Repositories: noRepositories{}, BundleItems: noItems{},
		Work: queue, TrustedKeys: access.TrustedKeys,
	}
	m, err = New(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := m.API().Distribution.(*distribution.Receiver)
	if !ok || r.Keys == nil || r.Store != db {
		t.Fatalf("Distribution = %#v", m.API().Distribution)
	}
	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if n, err := queue.RunDue(t.Context(), distribution.ReceiveKind); err != nil || n != 0 {
		t.Fatalf("RunDue = %d, %v", n, err)
	}
	deps.TrustedKeys = nil
	m, err = New(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if r := m.API().Distribution.(*distribution.Receiver); r.Keys != nil {
		t.Fatal("a receiver without trusted keys has a verifier")
	}
	// A queue that already serves the receive kind refuses the module's.
	taken, err := work.New(db, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := taken.Handle(distribution.ReceiveKind, r.Run); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(taken); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("RegisterWork over a registered receive kind = %v", err)
	}
	deps.Work = nil
	m, _ = New(t.Context(), deps)
	if m.API().Distribution != nil {
		t.Fatal("receiving bound without the queue")
	}
}

type noQueries struct{}

func (noQueries) Resolve(context.Context, string) ([]artifactsapi.BundleItem, error) { return nil, nil }

// TestUnitModuleExportsAndImports: export is served with the blob store,
// the queue and the export directory, import with the blob store, the
// import directory and what receiving needs; RegisterWork then registers
// their kinds. Without them both answer 501 and neither kind is
// registered, and a queue that already serves a kind refuses the module's.
func TestUnitModuleExportsAndImports(t *testing.T) {
	db := inmem.New()
	newQueue := func() *work.Queue {
		q, err := work.New(db, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	blobs, err := blobfs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue := newQueue()
	deps := Deps{Store: db, Repositories: noRepositories{}, BundleItems: noItems{}, Work: queue}
	m, err := New(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if d, v, _ := m.HTTP(); d.Exports != nil || d.Imports != nil || v.Imports != nil {
		t.Fatal("export or import served without the blob store and directories")
	}
	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{bundlev1.ExportKind, bundlev1.ImportKind} {
		if _, err := queue.RunDue(t.Context(), kind); !errors.Is(err, work.ErrNoHandler) {
			t.Fatalf("%s registered without its dependencies: %v", kind, err)
		}
	}
	deps.Blobs, deps.ExportDir, deps.ImportDir, deps.Work = blobs, t.TempDir(), t.TempDir(), newQueue()
	deps.BundleQueries = noQueries{}
	if m, err = New(t.Context(), deps); err != nil {
		t.Fatal(err)
	}
	d, v, _ := m.HTTP()
	if d.Exports == nil || d.Exports.Dir != deps.ExportDir || d.Imports == nil || v.Imports == nil ||
		v.Imports.Dir != deps.ImportDir || v.Imports.Applier == nil {
		t.Fatalf("served %+v %+v", d.Exports, v.Imports)
	}
	// Every version delete removes the export archive: the version service
	// (which the Distribution deletes and a remote delete's on_success
	// removal use), the view, retention and the edge's remote delete.
	r, _ := m.API().Distribution.(*distribution.Receiver)
	if d.Bundles == nil || d.Bundles.ExportDir != deps.ExportDir || v.View == nil || v.View.ExportDir != deps.ExportDir ||
		v.Retention == nil || v.Retention.ExportDir != deps.ExportDir || r == nil || r.ExportArchive == nil ||
		r.ExportArchive("app", "1") != filepath.Join(deps.ExportDir, "app-1.zip") {
		t.Fatal("a version delete path does not remove export archives")
	}
	if err := m.RegisterWork(deps.Work); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{bundlev1.ExportKind, bundlev1.ImportKind} {
		if n, err := deps.Work.RunDue(t.Context(), kind); err != nil || n != 0 {
			t.Fatalf("%s: RunDue = %d, %v", kind, n, err)
		}
	}
	for _, kind := range []string{bundlev1.ExportKind, bundlev1.ImportKind} {
		taken := newQueue()
		if err := taken.Handle(kind, func(context.Context, work.WorkItem) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := m.RegisterWork(taken); !errors.Is(err, work.ErrDuplicateHandler) {
			t.Fatalf("RegisterWork over a registered %s = %v", kind, err)
		}
	}
	// Import completes through the receive service: without the
	// repositories it is not served, while export still is.
	deps.Repositories = nil
	if m, err = New(t.Context(), deps); err != nil {
		t.Fatal(err)
	}
	if d, v, _ := m.HTTP(); d.Exports == nil || d.Imports != nil || v.Imports != nil {
		t.Fatal("import served without receiving")
	}
}

// TestUnitModuleAuthority: the module's release bundle v2 authority is
// built from the access module's services, each field from its own, so the
// writes of later tickets recheck the credential and the permissions with
// the services the server authenticates with. A module without them has an
// authority that refuses to judge a write.
func TestUnitModuleAuthority(t *testing.T) {
	authn, authz, projects := &accessapitest.Authenticator{}, &accessapitest.Authorizer{}, &accessapitest.Projects{}
	m, err := New(t.Context(), Deps{Store: nothingStore{}, Access: accessapi.API{
		Authenticator: authn, Authorizer: authz, Projects: projects,
	}})
	if err != nil {
		t.Fatal(err)
	}
	a := m.authority()
	if a.Authenticator != accessapi.Authenticator(authn) {
		t.Errorf("Authenticator = %v, want Deps.Access.Authenticator", a.Authenticator)
	}
	if a.Authorizer != accessapi.Authorizer(authz) {
		t.Errorf("Authorizer = %v, want Deps.Access.Authorizer", a.Authorizer)
	}
	if a.Projects != accessapi.Projects(projects) {
		t.Errorf("Projects = %v, want Deps.Access.Projects", a.Projects)
	}
	// The authority judges with those services: the module's answer is the
	// authorizer's evaluation, here an administrator's and then no one's.
	k := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0"}
	ctx := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "alice"})
	authz.DecideFunc = func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
		return &accessapitest.Decider{Admin: true}, nil
	}
	if err := a.AllowCurrent(ctx, k, authority.Create); err != nil {
		t.Errorf("AllowCurrent as an administrator = %v", err)
	}
	authz.DecideFunc = nil
	if err := a.AllowCurrent(ctx, k, authority.Create); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("AllowCurrent with no permission = %v, want forbidden", err)
	}

	bare, err := New(t.Context(), Deps{Store: nothingStore{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := bare.authority(); got != (authority.Authority{}) {
		t.Errorf("authority without access services = %+v, want none", got)
	}
	if err := bare.authority().AllowCurrent(ctx, k, authority.Create); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("AllowCurrent without access services = %v, want not implemented", err)
	}
}
