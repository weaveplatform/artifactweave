package evidence

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidencehttp "github.com/weaveplatform/artifactweave/internal/evidence/adapters/http"
	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// nothingStore is a Store whose every call panics, because its embedded
// Store is nil: New over it succeeding shows construction does no I/O.
type nothingStore struct{ Store }

// nothingRepositories is likewise a Repositories that cannot be called.
type nothingRepositories struct{ artifactsapi.Repositories }

// localRepositories answers every key with a local repository.
type localRepositories struct{ artifactsapi.Repositories }

func (localRepositories) ProjectRepository(_ context.Context, key string) (artifactsapi.ProjectRepository, error) {
	return artifactsapi.ProjectRepository{Key: key, Class: repo.Local}, nil
}

func TestUnitNewRefusesMissingDepsAndDoesNoIO(t *testing.T) {
	if _, err := New(Deps{Repositories: nothingRepositories{}}); !errors.Is(err, errNoStore) {
		t.Fatalf("New without a store = %v", err)
	}
	if _, err := New(Deps{Store: nothingStore{}}); !errors.Is(err, errNoRepositories) {
		t.Fatalf("New without repositories = %v", err)
	}
	m, err := New(Deps{Store: nothingStore{}, Repositories: nothingRepositories{}})
	if err != nil {
		t.Fatal(err)
	}
	if m.API().Reader == nil {
		t.Fatal("the module publishes no reader")
	}
	// The adapter the router mounts is the module's, and serves the
	// version without a store.
	got, err := m.HTTP().GetEvidenceServiceVersion(t.Context(), evidencegen.GetEvidenceServiceVersionRequestObject{})
	if err != nil || got != evidencegen.GetEvidenceServiceVersion200TextResponse(evidencehttp.ServiceVersion) {
		t.Fatalf("version through the module = %v, %v", got, err)
	}
}

// heldFiles is evidence files whose every path holds content with the
// digest "d1".
type heldFiles struct{ artifactsapi.EvidenceFiles }

func (heldFiles) CurrentDigests(_ context.Context, _ string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range paths {
		out[p] = "d1"
	}
	return out, nil
}

// Locate finds the file at any path of any repository.
func (heldFiles) Locate(_ context.Context, repository, path string) (artifactsapi.EvidenceSubject, error) {
	return artifactsapi.EvidenceSubject{Repository: repository, Path: path, SHA256: "d1"}, nil
}

// oneVersion is a package index in which every file belongs to app 1.0.
type oneVersion struct{ artifactsapi.PackageIndex }

func (oneVersion) VersionsOfFile(context.Context, string, string) ([]artifactsapi.IndexVersion, error) {
	return []artifactsapi.IndexVersion{{Package: artifactsapi.IndexPackage{Name: "app"}, Version: "1.0"}}, nil
}

