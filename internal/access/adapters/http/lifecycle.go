package accesshttp

import (
	"context"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// The lifecycle of a project or of the installation
// (/access/api/v2/lifecycle; research 47, "Stages and lifecycle"), under the
// rules of the stage operations (stages.go) for access, bodies and errors.

func lifecycleWire(l stages.Lifecycle) accessgen.Lifecycle {
	category := func(c accessapi.StageCategory, envs ...model.Environment) accessgen.LifecycleCategory {
		// Present when empty, so that a reader of the promote category finds it.
		all := make([]accessgen.LifecycleStage, 0, len(envs))
		for _, e := range envs {
			all = append(all, accessgen.LifecycleStage{Name: new(e.Name), Scope: stageScope(e)})
		}
		return accessgen.LifecycleCategory{Category: new(accessgen.StageCategory(c)), Stages: &all}
	}
	out := accessgen.Lifecycle{
		ReleaseStage: new(l.Release.Name),
		Categories: &[]accessgen.LifecycleCategory{
			category(accessapi.StagePromote, l.Promote...),
			category(accessapi.StageRelease, l.Release),
		},
	}
	if l.ProjectKey != "" {
		out.ProjectKey = &l.ProjectKey
	}
	return out
}

// GetLifecycle returns the global lifecycle, or with project_key the
// project's (GET /access/api/v2/lifecycle).
func (s AccessService) GetLifecycle(
	ctx context.Context, req accessgen.GetLifecycleRequestObject,
) (accessgen.GetLifecycleResponseObject, error) {
	projectKey := httpkit.Deref(req.Params.ProjectKey)
	var out stages.Lifecycle
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		var err error
		out, err = svc.Lifecycle(ctx, projectKey)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if err != nil {
		return nil, s.stageError(ctx, "get lifecycle", projectKey, "", err)
	}
	return accessgen.GetLifecycle200JSONResponse(lifecycleWire(out)), nil
}

// UpdateLifecycle replaces the promote stages of a lifecycle (PATCH
// /access/api/v2/lifecycle). The query names the project; the project_key
// and categories of the body, which the Terraform provider sends along, are
// ignored.
func (s AccessService) UpdateLifecycle(
	ctx context.Context, req accessgen.UpdateLifecycleRequestObject,
) (accessgen.UpdateLifecycleResponseObject, error) {
	projectKey := httpkit.Deref(req.Params.ProjectKey)
	body := httpkit.Deref(req.Body)
	var out stages.Lifecycle
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		if body.PromoteStages == nil {
			return httpkit.BadRequestf("%s", errStageInput)
		}
		// The provider omits release_stage or sends it empty when its user set none.
		if release := httpkit.Deref(body.ReleaseStage); release != "" && !strings.EqualFold(release, accessapi.EnvironmentProd) {
			return httpkit.BadRequestf("Release stage `%s` can not be assigned; the release stage is `PROD`", release)
		}
		var err error
		out, err = svc.SetLifecycle(ctx, projectKey, *body.PromoteStages)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if err != nil {
		return nil, s.stageError(ctx, "update lifecycle", projectKey, "", err)
	}
	return accessgen.UpdateLifecycle200JSONResponse(lifecycleWire(out)), nil
}
