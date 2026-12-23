package retention

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ArchiveRuns supplies archive admission, cooperative stop and durable run
// projections. It shares the project guard used by policy administration
// and artifact publication.
func (m *Module) ArchiveRuns() archive.Runs {
	d := m.deps
	store, _ := d.Store.(port.ArchiveRunPersistence)
	s := archive.Runs{
		Store: store, Queue: d.Store.WorkQueue(),
		Selection: m.ArchiveSelection(), Move: m.MoveArchive, Repositories: d.Repositories,
		Authorize: d.archiveRunAuthority, ColdAvailable: d.ColdBlobs != nil,
	}
	if restores, ok := d.Store.(interface {
		ArchiveRestore() port.ArchiveRestoreStore
	}); ok {
		s.Restores = restores.ArchiveRestore()
	}
	if d.Access.Projects != nil {
		s.Guard = d.Access.Projects.Guard
		s.ProjectIncarnation = d.Access.Projects.Incarnation
	}
	return s
}

func (d Deps) archiveRunAuthority(ctx context.Context, reference *kernel.CredentialReference) (archive.RunAuthority, error) {
	a, err := d.callers().ArchiveRun(ctx, reference)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller rule's errors are the service's; a wrap would change their text
	}
	return a, nil
}
