package artifactshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// restoredMessage is the plain-text body of a restore, as documented.
const restoredMessage = "Successfully restored trash items"

// RegisterTrashRoutes serves what the generated routes cannot: trash paths
// that span segments (the generated clean and restore routes match one
// segment, and answer that case with the same functions), the trash can's
// storage listing under its auto-trashcan key, and zap. The patterns are the
// ones the spec derives, so, registered before the router's stubs of the
// hand-written operations, they replace them.
func (s ArtifactoryAPI) RegisterTrashRoutes(r chi.Router) {
	r.Delete("/artifactory/api/trash/clean/*", s.cleanTrashPath)
	r.Post("/artifactory/api/trash/restore/*", s.restoreTrashPath)
	r.Get(storagePrefix+trash.Repository, s.trashStorage)
	r.Get(storagePrefix+trash.Repository+"/*", s.trashStorage)
	for _, p := range httpkit.ChiPatterns("/artifactory/api/zap/{repoPath}") {
		r.Post(p, s.zapCache)
	}
}

func (s ArtifactoryAPI) trashService(st Store) *trash.Service {
	return &trash.Service{Store: st, Items: s.Items(st)}
}

// trashRefusalf refuses a trash operation. Artifactory reports a signed-in
// caller without the right as 400, not 403, as the spec documents; an
// anonymous caller is told to authenticate.
func trashRefusalf(p kernel.Principal, format string, a ...any) error {
	if p.Anonymous {
		return kernel.ErrUnauthenticated
	}
	return httpkit.BadRequestf(format, a...)
}

// EmptyTrashCan purges every trashed item. Admin only; the blobs are
// reclaimed by the next garbage collection.
func (s ArtifactoryAPI) EmptyTrashCan(
	ctx context.Context,
	_ artgen.EmptyTrashCanRequestObject,
) (artgen.EmptyTrashCanResponseObject, error) {
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	p, err := httpkit.Principal(ctx)
	if err != nil {
		return nil, err
	}
	if !p.Admin {
		return nil, trashRefusalf(p, "Only an administrator can empty the trash can")
	}
	svc := s.trashService(st)
	svc.AuthorizeBatch = func(ctx context.Context, _ []model.TrashEntry) error {
		p, _, err := s.CurrentAccess(ctx)
		if err != nil {
			return fmt.Errorf("current trash administrator: %w", err)
		}
		if !p.Admin {
			return trashRefusalf(p, "Only an administrator can empty the trash can")
		}
		return nil
	}
	if _, err := svc.Empty(ctx); err != nil {
		return nil, s.ItemError(ctx, "empty trash", err)
	}
	return artgen.EmptyTrashCan202Response{}, nil
}

// DeleteItemFromTrashCan is the one-segment form of the clean route.
func (s ArtifactoryAPI) DeleteItemFromTrashCan(
	ctx context.Context,
	req artgen.DeleteItemFromTrashCanRequestObject,
) (artgen.DeleteItemFromTrashCanResponseObject, error) {
	if err := s.cleanTrash(ctx, req.RepoPath); err != nil {
		return nil, err
	}
	return artgen.DeleteItemFromTrashCan204Response{}, nil
}

