package artifactshttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// RegisterItemRoutes serves the item paths (decision 0002) and the AQL
// search on r. Like every registrar here, it must run before the router
// stubs the spec's hand-written operations: the routes take exactly the
// methods and patterns the spec derives (httpkit.ChiPatterns), and a stub
// is registered only where no handler claimed one, so each route replaces
// its 501 stub rather than sitting beside it. HEAD is not in the spec; it
// shares the GET handler. Item routes are outside the management body
// limit: an upload is streamed, however large.
func (s ArtifactoryAPI) RegisterItemRoutes(r chi.Router) {
	for _, p := range httpkit.ChiPatterns("/artifactory/{repoKey}/{filePath}") {
		r.Put(p, s.deployItem)
		r.Get(p, s.GetItem)
		r.Head(p, s.GetItem)
		r.Delete(p, s.deleteItem)
	}
	r.Post("/artifactory/api/search/aql", s.searchAQL)
}

// RootSlash adds the trailing slash to the path of a request for a
// repository's root that the item routes serve with one: DELETE
// /artifactory/<key>, and a copy or move of <key>. JFrog 7.184.0 answers
// both forms of the delete and of the move alike; a copy is [I]. Only these
// methods are rewritten, because a route of the bare key would answer every
// other method on it 405 in place of 404. It runs before chi routes the
// request. A key needs no escape, so one that holds an escape or a matrix
// parameter names no root.
func RootSlash(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if namesBareRoot(r.Method, r.URL.EscapedPath()) {
			r.URL.Path, r.URL.RawPath = r.URL.Path+"/", ""
		}
		next.ServeHTTP(w, r)
	})
}

func namesBareRoot(method, escaped string) bool {
	prefixes := []string{"/artifactory/"}
	switch method {
	case http.MethodDelete:
	case http.MethodPost:
		prefixes = []string{"/artifactory/api/copy/", "/artifactory/api/move/"}
	default:
		return false
	}
	for _, prefix := range prefixes {
		key, ok := strings.CutPrefix(escaped, prefix)
		// No repository has the key "api" (httpkit.NotAPI).
		if ok && key != "" && key != "api" && !strings.ContainsAny(key, "/;%") {
			return true
		}
	}
	return false
}

// PrivateItem reports the paths that only a format's own protocol serves,
// which the router passes to the item kit (itemkit.Deps.Private): Hugging
// Face's Xet and Conda's shards, the machine learning formats' private
// files and Chef's metadata.
func PrivateItem(c repo.Config, p string) bool {
	return protocolPrivateItem(c, p) || machineLearningPrivate(c, p) || chefMetadataItem(c, p)
}

// builds returns the service that writes items on behalf of builds, with
// the same format hooks, and settings, as items.
func (s ArtifactoryAPI) builds(st Store) *build.Service {
	svc := &build.Service{
		Store: st, Blobs: s.cfg.Blobs, Formats: s.Format,
		AllowDuplicateEntries: s.cfg.AllowDuplicateBuildEntries,
		Gate:                  s.Gate,
		Protector:             s.Protector,
	}
	if s.cfg.Work != nil {
		svc.Work = s.cfg.Work
	}
	return svc
}

// deployItem answers PUT on an item path: a file, a folder (trailing slash),
// a checksum deploy, or a checksum sidecar for an existing file.
func (s ArtifactoryAPI) deployItem(w http.ResponseWriter, r *http.Request) {
	s.deployEscapedItem(w, r, strings.TrimPrefix(r.URL.EscapedPath(), "/artifactory/"), itemkit.DeployRefusal)
}

