package artifactshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// The repositories API (research 02, decisions 0003 and 0013). Writes require
// current platform or owning-project administrative privileges; reads show a caller the repositories the permission
// evaluator lets them see (access.visible): those they may read anywhere in,
// or those a token's repo or system:info scope names (decision 0006).

const (
	// repoBatchLimit bounds the v2 batch reads and writes. JFrog documents
	// 100 for the batch read and only "batch limit exceeded" for the writes.
	repoBatchLimit = 100

	mediaLocal     = "application/vnd.org.jfrog.artifactory.repositories.LocalRepositoryConfiguration+json"
	mediaRemote    = "application/vnd.org.jfrog.artifactory.repositories.RemoteRepositoryConfiguration+json"
	mediaVirtual   = "application/vnd.org.jfrog.artifactory.repositories.VirtualRepositoryConfiguration+json"
	mediaFederated = "application/vnd.org.jfrog.artifactory.repositories.FederatedRepositoryConfiguration+json"
	mediaDetails   = "application/vnd.org.jfrog.artifactory.repositories.RepositoryDetailsList+json"
	mediaConfigs   = "application/vnd.org.jfrog.artifactory.repositories.RepositoryConfigurationsList+json"
	mediaShared    = "application/vnd.org.jfrog.artifactory.repositories.SharedRemoteRepositoryConfiguration+json"
)

// Messages quoted from JFrog's documented examples. The create confirmation,
// "Successfully created repository '<key>'", is quoted from JFrog's curl
// integration page
// (https://docs.jfrog.com/integrations/docs/curl-integration.md). No JFrog
// page shows the update confirmation, so its wording is our own, as are the
// error messages not listed here.
const (
	msgKeyExists = artifactsapi.MsgKeyExists
	msgProtected = "Cannot delete repository: repository key is blank, trash or support bundle"
	msgRemoved   = "Repository '%s' and all its content have been removed successfully."
	msgNoConfig  = "Cannot delete repository: '%s', repository config does not exist"
	msgNoRight   = "Cannot delete repository: '%s', Reason: User: ('%s') has insufficient permission to delete repositories: %s"
	// msgStopped is a BEFORE_REPO_DELETE STOP's report, the worker's message
	// after 7.161.26's RemoveRepositoryServiceImpl prefix.
	msgStopped    = "Cannot delete repository: '%s', Reason: %s"
	msgAllRemoved = "All repositories were removed successfully"
	msgSomeFailed = "Some repositories failed to be removed"
	msgAllFailed  = "Repositories batch removal failed"
	msgNoKeys     = "No repository keys were provided for deletion"
	msgBuildInfo  = "Deletion of Build Info repository %s is not allowed."
)

// errCreatedKeyTaken is a P2 remote repository planned with an update
// finding its key taken when it is stored: another write created it after
// the plan listed the repositories. The update answers as a create does
// for a taken key, where any other store failure is a 500.
var errCreatedKeyTaken = errors.New("repositories: a planned key was taken")

// SlashCollections returns the artifacts collection that the Terraform
// provider calls with a trailing slash, mapped to its path without one, for
// the router's rewrite of collection paths: the provider lists repositories
// at /api/repositories/ (research 08), which chi would otherwise read as a
// member with an empty key. Only these exact paths are rewritten, because a
// trailing slash elsewhere under /artifactory names a folder.
func SlashCollections() map[string]string {
	return map[string]string{
		"/artifactory/api/repositories/": "/artifactory/api/repositories",
	}
}

// KeepsRepositoryBody reports a repository update, which keeps its raw
// body: repo.Config cannot tell a field left out (keep the stored value)
// from one sent as null (reset it to its default), and an update needs
// both.
func KeepsRepositoryBody(r *http.Request) bool {
	return r.Method == http.MethodPost && isRepositoryUpdate(r.URL.Path)
}

func isRepositoryUpdate(path string) bool {
	if path == "/artifactory/api/v2/repositories/batch" {
		return true
	}
	key, ok := strings.CutPrefix(path, "/artifactory/api/repositories/")
	return ok && key != "" && !strings.Contains(key, "/")
}

// readerFor returns the principal of a read and what it may read.
func (s ArtifactoryAPI) readerFor(
	ctx context.Context,
	st Store,
) (kernel.Principal, func(repo.Config) bool, error) {
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return p, nil, err
	}
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, s.cfg.Access.Authorizer, p, d)
	if err != nil {
		return p, nil, s.InternalError(ctx, "repository read rights", err)
	}
	return p, acc.Visible, nil
}