func (s ArtifactoryAPI) cleanTrashPath(w http.ResponseWriter, r *http.Request) {
	rp := strings.TrimPrefix(r.URL.Path, "/artifactory/api/trash/clean/")
	if err := s.cleanTrash(r.Context(), rp); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cleanTrash purges what was trashed at repoPath. The caller needs delete or
// manage on the original repository; once that repository is gone only an
// admin can. Cleaning a path with nothing trashed succeeds: what the caller
// wanted gone is gone.
func (s ArtifactoryAPI) cleanTrash(ctx context.Context, repoPath string) error {
	st, err := s.content()
	if err != nil {
		return err
	}
	key, rest := cutRepoPath(repoPath)
	if key == "" {
		return httpkit.BadRequestf("a trash path starts with the original repository key")
	}
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		return err
	}
	if !p.Admin {
		c, err := st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return trashRefusalf(p, "Only an administrator can clean trash of a deleted repository")
		case err != nil:
			return s.InternalError(ctx, "get repository", err)
		case !removes(acc, c, rest):
			return trashRefusalf(p, "Delete or manage permission on '%s' is required", key)
		}
	}
	svc := s.trashService(st)
	svc.AuthorizeBatch = func(ctx context.Context, _ []model.TrashEntry) error {
		p, acc, err := s.CurrentAccess(ctx)
		if err != nil {
			return fmt.Errorf("current trash cleaner: %w", err)
		}
		if p.Admin {
			return nil
		}
		c, err := st.Repos().Get(ctx, key)
		if errors.Is(err, kernel.ErrNotFound) {
			return trashRefusalf(p, "Only an administrator can clean trash of a deleted repository")
		}
		if err != nil {
			return fmt.Errorf("current trash repository: %w", err)
		}
		if !removes(acc, c, rest) {
			return trashRefusalf(p, "Delete or manage permission on '%s' is required", key)
		}
		return nil
	}
	if _, err := svc.Clean(ctx, key, rest); err != nil {
		return s.ItemError(ctx, "clean trash", err)
	}
	return nil
}

// RestoreItemFromTrashCan is the one-segment form of the restore route.
func (s ArtifactoryAPI) RestoreItemFromTrashCan(
	ctx context.Context,
	req artgen.RestoreItemFromTrashCanRequestObject,
) (artgen.RestoreItemFromTrashCanResponseObject, error) {
	if err := s.restoreTrash(
		ctx,
		req.FromPath,
		httpkit.Deref(req.Params.To),
		req.Params.TransactionSize,
	); err != nil {
		return nil, err
	}
	return artgen.RestoreItemFromTrashCan202TextResponse(restoredMessage), nil
}

func (s ArtifactoryAPI) restoreTrashPath(w http.ResponseWriter, r *http.Request) {
	from := strings.TrimPrefix(r.URL.Path, "/artifactory/api/trash/restore/")
	q := r.URL.Query()
	var size *int
	if v := q.Get("transaction-size"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err != nil || n < 1 {
			httpkit.WriteErr(
				w,
				r,
				httpkit.BadRequestf("transaction-size must be a positive integer"),
			)
			return
		}
		size = &n
	}
	if err := s.restoreTrash(r.Context(), from, q.Get("to"), size); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(restoredMessage))
}

