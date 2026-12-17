package retention

import (
	"context"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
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
	p, err := archiveRunPrincipal(ctx, reference)
	if err != nil {
		return nil, err
	}
	a, err := d.currentAuthority(ctx, p)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func archiveRunPrincipal(ctx context.Context, reference *kernel.CredentialReference) (kernel.Principal, error) {
	if reference == nil {
		p, err := kernel.RequireAuthenticated(ctx)
		if err != nil {
			return kernel.Principal{}, fmt.Errorf("archive run caller: %w", err)
		}
		return p, nil
	}
	if err := model.ValidateArchiveCredential(*reference); err != nil {
		return kernel.Principal{}, fmt.Errorf("restore archive run caller: %w", err)
	}
	return reference.Principal(), nil
}

func (p policy) TokenExpiration() time.Time { return p.principal.TokenExpires }

func (p policy) CanRead(r artifactsapi.ProjectRepository, path string) bool {
	return p.decider.Allows(accessapi.ResourceArtifact, accessapi.Repo{Key: r.Key, Class: string(r.Class)}, path, accessapi.ActionRead)
}

func (p policy) CanDelete(r artifactsapi.ProjectRepository, path string) bool {
	return p.decider.Allows(accessapi.ResourceArtifact, accessapi.Repo{Key: r.Key, Class: string(r.Class)}, path, accessapi.ActionDelete)
}