// GetRepositoriesByTypeAndProject lists the repositories the caller may
// see, narrowed by class, package type and project, and paged by limit and
// offset. The store applies the filters, the caller's visibility and the
// window, and counts what the caller sees only when the list is paged. The
// distribution class lists nothing, because no distribution repository is
// served here, and the list takes the details-list vendor media type when
// the client asks for it.
func (s ArtifactoryAPI) GetRepositoriesByTypeAndProject(
	ctx context.Context,
	req artgen.GetRepositoriesByTypeAndProjectRequestObject,
) (artgen.GetRepositoriesByTypeAndProjectResponseObject, error) {
	page, err := newRepoPage(req.Params.Limit, req.Params.Offset)
	if err != nil {
		return nil, err
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	visible, err := s.visibleTo(ctx)
	if err != nil {
		return nil, err
	}
	out := artgen.GetRepositoriesByTypeAndProject200JSONResponse{}
	l := port.RepoListing{
		Visible: visible, Offset: page.offset, Limit: page.limit, Count: page.paged,
	}
	if req.Params.Type != nil {
		if *req.Params.Type == artgen.GetRepositoriesByTypeAndProjectParamsTypeDistribution {
			return page.of(ctx, out, port.RepoPage{}), nil
		}
		l.Class = repo.Class(strings.ToLower(string(*req.Params.Type)))
	}
	if req.Params.Project != nil {
		l.ProjectKey = *req.Params.Project
	}
	// The documented package type enumeration is stale, so any value
	// filters, compared without case. The listed spelling matches too,
	// which is how the documented "yum" finds rpm repositories.
	if f := req.Params.PackageType; f != nil {
		l.PackageTypes = repo.PackageTypesNamed(string(*f))
	}
	base := baseurl.From(ctx)
	if !page.paged {
		return s.streamRepositories(ctx, st, l, base)
	}
	got, err := st.Repos().Page(ctx, l)
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	page.query = httpkit.RawSearchQuery(ctx)
	if page.query == "" {
		page.query = repositoriesQuery(req.Params)
	}
	for _, c := range got.Repos {
		out.Body = append(out.Body, repoEntry(base, c))
	}
	return page.of(ctx, out, got), nil
}

// repoListEntry is an entry of Get Repositories' list. The generated body's
// element is an unnamed struct; this alias spells that type, so the paged
// list appends to the body and the streamed list encodes the same type,
// and a change to the generated element stops the build.
//
//nolint:revive,tagliatelle // the generated element's field names and JSON keys
type repoListEntry = struct {
	Configuration   *string `json:"configuration,omitempty"`
	Description     *string `json:"description,omitempty"`
	Key             string  `json:"key"`
	PackageType     string  `json:"packageType"`
	Type            string  `json:"type"`
	UpstreamRepoKey *string `json:"upstreamRepoKey,omitempty"`
	Url             string  `json:"url"`
}

// repoEntry is the list entry of the repository c summarises. A remote's
// url is its upstream URL and, when it shares its configuration, its
// configuration is where to read it, as 7.161.26's
// RepositoriesResource.addRemoteRepoDetails builds the entry
// (getRepoConfigUrl); every other repository's url is its root here
// (RepositoriesUtils.addNonRemoteRepoConfigDetails). upstreamRepoKey is the
// repository a project-scoped remote reads, whose url is "", and absent from
// every other entry: getrepositoriesbytypeandproject.md's prose calls it null
// there, but its list example leaves it out of the other rows, and 7.161.26's
// REST JsonProvider writes no null field (NON_NULL), which is also why an
// entry without a description or configuration leaves those out. The
// upstream URL holds no user name and password: a save moves them into the
// username and password (repos.PrepareCreate and repos.Merge), as 7.x's does.
func repoEntry(base string, c port.RepoSummary) repoListEntry {
	e := repoListEntry{
		Key: c.Key, Type: strings.ToUpper(string(c.Class)),
		PackageType: repo.PackageTypeName(string(c.PackageType)),
		Url:         base + "/artifactory/" + c.Key,
	}
	if c.UpstreamRepoKey != "" {
		e.UpstreamRepoKey = &c.UpstreamRepoKey
	}
	if c.Class == repo.Remote {
		e.Url = c.URL
		if c.Shared {
			e.Configuration = new(
				base + "/artifactory/api/repositories/" + c.Key + "/configuration",
			)
		}
	}
	if c.Description != "" {
		d := c.Description
		e.Description = &d
	}
	return e
}

// streamRepositories answers the list without limit, which is whole, from
// windows of the store's key order as they are read (decision 0043,
// "Streaming complete lists"): each window continues after the last key
// of the one before, so a repository created or removed meanwhile shifts
// nothing. Without limit the answer has no paging header and no Link.
func (s ArtifactoryAPI) streamRepositories(
	ctx context.Context,
	st Store,
	l port.RepoListing,
	base string,
) (artgen.GetRepositoriesByTypeAndProjectResponseObject, error) {
	// The cursor kernel.Pages hands back is the last key read, as this walk
	// alone reads it.
	pages := kernel.NewPages(
		func(ctx context.Context, p kernel.Page) ([]port.RepoSummary, string, error) {
			w := l
			w.Limit, w.After = p.Limit, p.After
			got, err := st.Repos().Page(ctx, w)
			if err != nil {
				return nil, "", s.InternalError(ctx, "list repositories", err)
			}
			if !got.More {
				return got.Repos, "", nil
			}
			return got.Repos, got.Repos[len(got.Repos)-1].Key, nil
		},
		maxRepoPage,
	)
	media := "application/json"
	if httpkit.Accepts(ctx, mediaDetails) {
		media = mediaDetails
	}
	list, err := httpkit.StreamList(
		ctx,
		pages,
		func(c port.RepoSummary) (repoListEntry, bool, error) { return repoEntry(base, c), true, nil },
		httpkit.ListOptions{ContentType: media},
	)
	if err != nil {
		return nil, err //nolint:wrapcheck // InternalError's answer
	}
	return streamed{list}, nil
}

// visibleTo returns the repositories the caller sees in a listing, as the
// sets a store filters by.
func (s ArtifactoryAPI) visibleTo(ctx context.Context) ([]port.RepoSet, error) {
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller check's typed error
	}
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, s.cfg.Access.Authorizer, p, d)
	if err != nil {
		return nil, s.InternalError(ctx, "repository read rights", err)
	}
	v := acc.Decider.VisibleRepos()
	sets := make([]port.RepoSet, 0, len(v))
	for _, vs := range v {
		set := port.RepoSet{Every: vs.Every, Keys: vs.Keys, RemoteKeys: vs.RemoteKeys}
		for _, c := range vs.Classes {
			set.Classes = append(set.Classes, repo.Class(c))
		}
		sets = append(sets, set)
	}
	return sets, nil
}

// maxRepoPage is the largest limit Get Repositories takes: "limit must be
// between 1 and 1000 inclusive" (getrepositoriesbytypeandproject, 7.173).
const maxRepoPage = 1000

// repoPage is the window of the repository list that limit and offset ask
// for. paged is false without limit, which keeps the list whole and sends no
// paging headers, as every Artifactory before 7.173 answered; limit is then
// 0, which a RepoListing reads as the whole list.
type repoPage struct {
	limit, offset int
	paged         bool
	// query is the query the client sent, which the next link keeps.
	query string
}

// newRepoPage checks limit and offset as JFrog's page lists them: "offset
// requires limit" and "limit must be between 1 and 1000" are its examples
// of the 400. The page names no message for a negative offset, nor which
// check comes first when several fail; both are inferred.
func newRepoPage(limit, offset *int) (repoPage, error) {
	switch {
	case limit == nil && offset != nil:
		return repoPage{}, httpkit.BadRequestf("offset requires limit")
	case limit == nil:
		return repoPage{}, nil
	case *limit < 1 || *limit > maxRepoPage:
		return repoPage{}, httpkit.BadRequestf("limit must be between 1 and %d", maxRepoPage)
	case offset != nil && *offset < 0:
		return repoPage{}, httpkit.BadRequestf("offset must be greater than or equal to 0")
	}
	return repoPage{limit: *limit, offset: httpkit.Deref(offset), paged: true}, nil
}

// repositoriesPath is the path Get Repositories serves, which its next
// link names: the router rewrites the Terraform provider's trailing slash
// to it before the handler runs.
const repositoriesPath = "/artifactory/api/repositories"

// of answers list as the window got of the repository list. JFrog's page
// says the server "still enumerates the full authorized filtered set, then
// returns a slice", so X-Total-Count counts the repositories the caller may
// see, not every repository the filters match. While more follow, a Link
// names the next window (decision 0043): the client's query with offset
// moved on by limit, an added header JFrog does not send.
func (p repoPage) of(
	ctx context.Context,
	list artgen.GetRepositoriesByTypeAndProject200JSONResponse,
	got port.RepoPage,
) artgen.GetRepositoriesByTypeAndProjectResponseObject {
	if p.paged {
		list.Headers.XTotalCount = &got.Total
		list.Headers.XResultOffset, list.Headers.XResultLimit = &p.offset, &p.limit
	}
	if got.More {
		link := httpkit.NextLink(
			repositoriesPath,
			p.query,
			"offset",
			strconv.Itoa(p.offset+p.limit),
		)
		list.Headers.Link = &link
	}
	// A nil body would be null on the wire; an empty list or page is [].
	list.Body = orEmpty(list.Body)
	if httpkit.Accepts(ctx, mediaDetails) {
		return artgen.GetRepositoriesByTypeAndProject200ApplicationVndOrgJfrogArtifactoryRepositoriesRepositoryDetailsListPlusJSONResponse(
			list,
		)
	}
	return list
}

// repositoriesQuery is the query a client sent with params: the router
// keeps the query as sent for this path (KeepsSearchQuery), and a handler
// called without the router rebuilds it from what was decoded.
func repositoriesQuery(params artgen.GetRepositoriesByTypeAndProjectParams) string {
	q := url.Values{}
	if params.Type != nil {
		q.Set("type", string(*params.Type))
	}
	if params.PackageType != nil {
		q.Set("packageType", string(*params.PackageType))
	}
	if params.Project != nil {
		q.Set("project", *params.Project)
	}
	if params.Limit != nil {
		q.Set("limit", strconv.Itoa(*params.Limit))
	}
	if params.Offset != nil {
		q.Set("offset", strconv.Itoa(*params.Offset))
	}
	return q.Encode()
}