// deployEscapedItem also serves package APIs that expose ordinary item PUTs.
// Keeping the original request preserves its error envelope and base URL.
// refuse answers an overwrite the caller may not make: only the item route
// hides it, since 7.x's package endpoints are closed code.
func (s ArtifactoryAPI) deployEscapedItem(
	w http.ResponseWriter,
	r *http.Request,
	escaped string,
	refuse func(context.Context, *item.OverwriteDeniedError) error,
) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	req, err := itemkit.ParseEscapedItemPath(escaped)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	c, cached, err := itemkit.ResolveRepo(ctx, st, req.Key)
	if err == nil {
		c, err = itemkit.ItemDeployTarget(ctx, st, c, cached)
	}
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "resolve deploy target", err))
		return
	}
	// c is now where the file lands, a virtual repository's default
	// deployment repository included, and Write, as Delete for an
	// overwrite below, is checked on its path: 7.x checks the deploy path
	// on the target repository (UploadServiceImpl.validateRequestAndUpload,
	// assertValidDeployPathAndPermissions), and a virtual repository has
	// no permission target of its own.
	if !acc.Item(c, req.Path, req.IsFolder, api.ActionWrite) {
		httpkit.WriteErr(w, r, httpkit.Denied(p))
		return
	}
	if req.Path == "" {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("a deploy needs a path inside the repository"))
		return
	}
	svc := s.Items(st)
	t := item.Target{Repo: c, Path: req.Path}
	explode := strings.EqualFold(r.Header.Get("X-Explode-Archive"), "true") ||
		strings.EqualFold(r.Header.Get("X-Explode-Archive-Atomic"), "true")
	t.CheckCurrent = s.PublicationCheck(c)
	if explode {
		check := t.CheckCurrent
		// Archive authorization is on the submitted archive operation, as
		// its overwrite flag has always been; entries are server-expanded.
		t.CheckCurrent = func(ctx context.Context, _ string, _ bool, want api.Actions) error {
			return check(ctx, req.Path, false, want)
		}
	}
	byChecksum := strings.EqualFold(r.Header.Get("X-Checksum-Deploy"), "true")
	// Overwriting replaces content, which needs the right to delete it,
	// except with the same content (item.Deploy.OverwriteIdentical). Only
	// the item service can tell that, once it holds the content, so only a
	// deploy that may not replace a file in any case is refused here.
	existing, err := st.Items().Get(ctx, c.Key, false, req.Path)
	switch {
	case err == nil && !existing.Folder && !req.IsFolder && !explode &&
		item.OverwriteNeedsDelete(req.Path) && !s.MayBeIdentical() &&
		!acc.File(c, req.Path, api.ActionDelete):
		httpkit.WriteErr(w, r, refuse(ctx, &item.OverwriteDeniedError{
			Repo: c.Key, Path: req.Path, User: p.Name,
		}))
		return
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		httpkit.WriteErr(w, r, s.InternalError(ctx, "get item", err))
		return
	}
	var it model.Item
	switch {
	case req.IsFolder:
		props, perr := s.deployProperties(ctx, acc, c, req, p)
		if perr != nil {
			httpkit.WriteErr(w, r, perr)
			return
		}
		it, err = svc.MakeFolder(ctx, t, props, p.Name)
	case explode:
		it, err = svc.Explode(ctx, item.Explode{
			Deploy: s.deployRequest(r, t, req, p),
			Atomic: strings.EqualFold(r.Header.Get("X-Explode-Archive-Atomic"), "true"),
			// Replacing files needs the right to delete them, as a deploy does;
			// it is checked at the archive's path, not per entry.
			CanOverwrite: acc.File(c, req.Path, api.ActionDelete),
		})
	case byChecksum:
		props, perr := s.deployProperties(ctx, acc, c, req, p)
		if perr != nil {
			httpkit.WriteErr(w, r, perr)
			return
		}
		d := s.fileDeploy(r, t, req, p, acc)
		d.Properties = props
		d.Retarget = retarget(st, acc, s.PublicationCheck)
		d.Reusable = s.reusable(st, r.Header.Get("X-Checksum-Deploy-Token"))
		d.OverwriteIdentical = s.MayBeIdentical()
		it, err = svc.DeployByChecksum(ctx, d)
	default:
		if artifact, alg, ok := item.Sidecar(req.Path); ok &&
			(svc.OwnsSidecars(c) || s.isFile(ctx, st, c, artifact)) {
			checksumTarget := t
			checksumTarget.Path = artifact
			s.recordChecksum(w, r, svc, checksumTarget, alg)
			return
		}
		props, perr := s.deployProperties(ctx, acc, c, req, p)
		if perr != nil {
			httpkit.WriteErr(w, r, perr)
			return
		}
		d := s.fileDeploy(r, t, req, p, acc)
		d.Properties = props
		d.Retarget = retarget(st, acc, s.PublicationCheck)
		d.OverwriteIdentical = s.MayBeIdentical()
		it, err = svc.Deploy(ctx, d)
	}
	s.answerDeploy(w, r, it, err, explode, refuse)
}

