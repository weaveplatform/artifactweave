package releaseshttp

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

const (
	// The default window of each list, as captured, and the largest any of
	// them takes.
	versionsLimit = 1000
	groupsLimit   = 10
	searchLimit   = 1000
	mostLimit     = 1000
)

// The refusals of a list's parameters, as captured. The search's missing
// file is the one without the "Bad request" form.
var (
	errLimitLow      = badRequest("The 'limit' parameter must be a positive number")
	errLimitHigh     = badRequest("The 'limit' parameter must be less than or equal to 1000")
	errOffset        = badRequest("The 'offset' parameter must be a positive number or zero")
	errVersionOrder  = badRequest("Supported values for the 'order_by' parameter include {created, created_by, release_bundle_version, promotion_created}")
	errGroupOrder    = badRequest("Supported values for the 'order_by' parameter include {release_bundle_name, release_bundle_version_latest, created}")
	errSearchOrder   = badRequest("Supported value for the 'order_by' parameter is {release_bundle_name, release_bundle_version}")
	errReleaseStatus = badRequest("Supported values for the 'release_status' parameter include {PRE_RELEASE, RELEASED, TRUSTED_RELEASE} (comma-separated values are allowed)")
	errBadEvent      = badRequest("Supported values for the 'event' parameter include {CREATED, PROMOTED, DISTRIBUTED, UPDATED, FINALIZED}")
	errBadOrigin     = badRequest("Supported value for the 'origin' parameter is {source, target}")
	errNoArtifact    = apierror.New(http.StatusBadRequest, "Either artifact_path or sha256 must be provided")
)

// window reads a list's offset and limit. Neither is corrected: a limit
// below 1 or above 1000 and an offset below 0 are refused, as captured. A
// request without a limit gets def.
func window(offset, limit *int, def int) (port.Window, error) {
	return windowUpTo(offset, limit, def, mostLimit)
}

// windowUpTo is window with the largest limit it takes; a most of 0 takes
// any. The record read is the one list that refuses no large limit, as
// captured.
func windowUpTo(offset, limit *int, def, most int) (port.Window, error) {
	w := port.Window{Offset: httpkit.Deref(offset), Limit: def}
	if limit != nil {
		w.Limit = *limit
		switch {
		case w.Limit <= 0:
			return w, errLimitLow
		case most > 0 && w.Limit > most:
			return w, errLimitHigh
		}
	}
	if w.Offset < 0 {
		return w, errOffset
	}
	return w, nil
}

// allowName asks Read on a bundle name for the request's caller, with the
// split of allow: 401 without a user, 403 for a user without it.
func (a LifecycleAPI) allowName(ctx context.Context, repository, name string) error {
	err := a.Authority.AllowName(ctx, repository, name, authority.Read)
	if err == nil {
		return nil
	}
	if _, authErr := kernel.RequireAuthenticated(ctx); authErr != nil {
		return authErr //nolint:wrapcheck // the typed refusal carries its status
	}
	return err //nolint:wrapcheck // as above
}

// allowScope is the check of a read that names no bundle: 401 without a
// user, and 403 for a user who may read none of the names the repository
// has. A repository without a name refuses no user.
func (a LifecycleAPI) allowScope(ctx context.Context, repository string) error {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return err //nolint:wrapcheck // the typed refusal carries its status
	}
	return a.Bundles.ScopeReadable(ctx, repository) //nolint:wrapcheck // mapped by apiError
}

