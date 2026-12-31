package retention

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	federationapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/caller"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// Store composes retention configuration and its durable schedule positions.
type Store interface {
	port.Store
	Schedules() schedule.Store
	WorkQueue() work.WorkQueue
}

// Deps supplies current access and repository ownership over the same store.
type Deps struct {
	Store        Store
	Access       accessapi.API
	Repositories artifactsapi.ProjectRepositoryLookup
	PackageIndex artifactsapi.PackageIndex
	ArchiveItems artifactsapi.ArchiveItemReader
	// ArchivedPackages searches the Smart Archiving manifest records.
	ArchivedPackages artifactsapi.ArchivedPackageSearch
	ItemRemoval      artifactsapi.ItemRemoval
	ArchiveMover     artifactsapi.ArchiveMover
	ArchiveRestorer  artifactsapi.ArchiveRestore
	Federation       federationapi.Cleanup
	// ColdBlobs is nil when the server has no configured archive tier.
	ColdBlobs blob.Store
	// NamespaceID reads the durable archive namespace independently of the tier.
	NamespaceID func(context.Context) (string, error)
	// Zone is the server's schedule timezone; empty means UTC.
	Zone string
}

var errNoStore = errors.New("retention: Deps.Store is required")

// Module owns package policy administration and execution. Report formatting
// retains CLN-05; archive/restore retain P16. Construction starts no worker.
type Module struct{ deps Deps }

// New constructs the module without starting a scheduler or doing any I/O.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	return &Module{deps: d}, nil
}

// NamespaceID reads the archive namespace established at startup.
func (m *Module) NamespaceID(ctx context.Context) (string, error) {
	if m.deps.NamespaceID == nil {
		return "", fmt.Errorf("archive namespace lookup unavailable: %w", kernel.ErrStore)
	}
	id, err := m.deps.NamespaceID(ctx)
	if err != nil {
		return "", fmt.Errorf("read archive namespace: %w", err)
	}
	if id == "" {
		return "", fmt.Errorf("archive namespace is uninitialized: %w", kernel.ErrStore)
	}
	return id, nil
}

// Policies supplies package configuration and the queued-generation fence.
func (m *Module) Policies() cleanup.Service { return m.PoliciesOf(model.CleanupPackage) }

// PoliciesOf supplies one item type's configuration and run admission. Until
// a release bundle or build binding supplies its Criteria, that service
// refuses every policy it is asked to store.
func (m *Module) PoliciesOf(itemType model.CleanupItemType) cleanup.Service {
	d := m.deps
	s := cleanup.Service{ItemType: itemType, Store: d.Store, Schedules: d.Store.Schedules(), Repositories: d.Repositories, Zone: d.Zone, Authorize: d.currentPolicy}
	s.Restore = d.restorePolicyCaller
	s.Work = d.Store.WorkQueue()
	s.PackageIndex = d.PackageIndex
	s.Federation = d.Federation
	if d.Access.Projects != nil {
		s.Guard, s.ProjectExists = d.Access.Projects.Guard, d.Access.Projects.Exists
		s.ProjectIncarnation = d.Access.Projects.Incarnation
		s.ProjectDisplayName = d.Access.Projects.DisplayName
	}
	return s
}

// MoveArchive binds a policy unit to this installation's archive namespace.
func (m *Module) MoveArchive(
	ctx context.Context, req artifactsapi.ArchiveRequest, skipTrashcan bool, checks artifactsapi.ArchiveChecks,
) (artifactsapi.ArchiveResult, error) {
	if m.deps.ColdBlobs == nil {
		return artifactsapi.ArchiveResult{}, artifactsapi.ErrColdTierUnavailable
	}
	if m.deps.ArchiveMover == nil {
		return artifactsapi.ArchiveResult{}, fmt.Errorf("archive mover unavailable: %w", kernel.ErrStore)
	}
	namespace, err := m.NamespaceID(ctx)
	if err != nil {
		return artifactsapi.ArchiveResult{}, err
	}
	req.Namespace = namespace
	result, err := m.deps.ArchiveMover.Move(ctx, req, skipTrashcan, checks)
	if err != nil {
		return artifactsapi.ArchiveResult{}, fmt.Errorf("move archive unit: %w", err)
	}
	return result, nil
}