// answerDeploy writes the answer to a deploy the item service took or refused.
func (s ArtifactoryAPI) answerDeploy(
	w http.ResponseWriter,
	r *http.Request,
	it model.Item,
	err error,
	explode bool,
	refuse func(context.Context, *item.OverwriteDeniedError) error,
) {
	ctx := r.Context()
	if answered(w, err) {
		return
	}
	var overwrite *item.OverwriteDeniedError
	switch {
	case errors.As(err, &overwrite):
		httpkit.WriteErr(w, r, refuse(ctx, overwrite))
		return
	case err != nil:
		httpkit.WriteErr(w, r, s.ItemError(ctx, "deploy", err))
		return
	}
	// Every deploy names what it stored, where a format may have put it, as
	// 6.20's SuccessfulDeploymentResponseHelper does; an archive names the
	// folder it was extracted into.
	w.Header().Set("Location", itemkit.DownloadURI(ctx, it.ReportedRepoKey(), it.FullPath()))
	if explode {
		// The deployartifactsfromarchive page documents a text/plain 201
		// and gives no text. jfrog-client-go decodes any body an upload
		// answers as JSON (ExtractSha256FromResponseBody), so jf rt u
		// --explode could only work against Artifactory with no body.
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		return
	}
	httpkit.WriteJSON(w, http.StatusCreated, itemkit.ItemCreated(ctx, it))
}

// deployProperties returns the matrix parameters a file or folder deploy
// sets on what it stores. As 7.161.26 does
// (UploadServiceUtils.populateAndValidateItemPropertiesFromRequest,
// UploadServiceImpl.createDirectory), a caller who may not annotate where
// the item lands deploys it without them, which is logged, not refused, and
// the keys a caller who may annotate sends must meet 7.x's property-name
// rule, or the deploy answers 400. An archive's explode is 7.x's closed
// code, so its matrix parameters are left as they were.
func (s ArtifactoryAPI) deployProperties(
	ctx context.Context,
	acc itemkit.Access,
	c repo.Config,
	req itemkit.ItemRequest,
	p kernel.Principal,
) (model.Properties, error) {
	if len(req.Props) == 0 {
		return req.Props, nil
	}
	if !acc.Item(c, req.Path, req.IsFolder, api.ActionAnnotate) {
		s.Log().WarnContext(ctx, "deploy matrix parameters dropped: the caller may not annotate",
			"request_id", httpkit.RequestIDFrom(ctx), "user", p.Name, "repo", c.Key, "path", req.Path)
		return nil, nil //nolint:nilnil // no properties is a deploy without them
	}
	for _, key := range slices.Sorted(maps.Keys(req.Props)) {
		if model.CheckDeployPropertyName(key) != nil {
			return nil, httpkit.BadRequestf("Property key: %s is invalid due to %s",
				key, model.DeployPropertyNameRule)
		}
	}
	return req.Props, nil
}