// GetAllRepositoryConfigurations returns every repository's configuration,
// secrets masked, grouped by class and narrowed by the comma-separated
// package type and class filters. It is for administrators only.
func (s ArtifactoryAPI) GetAllRepositoryConfigurations(
	ctx context.Context,
	req artgen.GetAllRepositoryConfigurationsRequestObject,
) (artgen.GetAllRepositoryConfigurationsResponseObject, error) {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	all, err := st.Repos().List(ctx, port.RepoFilter{})
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	packageTypes := commaSet(req.Params.PackageType)
	classes := commaSet(req.Params.RepoType)
	// Every group is present even when empty, as JFrog returns it.
	out := artgen.GetAllRepositoryConfigurations200JSONResponse{
		LOCAL: []artgen.RepositoryConfiguration{}, REMOTE: []artgen.RepositoryConfiguration{},
		VIRTUAL: []artgen.RepositoryConfiguration{}, FEDERATED: []artgen.RepositoryConfiguration{},
		RELEASEBUNDLE: []artgen.RepositoryConfiguration{},
	}
	for _, c := range all {
		if !packageTypes.has(string(c.PackageType)) || !classes.has(string(c.Class)) {
			continue
		}
		// Each entry has the v2 read's shape: JFrog's sample of a generic
		// local repository here lacks the Maven fields, as that read's does,
		// and has signedUrlTtl (repo.Full).
		c = repo.Relevant(repo.Full(c))
		if err := s.resolveMembers(ctx, &c); err != nil {
			return nil, err
		}
		if err := s.resolveUpstream(ctx, st, &c); err != nil {
			return nil, err
		}
		switch c.Class {
		case repo.Local:
			out.LOCAL = append(out.LOCAL, c)
		case repo.Remote:
			out.REMOTE = append(out.REMOTE, c)
		case repo.Virtual:
			out.VIRTUAL = append(out.VIRTUAL, c)
		case repo.Federated:
			out.FEDERATED = append(out.FEDERATED, c)
		}
	}
	if httpkit.Accepts(ctx, mediaConfigs) {
		return artgen.GetAllRepositoryConfigurations200ApplicationVndOrgJfrogArtifactoryRepositoriesRepositoryConfigurationsListPlusJSONResponse(
			out,
		), nil
	}
	return out, nil
}

// orEmpty returns s, or an empty slice for nil.
func orEmpty[E any](s []E) []E {
	if s == nil {
		return []E{}
	}
	return s
}

// set is a comma-separated filter; an empty one matches everything.
type set map[string]bool

func commaSet(v *string) set {
	s := set{}
	if v == nil {
		return s
	}
	for _, part := range strings.Split(*v, ",") {
		if part = strings.ToLower(strings.TrimSpace(part)); part != "" {
			s[part] = true
		}
	}
	return s
}

func (s set) has(v string) bool { return len(s) == 0 || s[strings.ToLower(v)] }

// CheckIfRepositoryExists reports whether a repository of any asked class
// exists, of any class when none is asked, within the project when one is
// named. It is for administrators only.
func (s ArtifactoryAPI) CheckIfRepositoryExists(
	ctx context.Context,
	req artgen.CheckIfRepositoryExistsRequestObject,
) (artgen.CheckIfRepositoryExistsResponseObject, error) {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	asked := []artgen.CheckIfRepositoryExistsParamsType{
		artgen.CheckIfRepositoryExistsParamsTypeLocal,
		artgen.CheckIfRepositoryExistsParamsTypeRemote,
		artgen.CheckIfRepositoryExistsParamsTypeVirtual,
		artgen.CheckIfRepositoryExistsParamsTypeFederated,
	}
	if req.Params.Type != nil && len(*req.Params.Type) > 0 {
		asked = *req.Params.Type
	}
	f := port.RepoFilter{}
	if req.Params.ProjectKey != nil {
		f.ProjectKey = *req.Params.ProjectKey
	}
	all, err := st.Repos().List(ctx, f)
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	// matchingRepoTypes lists the classes checked ("types used", JFrog's
	// description), not the ones found.
	out := artgen.CheckIfRepositoryExists200JSONResponse{
		MatchingRepoTypes: []string{},
		ProjectKey:        req.Params.ProjectKey,
	}
	for _, t := range asked {
		if t == artgen.CheckIfRepositoryExistsParamsTypeReleaseBundle {
			out.MatchingRepoTypes = append(out.MatchingRepoTypes, "RELEASE_BUNDLE")
			continue
		}
		out.MatchingRepoTypes = append(out.MatchingRepoTypes, strings.ToUpper(string(t)))
		if slices.ContainsFunc(
			all,
			func(c repo.Config) bool { return string(c.Class) == string(t) },
		) {
			out.Exists = true
		}
	}
	return out, nil
}

// readOne returns the configuration of key as p may see it.
func (s ArtifactoryAPI) readOne(
	ctx context.Context,
	key string,
) (kernel.Principal, repo.Config, error) {
	st, err := s.content()
	if err != nil {
		return kernel.Principal{}, repo.Config{}, err
	}
	p, can, err := s.readerFor(ctx, st)
	if err != nil {
		return p, repo.Config{}, err
	}
	whole, err := s.readsWhole(ctx, p)
	if err != nil {
		return p, repo.Config{}, err
	}
	c, err := st.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return p, repo.Config{}, itemkit.NotFoundRepo(key)
	case err != nil:
		return p, repo.Config{}, s.InternalError(ctx, "get repository", err)
	case !whole && !can(c):
		return p, repo.Config{}, httpkit.Denied(p)
	}
	c = itemkit.View(whole, c)
	if err := s.resolveMembers(ctx, &c); err != nil {
		return p, repo.Config{}, err
	}
	if err := s.resolveUpstream(ctx, st, &c); err != nil {
		return p, repo.Config{}, err
	}
	return p, c, nil
}

// readsWhole reports whether p reads any repository's whole configuration:
// an administrator, or a holder of the Manage Resources role, for whom it is
// all the role gives, as captured on JFrog 7.184.0 (decision 0006).
func (s ArtifactoryAPI) readsWhole(ctx context.Context, p kernel.Principal) (bool, error) {
	d, ok := accessapi.DeciderFrom(ctx)
	if p.Admin || p.Anonymous || !ok {
		return p.Admin, nil
	}
	held, err := s.cfg.Access.Authorizer.ManagesResources(ctx, d)
	if err != nil {
		return false, s.InternalError(ctx, "read the caller's roles", err)
	}
	return held, nil
}

// resolveMembers gives a federated repository's own member, stored as
// repo.SelfMemberURL, the base URL this instance's member has now, as 7.x
// resolves its placeholder on every read.
func (s ArtifactoryAPI) resolveMembers(ctx context.Context, c *repo.Config) error {
	if len(c.Members) == 0 || s.cfg.MemberBase == nil {
		return nil
	}
	base, err := s.cfg.MemberBase(ctx)
	if err != nil {
		return s.InternalError(ctx, "read federated member base URL", err)
	}
	repo.ResolveSelfMember(c, base)
	return nil
}

// resolveUpstream gives a project-scoped remote's read the current owner of
// the repository it reads as upstreamProjectKey (repos.UpstreamProject).
func (s ArtifactoryAPI) resolveUpstream(ctx context.Context, st Store, c *repo.Config) error {
	if err := repos.UpstreamProject(ctx, st.Repos(), c); err != nil {
		return s.InternalError(ctx, "read upstream repository", err)
	}
	return nil
}

