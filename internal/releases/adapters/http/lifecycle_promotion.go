package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

const (
	// promotionPrefix is what the repository path of the promotions by a
	// file follows.
	promotionPrefix = "/lifecycle/api/v2/promotion/"
	// promotionsLimit is the limit of a promotion list that names none.
	promotionsLimit = 1000
	// appTrustPromotion is the authorisation type P25 builds.
	appTrustPromotion = "app_trust_authorized_promotion"
)

// The refusals of a promotion's form and of the promotion reads (research
// 47, "Promotion"). JFrog answers an operation that is none with 500; the
// text is kept and the status is the one of a bad request.
var (
	errNoStage           = apierror.New(http.StatusBadRequest, "Parameter stage must be provided")
	errBadAuthorization  = badRequest("Supported value for 'promotionAuthorizationType' are: {undefined, app_trust_authorized_promotion}")
	errAppTrustPromotion = apierror.New(http.StatusBadRequest, "AppTrust authorized promotions are not supported yet (planned for P25)")
	errPromotionOrder    = badRequest("Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage, release_bundle_version}")
	errVersionPromotions = badRequest("Supported values for the 'order_by' parameter include {created, created_millis, created_by, environment, stage}")
	errPositiveLimit     = badRequest("limit must be a positive number")
	// errNotANumber answers a creation time that is not a number: the
	// route's own 404, before any record is looked for.
	errNotANumber = apierror.New(http.StatusNotFound, "Not Found")
)

// promotionWords are the first segments of the promotion operations the
// generated server routes. The promotions by a file take any path, so a
// request that starts with one of these and matches none of those
// operations is not asked about a repository of that name.
var promotionWords = map[string]bool{
	"records": true, "statuses": true, "rollback": true, "release-bundles-by-environment": true,
}

// RegisterRoutes mounts the one Lifecycle operation whose path parameter
// spans segments, which the generated server cannot route (decision 0002),
// at the {param} and the wildcard form of its path.
func (a LifecycleAPI) RegisterRoutes(r chi.Router) {
	for _, p := range httpkit.ChiPatterns(promotionPrefix + "{repositoryPath}") {
		r.Get(p, a.GetPromotionsByArtifact)
	}
}

// refused maps the error of a promotion operation to its answer. A missing
// permission is 401 for a request without a user, anonymous included, and
// the refusal itself for a user, the split every other route makes.
func (a LifecycleAPI) refused(ctx context.Context, err error) error {
	if errors.Is(err, kernel.ErrForbidden) {
		if _, authErr := kernel.RequireAuthenticated(ctx); authErr != nil {
			return authErr //nolint:wrapcheck // the typed refusal carries its status
		}
	}
	return apiError(ctx, err)
}

// promoteRequest checks the form of a promotion, in the order a client
// sees the refusals in, and returns the request the service takes. Nothing
// has been read or written when it refuses. The overwrite strategy is not
// checked here: a value that is none is refused with a record, which only
// the service can write.
func (a LifecycleAPI) promoteRequest(req lifecyclegen.CreatePromotionRequestObject) (lifecycle.PromoteRequest, error) {
	body, params := req.Body, req.Params
	if body == nil {
		return lifecycle.PromoteRequest{}, errMalformedJSON
	}
	operation := model.PromotionCopy
	if params.Operation != nil && *params.Operation != "" {
		operation = string(*params.Operation)
	}
	if operation != model.PromotionCopy && operation != model.PromotionMove {
		return lifecycle.PromoteRequest{}, apierror.New(http.StatusBadRequest, "Invalid promotion operation type: "+operation)
	}
	switch httpkit.Deref(body.PromotionAuthorizationType) {
	case "", "undefined":
	case appTrustPromotion:
		return lifecycle.PromoteRequest{}, errAppTrustPromotion
	default:
		return lifecycle.PromoteRequest{}, errBadAuthorization
	}
	stage := httpkit.Deref(body.Stage)
	if stage == "" {
		stage = httpkit.Deref(body.Environment)
	}
	if stage == "" {
		return lifecycle.PromoteRequest{}, errNoStage
	}
	repository, _ := a.scope(params.Project, params.RepositoryKey)
	in := lifecycle.PromoteRequest{
		Key:   model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version},
		Stage: stage, Operation: operation,
		OverwriteStrategy:    string(httpkit.Deref(body.OverwriteStrategy)),
		KeyName:              httpkit.Deref(params.XJFrogSigningKeyName),
		IncludedRepositories: httpkit.Deref(body.IncludedRepositoryKeys),
		ExcludedRepositories: httpkit.Deref(body.ExcludedRepositoryKeys),
		IncludedSourcePaths:  httpkit.Deref(body.IncludedSourcePaths),
		ExcludedSourcePaths:  httpkit.Deref(body.ExcludedSourcePaths),
		Sync:                 params.Async != nil && !*params.Async,
	}
	for _, p := range httpkit.Deref(body.ArtifactAdditionalProperties) {
		in.Properties = append(in.Properties, model.Property{Key: httpkit.Deref(p.Key), Values: httpkit.Deref(p.Values)})
	}
	return in, nil
}