// listOf reads a comma separated parameter: its values without the blanks
// around them, the empty ones left out.
func listOf(value string) []string {
	var out []string
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// releaseStatuses reads a release_status parameter: several values, in any
// case. A value JFrog does not have is refused; TRUSTED_RELEASE is one it
// has and no version here does, so it matches none.
func releaseStatuses(value string) ([]model.ReleaseStatus, error) {
	var out []model.ReleaseStatus
	for _, part := range listOf(value) {
		switch status := model.ReleaseStatus(strings.ToUpper(part)); status {
		case model.PreRelease, model.Released, "TRUSTED_RELEASE":
			out = append(out, status)
		default:
			return nil, errReleaseStatus
		}
	}
	return out, nil
}

// prefix reads a filter_by: the start a text must have. A "*" at its end
// is accepted and says nothing more, as captured.
func prefix(filterBy *string) string {
	return strings.TrimSuffix(httpkit.Deref(filterBy), "*")
}

// versionFilter reads the parameters that select and order the versions of
// one name, which the version list and the read of the latest version
// share. The refusal of an order names four of the orders; the semantic
// one is taken as well, and the name, which the page documents, is
// refused, both as captured.
func versionFilter(
	repository, name string, tag, releaseStatus, filterBy, orderBy *string, asc *bool,
) (port.VersionQuery, error) {
	q := port.VersionQuery{
		Repository: repository, Name: name, Tags: listOf(httpkit.Deref(tag)),
		Prefix: prefix(filterBy), Asc: httpkit.Deref(asc),
	}
	switch order := httpkit.Deref(orderBy); order {
	case "":
	case port.OrderCreated, port.OrderCreatedBy, port.OrderVersion, port.OrderSemver, port.OrderPromotionCreated:
		q.OrderBy = order
	default:
		return q, errVersionOrder
	}
	var err error
	q.ReleaseStatuses, err = releaseStatuses(httpkit.Deref(releaseStatus))
	return q, err
}

// versionSummary is one version of a version list. tag, and the three
// members of its current promotion, are present only when it has them.
func versionSummary(v model.Version) lifecyclegen.BundleVersionSummary {
	status, created, draft := string(v.Status), v.Created.UTC().Format(createdLayout), v.Draft()
	out := lifecyclegen.BundleVersionSummary{
		Status: &status, RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name,
		ReleaseBundleVersion: &v.Key.Version, ServiceId: &v.ServiceID, CreatedBy: &v.CreatedBy,
		Draft: &draft, Created: &created,
	}
	if v.ReleaseStatus != "" {
		out.ReleaseStatus = httpkit.PtrTo(string(v.ReleaseStatus))
	}
	if v.Tag != "" {
		out.Tag = &v.Tag
	}
	if v.CurrentStage != "" {
		out.CurrentEnvironment, out.CurrentStage = &v.CurrentStage, &v.CurrentStage
		out.CurrentPromotionCreated = httpkit.PtrTo(v.CurrentPromotion.UTC().Format(createdLayout))
	}
	return out
}

// GetBundleVersions lists the versions of one name, newest first unless
// the request orders them otherwise. Read on the name is asked first, and
// the list, its total and its window hold the versions the caller may
// read. A name without a version is an empty list.
func (a LifecycleAPI) GetBundleVersions(
	ctx context.Context, req lifecyclegen.GetBundleVersionsRequestObject,
) (lifecyclegen.GetBundleVersionsResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	repository, _ := a.scope(p.Project, p.RepositoryKey)
	q, err := versionFilter(repository, req.Name, p.Tag, p.ReleaseStatus, p.FilterBy, (*string)(p.OrderBy), p.OrderAsc)
	if err != nil {
		return nil, err
	}
	if q.Window, err = window(p.Offset, p.Limit, versionsLimit); err != nil {
		return nil, err
	}
	if err := a.allowName(ctx, repository, req.Name); err != nil {
		return nil, apiError(ctx, err)
	}
	versions, total, err := a.Bundles.List(ctx, q)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	var withPermissions, withMessages bool
	for _, part := range listOf(httpkit.Deref(p.Include)) {
		withPermissions = withPermissions || part == "permissions"
		withMessages = withMessages || part == "messages"
	}
	entries := make([]lifecyclegen.BundleVersionSummary, 0, len(versions))
	for _, v := range versions {
		entry := versionSummary(v)
		if withPermissions {
			may := a.Authority.Of(ctx, v.Key)
			entry.Permissions = &lifecyclegen.BundlePermissions{
				Create: &may.Create, Promote: &may.Promote, Distribute: &may.Distribute,
				Delete: &may.Delete, Annotate: &may.Annotate,
			}
		}
		if withMessages && len(v.Messages) > 0 {
			messages := make([]lifecyclegen.EventMessage, 0, len(v.Messages))
			for _, text := range v.Messages {
				messages = append(messages, lifecyclegen.EventMessage{Text: &text})
			}
			entry.Messages = &messages
		}
		entries = append(entries, entry)
	}
	// next_offset is documented and was not returned: it is left out.
	return lifecyclegen.GetBundleVersions200JSONResponse{
		ReleaseBundles: &entries, Total: &total, Limit: &q.Limit, Offset: &q.Offset,
	}, nil
}

// GetBundleNames lists the bundle names of one storing repository that the
// caller may read, each with the repository's project. draft is false for
// every one: a name that has only drafts is not listed, and the capture
// showed false for a name that had a draft beside a finished version.
func (a LifecycleAPI) GetBundleNames(
	ctx context.Context, req lifecyclegen.GetBundleNamesRequestObject,
) (lifecyclegen.GetBundleNamesResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	if err := a.allowScope(ctx, repository); err != nil {
		return nil, apiError(ctx, err)
	}
	names, err := a.Bundles.Names(ctx, repository)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	entries, draft := make([]lifecyclegen.BundleId, 0, len(names)), false
	if len(names) > 0 {
		project, projectName, err := a.Bundles.Project(ctx, repository)
		if err != nil {
			return nil, apiError(ctx, err)
		}
		for _, name := range names {
			entries = append(entries, lifecyclegen.BundleId{
				RepositoryKey: &repository, ReleaseBundleName: &name, Draft: &draft,
				ProjectKey: &project, ProjectName: &projectName,
			})
		}
	}
	return lifecyclegen.GetBundleNames200JSONResponse{ReleaseBundles: &entries}, nil
}

// eventTime reads a from or a to: a timestamp of RFC 3339, with or without
// a fraction of a second, or digits, the milliseconds since the epoch.
func eventTime(member string, value *string) (time.Time, error) {
	if value == nil || *value == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, *value); err == nil {
		return t, nil
	}
	if strings.Trim(*value, "0123456789") == "" {
		if ms, err := strconv.ParseInt(*value, 10, 64); err == nil {
			return time.UnixMilli(ms).UTC(), nil
		}
	}
	return time.Time{}, badRequest("Invalid '" + member + "': " + *value)
}