// refusal passes on a 4xx answer a repository write's consumer gave, such
// as a federated member refusal (artifactsapi.RepositoryAdmission), which
// the write's own error handling would otherwise turn into a 500.
func refusal(err error) (*apierror.Error, bool) {
	var e *apierror.Error
	return e, errors.As(err, &e) && e.Status >= 400 && e.Status < 500
}

// GetRepositoryConfiguration returns a repository's configuration as the
// caller may see it (itemkit.View, readsWhole), in the class's vendor media
// type when the client asks for it. A missing key answers 404, and a key the
// caller may not see is refused as httpkit.Denied refuses a read.
func (s ArtifactoryAPI) GetRepositoryConfiguration(
	ctx context.Context,
	req artgen.GetRepositoryConfigurationRequestObject,
) (artgen.GetRepositoryConfigurationResponseObject, error) {
	_, c, err := s.readOne(ctx, string(req.RepoKey))
	if err != nil {
		return nil, err
	}
	return configResponse(ctx, c), nil
}

// GetRepositoryConfigurationV2 is the v2 form of GetRepositoryConfiguration,
// which leaves out the fields the repository's class and package type do
// not use (repo.Relevant).
func (s ArtifactoryAPI) GetRepositoryConfigurationV2(
	ctx context.Context,
	req artgen.GetRepositoryConfigurationV2RequestObject,
) (artgen.GetRepositoryConfigurationV2ResponseObject, error) {
	_, c, err := s.readOne(ctx, string(req.RepoKey))
	if err != nil {
		return nil, err
	}
	c = repo.Relevant(c)
	switch {
	case c.Class == repo.Local && httpkit.Accepts(ctx, mediaLocal):
		return artgen.GetRepositoryConfigurationV2200ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONResponse(
			c,
		), nil
	case c.Class == repo.Remote && httpkit.Accepts(ctx, mediaRemote):
		return artgen.GetRepositoryConfigurationV2200ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONResponse(
			c,
		), nil
	case c.Class == repo.Virtual && httpkit.Accepts(ctx, mediaVirtual):
		return artgen.GetRepositoryConfigurationV2200ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONResponse(
			c,
		), nil
	case c.Class == repo.Federated && httpkit.Accepts(ctx, mediaFederated):
		return artgen.GetRepositoryConfigurationV2200ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONResponse(
			c,
		), nil
	}
	return artgen.GetRepositoryConfigurationV2200JSONResponse(c), nil
}

// configResponse answers in the class's vendor media type when the client
// asks for it, as Artifactory does, and in plain JSON otherwise.
func configResponse(
	ctx context.Context,
	c repo.Config,
) artgen.GetRepositoryConfigurationResponseObject {
	switch {
	case c.Class == repo.Local && httpkit.Accepts(ctx, mediaLocal):
		return artgen.GetRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONResponse(
			c,
		)
	case c.Class == repo.Remote && httpkit.Accepts(ctx, mediaRemote):
		return artgen.GetRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONResponse(
			c,
		)
	case c.Class == repo.Virtual && httpkit.Accepts(ctx, mediaVirtual):
		return artgen.GetRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONResponse(
			c,
		)
	case c.Class == repo.Federated && httpkit.Accepts(ctx, mediaFederated):
		return artgen.GetRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONResponse(
			c,
		)
	}
	return artgen.GetRepositoryConfiguration200JSONResponse(c)
}

// GetRemoteRepositoryConfiguration returns the shared configuration of a
// remote repository, its masked remote descriptor (repo.Descriptor), to any
// caller, anonymous included while anonymous access is on. 7.161.26's
// RepositoriesResource admits ROLE_ADMIN and ROLE_USER alike, and its
// RestAuthenticationFilter gives an unauthenticated request ROLE_USER while
// anonymous access is on; RepoConfigurationResource.getRemoteDescriptor
// checks nothing more, so anonymous and every user get the same descriptor
// (#1509). While anonymous access is off the authentication middleware
// answers a request without credentials 401 before it gets here, as
// 7.161.26's AccessFilter does through its authentication entry point. A
// key that names no remote, or a remote whose shareConfiguration is off,
// answers 404 to every caller, administrators included, as
// getRemoteDescriptor's Response.status(SC_NOT_FOUND) does. That response
// has no entity, so 7.x's RestResponseFilter, registered for every REST
// resource (JerseyApplication), gives it the error envelope with the
// reason phrase as its message: {"errors":[{"status":404,"message":
// "Not Found"}]}.
func (s ArtifactoryAPI) GetRemoteRepositoryConfiguration(
	ctx context.Context,
	req artgen.GetRemoteRepositoryConfigurationRequestObject,
) (artgen.GetRemoteRepositoryConfigurationResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	// A context without a principal is a router built without
	// authentication, refused as unauthenticated; the principal itself
	// gates nothing here.
	if _, err := httpkit.Principal(ctx); err != nil {
		return nil, err
	}
	c, err := st.Repos().Get(ctx, string(req.RemoteRepoName))
	switch {
	case errors.Is(err, kernel.ErrNotFound),
		err == nil && (c.Class != repo.Remote || c.ShareConfiguration == nil || !*c.ShareConfiguration):
		return nil, apierror.New(http.StatusNotFound, http.StatusText(http.StatusNotFound))
	case err != nil:
		return nil, s.InternalError(ctx, "get repository", err)
	}
	d := repo.Descriptor(c)
	if httpkit.Accepts(ctx, mediaShared) {
		return artgen.GetRemoteRepositoryConfiguration200ApplicationVndOrgJfrogArtifactoryRepositoriesSharedRemoteRepositoryConfigurationPlusJSONResponse(
			d,
		), nil
	}
	return artgen.GetRemoteRepositoryConfiguration200JSONResponse(d), nil
}

// GetBatchOfRepositoriesByName returns, keyed by name, the configurations
// of up to repoBatchLimit named repositories as the caller may see them. A
// name that does not exist or that the caller may not see is left out
// rather than refused.
func (s ArtifactoryAPI) GetBatchOfRepositoriesByName(
	ctx context.Context,
	req artgen.GetBatchOfRepositoriesByNameRequestObject,
) (artgen.GetBatchOfRepositoriesByNameResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	p, can, err := s.readerFor(ctx, st)
	if err != nil {
		return nil, err
	}
	// Names arrive repeated, comma-separated, or both.
	var names []string
	for _, n := range req.Params.Names {
		for part := range strings.SplitSeq(n, ",") {
			if part = strings.TrimSpace(part); part != "" && !slices.Contains(names, part) {
				names = append(names, part)
			}
		}
	}
	switch {
	case len(names) == 0:
		return nil, httpkit.BadRequestf("No repository names were given")
	case len(names) > repoBatchLimit:
		return nil, httpkit.BadRequestf(
			"At most %d repositories can be read at once",
			repoBatchLimit,
		)
	}
	out := artgen.GetBatchOfRepositoriesByName200JSONResponse{}
	for _, key := range names {
		c, err := st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return nil, s.InternalError(ctx, "get repository", err)
		case can(c):
			view := itemkit.View(p.Admin, c)
			if err := s.resolveMembers(ctx, &view); err != nil {
				return nil, err
			}
			if err := s.resolveUpstream(ctx, st, &view); err != nil {
				return nil, err
			}
			out[key] = view
		}
	}
	return out, nil
}

// requestConfig returns the configuration in a create or update body, which
// arrives in the plain JSON field or, when a client's vendor media type was
// not normalised, in that type's field.
func requestConfig(bodies ...*repo.Config) *repo.Config {
	for _, b := range bodies {
		if b != nil {
			return b
		}
	}
	return nil
}