// restoreTrash moves what was trashed at from into to, a repository key
// with an optional path, or, when to is empty, back to where it was, as
// 7.161.26's TrashcanResource.restoreFromTrash takes the trashed path for a
// missing to. The destination must be a local or federated repository.
// trashRestoreAuthority says what the caller needs of each item.
func (s ArtifactoryAPI) restoreTrash(
	ctx context.Context,
	from, to string,
	size *int,
) error {
	st, err := s.content()
	if err != nil {
		return err
	}
	if strings.TrimSpace(to) == "" {
		to = from
	}
	fromKey, fromPath := cutRepoPath(from)
	toKey, toPath := cutRepoPath(to)
	if fromKey == "" {
		return httpkit.BadRequestf("a trash path starts with the original repository key")
	}
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		return err
	}
	dst, err := st.Repos().Get(ctx, toKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return httpkit.BadRequestf("Destination repository '%s' does not exist", toKey)
	case err != nil:
		return s.InternalError(ctx, "get repository", err)
	case dst.Class != repo.Local && dst.Class != repo.Federated:
		return httpkit.BadRequestf("Items can be restored only into a local repository; '%s' is %s",
			toKey, dst.Class)

	}
	authority := &trashRestoreAuthority{store: st, from: from, to: to, destination: dst}
	permit, err := authority.permit(ctx, p, acc)
	if err != nil {
		return s.ItemError(ctx, "trash restore authority", err)
	}

	svc := s.trashService(st)
	svc.AuthorizeBatch = func(ctx context.Context, entries []model.TrashEntry) error {
		current, acc, err := s.CurrentAccess(ctx)
		if err != nil {
			return fmt.Errorf("current trash restorer: %w", err)
		}
		permit, err := authority.permit(ctx, current, acc)
		if err != nil {
			return err
		}
		if permit != nil {
			for _, entry := range entries {
				to, ok := authority.landed(entry.Record)
				if !ok || !permit(entry.Record, to) {
					return trash.ErrNotPermitted
				}
			}
		}
		return nil
	}
	if size != nil {
		svc.Batch = *size
	}
	_, err = svc.Restore(ctx, fromKey, fromPath,
		trash.Destination{Repo: dst, Path: toPath}, p.Name,
		func(rec model.TrashRecord, to string) bool { return authority.record(permit, rec, to) })
	switch {
	case errors.Is(err, trash.ErrNotPermitted):
		if authority.modelRelocation {
			return trashRefusalf(
				p,
				"Private model metadata must be restored to its original repository and paths",
			)
		}
		if authority.nativeMetadataRelocation {
			return trashRefusalf(
				p,
				"Native metadata must be restored to its original repository and paths",
			)
		}
		if authority.landingRefused != "" {
			return trashRefusalf(p, "Delete permission on '%s' is required", authority.landingRefused)
		}
		return trashRefusalf(p, trashRestoreRefusal, strings.Trim(from, "/"))
	case errors.Is(err, trash.ErrNothingTrashed):
		return apierror.New(http.StatusNotFound, fmt.Sprintf("Nothing is trashed at '%s'", from))
	case errors.Is(err, item.ErrConflict), errors.Is(err, kernel.ErrInvalidItemPath):
		return apierror.New(http.StatusConflict, err.Error())
	case err != nil:
		return s.ItemError(ctx, "restore trash", err)
	}
	return nil
}

// removes reports whether a may take what lies at path in c out of the
// trash can: delete or manage there. Manage is accepted on its own because
// a permission can grant it without delete.
func removes(a itemkit.Access, c repo.Config, path string) bool {
	return a.File(c, path, api.ActionDelete) || a.File(c, path, api.ActionManage)
}

// opensTrash reports whether a's rights at path in c open the trash can's
// root to it: deploy or manage. Manage is accepted on its own because a
// permission can grant it without deploy.
func opensTrash(a itemkit.Access, c repo.Config, path string, folder bool) bool {
	return a.Item(c, path, folder, api.ActionWrite) ||
		a.Item(c, path, folder, api.ActionManage)
}

// seesTrash reports whether a sees what was trashed from path in c: read,
// and deploy or manage, there. A caller that deploys but may not read gets
// an empty root and is refused below it, as captured on JFrog 7.184.0.
func seesTrash(a itemkit.Access, c repo.Config, path string, folder bool) bool {
	return a.Item(c, path, folder, api.ActionRead) && opensTrash(a, c, path, folder)
}

// cutRepoPath splits "key/some/path" into the key and the path, as given.
func cutRepoPath(rp string) (key, rest string) {
	key, rest, _ = strings.Cut(strings.Trim(rp, "/"), "/")
	return key, rest
}