// groupQuery reads the parameters of the groups read.
func groupQuery(repository string, p lifecyclegen.GetBundleGroupsParams) (port.GroupQuery, error) {
	q := port.GroupQuery{Repository: repository, Prefix: prefix(p.FilterBy), Asc: httpkit.Deref(p.OrderAsc)}
	switch order := string(httpkit.Deref(p.OrderBy)); order {
	case "":
	case port.OrderCreated, port.OrderName, port.OrderLatestVersion:
		q.OrderBy = order
	default:
		return q, errGroupOrder
	}
	if event := httpkit.Deref(p.Event); event != "" {
		if !event.Valid() {
			return q, errBadEvent
		}
		q.Event = string(event)
	}
	var err error
	if q.From, err = eventTime("from", p.From); err != nil {
		return q, err
	}
	if q.To, err = eventTime("to", p.To); err != nil {
		return q, err
	}
	q.Window, err = window(p.Offset, p.Limit, groupsLimit)
	return q, err
}

// GetBundleGroups lists the bundle names of one storing repository that
// the caller may read, each with its latest version and its number of
// versions, by the latest version's creation time unless asked otherwise.
func (a LifecycleAPI) GetBundleGroups(
	ctx context.Context, req lifecyclegen.GetBundleGroupsRequestObject,
) (lifecyclegen.GetBundleGroupsResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	q, err := groupQuery(repository, req.Params)
	if err != nil {
		return nil, err
	}
	if err := a.allowScope(ctx, repository); err != nil {
		return nil, apiError(ctx, err)
	}
	groups, total, err := a.Bundles.Groups(ctx, q)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	entries := make([]lifecyclegen.BundleGroup, 0, len(groups))
	if len(groups) > 0 {
		project, projectName, err := a.Bundles.Project(ctx, repository)
		if err != nil {
			return nil, apiError(ctx, err)
		}
		for _, g := range groups {
			entries = append(entries, lifecyclegen.BundleGroup{
				RepositoryKey: &repository, ProjectKey: &project, ProjectName: &projectName,
				ServiceId: &g.ServiceID, Created: httpkit.PtrTo(g.Created.UTC().Format(createdLayout)),
				ReleaseBundleName: &g.Name, Draft: &g.Draft,
				ReleaseBundleVersionLatest: &g.LatestVersion, ReleaseBundleVersionsCount: &g.Versions,
			})
		}
	}
	return lifecyclegen.GetBundleGroups200JSONResponse{
		ReleaseBundles: &entries, Total: &total, Limit: &q.Limit, Offset: &q.Offset,
	}, nil
}