func requestConfigs(bodies ...*[]repo.Config) []repo.Config {
	for _, b := range bodies {
		if b != nil {
			return *b
		}
	}
	return nil
}

// CreateRepository creates one repository, for administrators only. Its
// configuration gets its defaults and is checked, together with the
// members, signing key pairs and environments it names, before anything is
// stored; a key already taken answers 400. A P2 virtual repository also
// gets the members its p2Urls need, and the P2 remote repositories it
// needs are created with it (repos.PlanP2Virtual).
func (s ArtifactoryAPI) CreateRepository(ctx context.Context, req artgen.CreateRepositoryRequestObject) (artgen.CreateRepositoryResponseObject, error) {
	return gatedRepositoryMutation(ctx, s, func(ctx context.Context) (artgen.CreateRepositoryResponseObject, error) {
		return s.createRepository(ctx, req)
	})
}

func (s ArtifactoryAPI) createRepository(
	ctx context.Context,
	req artgen.CreateRepositoryRequestObject,
) (artgen.CreateRepositoryResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	body := requestConfig(
		req.JSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONBody,
	)
	if body == nil {
		return nil, httpkit.BadRequestf("A repository configuration is required")
	}
	c := *body
	// The key in the path wins over the body (research 03).
	c.Key = string(req.RepoKey)
	repo.Defaults(&c)
	if err := repositoryPermission(ctx, c, accessapi.RepositoryCreate); err != nil {
		return nil, err
	}
	existing, err := st.Repos().List(ctx, port.RepoFilter{})
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	if c, err = repos.PrepareCreate(c, existing); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if err := repos.CheckMembers(&c, nil, existing); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	c, created, err := repos.PlanP2Virtual(c, existing)
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if err := s.edgeRefusal(c, nil, created); err != nil {
		return nil, err
	}
	if err := repos.CheckKeypairs(ctx, s.cfg.Access.Keys, c); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if err := repos.CheckEnvironments(ctx, s.cfg.Access.Projects, &c); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	created = append(created, c)
	if err := createdRepositoryPermissions(ctx, created); err != nil {
		return nil, err
	}
	if err := repos.GateChanges(ctx, s.repositoryGate(), creates(created...)); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	err = createAll(ctx, st, created, s.cfg.Access.Projects, s.cfg.RepositoryLifecycle)
	if e, ok := refusal(err); ok {
		return nil, e
	}
	switch {
	case errors.Is(err, kernel.ErrConflict):
		return nil, httpkit.BadRequestf(msgKeyExists)
	case err != nil:
		return nil, s.InternalError(ctx, "create repository", err)
	}
	return artgen.CreateRepository200TextResponse(
		fmt.Sprintf("Successfully created repository '%s'", c.Key),
	), nil
}

// CreateMultipleRepositories creates a batch of up to repoBatchLimit
// repositories, all or none, for administrators only. A key already taken
// answers 409, where CreateRepository answers 400. The P2 remote
// repositories a P2 virtual repository's p2Urls need are created with the
// batch, as CreateRepository creates them, and the answer names only the
// repositories the batch asked for [I].
func (s ArtifactoryAPI) CreateMultipleRepositories(
	ctx context.Context,
	req artgen.CreateMultipleRepositoriesRequestObject,
) (artgen.CreateMultipleRepositoriesResponseObject, error) {
	return gatedRepositoryMutation(ctx, s, func(ctx context.Context) (artgen.CreateMultipleRepositoriesResponseObject, error) {
		return s.createMultipleRepositories(ctx, req)
	})
}

func (s ArtifactoryAPI) createMultipleRepositories(
	ctx context.Context,
	req artgen.CreateMultipleRepositoriesRequestObject,
) (artgen.CreateMultipleRepositoriesResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	batch := requestConfigs(
		req.JSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONBody,
	)
	if err := batchSize(len(batch)); err != nil {
		return nil, err
	}
	for i := range batch {
		repo.Defaults(&batch[i])
		if err := repositoryPermission(ctx, batch[i], accessapi.RepositoryCreate); err != nil {
			return nil, err
		}
	}
	known, err := st.Repos().List(ctx, port.RepoFilter{})
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	// Everything is validated before anything is created, so a bad entry
	// leaves the batch unapplied.
	prepared := make([]repo.Config, 0, len(batch))
	for i, c := range batch {
		if c.Key == "" {
			return nil, httpkit.BadRequestf("Repository %d of the batch has no key", i+1)
		}
		if slices.ContainsFunc(
			known,
			func(k repo.Config) bool { return strings.EqualFold(k.Key, c.Key) },
		) {
			return nil, apierror.New(http.StatusConflict,
				fmt.Sprintf("%s: '%s'", msgKeyExists, c.Key))
		}
		c, err := repos.PrepareCreate(c, nil)
		if err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
		prepared = append(prepared, c)
		known = append(known, c)
	}
	var created []repo.Config
	for i := range prepared {
		if err := repos.CheckMembers(&prepared[i], nil, known); err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
		// known grows by each plan's remotes, so a later virtual repository
		// in the batch that needs the same site uses the remote an earlier
		// one created instead of creating a second under <key>-1.
		var made []repo.Config
		if prepared[i], made, err = repos.PlanP2Virtual(prepared[i], known); err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
		if err := s.edgeRefusal(prepared[i], nil, made); err != nil {
			return nil, err
		}
		created = append(created, made...)
		known = append(known, made...)
		if err := repos.CheckKeypairs(ctx, s.cfg.Access.Keys, prepared[i]); err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
		if err := repos.CheckEnvironments(ctx, s.cfg.Access.Projects, &prepared[i]); err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
	}
	all := slices.Concat(created, prepared)
	if err := createdRepositoryPermissions(ctx, all); err != nil {
		return nil, err
	}
	// One refusal refuses the whole batch, which is created all or none.
	if err := repos.GateChanges(ctx, s.repositoryGate(), creates(all...)); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	err = createAll(ctx, st, all, s.cfg.Access.Projects, s.cfg.RepositoryLifecycle)
	if e, ok := refusal(err); ok {
		return nil, e
	}
	switch {
	case errors.Is(err, kernel.ErrConflict):
		return nil, apierror.New(http.StatusConflict, msgKeyExists)
	case err != nil:
		return nil, s.InternalError(ctx, "create repositories", err)
	}
	lines := make([]string, len(prepared))
	for i, c := range prepared {
		lines[i] = fmt.Sprintf("Successfully created repository '%s'", c.Key)
	}
	return artgen.CreateMultipleRepositories201TextResponse(strings.Join(lines, "\n")), nil
}