// trashStorage answers the storage API for the auto-trashcan repository
// with the views it serves for any other repository (#455): its root holds
// a folder per repository with trashed items, below which lie the trashed
// paths. An administrator sees all of it; anyone else what trashSight
// allows, in every view.
//
// While the trash can is off, every view answers 404, root included and to
// an administrator too, as a path that is not there does: 7.x fixed its
// trashed files being reachable through the native browser while the trash
// can was off (RTDEV-97807, SaaS 7.170.0). The check runs before the caller's
// rights are weighed, as a repository that does not exist answers 404 before
// them. What the trash can holds is kept, for restore, clean and empty.
func (s ArtifactoryAPI) trashStorage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	q, err := rawQuery(r.URL.RawQuery)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	caller, err := httpkit.Principal(ctx)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	switch cfg, err := trash.Settings(ctx, st); {
	case err != nil:
		httpkit.WriteErr(w, r, s.InternalError(ctx, "trash can settings", err))
		return
	case !cfg.Enabled:
		httpkit.WriteErr(w, r, itemkit.ItemNotFound())
		return
	}
	// The file list refuses an anonymous caller first, here as in any
	// repository (getStorage, #1573).
	if caller.Anonymous && q.Has("list") {
		httpkit.WriteErr(w, r, apierror.New(http.StatusForbidden,
			"This resource is available to authenticated users only."))
		return
	}
	mode, err := storageMode(q)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	dir := strings.Trim(strings.TrimPrefix(
		strings.TrimPrefix(r.URL.Path, storagePrefix+trash.Repository), "/"), "/")
	key, rest := cutRepoPath(dir)
	p, sees, err := s.trashSight(ctx, st, key, rest)
	if errors.Is(err, errTrashRefused) {
		err = trashRefusal(mode, dir, p)
	}
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	if mode == "permissions" && !p.Admin {
		httpkit.WriteErr(w, r, trashRefusal(mode, dir, p))
		return
	}
	v := trashView{
		svc: s.trashService(st), dir: dir, sees: sees,
		base:     baseurl.From(ctx) + storagePrefix + trash.Repository,
		download: baseurl.From(ctx) + "/artifactory/" + trash.Repository,
		slash:    strings.HasSuffix(r.URL.Path, "/"),
	}
	n, err := v.target(ctx)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		httpkit.WriteErr(w, r, trashMiss(mode, dir))
		return
	case err != nil:
		httpkit.WriteErr(w, r, s.InternalError(ctx, "find trash", err))
		return
	}
	// The folder check let the path through; an item needs the exact right,
	// as the storage API asks once it has found the item.
	if n.Entry != nil && sees != nil && !sees(n.Entry.Record.Item) {
		httpkit.WriteErr(w, r, trashRefusal(mode, dir, p))
		return
	}
	// The file list and a folder's info are written as they are read, as
	// a repository's are.
	if mode == "list" || mode == "" && n.Folder {
		var l *httpkit.ListStream
		if mode == "list" {
			l, err = v.list(ctx, n, q)
		} else {
			l, err = v.folderInfo(ctx)
		}
		if err != nil {
			httpkit.WriteErr(w, r, s.ItemError(ctx, "trash "+mode, err))
			return
		}
		_ = l.Write(w)
		return
	}
	media, body, err := v.view(ctx, mode, n, q)
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "trash "+mode, err))
		return
	}
	w.Header().Set("Content-Type", media)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}

// errTrashRefused is trashSight's refusal, which trashStorage answers in
// the view's words (trashRefusal).
var errTrashRefused = errors.New("trash can refused")

// trashRefusal is a trash can view's answer to a caller trashSight refuses,
// as for any local repository: 7.x keeps the trash can in one, so its item
// info and statistics refuse with prepareUnAuthorizedResponse's 403 under
// the auto-trashcan key, its properties are empty, and the add-on's views
// refuse with the mappers' answer (storageRefused, addonRefused).
func trashRefusal(mode, dir string, p kernel.Principal) error {
	switch mode {
	case "", "stats":
		return storageRefused(trash.Repository, dir, p)
	case "properties":
		return noProperties()
	}
	return addonRefused(p)
}

// trashMiss is a trash can view's answer for a path that holds nothing the
// caller sees, as for any local repository's miss (storageView.miss).
func trashMiss(mode, dir string) error {
	switch mode {
	case "":
		return apierror.New(http.StatusNotFound, textNoItem)
	case "stats":
		return apierror.New(http.StatusNotFound, textNoItemPath)
	case "properties":
		return noProperties()
	}
	return addonMiss(mode, trash.Repository, dir)
}