// answered writes the status of a write the format took without making it
// (format.AcceptedError), with no body, as Artifactory answers one.
func answered(w http.ResponseWriter, err error) bool {
	var accepted *format.AcceptedError
	if !errors.As(err, &accepted) {
		return false
	}
	w.WriteHeader(accepted.Status)
	return true
}

func (ArtifactoryAPI) deployRequest(
	r *http.Request,
	t item.Target,
	req itemkit.ItemRequest,
	p kernel.Principal,
) item.Deploy {
	middleware.ContentBody(r)
	return item.Deploy{
		Target:     t,
		Body:       r.Body,
		Declared:   pkgroute.DeclaredChecksums(r.Header),
		Properties: req.Props,
		Requested:  req.Props,
		By:         p.Name,
	}
}

// fileDeploy is the deploy of one file. The format may store it under
// another name (Maven's unique snapshots), and replacing a file there needs
// the right to delete it, as at the path sent.
func (s ArtifactoryAPI) fileDeploy(
	r *http.Request,
	t item.Target,
	req itemkit.ItemRequest,
	p kernel.Principal,
	acc itemkit.Access,
) item.Deploy {
	d := s.deployRequest(r, t, req, p)
	d.CanOverwritePath = func(full string) bool { return acc.File(t.Repo, full, api.ActionDelete) }
	return d
}

// retarget is a deploy's item.Deploy.Retarget: a BEFORE_UPLOAD worker's
// modifiedRepoPath (HOOK-03) moves the deploy only to a local or
// federated repository that exists and on whose path the caller holds
// Write, as at the path it sent, so a worker never widens what the caller
// may write (baseline rule 12) [I]. Replacing a file there needs Delete,
// which the publication check of the new repository asks inside the
// write's transaction. A virtual repository's default deployment
// repository is not followed: the worker names where the file goes.
func retarget(
	st Store, acc itemkit.Access, check func(repo.Config) func(context.Context, string, bool, api.Actions) error,
) func(context.Context, item.Deploy, string, string) (item.Deploy, error) {
	return func(ctx context.Context, d item.Deploy, key, p string) (item.Deploy, error) {
		c, err := st.Repos().Get(ctx, key)
		if err != nil {
			return d, fmt.Errorf("modifiedRepoPath repository %s: %w", key, err)
		}
		if c.Class != repo.Local && c.Class != repo.Federated || !acc.Item(c, p, false, api.ActionWrite) {
			return d, fmt.Errorf("modifiedRepoPath %s/%s: %w", key, p, kernel.ErrForbidden)
		}
		d.Target = item.Target{Repo: c, Path: p, CheckCurrent: check(c)}
		d.CanOverwritePath = func(full string) bool { return acc.File(c, full, api.ActionDelete) }
		return d, nil
	}
}

// reusable decides whether a checksum deploy may store content the server
// already holds, as Artifactory does: only when the caller may read a file
// with that content. Otherwise anyone who learned a checksum could copy a
// file out of a repository it cannot read into one it can write. The
// exception is token, the checksum token of the caller's own finished
// multipart upload of the content, which no item holds until this deploy.
func (s ArtifactoryAPI) reusable(
	st Store,
	token string,
) func(context.Context, blob.Blob) (bool, error) {
	return func(ctx context.Context, b blob.Blob) (bool, error) {
		current, access, err := s.CurrentAccess(ctx)
		if err != nil {
			return false, fmt.Errorf("current checksum deploy authority: %w", err)
		}
		if token != "" && s.cfg.Multipart != nil {
			ok, err := s.cfg.Multipart.Finished(ctx, token, current.Name, b.Checksums.SHA256)
			if err != nil || ok {
				return ok, err //nolint:wrapcheck // DeployByChecksum wraps it
			}
		}
		return readsContent(ctx, st, access, b.Checksums.SHA256, s.Private)
	}
}

