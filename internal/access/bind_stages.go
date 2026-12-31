package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
)

var _ accessapi.Stages = stageReader{}

// stageReader answers other modules' questions about stages. Its service has
// no repositories: a published Stage names none.
type stageReader struct{ svc stages.Service }

func (b stageReader) Stage(ctx context.Context, project, name string) (accessapi.Stage, error) {
	e, err := b.svc.Find(ctx, project, name)
	if err != nil {
		return accessapi.Stage{}, err //nolint:wrapcheck // the service's errors are the contract's
	}
	return accessapi.Stage{
		Name: e.Name, ProjectKey: e.ProjectKey, Category: e.Category, Created: e.Created, Modified: e.Modified,
	}, nil
}