// trashView is one storage request on the trash can: the path asked for,
// below the auto-trashcan key, and what the caller sees. base is the
// storage API URL of the trash can, download its download URL, and slash
// whether the request's path ended in "/".
type trashView struct {
	svc      *trash.Service
	dir      string
	sees     func(model.Item) bool
	base     string
	download string
	slash    bool
}

// uri is the storage API URL of p, a path in the trash can ("" for its root).
func (v trashView) uri(p string) string {
	if p == "" {
		return v.base
	}
	return v.base + "/" + httpkit.EscapePath(p)
}

// target finds what the trash can holds at the path: the root, which is
// always there, a trashed item, or a folder holding what the caller sees
// was trashed below it. Anything else is kernel.ErrNotFound. Whether the
// caller sees anything below the path is asked of the first entries there,
// not of the whole tree.
//
// The root's is asked too, though the root is always there: the collected
// read this replaced read the trash for every path, so a failing store
// failed every view, and still does.
func (v trashView) target(ctx context.Context) (trash.Node, error) {
	n := trash.Node{Path: v.dir, Folder: true}
	holds, err := v.svc.Holds(ctx, v.dir, v.sees)
	if err != nil {
		return n, err //nolint:wrapcheck // the trash service wraps its own
	}
	key, rest := cutRepoPath(v.dir)
	if key == "" {
		return n, nil
	}
	if rest == "" {
		if !holds {
			return n, kernel.ErrNotFound
		}
		return n, nil
	}
	e, err := v.svc.Find(ctx, key, rest)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && !holds:
		return n, kernel.ErrNotFound
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return n, err //nolint:wrapcheck // as above
	// A file trashed where a folder later held trashed items gives way to
	// the folder, as in Below.
	case !holds || e.Record.Item.Folder:
		n.Entry, n.Folder = &e, e.Record.Item.Folder
	}
	return n, nil
}

// nodes are the trash can's tree below the path, direct children or (deep)
// every descendant, read a store page at a time in Below's order.
func (v trashView) nodes(deep bool) *kernel.Pages[trash.Node] {
	return kernel.NewPages(v.svc.Walk(v.dir, deep, v.sees).Page, kernel.MaxLimit)
}

// view renders the view mode selects, as getStorage does for a repository,
// but for the file list and a folder's info, which trashStorage streams.
func (v trashView) view(
	ctx context.Context,
	mode string,
	n trash.Node,
	q url.Values,
) (string, any, error) {
	switch mode {
	case "properties":
		return v.properties(ctx, n, q.Get("properties"))
	case "stats":
		return v.stats()
	case "lastModified":
		return v.lastModified(ctx, n)
	case "permissions":
		// No permission target can name the trash can (RTFACT-30167): who
		// sees a trashed item follows from the repository it was deleted
		// from, which this view does not describe.
		return "", nil, httpkit.BadRequestf(
			"the permissions view does not apply to the %s repository",
			trash.Repository,
		)
	}
	return mediaFileInfo, trashFileInfo(v.uri(v.dir), v.dir, *n.Entry), nil
}

// trashItem is how a node of the trash can's tree shows in a view: the
// trashed item as recorded, whose properties last changed when it was
// trashed, as that set its trash.* properties. A folder only implied by
// what was trashed below it has no record, and so no times.
func trashItem(n trash.Node) model.Item {
	if n.Entry == nil {
		return model.Item{Folder: n.Folder}
	}
	it := n.Entry.Record.Item
	it.Folder, it.PropertiesModified = n.Folder, n.Entry.DeletedAt
	return it
}