// promoteResponse is the captured body of a promotion: every member is
// present, the lists empty and the source stage "" when there is none.
func promoteResponse(p model.Promotion) lifecyclegen.PromoteBundleResponse {
	created, millis := p.Created.UTC().Format(createdLayout), p.Created.UnixMilli()
	included := append([]string{}, p.IncludedRepositories...)
	excluded := append([]string{}, p.ExcludedRepositories...)
	properties := make([]lifecyclegen.BundleItemProperty, 0, len(p.Properties))
	for _, prop := range p.Properties {
		values := append([]string{}, prop.Values...)
		properties = append(properties, lifecyclegen.BundleItemProperty{Key: &prop.Key, Values: &values})
	}
	return lifecyclegen.PromoteBundleResponse{
		RepositoryKey: &p.Key.Repository, ReleaseBundleName: &p.Key.Name, ReleaseBundleVersion: &p.Key.Version,
		Environment: &p.Stage, Stage: &p.Stage, IncludedRepositoryKeys: &included, ExcludedRepositoryKeys: &excluded,
		ArtifactAdditionalProperties: &properties, Created: &created, CreatedMillis: &millis,
		SourceEnvironment: &p.SourceStage,
	}
}

// CreatePromotion promotes a version to a stage: 201 once its files are
// placed when the request waits, and 200 once the promotion is recorded
// when it does not.
func (a LifecycleAPI) CreatePromotion(
	ctx context.Context, req lifecyclegen.CreatePromotionRequestObject,
) (lifecyclegen.CreatePromotionResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	in, err := a.promoteRequest(req)
	if err != nil {
		return nil, err
	}
	p, err := a.Promotions.Promote(ctx, in)
	if err != nil {
		return nil, a.refused(ctx, err)
	}
	if in.Sync {
		return lifecyclegen.CreatePromotion201JSONResponse(promoteResponse(p)), nil
	}
	return lifecyclegen.CreatePromotion200JSONResponse(promoteResponse(p)), nil
}

// promotionOrder reads the order_by of a promotion list. created_millis
// orders as created does and stage as environment; the version is an order
// of the list of a name alone, and each list names its own orders in its
// refusal, both as captured.
func promotionOrder(orderBy *string, byVersion bool) (string, error) {
	switch order := httpkit.Deref(orderBy); {
	case order == "":
		return "", nil
	case order == "created" || order == "created_millis":
		return port.OrderCreated, nil
	case order == "created_by":
		return port.OrderCreatedBy, nil
	case order == "environment" || order == "stage":
		return port.OrderEnvironment, nil
	case order == port.OrderVersion && !byVersion:
		return port.OrderVersion, nil
	case byVersion:
		return "", errVersionPromotions
	}
	return "", errPromotionOrder
}