// readsContent reports whether the caller may read a file whose content
// has SHA-256 sum. Only files in repositories count, so content that only
// the trash can or a multipart upload holds is reused by no one; the client
// uploads it again. Neither does a file only its format's protocol serves
// (private, Deps.Private).
func readsContent(
	ctx context.Context,
	st Store,
	acc itemkit.Access,
	sum string,
	private func(repo.Config, string) bool,
) (bool, error) {
	// A nil entry is a repository that no longer exists.
	repos := map[string]*repo.Config{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		files, next, err := st.Items().FindByChecksum(ctx, kernel.Checksums{SHA256: sum}, page)
		if err != nil {
			return false, fmt.Errorf("find files by checksum: %w", err)
		}
		for _, f := range files {
			c, seen := repos[f.RepoKey]
			if !seen {
				got, err := st.Repos().Get(ctx, f.RepoKey)
				switch {
				case err == nil:
					c = &got
				case !errors.Is(err, kernel.ErrNotFound):
					return false, fmt.Errorf("get repository %s: %w", f.RepoKey, err)
				}
				repos[f.RepoKey] = c
			}
			if c != nil && !private(*c, f.FullPath()) &&
				acc.File(*c, f.FullPath(), api.ActionRead) {
				return true, nil
			}
		}
		if next == "" {
			return false, nil
		}
		page.After = next
	}
}

func (ArtifactoryAPI) isFile(
	ctx context.Context,
	st Store,
	c repo.Config,
	p string,
) bool {
	it, err := st.Items().Get(ctx, c.Key, false, p)
	return err == nil && !it.Folder
}

// Allow the checksum followed by the file name, as in sha1sum output.
const checksumSidecarLimit = 256

// recordChecksum stores a checksum sidecar upload (Maven sends one after
// each file) as the file's original checksum.
func (s ArtifactoryAPI) recordChecksum(
	w http.ResponseWriter,
	r *http.Request,
	svc *item.Service,
	t item.Target,
	alg item.Algorithm,
) {
	// A checksum is at most 64 hex characters; anything longer is not one.
	b, err := io.ReadAll(io.LimitReader(r.Body, checksumSidecarLimit))
	if err != nil {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("reading the checksum: %v", err))
		return
	}
	// Sidecars may carry "<hex>  <file name>" as sha1sum writes them.
	value, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	it, err := svc.RecordSidecar(r.Context(), t, alg, value, r.ContentLength)
	if answered(w, err) {
		return
	}
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(r.Context(), "record checksum", err))
		return
	}
	// The file the checksum was recorded on, which a format may have named
	// differently from the sidecar (UploadServiceUtils
	// .sendUploadedChecksumResponse in 6.20).
	w.Header().
		Set("Location", itemkit.DownloadURI(r.Context(), it.ReportedRepoKey(), it.FullPath()))
	w.WriteHeader(http.StatusCreated)
}

// deleteItem answers DELETE on an item path: the item and everything below
// it, into the trash can for local repositories.
func (s ArtifactoryAPI) deleteItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	req, err := itemkit.ParseItemPath(r)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	c, cached, err := itemkit.ResolveRepo(ctx, st, req.Key)
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "resolve repository", err))
		return
	}
	if c.Class == repo.Virtual {
		// 7.x deletes only in local, federated and cache repositories:
		// DeleteMethod.handle (7.161.26, 75-83) answers any other key 404
		// with no body, before any permission check (decision 0008, R6).
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !acc.File(c, req.Path, api.ActionDelete) || req.Path == "" && !p.Admin {
		if req.Path == "" {
			httpkit.WriteErr(w, r, rootDeleteRefused(req.Key, p))
			return
		}
		httpkit.WriteErr(w, r, deleteRefused(c, req.Path, p))
		return
	}
	if c.PackageType == repo.Debian && strings.HasPrefix(req.Path, "snapshots/") {
		parts := strings.Split(req.Path, "/")
		if len(parts) != 2 || parts[1] == "" {
			httpkit.WriteErr(w, r, apierror.New(http.StatusConflict,
				"Delete the complete Debian snapshot folder"))
			return
		}
		ctx = debian.WithSnapshotDelete(ctx)
	}
	t := item.Target{Repo: c, Cached: cached || c.Class == repo.Remote, Path: req.Path, CheckCurrent: s.PublicationCheck(c)}
	if req.Path == "" {
		t.CheckCurrent = s.rootDeletionCheck(t.CheckCurrent)
	}
	svc := s.Items(st)
	// A file's sidecars go with it, such as a Helm chart's .prov, so the
	// caller needs Delete on each as on the file (decision 0039).
	sidecars, err := svc.SidecarsBeside(ctx, t, t.Path)
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "sidecars", err))
		return
	}
	for _, sc := range sidecars {
		if !acc.File(c, sc.From, api.ActionDelete) {
			httpkit.WriteErr(w, r, deleteRefused(c, req.Path, p))
			return
		}
	}
	if _, err := svc.Delete(ctx, t, p.Name); err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "delete item", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rootDeletionCheck is check for the deletion of a repository's whole