// folderInfo is a trash can folder's FolderInfo, its children written a
// store page at a time (decision 0043, "Streaming complete lists").
func (v trashView) folderInfo(ctx context.Context) (*httpkit.ListStream, error) {
	// A document of strings and an empty array, which always splits.
	env, _ := httpkit.EnvelopeOf(map[string]any{
		"repo": trash.Repository, "path": "/" + v.dir, "children": []map[string]any{},
		"uri": v.uri(v.dir),
	}, "children")
	//nolint:wrapcheck // the trash service's error, which the handler maps
	return httpkit.StreamList(ctx, v.nodes(false),
		func(c trash.Node) (map[string]any, bool, error) {
			return map[string]any{"uri": "/" + path.Base(c.Path), "folder": c.Folder}, true, nil
		},
		httpkit.ListOptions{ContentType: mediaFolderInfo, Envelope: env})
}

// list is the FileList view of a trash can folder, with the parameters it
// takes on any other repository, written a store page at a time. The
// tree's nodes come in path order, which is their entries' uri order, the
// order render sorts by.
func (v trashView) list(
	ctx context.Context,
	n trash.Node,
	q url.Values,
) (*httpkit.ListStream, error) {
	if !n.Folder {
		return nil, expectedFolder(trash.Repository, v.dir)
	}
	l, err := parseListing(q)
	if err != nil {
		return nil, err
	}
	// A constant document, which always splits.
	env, _ := httpkit.EnvelopeOf(map[string]any{
		"uri": v.uri(v.dir), "created": httpkit.FormatTime(time.Now()),
		"files": []map[string]any{},
	}, "files")
	walk, root := v.svc.Walk(v.dir, l.isDeep, v.sees), l.shouldIncludeRootPath
	read := func(ctx context.Context, p kernel.Page) ([]trash.Node, string, error) {
		nodes, next, err := walk.Page(ctx, p)
		if root {
			// The folder itself, at "/", sorts before every entry below it;
			// a node with no path stands for it.
			nodes, root = append([]trash.Node{{}}, nodes...), false
		}
		return nodes, next, err //nolint:wrapcheck // the trash service wraps its own
	}
	//nolint:wrapcheck // the trash service's error, which the handler maps
	return httpkit.StreamList(ctx, kernel.NewPages(read, kernel.MaxLimit),
		func(c trash.Node) (map[string]any, bool, error) {
			if c.Path == "" {
				return l.rootEntry(trashItem(n)), true, nil
			}
			m, ok := l.entry(v.dir, listed{path: c.Path, item: trashItem(c)})
			return m, ok, nil
		},
		httpkit.ListOptions{ContentType: mediaFileList, Envelope: env})
}

// properties is the properties view of a trashed item: its own properties
// and the trash.* ones, as Artifactory keeps both on the item in the trash
// can (TrashServiceImpl.buildDeletedItemProperties in 6.20). The folder of a
// deleted repository has those of the repository's root in the same way, as
// captured on JFrog 7.184.0. A folder only implied by what was trashed below
// it has none.
func (v trashView) properties(ctx context.Context, n trash.Node, names string) (string, any, error) {
	if key, rest := cutRepoPath(v.dir); key != "" && rest == "" {
		root, err := v.svc.Root(ctx, key)
		switch {
		case err == nil && (v.sees == nil || v.sees(root.Record.Item)):
			n.Entry = &root
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return "", nil, err //nolint:wrapcheck // the trash service wraps its own
		}
	}
	if n.Entry == nil {
		return "", nil, noProperties()
	}
	props := model.Properties{}
	maps.Copy(props, n.Entry.Record.Properties)
	maps.Copy(props, trashProperties(*n.Entry))
	if names != "" {
		want := pkgroute.SplitValues(names)
		maps.DeleteFunc(props, func(k string, _ []string) bool { return !slices.Contains(want, k) })
	}
	if len(props) == 0 {
		return "", nil, noProperties()
	}
	return mediaProperties, map[string]any{"uri": v.uri(v.dir), "properties": props}, nil
}

// stats is the download statistics view of what the trash can holds, as
// a repository's (storageView.stats): zero counts for a trashed file, as
// Artifactory trashes a copy of the file, which nothing has downloaded,
// and for a folder or the root, which keep none, under the download URL of
// the path as the request gave it.
func (v trashView) stats() (string, any, error) {
	u := v.download
	if v.dir != "" {
		u += "/" + httpkit.EscapePath(v.dir)
	}
	if v.slash {
		u += "/"
	}
	return mediaStats, statsBody(u, model.ItemStats{}), nil
}