// searchOrder reads the order of a search by artifact. sort is a list of
// "<member>:asc" and "<member>:desc". A value of another form, and a value
// of that form with a member the search does not order by, are refused each
// in its captured words. order_by and order_asc give one member, ascending
// unless order_asc is false. sort wins over them, and with none of the
// three the order is the default.
func searchOrder(p lifecyclegen.GetBundlesByArtifactParams) ([]bundlev2.Ordering, error) {
	var order []bundlev2.Ordering
	for _, part := range listOf(httpkit.Deref(p.Sort)) {
		member, direction, _ := strings.Cut(part, ":")
		if direction != "asc" && direction != "desc" {
			return nil, apierror.New(http.StatusBadRequest, "Invalid order key/value: "+part)
		}
		if member != bundlev2.SortName && member != bundlev2.SortVersion {
			return nil, apierror.New(http.StatusBadRequest, "Invalid filter option: "+member)
		}
		order = append(order, bundlev2.Ordering{By: member, Asc: direction == "asc"})
	}
	by := string(httpkit.Deref(p.OrderBy))
	switch by {
	case "", bundlev2.SortName, bundlev2.SortVersion:
	default:
		return nil, errSearchOrder
	}
	if len(order) > 0 || by == "" && p.OrderAsc == nil {
		return order, nil
	}
	if by == "" {
		by = bundlev2.SortName
	}
	return []bundlev2.Ordering{{By: by, Asc: p.OrderAsc == nil || *p.OrderAsc}}, nil
}

// artifactSummary is one version of a search by artifact. project_key is
// given for a version created here; a received version's source project is
// not recorded, so it has neither project member.
func artifactSummary(v model.Version) lifecyclegen.BundleByArtifactSummary {
	status, created, draft := string(v.Status), v.Created.UTC().Format(createdLayout), v.Draft()
	out := lifecyclegen.BundleByArtifactSummary{
		ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version, Status: &status,
		Created: &created, CreatedBy: &v.CreatedBy, Draft: &draft,
	}
	if v.ReleaseStatus != "" {
		out.ReleaseStatus = httpkit.PtrTo(string(v.ReleaseStatus))
	}
	if v.Tag != "" {
		out.Tag = &v.Tag
	}
	if v.CurrentStage != "" {
		out.CurrentStage = &v.CurrentStage
	}
	if v.Origin == model.BundleReceived {
		out.Origin = httpkit.PtrTo("target")
		return out
	}
	out.Origin = httpkit.PtrTo("source")
	out.ProjectKey = httpkit.PtrTo(defaultProject)
	if v.ProjectKey != "" {
		out.ProjectKey = &v.ProjectKey
	}
	return out
}

// GetBundlesByArtifact lists the versions of one storing repository that
// hold a file, named by a path, a SHA-256 or both, and that the caller may
// read. As captured, the answer has no total, and its offset is not the
// one asked for: it is that plus the number of versions returned, the
// offset of the request for what follows.
func (a LifecycleAPI) GetBundlesByArtifact(
	ctx context.Context, req lifecyclegen.GetBundlesByArtifactRequestObject,
) (lifecyclegen.GetBundlesByArtifactResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	repository, _ := a.scope(p.Project, nil)
	q := bundlev2.ArtifactQuery{
		Repository: repository, ArtifactPath: httpkit.Deref(p.ArtifactPath), SHA256: httpkit.Deref(p.Sha256),
		Name: httpkit.Deref(p.ReleaseBundleName),
	}
	if q.ArtifactPath == "" && q.SHA256 == "" {
		return nil, errNoArtifact
	}
	var err error
	if q.Order, err = searchOrder(p); err != nil {
		return nil, err
	}
	if q.Window, err = window(p.Offset, p.Limit, searchLimit); err != nil {
		return nil, err
	}
	switch httpkit.Deref(p.Origin) {
	case "", lifecyclegen.Both:
	case lifecyclegen.Source:
		q.Origin = model.BundleSource
	case lifecyclegen.Target:
		q.Origin = model.BundleReceived
	default:
		return nil, errBadOrigin
	}
	if err := a.allowScope(ctx, repository); err != nil {
		return nil, apiError(ctx, err)
	}
	versions, err := a.Bundles.ByArtifact(ctx, q)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	entries := make([]lifecyclegen.BundleByArtifactSummary, 0, len(versions))
	for _, v := range versions {
		entries = append(entries, artifactSummary(v))
	}
	next := q.Offset + len(entries)
	return lifecyclegen.GetBundlesByArtifact200JSONResponse{ReleaseBundles: &entries, Limit: &q.Limit, Offset: &next}, nil
}