// promotionSummary is one promotion of a promotion list. The scan status
// is left out: nothing scans a promotion (decision 77).
func promotionSummary(p model.Promotion, withMessages bool) lifecyclegen.PromotionSummary {
	status, created, millis := string(p.Status), p.Created.UTC().Format(createdLayout), p.Created.UnixMilli()
	out := lifecyclegen.PromotionSummary{
		Status: &status, RepositoryKey: &p.Key.Repository, ReleaseBundleName: &p.Key.Name,
		ReleaseBundleVersion: &p.Key.Version, Environment: &p.Stage, Stage: &p.Stage,
		SourceEnvironment: &p.SourceStage, ServiceId: &p.ServiceID, CreatedBy: &p.CreatedBy,
		Created: &created, CreatedMillis: &millis,
	}
	if withMessages && len(p.Messages) > 0 {
		out.Messages = eventMessages(p.Messages)
	}
	return out
}

func eventMessages(texts []string) *[]lifecyclegen.EventMessage {
	messages := make([]lifecyclegen.EventMessage, 0, len(texts))
	for _, text := range texts {
		messages = append(messages, lifecyclegen.EventMessage{Text: &text})
	}
	return &messages
}

// promotions answers the two promotion lists. The form is checked before
// the permission, as on the version lists.
func (a LifecycleAPI) promotions(
	ctx context.Context, q lifecycle.PromotionQuery, filterBy, orderBy, include *string, asc *bool, offset, limit *int,
) (lifecyclegen.PromotionList, error) {
	if a.Promotions == nil {
		return lifecyclegen.PromotionList{}, apierror.ErrNotImplemented
	}
	var err error
	if q.OrderBy, err = promotionOrder(orderBy, q.Version != ""); err != nil {
		return lifecyclegen.PromotionList{}, err
	}
	if q.Window, err = window(offset, limit, promotionsLimit); err != nil {
		return lifecyclegen.PromotionList{}, err
	}
	q.Prefix, q.Asc = prefix(filterBy), httpkit.Deref(asc)
	page, total, err := a.Promotions.Promotions(ctx, q)
	if err != nil {
		return lifecyclegen.PromotionList{}, a.refused(ctx, err)
	}
	withMessages := false
	for _, part := range listOf(httpkit.Deref(include)) {
		withMessages = withMessages || part == "messages"
	}
	entries := make([]lifecyclegen.PromotionSummary, 0, len(page))
	for _, p := range page {
		entries = append(entries, promotionSummary(p, withMessages))
	}
	return lifecyclegen.PromotionList{Promotions: &entries, Total: &total, Limit: &q.Limit, Offset: &q.Offset}, nil
}

// GetPromotions lists the promotions of every version of one name, newest
// first unless the request orders them otherwise. A name without a
// promotion is an empty list.
func (a LifecycleAPI) GetPromotions(
	ctx context.Context, req lifecyclegen.GetPromotionsRequestObject,
) (lifecyclegen.GetPromotionsResponseObject, error) {
	p := req.Params
	repository, _ := a.scope(p.Project, p.RepositoryKey)
	out, err := a.promotions(ctx, lifecycle.PromotionQuery{Repository: repository, Name: req.Name},
		p.FilterBy, (*string)(p.OrderBy), p.Include, p.OrderAsc, p.Offset, p.Limit)
	if err != nil {
		return nil, err
	}
	return lifecyclegen.GetPromotions200JSONResponse(out), nil
}

// GetPromotionsByVersion lists the promotions of one version.
func (a LifecycleAPI) GetPromotionsByVersion(
	ctx context.Context, req lifecyclegen.GetPromotionsByVersionRequestObject,
) (lifecyclegen.GetPromotionsByVersionResponseObject, error) {
	p := req.Params
	repository, _ := a.scope(p.Project, p.RepositoryKey)
	out, err := a.promotions(ctx, lifecycle.PromotionQuery{Repository: repository, Name: req.Name, Version: req.Version},
		p.FilterBy, (*string)(p.OrderBy), p.Include, p.OrderAsc, p.Offset, p.Limit)
	if err != nil {
		return nil, err
	}
	return lifecyclegen.GetPromotionsByVersion200JSONResponse(out), nil
}