// lastModified is the last-modified view: a trashed file's modification
// time, or for a folder the newest item the caller sees below it.
func (v trashView) lastModified(ctx context.Context, n trash.Node) (string, any, error) {
	newest, at := trashItem(n), v.dir
	if n.Folder {
		// The walk meets the nodes in Below's order, so a tie goes to the
		// node Below listed first, as it did.
		pages := v.nodes(true)
		for {
			nodes, ok, err := pages.Next(ctx)
			if err != nil {
				return "", nil, err //nolint:wrapcheck // the trash service wraps its own
			}
			if !ok {
				break
			}
			for _, c := range nodes {
				if it := trashItem(c); it.Modified.After(newest.Modified) {
					newest, at = it, c.Path
				}
			}
		}
		if newest.Modified.IsZero() {
			return "", nil, itemkit.ItemNotFound()
		}
	}
	return mediaLastModified, map[string]any{
		"uri": v.uri(at), "lastModified": httpkit.FormatTime(newest.Modified),
	}, nil
}

// trashSight decides what a caller sees of the trash can at key/rest, as
// 7.x filters it from 7.41.4 (decision 0010): what was trashed from the
// repositories where it holds read, and deploy or manage, judged at each
// item's original path so exclude patterns hold, and no trash can at all
// for a caller that holds neither deploy nor manage anywhere. A path below
// the root where it sees nothing is refused before
// the trash is read, so a refusal never tells it whether anything is
// trashed there.
//
// An administrator gets a nil filter. Only it sees the trash of a deleted
// repository, which has no configuration left to judge a permission by, as
// for clean and restore. Anonymous is refused even holding deploy, an
// inferred choice: the listing names who deleted each item.
func (s ArtifactoryAPI) trashSight(
	ctx context.Context,
	st Store,
	key, rest string,
) (kernel.Principal, func(model.Item) bool, error) {
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil || p.Admin {
		return p, nil, err
	}
	if p.Anonymous {
		return p, nil, errTrashRefused
	}
	var origins []repo.Config
	if key == "" {
		// The root shows to a holder of deploy or manage anywhere, so every
		// repository is a candidate.
		origins, err = st.Repos().List(ctx, port.RepoFilter{})
		if err != nil {
			return p, nil, s.InternalError(ctx, "list repositories", err)
		}
	} else {
		c, err := st.Repos().Get(ctx, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return p, nil, errTrashRefused
		case err != nil:
			return p, nil, s.InternalError(ctx, "get repository", err)
		}
		origins = []repo.Config{c}
	}
	byKey := make(map[string]repo.Config, len(origins))
	allowed := false
	for _, c := range origins {
		byKey[c.Key] = c
		if key == "" {
			allowed = allowed || opensTrash(acc, c, rest, true)
			continue
		}
		// A folder shows when something below it does.
		allowed = seesTrash(acc, c, rest, true)
	}
	if !allowed {
		return p, nil, errTrashRefused
	}
	return p, func(it model.Item) bool {
		c, ok := byKey[it.RepoKey]
		return ok && seesTrash(acc, c, it.FullPath(), it.Folder)
	}, nil
}

// trashFileInfo is a trashed file's storage info, with when and by whom it
// was deleted, as Artifactory records them in trash.* properties.
func trashFileInfo(uri, dir string, e model.TrashEntry) map[string]any {
	it := e.Record.Item
	return map[string]any{
		"repo": trash.Repository, "path": "/" + dir,
		"created": httpkit.FormatTime(it.Created), "createdBy": it.CreatedBy,
		"lastModified": httpkit.FormatTime(it.Modified), "modifiedBy": it.ModifiedBy,
		"lastUpdated": httpkit.FormatTime(it.Updated), "mimeType": it.MimeType,
		"size": fmt.Sprint(it.Size), "checksums": itemkit.ChecksumsJSON(it.Actual),
		"originalChecksums": itemkit.ChecksumsJSON(it.Original),
		"properties":        trashProperties(e),
		"uri":               uri,
	}
}