// ArchivePolicies supplies archive configuration independently of the cold tier.
func (m *Module) ArchivePolicies() archive.Policies {
	d := m.deps
	s := archive.Policies{Store: d.Store, Zone: d.Zone, Authorize: d.currentArchiveAuthority}
	if _, ok := d.Store.(port.ArchiveRunPersistence); ok {
		s.Schedules = d.Store.Schedules()
	}
	if d.Access.Projects != nil {
		s.ProjectExists = d.Access.Projects.Exists
		s.ProjectIncarnation = d.Access.Projects.Incarnation
	}
	return s
}

// callers binds the caller rules to the access contracts and the store.
func (d Deps) callers() caller.Service {
	return caller.Service{
		Projects: d.Access.Projects, Authenticator: d.Access.Authenticator, Authorizer: d.Access.Authorizer,
		Store: d.Store,
	}
}

// currentArchiveAuthority, like currentPolicy and archiveRunAuthority, answers
// nil with an error: returning the core call directly would hand the service
// a non-nil interface that holds a zero Policy.
func (d Deps) currentArchiveAuthority(ctx context.Context) (archive.Authority, error) {
	authority, err := d.callers().Archive(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller rule's errors are the service's; a wrap would change their text
	}
	return authority, nil
}

// ArchiveSelection supplies the read-only candidate evaluator over the hot index.
func (m *Module) ArchiveSelection() archive.Selector {
	d := m.deps
	return archive.Selector{Tx: d.Store, Items: d.ArchiveItems, PackageIndex: d.PackageIndex}
}

// Executor binds normal artifact removal to durable cleanup state.
func (m *Module) Executor() (cleanup.Executor, error) {
	store, ok := m.deps.Store.(port.CleanupExecutionStore)
	if !ok || m.deps.ItemRemoval == nil || m.deps.PackageIndex == nil || m.deps.Access.Projects == nil || m.deps.Access.Authenticator == nil || m.deps.Access.Authorizer == nil {
		return cleanup.Executor{}, fmt.Errorf("cleanup execution contracts unavailable: %w", kernel.ErrStore)
	}
	// CLN-01b and CLN-02 add the release bundle and build subjects; until then
	// such a run fails with kernel.ErrStore, which REST cannot admit yet.
	subjects := map[model.CleanupItemType]cleanup.Subjects{}
	return cleanup.Executor{Store: store, Policies: m.Policies(), Removal: m.deps.ItemRemoval, Subjects: subjects}, nil
}

// RegisterWork binds the persisted run kind before the application starts its
// queue. It does not lease work or start a goroutine.
func (m *Module) RegisterWork(queue *work.Queue) error {
	if queue == nil {
		return fmt.Errorf("cleanup work queue unavailable: %w", kernel.ErrStore)
	}
	executor, err := m.Executor()
	if err != nil {
		return err
	}
	if err := queue.Handle(cleanup.WorkKind, executor.Execute); err != nil {
		return fmt.Errorf("register cleanup execution: %w", err)
	}
	if err := queue.Handle(archive.WorkKind, m.ArchiveRuns().Execute); err != nil {
		return fmt.Errorf("register archive execution: %w", err)
	}
	return nil
}

// ScheduleHandlers supplies the shared scheduler's cleanup admission handlers,
// one for each item type. The occurrence and run queue writes share its final lease fence.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	runs := m.ArchiveRuns()
	archiveHandler := func(ctx context.Context, trigger schedule.Trigger) error {
		if _, err := runs.ScheduledRun(ctx, trigger); err != nil {
			return fmt.Errorf("admit scheduled archive: %w", err)
		}
		return nil
	}
	handlers := map[string]schedule.Handler{
		archive.RetentionScheduleKind: archiveHandler,
		archive.SmartScheduleKind:     archiveHandler,
	}
	for _, itemType := range []model.CleanupItemType{model.CleanupPackage, model.CleanupBuild, model.CleanupReleaseBundle} {
		policies := m.PoliciesOf(itemType)
		handlers[cleanup.ScheduleKindOf(itemType)] = func(ctx context.Context, trigger schedule.Trigger) error {
			if _, err := policies.ScheduledRun(ctx, trigger); err != nil {
				return fmt.Errorf("admit scheduled %s cleanup: %w", itemType, err)
			}
			return nil
		}
	}
	return handlers
}

func (d Deps) currentPolicy(ctx context.Context) (cleanup.Policy, error) {
	authority, err := d.callers().Cleanup(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller rule's errors are the service's; a wrap would change their text
	}
	return authority, nil
}

func (d Deps) restorePolicyCaller(ctx context.Context, reference kernel.CredentialReference) (context.Context, error) {
	//nolint:wrapcheck // the caller rule's errors are the service's; a wrap would change their text
	return d.callers().RestoreCleanup(ctx, reference)
}