// createAll stores every one of cs in one transaction, so a P2 virtual
// repository and the remote repositories it was planned with are created
// together or not at all. A taken key stays kernel.ErrConflict under the
// wrapping, for the caller to tell it from a failure.
func createAll(ctx context.Context, st Store, cs []repo.Config, projects accessapi.Projects, lifecycle artifactsapi.RepositoryLifecycle) error {
	bindings := repos.NewRepositories(st, nil, projects, lifecycle)
	err := st.Tx(ctx, func(ctx context.Context) error {
		for _, c := range cs {
			if err := bindings.Create(ctx, c); err != nil {
				return fmt.Errorf("create %s: %w", c.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	return nil
}

func batchSize(n int) error {
	switch {
	case n == 0:
		return httpkit.BadRequestf("No repositories were given")
	case n > repoBatchLimit:
		return httpkit.BadRequestf("At most %d repositories can be changed at once", repoBatchLimit)
	}
	return nil
}

// updateBody returns the raw update the middleware saved, or, for a handler
// reached without it, the decoded body re-encoded. The re-encoding cannot
// express null resets, and it always carries description and notes, so it
// overwrites both; only the router supplies a body that leaves them out.
func updateBody(ctx context.Context, decoded any) ([]byte, error) {
	if b := httpkit.RawBody(ctx); b != nil {
		return b, nil
	}
	b, err := json.Marshal(decoded)
	if err != nil {
		return nil, fmt.Errorf("encode update: %w", err)
	}
	return b, nil
}

// UpdateRepositoryConfiguration merges a partial configuration into a
// stored repository (repos.Merge), for administrators only: a field left
// out keeps its stored value and one sent as null returns to its default.
// The reindex an update owes the repository (repos.OwesReindex) is queued
// in the same transaction. An update that sends a P2 virtual repository's
// p2Urls adds the members they need and creates the P2 remote
// repositories they need, as CreateRepository does.
func (s ArtifactoryAPI) UpdateRepositoryConfiguration(
	ctx context.Context,
	req artgen.UpdateRepositoryConfigurationRequestObject,
) (artgen.UpdateRepositoryConfigurationResponseObject, error) {
	return gatedRepositoryMutation(ctx, s, func(ctx context.Context) (artgen.UpdateRepositoryConfigurationResponseObject, error) {
		return s.updateRepositoryConfiguration(ctx, req)
	})
}

func (s ArtifactoryAPI) updateRepositoryConfiguration(
	ctx context.Context,
	req artgen.UpdateRepositoryConfigurationRequestObject,
) (artgen.UpdateRepositoryConfigurationResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	key := string(req.RepoKey)
	if err := s.existingRepositoryPermission(ctx, st, key, accessapi.RepositoryUpdate); err != nil {
		return nil, err
	}
	stored, err := st.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil, itemkit.NotFoundRepo(key)
	case err != nil:
		return nil, s.InternalError(ctx, "get repository", err)
	}
	body, err := updateBody(ctx, requestConfig(
		req.JSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONBody,
	))
	if err != nil {
		return nil, s.InternalError(ctx, "read update", err)
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil || patch == nil {
		return nil, httpkit.BadRequestf("A repository configuration object is required")
	}
	updated, err := repos.Merge(stored, patch)
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	current, _ := accessapi.DeciderFrom(ctx)
	if updated.ProjectKey != stored.ProjectKey && !current.IsAdmin() {
		return nil, kernel.ErrForbidden
	}
	if err := s.storeUpdate(ctx, st, stored, updated, sendsP2URLs(patch)); err != nil {
		return nil, err
	}
	return artgen.UpdateRepositoryConfiguration200TextResponse(
		fmt.Sprintf("Successfully updated repository '%s'", key),
	), nil
}

// storeUpdate checks updated, the update of stored, as every single
// repository update is checked, asks the BEFORE_REPO_UPDATE workers and
// stores it with its event and the reindex it owes: the reference checks
// (checkReferences, which planP2 is for), the edge's refusal and the
// caller's right to create what the update plans. It runs under
// gatedRepositoryMutation, in the transaction that read stored. The caller
// has decided who may update the repository.
func (s ArtifactoryAPI) storeUpdate(
	ctx context.Context,
	st Store,
	stored, updated repo.Config,
	planP2 bool,
) error {
	created, err := s.checkReferences(ctx, st, &updated, &stored, planP2, nil)
	if err != nil {
		return err
	}
	if err := s.edgeRefusal(updated, &stored, created); err != nil {
		return err
	}
	if err := createdRepositoryPermissions(ctx, created); err != nil {
		return err
	}
	changes := append(creates(created...), updates([]repo.Config{stored}, []repo.Config{updated})...)
	if err := repos.GateChanges(ctx, s.repositoryGate(), changes); err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	err = s.writeUpdates(ctx, st, created, []repo.Config{stored}, []repo.Config{updated})
	if e, ok := refusal(err); ok {
		return e
	}
	switch {
	case errors.Is(err, errCreatedKeyTaken):
		return httpkit.BadRequestf(msgKeyExists)
	case err != nil:
		return s.InternalError(ctx, "update repository", err)
	}
	return nil
}

// writeUpdates creates each of created, then stores each of updated, the
// update of stored's entry at the same index, in one transaction, with the
// reindex an update owes its repository (repos.OwesReindex), which is then
// asked for exactly when the update commits.
func (s ArtifactoryAPI) writeUpdates(
	ctx context.Context,
	st Store,
	created, stored, updated []repo.Config,
) error {
	var by string
	if p, err := httpkit.Principal(ctx); err == nil {
		by = p.Name
	}
	err := st.Tx(ctx, func(ctx context.Context) error {
		bindings := repos.NewRepositories(st, s.cfg.Access.Keys, s.cfg.Access.Projects, s.cfg.RepositoryLifecycle)
		for _, c := range created {
			switch err := bindings.Create(ctx, c); {
			case errors.Is(err, kernel.ErrConflict):
				return fmt.Errorf("%w: %s", errCreatedKeyTaken, c.Key)
			case err != nil:
				return fmt.Errorf("create %s: %w", c.Key, err)
			}
		}
		for i, c := range updated {
			if err := bindings.Update(ctx, c); err != nil {
				return fmt.Errorf("update %s: %w", c.Key, err)
			}
			if repos.OwesReindex(stored[i], c) {
				if err := s.Queue(ctx, st, format.KindReindex, c.Key, by); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	return nil
}

// checkReferences rejects c, an update of stored, whose signing key pairs
// or environments do not exist, or (for a virtual repository) whose members
// and deployment repository break 7.x's save rules (repos.CheckMembers),
// and rewrites its environments to their stored spelling. With planP2 it
// then gives a P2 virtual repository the members its p2Urls need
// (repos.PlanP2Virtual) and returns the P2 remote repositories to create
// for them. pending holds those an earlier entry of the same batch will
// create, which count as existing.
func (s ArtifactoryAPI) checkReferences(
	ctx context.Context,
	st Store,
	c, stored *repo.Config,
	planP2 bool,
	pending []repo.Config,
) ([]repo.Config, error) {
	if err := repos.CheckKeypairs(ctx, s.cfg.Access.Keys, *c); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if stored != nil {
		if err := repos.LeaveProject(ctx, s.cfg.Access.Projects, *stored, c); err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
	}
	if err := repos.CheckEnvironments(ctx, s.cfg.Access.Projects, c); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if c.Class != repo.Virtual {
		return nil, nil
	}
	known, err := st.Repos().List(ctx, port.RepoFilter{})
	if err != nil {
		return nil, s.InternalError(ctx, "list repositories", err)
	}
	known = append(known, pending...)
	if err := repos.CheckMembers(c, stored, known); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if !planP2 {
		return nil, nil
	}
	planned, created, err := repos.PlanP2Virtual(*c, known)
	if err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	*c = planned
	return created, nil
}

// sendsP2URLs reports whether an update sends p2Urls. Only such an update
// plans the P2 members [I]: one that leaves p2Urls out, a description
// change say, keeps the members it stored, even where p2Urls stored
// through the YAML configuration name a site no member serves.
func sendsP2URLs(patch map[string]json.RawMessage) bool {
	_, ok := patch["p2Urls"]
	return ok
}

// UpdateMultipleRepositories applies UpdateRepositoryConfiguration's merge
// to a batch of up to repoBatchLimit repositories, each named by its key
// field, all in one transaction, for administrators only. An entry without
// a key or naming a missing repository refuses the whole batch.
func (s ArtifactoryAPI) UpdateMultipleRepositories(
	ctx context.Context,
	req artgen.UpdateMultipleRepositoriesRequestObject,
) (artgen.UpdateMultipleRepositoriesResponseObject, error) {
	return gatedRepositoryMutation(ctx, s, func(ctx context.Context) (artgen.UpdateMultipleRepositoriesResponseObject, error) {
		return s.updateMultipleRepositories(ctx, req)
	})
}

func (s ArtifactoryAPI) updateMultipleRepositories(
	ctx context.Context,
	req artgen.UpdateMultipleRepositoriesRequestObject,
) (artgen.UpdateMultipleRepositoriesResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	body, err := updateBody(ctx, requestConfigs(
		req.JSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesLocalRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesRemoteRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesVirtualRepositoryConfigurationPlusJSONBody,
		req.ApplicationVndOrgJfrogArtifactoryRepositoriesFederatedRepositoryConfigurationPlusJSONBody,
	))
	if err != nil {
		return nil, s.InternalError(ctx, "read update", err)
	}
	var patches []map[string]json.RawMessage
	if err := json.Unmarshal(body, &patches); err != nil {
		return nil, httpkit.BadRequestf("A list of repository configurations is required")
	}
	if err := batchSize(len(patches)); err != nil {
		return nil, err
	}
	before := make([]repo.Config, 0, len(patches))
	updated := make([]repo.Config, 0, len(patches))
	var created []repo.Config
	for i, patch := range patches {
		var key string
		if raw, ok := patch["key"]; ok {
			_ = json.Unmarshal(raw, &key)
		}
		if key == "" {
			return nil, httpkit.BadRequestf("Repository %d of the batch has no key", i+1)
		}
		if err := s.existingRepositoryPermission(ctx, st, key, accessapi.RepositoryUpdate); err != nil {
			return nil, err
		}
		stored, err := st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil, itemkit.NotFoundRepo(key)
		case err != nil:
			return nil, s.InternalError(ctx, "get repository", err)
		}
		c, err := repos.Merge(stored, patch)
		if err != nil {
			return nil, fmt.Errorf("repositories: %w", err)
		}
		current, _ := accessapi.DeciderFrom(ctx)
		if c.ProjectKey != stored.ProjectKey && !current.IsAdmin() {
			return nil, kernel.ErrForbidden
		}
		made, err := s.checkReferences(ctx, st, &c, &stored, sendsP2URLs(patch), created)
		if err != nil {
			return nil, err
		}
		if err := s.edgeRefusal(c, &stored, made); err != nil {
			return nil, err
		}
		created = append(created, made...)
		before = append(before, stored)
		updated = append(updated, c)
	}
	if err := createdRepositoryPermissions(ctx, created); err != nil {
		return nil, err
	}
	// One refusal refuses the whole batch, which is written all or none.
	if err := repos.GateChanges(ctx, s.repositoryGate(), append(creates(created...), updates(before, updated)...)); err != nil {
		return nil, fmt.Errorf("repositories: %w", err)
	}
	err = s.writeUpdates(ctx, st, created, before, updated)
	if e, ok := refusal(err); ok {
		return nil, e
	}
	switch {
	case errors.Is(err, errCreatedKeyTaken):
		// The batch create's answer for a taken key.
		return nil, apierror.New(http.StatusConflict, msgKeyExists)
	case err != nil:
		return nil, s.InternalError(ctx, "update repositories", err)
	}
	return artgen.UpdateMultipleRepositories200JSONResponse(
		fmt.Sprintf("Successfully updated %d repositories", len(updated)),
	), nil
}

func removed(key string, files int64) artgen.RemoveRepositorySuccessReport {
	return artgen.RemoveRepositorySuccessReport{
		RepoKey: key, StatusMsg: fmt.Sprintf(msgRemoved, key), DeletedArtifactsCount: files,
		Success: artgen.True,
	}
}

func noConfig(key string) artgen.RemoveRepositorySuccessReport {
	return artgen.RemoveRepositorySuccessReport{
		RepoKey: key, StatusMsg: fmt.Sprintf(msgNoConfig, key), Success: artgen.True,
	}
}

func failed(key, msg string) artgen.RemoveRepositoryFailureReport {
	return artgen.RemoveRepositoryFailureReport{
		RepoKey: key, StatusMsg: msg, Errors: []artgen.ArtifactDeleteFailure{},
		Success: artgen.False,
	}
}

// edgeRefusal is, on an edge, the 400 that refuses saving c, a create when
// stored is nil, or one of the P2 remote repositories its save creates
// (repos.EdgeRefusal); nil off an edge.
func (s ArtifactoryAPI) edgeRefusal(c repo.Config, stored *repo.Config, created []repo.Config) error {
	if !s.cfg.EdgeRole {
		return nil
	}
	if err := repos.EdgeRefusal(c, stored); err != nil {
		return fmt.Errorf("repositories: %w", err)
	}
	for _, r := range created {
		if err := repos.EdgeRefusal(r, nil); err != nil {
			return fmt.Errorf("repositories: %w", err)
		}
	}
	return nil
}

// refuseDelete returns the message that refuses a delete of key before
// anything is deleted, and whether it is a 403 rather than a 400: the
// build-info repository and, on an edge, artifactory-edge-uploads are a
// 403, a blank key, the trash can and the support bundle repository a 400.
// ok is false for any other key.
func refuseDelete(key string, edge bool) (msg string, forbidden, ok bool) {
	switch {
	case edge && strings.EqualFold(key, artifactsapi.EdgeUploadsRepository):
		// 7.161.26 EdgeUploadReposConfigInterceptor.java:86-88.
		return artifactsapi.MsgEdgeUploadsDelete, true, true
	case strings.EqualFold(key, accessapi.BuildInfoRepository):
		// Keys are unique without case, so any spelling names this one
		// repository, and the message names it by its stored key.
		return fmt.Sprintf(msgBuildInfo, accessapi.BuildInfoRepository), true, true
	case repos.Protected(key):
		return msgProtected, false, true
	}
	return "", false, false
}

// failFast403 is the batch delete's 403 that carries a statusMessage and no
// per-repository reports.
func failFast403(msg string) artgen.DeleteRepositories403JSONResponse {
	var body artgen.DeleteRepositories403JSONResponseBody
	_ = body.FromRepoBulkRemovalFailFastReport(
		artgen.RepoBulkRemovalFailFastReport{StatusMessage: msg},
	)
	return artgen.DeleteRepositories403JSONResponse(body)
}

// DeleteRepository deletes a repository and everything in it, for
// current repository administrators, and answers with JFrog's removal report even when it
// refuses: 403 for a signed-in user without the right and for the
// build-info repository, 400 for a protected key, 404 for a missing one and
// 409 for a BEFORE_REPO_DELETE worker's STOP, as 7.161.26's
// RemoveRepositoryServiceImpl.triggerRepoConfigChangeInterceptors reports
// it. Only an anonymous caller gets the ordinary 401.
func (s ArtifactoryAPI) DeleteRepository(
	ctx context.Context,
	req artgen.DeleteRepositoryRequestObject,
) (artgen.DeleteRepositoryResponseObject, error) {
	key := string(req.RepoKey)
	out, err := repos.GateWrites(ctx, s.repositoryGate(), func(ctx context.Context) (artgen.DeleteRepositoryResponseObject, error) {
		return repositoryMutation(ctx, s, func(ctx context.Context) (artgen.DeleteRepositoryResponseObject, error) {
			return s.deleteRepository(ctx, req)
		})
	})
	if refused, ok := gateRefusal(err); ok {
		return artgen.DeleteRepository409JSONResponse(failed(key, fmt.Sprintf(msgStopped, key, refused.Message))), nil
	}
	if errors.Is(err, kernel.ErrForbidden) {
		p, _ := kernel.FromContext(ctx)
		return artgen.DeleteRepository403JSONResponse(failed(key, fmt.Sprintf(msgNoRight, key, p.Name, key))), nil
	}
	if errors.Is(err, errRemoveRepository) {
		_ = s.InternalError(ctx, "delete repository", err)
		return artgen.DeleteRepository500JSONResponse(failed(key, fmt.Sprintf("Cannot delete repository: '%s'. See the server log.", key))), nil
	}
	return out, err //nolint:wrapcheck // repositoryMutation's error, which GateWrites returns as it is
}

var errRemoveRepository = errors.New("repository removal failed")

func (s ArtifactoryAPI) deleteRepository(
	ctx context.Context, req artgen.DeleteRepositoryRequestObject,
) (artgen.DeleteRepositoryResponseObject, error) {
	key := string(req.RepoKey)
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	if err := s.existingRepositoryPermission(ctx, st, key, accessapi.RepositoryDelete); err != nil {
		return nil, err
	}
	if msg, forbidden, ok := refuseDelete(key, s.cfg.EdgeRole); ok {
		if forbidden {
			return artgen.DeleteRepository403JSONResponse(failed(key, msg)), nil
		}
		return artgen.DeleteRepository400JSONResponse(failed(key, msg)), nil
	}
	if err := s.gateDeletes(ctx, st, []string{key}); err != nil {
		return nil, err
	}
	p, _ := kernel.FromContext(ctx)
	files, found, err := repos.NewRepositories(st, s.cfg.Access.Keys, s.cfg.Access.Projects, s.cfg.RepositoryLifecycle).Remove(ctx, key, p.Name)
	switch {
	case err != nil:
		// Let the outer transaction roll back configuration, contents and
		// assignment before rendering the native per-repository failure report.
		return nil, fmt.Errorf("%w: %w", errRemoveRepository, err)
	case !found:
		return artgen.DeleteRepository404JSONResponse(noConfig(key)), nil
	}
	if s.cfg.RemoteHTTP != nil {
		s.cfg.RemoteHTTP.Remove(key)
	}
	return artgen.DeleteRepository200JSONResponse(removed(key, files)), nil
}

// DeleteRepositories deletes a list of repositories with current administrative
// privileges, and answers with a report per key: 200 when every key was removed
// (a missing key counts as removed), 207 when some failed and 500 when all
// did, 409 when a BEFORE_REPO_DELETE worker stopped every one. A refused key
// refuses the whole list before anything is deleted. A worker's STOP
// (HOOK-06) fails only its own key, and the others are still deleted, as
// 7.161.26's RemoveRepositoryServiceImpl.removeRepositoriesInternal records
// each failure and goes on.
func (s ArtifactoryAPI) DeleteRepositories(
	ctx context.Context,
	req artgen.DeleteRepositoriesRequestObject,
) (artgen.DeleteRepositoriesResponseObject, error) {
	var keys []string
	if req.Body != nil {
		keys = *req.Body
	}
	// Preflight the complete selection before any effect, then recheck each
	// independent deletion. Keeping separate commits retains the native partial
	// success report when a later delete fails or authority changes meanwhile.
	_, err := repositoryMutation(ctx, s, func(ctx context.Context) (struct{}, error) {
		st, err := s.content()
		if err != nil {
			return struct{}{}, err
		}
		if len(keys) == 0 {
			return struct{}{}, repositoryPermission(ctx, repo.Config{}, accessapi.RepositoryDelete)
		}
		for _, key := range keys {
			if err := s.existingRepositoryPermission(ctx, st, key, accessapi.RepositoryDelete); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err != nil {
		if errors.Is(err, kernel.ErrForbidden) {
			p, _ := kernel.FromContext(ctx)
			return failFast403(fmt.Sprintf(
				"User: ('%s') has insufficient permission to delete repositories", p.Name)), nil
		}
		return nil, fmt.Errorf("repositories: %w", err)
	}
	if len(keys) == 0 {
		return artgen.DeleteRepositories400JSONResponse{StatusMessage: msgNoKeys}, nil
	}
	// The whole batch is refused before the first delete, so a refused key
	// late in the list leaves the earlier ones in place. The first refused
	// key decides between 403 and 400.
	for _, key := range keys {
		if msg, forbidden, ok := refuseDelete(key, s.cfg.EdgeRole); ok {
			if forbidden {
				return failFast403(msg), nil
			}
			return artgen.DeleteRepositories400JSONResponse{StatusMessage: msg}, nil
		}
	}
	report := artgen.RepoBulkRemovalReport{Reports: []artgen.RepoBulkRemovalReport_Reports_Item{}}
	failures, stopped := 0, 0
	for _, key := range keys {
		var item artgen.RepoBulkRemovalReport_Reports_Item
		// Without a worker that could want the key, no configuration is
		// read.
		if repos.Wanted(s.repositoryGate(), artifactsapi.ActionBeforeRepoDelete, key) {
			refused, err := s.gateBatchDelete(ctx, []string{key})
			if err != nil {
				return nil, err
			}
			if refused != "" {
				failures++
				stopped++
				_ = item.FromRemoveRepositoryFailureReport(failed(key, fmt.Sprintf(msgStopped, key, refused)))
				report.Reports = append(report.Reports, item)
				continue
			}
		}
		result, err := repositoryMutation(ctx, s, func(ctx context.Context) (repositoryRemoval, error) {
			st, err := s.content()
			if err != nil {
				return repositoryRemoval{}, err
			}
			if err := s.existingRepositoryPermission(ctx, st, key, accessapi.RepositoryDelete); err != nil {
				return repositoryRemoval{}, err
			}
			p, _ := kernel.FromContext(ctx)
			files, found, err := repos.NewRepositories(st, s.cfg.Access.Keys, s.cfg.Access.Projects, s.cfg.RepositoryLifecycle).Remove(ctx, key, p.Name)
			if err != nil {
				return repositoryRemoval{}, fmt.Errorf("remove repository %s: %w", key, err)
			}
			return repositoryRemoval{files: files, found: found}, nil
		})
		switch {
		case err != nil:
			_ = s.InternalError(ctx, "delete repository", err)
			failures++
			_ = item.FromRemoveRepositoryFailureReport(failed(key,
				fmt.Sprintf("Cannot delete repository: '%s'. See the server log.", key)))
		case !result.found:
			// A missing key counts as removed (JFrog's documented example).
			_ = item.FromRemoveRepositorySuccessReport(noConfig(key))
		default:
			_ = item.FromRemoveRepositorySuccessReport(removed(key, result.files))
		}
		if err == nil && s.cfg.RemoteHTTP != nil {
			s.cfg.RemoteHTTP.Remove(key)
		}
		report.Reports = append(report.Reports, item)
	}
	switch {
	case failures == 0:
		report.StatusMessage = msgAllRemoved
		return artgen.DeleteRepositories200JSONResponse(report), nil
	case stopped == len(keys):
		report.StatusMessage = msgAllFailed
		return artgen.DeleteRepositories409JSONResponse(report), nil
	case failures == len(keys):
		report.StatusMessage = msgAllFailed
		return artgen.DeleteRepositories500JSONResponse(report), nil
	default:
		report.StatusMessage = msgSomeFailed
		return artgen.DeleteRepositories207JSONResponse(report), nil
	}
}