// trashProperties are the properties Artifactory sets on an item it moves
// to the trash can, with 6.20's values (TrashServiceImpl
// .buildDeletedItemProperties). The time is in Unix milliseconds, as 7.x
// keeps it too: RTFACT-29920 compares trash.time with an epoch in
// milliseconds. The repository type is RepoType.getType(), the enumeration
// name in lower case, which is yum for rpm.
func trashProperties(e model.TrashEntry) model.Properties {
	it := e.Record.Item
	props := model.Properties{
		"trash.time":               {strconv.FormatInt(e.DeletedAt.UnixMilli(), 10)},
		"trash.deletedBy":          {e.DeletedBy},
		"trash.originalRepository": {it.RepoKey},
		"trash.originalPath":       {it.FullPath()},
	}
	if t := e.Record.PackageType; t != "" {
		props["trash.originalRepositoryType"] = []string{strings.ToLower(repo.PackageTypeName(t))}
	}
	return props
}

// RunGarbageCollection runs a pass and answers when it is done. Admin only.
// A pass another instance is running counts as done: it collects the same
// store.
func (s ArtifactoryAPI) RunGarbageCollection(
	ctx context.Context,
	_ artgen.RunGarbageCollectionRequestObject,
) (artgen.RunGarbageCollectionResponseObject, error) {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return nil, err
	}
	c, err := s.collector()
	if err != nil {
		return nil, err
	}
	if _, err := c.Run(ctx); err != nil {
		return nil, s.InternalError(ctx, "garbage collection", err)
	}
	return artgen.RunGarbageCollection200Response{}, nil
}

func (s ArtifactoryAPI) collector() (*gc.Collector, error) {
	if s.cfg.GC != nil {
		return s.cfg.GC, nil
	}
	st, err := s.content()
	if err != nil {
		return nil, err
	}
	c, err := gc.New(st, s.cfg.Blobs, gc.Options{Tokens: s.cfg.Access.Tokens, OnPass: s.cfg.GCOnPass})
	if err != nil {
		return nil, fmt.Errorf("garbage collector: %w", err)
	}
	return c, nil
}

// zapCache marks a remote cache's items at a path as expired. The path must
// use the <key>-cache alias; the caller needs delete or manage on the remote
// repository.
func (s ArtifactoryAPI) zapCache(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	rp := strings.Trim(strings.TrimPrefix(r.URL.Path, "/artifactory/api/zap/"), "/")
	key, rest := cutRepoPath(rp)
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	c, cached, err := itemkit.ResolveRepo(ctx, st, key)
	switch {
	case err != nil:
		httpkit.WriteErr(w, r, s.ItemError(ctx, "resolve zap target", err))
		return
	case !cached:
		httpkit.WriteErr(
			w,
			r,
			httpkit.BadRequestf("Zap applies to a remote repository's cache: use '%s'",
				key+model.CacheSuffix),
		)
		return
	case !acc.File(c, rest, api.ActionDelete) && !acc.File(c, rest, api.ActionManage):
		httpkit.WriteErr(w, r, httpkit.Denied(p))
		return
	}
	if _, err := s.Items(st).Zap(ctx, item.Target{Repo: c, Cached: true, Path: rest}); err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "zap", err))
		return
	}
	if s.RemoteSources != nil {
		// 7.x's zap also clears the missed-retrieval cache, so a path
		// refused for its upstream label is fetched again at once.
		s.RemoteSources.ForgetRefusals(c.Key, rest)
	}
	httpkit.WriteJSON(w, http.StatusOK, map[string]string{
		"Message": "Completed zapping cache in path " + rp,
	})
}
