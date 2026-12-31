package accesshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Lifecycle stages (/access/api/v2/stages; research 47, "Stages and
// lifecycle"). Statuses and texts are the captured ones; those no capture
// shows are in the page's "Artifactweave choices".

const (
	stagesPath    = "/access/api/v2/stages"
	lifecyclePath = "/access/api/v2/lifecycle"
	// errStageInput is JFrog's answer to a body or a value it cannot read.
	errStageInput = "Error occurred when parsing the json input"
)

// stageName is the captured rule for a name given to a stage, narrower than
// the environment operations' (model.ValidEnvironmentName), with their limit
// of 32 characters.
var stageName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,31}$`)

// rewriteStageBody refuses a stage or lifecycle write whose body is not a JSON object, in
// JFrog's words. The generated decoder would refuse it first otherwise, in
// its own. Every other request passes unchanged.
func rewriteStageBody(r *http.Request) error {
	if !stageWrite(r.Method, r.URL.Path) {
		return nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("stages: read body: %w", err)
	}
	var doc map[string]json.RawMessage
	// A null decodes into a nil map without an error.
	if err := json.Unmarshal(b, &doc); err != nil || doc == nil {
		return httpkit.BadRequestf("%s", errStageInput)
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return nil
}

// stageWrite reports a stage or lifecycle operation that takes a body.
func stageWrite(method, path string) bool {
	if path == lifecyclePath {
		return method == http.MethodPatch
	}
	rest, ok := strings.CutPrefix(path, stagesPath)
	switch {
	case !ok:
		return false
	case rest == "":
		return method == http.MethodPost
	case !strings.HasPrefix(rest, "/"):
		return false
	}
	name, operation, nested := strings.Cut(rest[1:], "/")
	if nested {
		return name != "" && operation == "rename" && method == http.MethodPost
	}
	return name != "" && method == http.MethodPatch
}

// stageAccess runs fn for a caller who may administer the stages of
// projectKey, or for "" the global ones: the rule of the environment
// operations, reads included.
func (s AccessService) stageAccess(
	ctx context.Context, projectKey string, fn func(context.Context, stages.Service) error,
) error {
	if projectKey == "" {
		if err := httpkit.AdminOnly(ctx); err != nil {
			return err
		}
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	svc := stages.Service{
		Store: st, Repositories: s.deps.Repositories, GlobalLimit: s.deps.Settings.GlobalEnvironmentLimit,
	}
	if projectKey == "" {
		return fn(ctx, svc)
	}
	return s.projectAccess(ctx, projectKey, projectAdministrator,
		func(ctx context.Context, _ project.Service, _ projectCaller) error { return fn(ctx, svc) })
}

// checkStageCategory refuses the categories no caller can give. Any other
// value is one the server does not know, which JFrog reports as unreadable
// input.
func checkStageCategory(c accessapi.StageCategory) error {
	switch c {
	case accessapi.StagePromote, accessapi.StageNone:
		return nil
	case accessapi.StageCode, accessapi.StageRelease:
		return httpkit.BadRequestf("Stage category `%s` is not enabled", c)
	default:
		return httpkit.BadRequestf("%s", errStageInput)
	}
}

// checkStageName refuses a name that a stage of projectKey cannot be given.
func checkStageName(projectKey, name string) error {
	if !stageName.MatchString(name) {
		return badStageName(name)
	}
	if projectKey != "" && (!strings.HasPrefix(name, projectKey+"-") || len(name) == len(projectKey)+1) {
		return httpkit.BadRequestf(
			"Stage/Environment name must have project key as prefix : %s name: %s", projectKey, name)
	}
	return nil
}

func badStageName(name string) error {
	return httpkit.BadRequestf(
		"Stage/Environment name must start with a letter and contain letters, digits and `-` character. name: %s", name)
}

// stageError maps the errors of a stage operation. projectKey and name are
// what the request gave: for a create or a rename, the wanted name.
func (s AccessService) stageError(ctx context.Context, op, projectKey, name string, err error) error {
	var (
		globalUse        *roles.InUseError
		projectUse       *project.InUseError
		globalLimit      *roles.LimitError
		projectLimit     *project.LimitError
		globalLifecycle  *roles.InLifecycleError
		projectLifecycle *project.InLifecycleError
		unknown          *stages.UnknownStageError
		category         *stages.CategoryError
	)
	switch {
	case errors.As(err, &globalLifecycle):
		return stageInLifecycle(globalLifecycle.Environment)
	case errors.As(err, &projectLifecycle):
		return stageInLifecycle(projectLifecycle.Environment)
	case errors.As(err, &unknown):
		return apierror.New(http.StatusNotFound, fmt.Sprintf("Could not find stage `%s`", unknown.Name))
	case errors.As(err, &category):
		return httpkit.BadRequestf("Can not assign stage `%s` with type `%s` to lifecycle category `promote`",
			category.Name, category.Category)
	case errors.Is(err, stages.ErrRepeated):
		return httpkit.BadRequestf("Stages for category PROMOTE must be unique")
	case errors.As(err, &globalUse):
		return stageInUse(globalUse.Environment, globalUse.Repository, globalUse.Role)
	case errors.As(err, &projectUse):
		return stageInUse(projectUse.Environment, projectUse.Repository, projectUse.Role)
	case errors.As(err, &globalLimit):
		return stageLimit(globalLimit.Limit, globalLimit.Scope)
	case errors.As(err, &projectLimit):
		return stageLimit(projectLimit.Limit, projectLimit.Scope)
	case errors.Is(err, stages.ErrBuiltin):
		return httpkit.BadRequestf("Stage `%s` is built in and can not be modified", name)
	case errors.Is(err, stages.ErrNotFound):
		return apierror.New(http.StatusNotFound, "Stage/Environment not found: "+name)
	case errors.Is(err, project.ErrNotFound):
		// projectAccess finds the project before anything else runs, and the
		// stages service finds the stage before it calls the environment
		// services, so what is missing here is the project.
		return apierror.New(http.StatusNotFound, fmt.Sprintf("Could not find project `%s`", projectKey))
	case errors.Is(err, roles.ErrConflict), errors.Is(err, project.ErrConflict):
		return apierror.New(http.StatusConflict, fmt.Sprintf(
			"Could not insert/update stage/environment with name `%s`; stage/environment with the same name already exists", name))
	case errors.Is(err, roles.ErrInvalid), errors.Is(err, project.ErrInvalid):
		return badStageName(name)
	}
	var answer *apierror.Error
	if errors.As(err, &answer) {
		return err
	}
	return s.internalError(ctx, op, err)
}

func stageLimit(limit int, scope string) error {
	return httpkit.BadRequestf("at most %d %s environments may exist", limit, scope)
}

func stageInUse(stage, repository, role string) error {
	what, by := "repository", repository
	if role != "" {
		what, by = "role", role
	}
	return apierror.New(http.StatusConflict,
		fmt.Sprintf("Stage `%s` is assigned to %s `%s` and can not be deleted", stage, what, by))
}

// stageInLifecycle prints the stage's name where JFrog prints an internal
// identifier, which artifactweave has none of.
func stageInLifecycle(stage string) error {
	return apierror.New(http.StatusConflict,
		fmt.Sprintf("Stage `%s` is used in lifecycles and can not be modified", stage))
}

func stageScope(e model.Environment) *accessgen.StageScope {
	if e.ProjectKey != "" {
		return new(accessgen.StageScope("project"))
	}
	return new(accessgen.StageScope("global"))
}

func stageWire(v stages.Stage) accessgen.Stage {
	var projectKey *string
	if v.ProjectKey != "" {
		projectKey = &v.ProjectKey
	}
	// Both arrays are present when empty, as JFrog sends them.
	repositories := append([]string{}, v.Repositories...)
	lifecycles := append([]string{}, v.Lifecycles...)
	return accessgen.Stage{
		Name: &v.Name, Scope: stageScope(v.Environment), ProjectKey: projectKey,
		Category:     new(accessgen.StageCategory(v.Category)),
		Repositories: &repositories, TotalRepositoryCount: new(len(repositories)),
		UsedInLifecycles: &lifecycles,
		Created:          new(v.Created.UnixMilli()), Modified: new(v.Modified.UnixMilli()),
	}
}

// GetLifecycleStages lists the global stages, with a project those and its
// own (GET /access/api/v2/stages).
func (s AccessService) GetLifecycleStages(
	ctx context.Context, req accessgen.GetLifecycleStagesRequestObject,
) (accessgen.GetLifecycleStagesResponseObject, error) {
	projectKey := httpkit.Deref(req.Params.ProjectKey)
	out := accessgen.GetLifecycleStages200JSONResponse{}
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		f, err := stageFilter(req.Params)
		if err != nil {
			return err
		}
		all, err := svc.List(ctx, projectKey, f)
		if err != nil {
			return fmt.Errorf("list: %w", err)
		}
		for _, v := range all {
			out = append(out, stageWire(v))
		}
		return nil
	})
	if err != nil {
		return nil, s.stageError(ctx, "list stages", projectKey, "", err)
	}
	return out, nil
}

// stageFilter reads the list's filters. The binder takes any string for
// either, so a value outside the enums is refused here.
func stageFilter(p accessgen.GetLifecycleStagesParams) (stages.Filter, error) {
	var f stages.Filter
	switch httpkit.Deref(p.Scope) {
	case "":
	case "global":
		f.GlobalOnly = true
	case "project":
		f.ProjectOnly = true
	default:
		return f, httpkit.BadRequestf("%s", errStageInput)
	}
	f.Category = accessapi.StageCategory(httpkit.Deref(p.Category))
	switch f.Category {
	case "", accessapi.StagePromote, accessapi.StageRelease, accessapi.StageNone, accessapi.StageCode:
		return f, nil
	default:
		return f, httpkit.BadRequestf("%s", errStageInput)
	}
}

// CreateLifecycleStage creates a global stage, or with project_key in the
// body one of that project (POST /access/api/v2/stages). The read-only
// members, which the Terraform provider sends with zero values, are ignored.
func (s AccessService) CreateLifecycleStage(
	ctx context.Context, req accessgen.CreateLifecycleStageRequestObject,
) (accessgen.CreateLifecycleStageResponseObject, error) {
	body := httpkit.Deref(req.Body)
	projectKey := httpkit.Deref(body.ProjectKey)
	var out stages.Stage
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		category := accessapi.StagePromote
		if body.Category != nil {
			category = accessapi.StageCategory(*body.Category)
		}
		if err := checkStageCategory(category); err != nil {
			return err
		}
		if err := checkStageName(projectKey, body.Name); err != nil {
			return err
		}
		var err error
		out, err = svc.Create(ctx, projectKey, body.Name, category)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if err != nil {
		return nil, s.stageError(ctx, "create stage", projectKey, body.Name, err)
	}
	return accessgen.CreateLifecycleStage201JSONResponse(stageWire(out)), nil
}

// GetLifecycleStage returns one stage; a project's only with its project_key
// (GET /access/api/v2/stages/{stageName}).
func (s AccessService) GetLifecycleStage(
	ctx context.Context, req accessgen.GetLifecycleStageRequestObject,
) (accessgen.GetLifecycleStageResponseObject, error) {
	projectKey, name := httpkit.Deref(req.Params.ProjectKey), req.StageName
	var out stages.Stage
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		var err error
		out, err = svc.Stage(ctx, projectKey, name)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if err != nil {
		return nil, s.stageError(ctx, "get stage", projectKey, name, err)
	}
	return accessgen.GetLifecycleStage200JSONResponse(stageWire(out)), nil
}

// UpdateLifecycleStage changes a stage's category (PATCH
// /access/api/v2/stages/{stageName}).
func (s AccessService) UpdateLifecycleStage(
	ctx context.Context, req accessgen.UpdateLifecycleStageRequestObject,
) (accessgen.UpdateLifecycleStageResponseObject, error) {
	projectKey, name := httpkit.Deref(req.Params.ProjectKey), req.StageName
	body := httpkit.Deref(req.Body)
	var out stages.Stage
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		var category accessapi.StageCategory
		if body.Category != nil {
			category = accessapi.StageCategory(*body.Category)
			if err := checkStageCategory(category); err != nil {
				return err
			}
		}
		if given := httpkit.Deref(body.Name); given != "" && !strings.EqualFold(given, name) {
			return httpkit.BadRequestf(
				"Stage/Environment name can not be changed by an update. name: %s", given)
		}
		var err error
		out, err = svc.Update(ctx, projectKey, name, category)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if err != nil {
		return nil, s.stageError(ctx, "update stage", projectKey, name, err)
	}
	return accessgen.UpdateLifecycleStage200JSONResponse(stageWire(out)), nil
}

// RenameLifecycleStage renames a stage with every repository and role that
// names it (POST /access/api/v2/stages/{stageName}/rename).
func (s AccessService) RenameLifecycleStage(
	ctx context.Context, req accessgen.RenameLifecycleStageRequestObject,
) (accessgen.RenameLifecycleStageResponseObject, error) {
	projectKey, name := httpkit.Deref(req.Params.ProjectKey), req.StageName
	to := httpkit.Deref(req.Body).NewName
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		if err := checkStageName(projectKey, to); err != nil {
			return err
		}
		_, err := svc.Rename(ctx, projectKey, name, to)
		return err //nolint:wrapcheck // stageError reads the service's errors
	})
	if errors.Is(err, roles.ErrConflict) || errors.Is(err, project.ErrConflict) {
		// The taken name is the new one; every other refusal is about the old.
		name = to
	}
	if err != nil {
		return nil, s.stageError(ctx, "rename stage", projectKey, name, err)
	}
	return accessgen.RenameLifecycleStage200JSONResponse{Name: &to}, nil
}

// DeleteLifecycleStage removes a stage nothing names (DELETE
// /access/api/v2/stages/{stageName}).
func (s AccessService) DeleteLifecycleStage(
	ctx context.Context, req accessgen.DeleteLifecycleStageRequestObject,
) (accessgen.DeleteLifecycleStageResponseObject, error) {
	projectKey, name := httpkit.Deref(req.Params.ProjectKey), req.StageName
	err := s.stageAccess(ctx, projectKey, func(ctx context.Context, svc stages.Service) error {
		return svc.Delete(ctx, projectKey, name) //nolint:wrapcheck // stageError reads the service's errors
	})
	if errors.Is(err, stages.ErrNotFound) {
		return nil, apierror.New(http.StatusNotFound, fmt.Sprintf(
			"Could not delete stage/environment with name `%s`; stage/environment with the name does not exist", name))
	}
	if err != nil {
		return nil, s.stageError(ctx, "delete stage", projectKey, name, err)
	}
	return accessgen.DeleteLifecycleStage204Response{}, nil
}