// TestUnitModuleBindsItsStoreAndAccess: the published reader reads the
// module's store as the caller in the context, over the evidence files and
// the package index the module was given, and the authority asks the
// access contracts the module was given. Without evidence files the
// reader shows no record, and without a package index it names no subject.
func TestUnitModuleBindsItsStoreAndAccess(t *testing.T) {
	st := evinmem.New(memtx.New())
	asked := 0
	m, err := New(Deps{
		Store: st, Repositories: localRepositories{}, Files: heldFiles{}, Packages: oneVersion{},
		Access: accessapi.API{
			Authenticator: &accessapitest.Authenticator{},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				asked++
				return &accessapitest.Decider{}, nil
			}},
			Projects: &accessapitest.Projects{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EvidenceRecords().Create(t.Context(), evidenceapi.Evidence{
		ID: "ev", Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: "a.bin", SHA256: "d1"},
	}); err != nil {
		t.Fatal(err)
	}
	admin := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "admin"}, &accessapitest.Decider{Admin: true})
	if e, err := m.API().Reader.ByID(admin, "ev", false); err != nil || e.ID != "ev" || e.Subject.Name != "app" || e.Subject.Version != "1.0" {
		t.Fatalf("the reader over the module's store = %+v, %v", e, err)
	}
	// A reserved entity type is resolved through the same files.
	if n, err := m.API().Reader.Count(admin, evidenceapi.Query{
		EntityType: "artifact", EntityID: "a.bin", Repository: "libs-local",
	}); err != nil || n != 1 {
		t.Fatalf("the reader finds %d records of the artifact, %v", n, err)
	}
	unnamed, err := New(Deps{Store: st, Repositories: localRepositories{}, Files: heldFiles{}})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := unnamed.API().Reader.ByID(admin, "ev", false); err != nil || e.Subject.Name != "" || e.Subject.Version != "" {
		t.Fatalf("the reader of a module without a package index = %+v, %v", e, err)
	}
	fileless, err := New(Deps{Store: st, Repositories: localRepositories{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fileless.API().Reader.ByID(admin, "ev", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the reader of a module without evidence files = %v, want not found", err)
	}
	if n, err := fileless.API().Reader.Count(admin, evidenceapi.Query{}); err != nil || n != 0 {
		t.Fatalf("the reader of a module without evidence files counts %d, %v", n, err)
	}
	// The current evaluation holds nothing, whatever the request's decider.
	err = m.Authority().AllowCurrent(admin, accessapi.ResourceArtifact,
		accessapi.Repo{Key: "libs-local", Class: "local"}, "a.bin", authority.Read)
	if !errors.Is(err, kernel.ErrForbidden) || asked != 1 {
		t.Fatalf("AllowCurrent = %v after %d evaluations, want forbidden after one", err, asked)
	}
}

// nothingFiles is evidence files that cannot be called.
type nothingFiles struct{ artifactsapi.EvidenceFiles }

// nothingLeads and nothingBuilds are likewise the two ports a prepare asks.
type nothingLeads struct{ artifactsapi.LeadFiles }

type nothingBuilds struct{ artifactsapi.BuildSubjects }

// nothingKeys is likewise trusted keys that cannot be called.
type nothingKeys struct{ accessapi.TrustedKeys }

// TestUnitModuleServesWritesOnlyOverFiles: the operations that store a file
// are served where the module was given the evidence files and nowhere
// else, with the node's role, the clock, the trusted keys, the trust roots
// and the signer rules it was given; without trusted keys the judge has
// none, never a nil contract it would call.
func TestUnitModuleServesWritesOnlyOverFiles(t *testing.T) {
	base := Deps{Store: nothingStore{}, Repositories: nothingRepositories{}}
	m, err := New(base)
	if err != nil || m.HTTP().Service != nil {
		t.Fatalf("a module without files serves writes: %+v, %v", m.HTTP().Service, err)
	}
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	withFiles := base
	withFiles.Files, withFiles.EdgeRole, withFiles.Now = nothingFiles{}, true, func() time.Time { return at }
	m, err = New(withFiles)
	if err != nil {
		t.Fatal(err)
	}
	svc := m.HTTP().Service
	if svc == nil || svc.Files == nil || !svc.EdgeRole || !svc.Now().Equal(at) || svc.Judge.Keys != nil || svc.Reader == nil ||
		svc.Leads != nil || svc.Builds != nil || svc.Packages != nil {
		t.Fatalf("the service over files = %+v", svc)
	}
	withFiles.Leads, withFiles.Builds, withFiles.Packages = nothingLeads{}, nothingBuilds{}, oneVersion{}
	if m, err = New(
		withFiles,
	); err != nil || m.HTTP().Service.Packages != (oneVersion{}) || m.HTTP().Service.Leads != (nothingLeads{}) ||
		m.HTTP().Service.Builds != (nothingBuilds{}) {
		t.Fatalf("the service of a module with lead files and build subjects lacks one, or the package index: %v", err)
	}
	withFiles.Access.TrustedKeys = nothingKeys{}
	if m, err = New(withFiles); err != nil || m.HTTP().Service.Judge.Keys == nil {
		t.Fatalf("the judge of a module with trusted keys has none: %v", err)
	}
	// The trust the judge of a bundle is given is the trust app read at
	// start: without it no root is configured and no signer is named.
	if j := m.HTTP().Service.Judge; j.Roots != nil {
		t.Fatal("the judge of a module without trust roots has some")
	} else if _, ok := j.Signers.Match(attesttest.Issuer, attesttest.Subject); ok {
		t.Fatal("the judge of a module without signer rules trusts a signer")
	}
	roots, err := attest.LoadRoots(attesttest.NewAuthority("trusted", false).RootJSON(nil, attesttest.NewServices().TSA()))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := verify.NewSigners([]verify.SignerRule{{Name: "builder", Issuer: attesttest.Issuer, Subject: attesttest.Subject}})
	if err != nil {
		t.Fatal(err)
	}
	withFiles.TrustRoots, withFiles.TrustedSigners = roots, rules
	if m, err = New(withFiles); err != nil {
		t.Fatal(err)
	}
	j := m.HTTP().Service.Judge
	if rule, _ := j.Signers.Match(attesttest.Issuer, attesttest.Subject); j.Roots != roots || rule != "builder" || j.Keys == nil {
		t.Fatalf("the judge of a module with roots and rules = %+v", j)
	}
}

// noBundles is release bundle versions that cannot be asked.
type noBundles struct{ evidenceapi.BundleVersions }

// TestUnitModuleBundlesAndRecorder: the module publishes a recorder over
// its evidence files and hands the registered release bundles to its
// service; a module without files has neither, and the registration is no
// fault.
func TestUnitModuleBundlesAndRecorder(t *testing.T) {
	deps := Deps{Store: nothingStore{}, Repositories: nothingRepositories{}}
	m, err := New(deps)
	if err != nil {
		t.Fatal(err)
	}
	m.RegisterBundleVersions(noBundles{})
	if m.API().Recorder != nil || m.HTTP().Service != nil {
		t.Fatalf("a module without files publishes %+v", m.API())
	}
	deps.Files = nothingFiles{}
	if m, err = New(deps); err != nil {
		t.Fatal(err)
	}
	if m.API().Recorder == nil || m.HTTP().Service.Bundles != nil {
		t.Fatalf("a module over files publishes %+v", m.API())
	}
	m.RegisterBundleVersions(noBundles{})
	if m.HTTP().Service.Bundles != (noBundles{}) {
		t.Fatal("the registered release bundles are not the service's")
	}
}

// heardBus records the subscriptions it is asked for.
type heardBus struct {
	subscribed []string
	fail       error
}

func (b *heardBus) Subscribe(topic, consumer string, _ events.Handler) error {
	b.subscribed = append(b.subscribed, topic+" as "+consumer)
	return b.fail
}

// TestUnitModuleSubscribesOnlyOverFiles: the consumer of evidence file
// events is registered where the module was given the evidence files,
// under the name its position is stored by, and nowhere else: a module
// without files has no record a file could lead.
func TestUnitModuleSubscribesOnlyOverFiles(t *testing.T) {
	base := Deps{Store: nothingStore{}, Repositories: nothingRepositories{}}
	m, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	bus := &heardBus{}
	if err := m.Subscribe(bus); err != nil || len(bus.subscribed) != 0 {
		t.Fatalf("a module without files subscribed %q, %v", bus.subscribed, err)
	}
	base.Files = nothingFiles{}
	if m, err = New(base); err != nil {
		t.Fatal(err)
	}
	if err := m.Subscribe(bus); err != nil || len(bus.subscribed) != 1 ||
		bus.subscribed[0] != artifactsapi.EvidenceFileChanged+" as evidence.lifecycle" {
		t.Fatalf("a module over files subscribed %q, %v", bus.subscribed, err)
	}
	if err := m.Subscribe(&heardBus{fail: errors.New("frozen")}); err == nil {
		t.Fatal("a bus that refuses the subscription was not reported")
	}
}

// queueStore is a work queue's store that is never called: registering a
// handler reads and writes nothing.
type queueStore struct{ work.Store }

func (queueStore) WorkQueue() work.WorkQueue { return nil }

// TestUnitModuleRegistersTheJudgement: the handler that judges the
// documents federated members sent is registered where the module was
// given the evidence files, once, under the kind its queued work is stored
// by; a module without files has nothing to judge, and one with files
// needs the queue.
func TestUnitModuleRegistersTheJudgement(t *testing.T) {
	queue, err := work.New(queueStore{}, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	base := Deps{Store: nothingStore{}, Repositories: nothingRepositories{}}
	m, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(nil); err != nil {
		t.Fatalf("a module without files and without a queue: %v", err)
	}
	if err := m.RegisterWork(queue); err != nil {
		t.Fatalf("a module without files: %v", err)
	}
	// With the queue as a dependency too, which the consumer enqueues on.
	base.Files, base.Work = nothingFiles{}, queue
	if m, err = New(base); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(nil); !errors.Is(err, errNoQueue) {
		t.Fatalf("a module over files without a queue: %v", err)
	}
	// The module without files registered nothing, so this is the first.
	if err := m.RegisterWork(queue); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(queue); !errors.Is(err, work.ErrDuplicateHandler) {
		t.Fatalf("a second registration of the kind: %v", err)
	}
	if got := m.reconciler().Work; got != lifecycle.Enqueuer(queue) {
		t.Fatalf("the consumer asks %v, want the module's queue", got)
	}
	base.Work = nil
	if m, err = New(base); err != nil {
		t.Fatal(err)
	}
	if got := m.reconciler().Work; got != nil {
		t.Fatalf("a module without a queue gives its consumer %v, want none", got)
	}
	if err := m.Subscribe(&heardBus{}); err != nil {
		t.Fatal(err)
	}
}