// promotionOf reads the promotion a path names, for the two reads of one.
// Read on the bundle is asked before the creation time is looked at, so a
// caller without it learns nothing from the time's form either.
func (a LifecycleAPI) promotionOf(
	ctx context.Context, k model.VersionKey, created string,
	read func(context.Context, model.VersionKey, time.Time) (model.Promotion, error),
) (model.Promotion, error) {
	if err := a.allow(ctx, k, authority.Read); err != nil {
		return model.Promotion{}, apiError(ctx, err)
	}
	millis, err := strconv.ParseInt(created, 10, 64)
	if err != nil {
		return model.Promotion{}, errNotANumber
	}
	p, err := read(ctx, k, time.UnixMilli(millis).UTC())
	return p, a.refused(ctx, err)
}

// GetPromotionDetails returns one promotion with the target path of each
// file it lists. It takes no window, as captured.
func (a LifecycleAPI) GetPromotionDetails(
	ctx context.Context, req lifecyclegen.GetPromotionDetailsRequestObject,
) (lifecyclegen.GetPromotionDetailsResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	p, err := a.promotionOf(ctx, key, req.Created, a.Promotions.Promotion)
	if err != nil {
		return nil, err
	}
	files, err := a.Promotions.PromotedFiles(ctx, key, p.Created)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	artifacts := make([]lifecyclegen.BundleItemDescriptorModel, 0, len(files))
	for _, f := range files {
		artifacts = append(artifacts, lifecyclegen.BundleItemDescriptorModel{
			Path: httpkit.PtrTo(f.Repository + "/" + f.Path), Checksum: &f.SHA256, PackageType: &f.PackageType,
		})
	}
	created, millis := p.Created.UTC().Format(createdLayout), p.Created.UnixMilli()
	return lifecyclegen.GetPromotionDetails200JSONResponse{
		Environment: &p.Stage, Stage: &p.Stage, CreatedBy: &p.CreatedBy, Created: &created, CreatedMillis: &millis,
		Artifacts: &artifacts,
	}, nil
}

// GetPromotionStatus returns a promotion's status, with what it reported
// when it has any message.
func (a LifecycleAPI) GetPromotionStatus(
	ctx context.Context, req lifecyclegen.GetPromotionStatusRequestObject,
) (lifecyclegen.GetPromotionStatusResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	p, err := a.promotionOf(ctx, key, req.Created, a.Promotions.Status)
	if err != nil {
		return nil, err
	}
	status := string(p.Status)
	out := lifecyclegen.GetStatusResponse{Status: &status}
	if len(p.Messages) > 0 {
		out.Messages = eventMessages(p.Messages)
	}
	return lifecyclegen.GetPromotionStatus200JSONResponse(out), nil
}

// openWindow reads the offset and limit of a read that names no bundle: a
// limit below 1 is refused with its own captured text, and none is too
// large.
func openWindow(offset, limit *int) (port.Window, error) {
	w := port.Window{Offset: httpkit.Deref(offset), Limit: promotionsLimit}
	if limit != nil {
		w.Limit = *limit
	}
	switch {
	case w.Limit <= 0:
		return w, errPositiveLimit
	case w.Offset < 0:
		return w, errOffset
	}
	return w, nil
}

// projectOf is the project_key of an entry of the two reads that name no
// bundle: the project the request names, which chose the storing
// repository.
func projectOf(projectKey string) *string {
	if projectKey == "" {
		return httpkit.PtrTo(defaultProject)
	}
	return &projectKey
}