// content, which also needs the caller to be an administrator still when
// the transaction holds the authority guard.
func (s ArtifactoryAPI) rootDeletionCheck(
	check func(context.Context, string, bool, api.Actions) error,
) func(context.Context, string, bool, api.Actions) error {
	return func(ctx context.Context, path string, folder bool, want api.Actions) error {
		p, _, err := s.CurrentAccess(ctx)
		if err != nil {
			return err //nolint:wrapcheck // PublicationCheck's own error
		}
		if !p.Admin {
			return fmt.Errorf("%w: %w", item.ErrPermissionDenied, httpkit.Denied(p))
		}
		return check(ctx, path, folder, want)
	}
}

// rootDeleteRefused is deleteItem's refusal of a repository's root, which is
// for administrators alone: a Delete grant on ** covers each item, and a
// repository's manager holds every action, yet neither may empty the
// repository in one request (captured on JFrog 7.184.0). A move of the root
// needs no administrator there, nor here.
//
// hideUnauthorizedResources does not change it, as 7.x's
// isForbiddenRootPathDelete never hides. The text names key as the request
// does, so it does not tell a caller without rights that a repository is
// remote.
func rootDeleteRefused(key string, p kernel.Principal) error {
	if p.Anonymous {
		return httpkit.Denied(p)
	}
	return apierror.New(http.StatusForbidden, fmt.Sprintf(
		"Artifact deletion error: Not enough permissions to delete/overwrite all artifacts under "+
			"'%s' (user: '%s' needs DELETE permission).", key, p.Name))
}

// deleteRefused is deleteItem's refusal of a caller without Delete on path,
// an item's, with the answer that hides it.
//
// While hideUnauthorizedResources is on, 7.161.26's
// assertNonRootPathDelete records ARTIFACT_NOT_FOUND in place
// of REQUIRES_DELETE_PERMISSION (3428-3444), and DeleteMethod sends it as
// 404 with its text, which names the path as RepoPath.toPrettyPath does,
// under the storing repository's key: a remote's cache's. A sidecar's
// refusal is the requested path's, as 7.x asks Delete of that path alone.
func deleteRefused(c repo.Config, path string, p kernel.Principal) error {
	key := c.Key
	if c.Class == repo.Remote {
		key += model.CacheSuffix
	}
	return apierror.Hide(httpkit.Denied(p), apierror.New(http.StatusNotFound, item.ArtifactNotFound(key, path)))
}

// GetUploadsConfig tells the JFrog CLI whether to upload large files in
// parts (internal/artifacts/core/multipart) or in one request (research 09).
func (s ArtifactoryAPI) GetUploadsConfig(
	context.Context,
	artgen.GetUploadsConfigRequestObject,
) (artgen.GetUploadsConfigResponseObject, error) {
	supported := s.cfg.Multipart != nil
	return artgen.GetUploadsConfig200JSONResponse{Supported: &supported}, nil
}