// GetBundlesByEnvironment lists the versions whose current stage is the
// one asked for, each with the promotion that put it there. It refuses no
// signed-in caller and lists what that caller may read. As captured, the
// answer is an object with no total, and its offset is the request's plus
// the number of entries returned.
func (a LifecycleAPI) GetBundlesByEnvironment(
	ctx context.Context, req lifecyclegen.GetBundlesByEnvironmentRequestObject,
) (lifecyclegen.GetBundlesByEnvironmentResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	w, err := openWindow(p.Offset, p.Limit)
	if err != nil {
		return nil, err
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the typed refusal carries its status
	}
	repository, project := a.scope(p.Project, nil)
	page, err := a.Promotions.ByStage(ctx, repository, req.Environment, httpkit.Deref(p.OrderAsc), w)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	entries := make([]lifecyclegen.BundleByEnvironmentSummary, 0, len(page))
	for _, pr := range page {
		created, millis := pr.Created.UTC().Format(createdLayout), pr.Created.UnixMilli()
		entries = append(entries, lifecyclegen.BundleByEnvironmentSummary{
			RepositoryKey: &pr.Key.Repository, ReleaseBundleName: &pr.Key.Name, ReleaseBundleVersion: &pr.Key.Version,
			Environment: &pr.Stage, Stage: &pr.Stage, Created: &created, CreatedMillis: &millis,
			CreatedBy: &pr.CreatedBy, ProjectKey: projectOf(project),
		})
	}
	return lifecyclegen.GetBundlesByEnvironment200JSONResponse{
		Promotions: &entries, Offset: httpkit.PtrTo(w.Offset + len(entries)),
	}, nil
}

// queryInt reads an integer query parameter, nil when it is absent; a
// value that is no integer is refused with bad.
func queryInt(r *http.Request, name string, bad error) (*int, error) {
	if !r.URL.Query().Has(name) {
		return nil, nil //nolint:nilnil // an absent parameter is no value and no error
	}
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return nil, bad
	}
	return &n, nil
}

// GetPromotionsByArtifact lists the promotions that list the file at the
// repository path the request's path ends in, under the rules of
// GetBundlesByEnvironment. The path is read decoded, so its escaped
// spelling, which routes to the {param} pattern, and the plain one, which
// routes to the wildcard, name the same file.
func (a LifecycleAPI) GetPromotionsByArtifact(w http.ResponseWriter, r *http.Request) {
	repositoryPath := strings.TrimPrefix(r.URL.Path, promotionPrefix)
	if first, _, _ := strings.Cut(repositoryPath, "/"); promotionWords[first] {
		http.NotFound(w, r)
		return
	}
	if a.Promotions == nil {
		httpkit.WriteErr(w, r, apierror.ErrNotImplemented)
		return
	}
	ctx := r.Context()
	offset, err := queryInt(r, "offset", errOffset)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	limit, err := queryInt(r, "limit", errPositiveLimit)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	win, err := openWindow(offset, limit)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	var projectParam *string
	if r.URL.Query().Has("project") {
		projectParam = httpkit.PtrTo(r.URL.Query().Get("project"))
	}
	repository, project := a.scope(projectParam, nil)
	page, err := a.Promotions.ByArtifact(ctx, repository, repositoryPath, win)
	if err != nil {
		httpkit.WriteErr(w, r, apiError(ctx, err))
		return
	}
	entries := make([]lifecyclegen.PromotionSummary, 0, len(page))
	for _, pr := range page {
		created, millis := pr.Created.UTC().Format(createdLayout), pr.Created.UnixMilli()
		entries = append(entries, lifecyclegen.PromotionSummary{
			RepositoryKey: &pr.Key.Repository, ReleaseBundleName: &pr.Key.Name, ReleaseBundleVersion: &pr.Key.Version,
			Environment: &pr.Stage, Stage: &pr.Stage, Created: &created, CreatedMillis: &millis,
			CreatedBy: &pr.CreatedBy, ProjectKey: projectOf(project),
		})
	}
	httpkit.WriteJSON(w, http.StatusOK, lifecyclegen.PromotionsByArtifactList{
		Promotions: &entries, Offset: httpkit.PtrTo(win.Offset + len(entries)),
	})
}
