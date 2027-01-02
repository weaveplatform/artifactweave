package artifactshttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/downloadadmission"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// copyOrMoveType is the media type of a copy or move report.
const copyOrMoveType = "application/vnd.org.jfrog.artifactory.storage.CopyOrMoveResult+json"

// RegisterTransferRoutes serves copy, move, folder archive download and
// archive entries, all hand-written in the spec, under the patterns
// httpkit.ChiPatterns derives, so, registered before the router's stubs of
// the hand-written operations, they replace the 501 stubs. An archive entry
// in a nested folder does not fit the entry pattern (a chi parameter is one
// segment) and reaches GetItem through the plain item route instead.
func (s ArtifactoryAPI) RegisterTransferRoutes(r chi.Router) {
	for _, p := range httpkit.ChiPatterns("/artifactory/api/copy/{srcRepoKey}/{srcFilePath}") {
		r.Post(p, s.copyItem)
	}
	for _, p := range httpkit.ChiPatterns("/artifactory/api/move/{srcRepoKey}/{srcFilePath}") {
		r.Post(p, s.moveItem)
	}
	for _, p := range httpkit.ChiPatterns("/artifactory/api/archive/download/{repoKey}/{path}") {
		r.Get(p, s.downloadFolderArchive)
	}
	for _, p := range httpkit.ChiPatterns("/artifactory/{repoKey}/{archivePath}!/{entryPath}") {
		r.Get(p, s.GetItem)
		r.Head(p, s.GetItem)
	}
}

// flag01 reads a 0/1 query parameter (true and false are accepted too).
func flag01(q url.Values, name string, def bool) (bool, error) {
	v := q.Get(name)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, httpkit.BadRequestf("%s must be 0 or 1", name)
	}
	return b, nil
}

func (s ArtifactoryAPI) copyItem(w http.ResponseWriter, r *http.Request) {
	s.transfer(w, r, false)
}

func (s ArtifactoryAPI) moveItem(w http.ResponseWriter, r *http.Request) {
	s.transfer(w, r, true)
}

// transfer answers POST /api/copy and /api/move. Malformed requests, and
// sources or targets that are missing or cannot take part, answer 400 with
// a report, as JFrog's copy and move pages list no 404; a caller without
// the rights gets 401 or 403. An item the target's patterns reject, or one
// the caller may not replace, answers 403 with the messages, and a folder
// whose own path the patterns reject 400, as captured on JFrog 7.184.0: the
// other items are still written. Otherwise the answer is 200 with per-item
// messages, even when items failed.
func (s ArtifactoryAPI) transfer(w http.ResponseWriter, r *http.Request, move bool) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	verb := "copy"
	if move {
		verb = "move"
	}
	srcKey, srcPath, _, err := itemkit.SplitRepoPath(
		strings.TrimPrefix(r.URL.EscapedPath(), "/artifactory/api/"+verb+"/"))
	if err != nil {
		refuseTransfer(w, err.Error())
		return
	}
	q := r.URL.Query()
	to := strings.TrimPrefix(q.Get("to"), "/")
	if to == "" {
		refuseTransfer(w, "The 'to' parameter must name the target as /<repository>/<path>")
		return
	}
	dry, err := flag01(q, "dry", false)
	if err != nil {
		refuseTransfer(w, err.Error())
		return
	}
	suppress, err := flag01(q, "suppressLayouts", true)
	if err != nil {
		refuseTransfer(w, err.Error())
		return
	}
	failFast, err := flag01(q, "failFast", false)
	if err != nil {
		refuseTransfer(w, err.Error())
		return
	}
	p, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	from, cached, err := itemkit.ResolveRepo(ctx, st, srcKey)
	var missing *apierror.Error
	switch {
	case errors.As(err, &missing) && missing.Status == http.StatusNotFound:
		refuseTransfer(w, missing.Message)
		return
	case err != nil:
		httpkit.WriteErr(w, r, s.ItemError(ctx, "resolve source repository", err))
		return
	}
	if !acc.File(from, srcPath, api.ActionRead) ||
		(move && !acc.File(from, srcPath, api.ActionDelete)) {
		httpkit.WriteErr(w, r, httpkit.Denied(p))
		return
	}
	cached = cached || from.Class == repo.Remote
	switch {
	case from.Class == repo.Virtual:
		// No source settles 7.x's answer to a copy or move out of a
		// virtual repository: its copy and move resource is closed code,
		// RTFACT-13890 asks for it, and RTFACT-17750 shows 7.11 failing it
		// with a ClassCastException [I].
		refuseTransfer(w, fmt.Sprintf("Cannot %s from the virtual repository '%s'", verb, from.Key))
		return
	case move && cached:
		refuseTransfer(w, fmt.Sprintf("Cannot move from the remote repository '%s'", from.Key))
		return
	}
	toKey, toPath, into := splitTarget(to)
	target, toCache, err := transferTarget(ctx, st, toKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		refuseTransfer(w, fmt.Sprintf("The target repository '%s' does not exist", toKey))
		return
	case err != nil:
		httpkit.WriteErr(w, r, s.InternalError(ctx, "get target repository", err))
		return
	case target.Class != repo.Local && target.Class != repo.Federated:
		refuseTransfer(w, forbiddenTarget(toKey, target.Class, toCache, verb))
		return
	}
	// The rights are checked where the source lands: inside the target
	// folder when the target names one (a trailing slash, or the root).
	dest := toPath
	if into || toPath == "" {
		dest = path.Join(toPath, path.Base(srcPath))
	}
	if !acc.File(target, dest, api.ActionWrite) {
		httpkit.WriteErr(w, r, httpkit.Denied(p))
		return
	}
	svc, src := s.Items(st), item.Target{Repo: from, Cached: cached, Path: srcPath, CheckCurrent: s.PublicationCheck(from)}
	if err := s.sidecarRights(ctx, st, acc, p, landing{
		src: src, target: target, dest: dest, shouldMove: move,
	}); err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	res, err := svc.Transfer(ctx, item.Transfer{
		From:       src,
		To:         item.Target{Repo: target, Path: toPath, CheckCurrent: s.PublicationCheck(target)},
		IntoFolder: into, Move: move, Dry: dry, FailFast: failFast,
		TranslateLayouts: !suppress,
		CanOverwritePath: func(path string) bool { return acc.File(target, path, api.ActionDelete) },
		ResetStats:       true, By: p.Name,
	})
	if err != nil {
		s.transferFailed(w, r, verb, srcKey+":"+srcPath, err)
		return
	}
	writeTransfer(w, transferStatus(res.Refused), res.Messages)
}

// transferStatus is the answer to a copy or move that refused an item, as
// captured on JFrog 7.184.0, or 200.
func transferStatus(refused item.TransferRefusal) int {
	switch refused {
	case item.ItemRefused:
		return http.StatusForbidden
	case item.FolderRejected:
		return http.StatusBadRequest
	case item.NothingRefused:
	}
	return http.StatusOK
}

// transferFailed answers the error of a copy or move, the verb, of source,
// "<repository>:<path>" as the request names it.
func (s ArtifactoryAPI) transferFailed(w http.ResponseWriter, r *http.Request, verb, source string, err error) {
	var protected *artifactsapi.ProtectedError
	switch {
	case errors.Is(err, item.ErrInvalidTransfer):
		refuseTransfer(w, strings.TrimPrefix(err.Error(), item.ErrInvalidTransfer.Error()+": "))
	case errors.Is(err, item.ErrNoSource):
		refuseTransfer(w, "The source "+source+" does not exist")
	case errors.As(err, &protected):
		// A promoted file answers in the copy and move envelope, with 409,
		// as captured on JFrog 7.184.0.
		writeTransfer(w, http.StatusConflict, []item.Message{{Level: item.LevelError, Text: protected.Error()}})
	default:
		httpkit.WriteErr(w, r, s.ItemError(r.Context(), verb, err))
	}
}

// transferTarget returns the repository a copy or move names by key, and
// whether key is a remote repository's cache. As 7.x's
// RepositoryServiceImpl.repositoryByKey finds one, a cache exists only for a
// remote repository that stores artifacts locally; any other key ending in
// "-cache" that names no repository is kernel.ErrNotFound.
func transferTarget(ctx context.Context, st Store, key string) (repo.Config, bool, error) {
	stored, cached := model.ResolveRepoKey(key)
	c, err := st.Repos().Get(ctx, stored)
	switch {
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		return c, false, fmt.Errorf("get repository %s: %w", stored, err)
	case err != nil:
		return c, false, kernel.ErrNotFound
	case cached && (c.Class != repo.Remote ||
		c.StoreArtifactsLocally != nil && !*c.StoreArtifactsLocally):
		return c, false, kernel.ErrNotFound
	}
	return c, cached, nil
}

// forbiddenTarget is 7.x's refusal of a copy or move (verb) into key, a
// repository of class that holds no deployed files, or a remote
// repository's cache: RepoPathMover.throwExceptionIfTargetRepoIsForbidden
// (7.161.26, 121-138). Its status and envelope are [I]: the copy and move
// resource is closed code and JFrog's copy and move pages document 400 in
// the CopyOrMoveResult envelope only for invalid parameters and a missing
// source (decision 0008, R6).
func forbiddenTarget(key string, class repo.Class, cache bool, verb string) string {
	kind := "virtual"
	switch {
	case cache:
		kind = "cache"
	case class == repo.Remote:
		kind = "remote"
	}
	return fmt.Sprintf(
		"Target repository %s is a %s repository. %s to %s repositories is not allowed.",
		key,
		kind,
		verb,
		kind,
	)
}

// landing is where a copy or move of the item at src lands: dest in
// target, the path the caller's rights are checked at.
type landing struct {
	src        item.Target
	target     repo.Config
	dest       string
	shouldMove bool
}

// sidecarRights checks the caller's rights on each stored sidecar that the
// file of a copy or move l takes along (format.SidecarKeeper), a Helm
// chart's .prov say: those it needs on the file (decision 0039), which are
// Read at the source, Delete there too for a move, and Deploy where it
// lands. Without one the request is refused, as for the file. Delete on a
// sidecar already there is asked with the plan, which holds the file back.
func (s ArtifactoryAPI) sidecarRights(
	ctx context.Context,
	st Store,
	acc itemkit.Access,
	p kernel.Principal,
	l landing,
) error {
	moves, err := s.Items(st).SidecarsBeside(ctx, l.src, l.dest)
	if err != nil {
		return s.ItemError(ctx, "sidecars", err)
	}
	want := api.ActionRead
	if l.shouldMove {
		want |= api.ActionDelete
	}
	for _, m := range moves {
		if !acc.File(l.src.Repo, m.From, want) || !acc.File(l.target, m.To, api.ActionWrite) {
			return httpkit.Denied(p)
		}
	}
	return nil
}

// splitTarget splits a decoded "to" value, "<repo>/<path>", noting a
// trailing slash (the source goes inside the target folder).
func splitTarget(to string) (key, p string, into bool) {
	into = strings.HasSuffix(to, "/")
	key, p, _ = strings.Cut(strings.Trim(to, "/"), "/")
	return key, p, into
}

func refuseTransfer(w http.ResponseWriter, text string) {
	writeTransfer(w, http.StatusBadRequest, []item.Message{{Level: item.LevelError, Text: text}})
}

func writeTransfer(w http.ResponseWriter, status int, msgs []item.Message) {
	type message struct {
		Level   string `json:"level"`
		Message string `json:"message"`
	}
	out := struct {
		Messages []message `json:"messages"`
	}{Messages: make([]message, 0, len(msgs))}
	for _, m := range msgs {
		out.Messages = append(out.Messages, message{m.Level, m.Text})
	}
	w.Header().Set("Content-Type", copyOrMoveType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

// defaultFolderSlots is Artifactory's "Max Parallel Folder Downloads"
// default (folderDownloadConfig.maxConcurrentRequests).
const defaultFolderSlots = 10

// downloadFolderArchive answers GET and HEAD
// /api/archive/download/{repo}/{path}: a folder, or a whole repository with
// an empty path, streamed as one archive.
// Like Artifactory it is off until the folder download setting enables it,
// bounded by that setting's file count and size, and refused with 400 while
// the most folder downloads that may run at once are running, after every
// other check as 6.20's FolderDownloadServiceImpl orders them. The download
// policy applies as to any download, after read permission and before
// anything is listed: 7.x refuses a blacked-out repository's archive
// (RTFACT-30253, fixed in 7.68.14 and 7.71.11; RTDEV-38679, SaaS 7.80.0),
// and a folder its patterns reject answers as the item route does [I].
func (s ArtifactoryAPI) downloadFolderArchive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	key, p, _, err := itemkit.SplitRepoPath(
		strings.TrimPrefix(r.URL.EscapedPath(), "/artifactory/api/archive/download/"))
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	kind, ok := item.ParseArchiveKind(r.URL.Query().Get("archiveType"))
	if !ok {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("archiveType must be zip, tar, tar.gz or tgz"))
		return
	}
	sums, err := flag01(r.URL.Query(), "includeChecksumFiles", false)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	caller, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	c, cached, err := itemkit.ResolveRepo(ctx, st, key)
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "resolve repository", err))
		return
	}
	if !acc.Folder(c, p, api.ActionRead) {
		httpkit.WriteErr(w, r, httpkit.Denied(caller))
		return
	}
	if c.Class == repo.Virtual {
		httpkit.WriteErr(w, r, httpkit.BadRequestf(
			"Only local repositories and remote caches can be downloaded as an archive"))
		return
	}
	fd, err := item.FolderDownload(ctx, st)
	if err != nil {
		httpkit.WriteErr(w, r, s.InternalError(ctx, "folder download setting", err))
		return
	}
	if !fd.Enabled || (caller.Anonymous && !fd.EnabledForAnonymous) {
		httpkit.WriteErr(w, r, apierror.New(http.StatusForbidden, "Folder download is disabled"))
		return
	}
	if err := generic.CheckDownload(c, p, true); err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "download check", err))
		return
	}
	t := item.Target{Repo: c, Cached: cached || c.Class == repo.Remote, Path: p}
	tree, err := s.Items(st).Tree(ctx, t)
	if err != nil {
		httpkit.WriteErr(w, r, s.ItemError(ctx, "list folder", err))
		return
	}
	if len(tree) > 0 && p != "" && !tree[0].Folder {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("%s is a file, not a folder", p))
		return
	}
	files, total, err := archiveFiles(ctx, st, c, tree, acc)
	if err != nil {
		httpkit.WriteErr(w, r, s.InternalError(ctx, "folder download policy", err))
		return
	}
	if len(files) > fd.MaxFiles || total > int64(fd.MaxDownloadSizeMB)<<20 {
		httpkit.WriteErr(w, r, httpkit.BadRequestf(
			"The folder exceeds the download limits: %d files and %d MB at most",
			fd.MaxFiles, fd.MaxDownloadSizeMB))
		return
	}
	if !s.takeFolderSlot() {
		httpkit.WriteErr(w, r, httpkit.BadRequestf(
			"There are too many folder download requests currently running. Try again later."))
		return
	}
	defer s.releaseFolderSlot()
	name := c.Key
	if p != "" {
		name = path.Base(p)
	}
	w.Header().Set("Content-Type", kind.ContentType())
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+kind.Ext()))
	// A HEAD answers the GET's status and header (7.161.26's
	// ArchiveResource has a @GET alone, which Jersey runs for a HEAD) but
	// reads no file to build an archive it would drop. The GET streams the
	// archive without a length, and so the HEAD goes without one.
	if r.Method == http.MethodHead {
		middleware.HeadLengthUnknown(w)
		w.WriteHeader(http.StatusOK)
		return
	}
	for _, file := range files {
		done, err := downloadadmission.Begin(ctx, st, c, file)
		if err != nil {
			httpkit.WriteErr(w, r, s.ItemError(ctx, "admit folder download", err))
			return
		}
		defer done()
	}
	w.WriteHeader(http.StatusOK)
	if err := s.Items(st).ArchiveFiles(ctx, files, p, kind, sums, w); err != nil {
		// The status is sent; the client sees a truncated archive.
		_ = s.InternalError(ctx, "stream folder archive", err)
	}
}

// archiveFiles returns the files of tree a folder archive holds, and their
// total size: each one the caller may read and a download of it would serve.
// A file the patterns reject is left out, as a folder listing leaves it out
// [I], and so is a file a protocol keeps private.
func archiveFiles(
	ctx context.Context,
	st itemkit.Store,
	c repo.Config,
	tree []model.Item,
	acc itemkit.Access,
) ([]model.Item, int64, error) {
	var files []model.Item
	var total int64
	for _, it := range tree {
		p := it.FullPath()
		if it.Folder || protocolPrivateItem(c, p) || machineLearningPrivate(c, p) ||
			chefMetadataItem(c, p) || !acc.File(c, p, api.ActionRead) ||
			generic.CheckDownload(c, p, false) != nil {
			continue
		}
		if err := itemkit.CheckCached(ctx, st, c, it); err != nil {
			if errors.As(err, new(*format.RejectionError)) {
				continue
			}
			return nil, 0, fmt.Errorf("cached policy: %w", err)
		}
		files = append(files, it)
		total += it.Size
	}
	return files, total, nil
}

// takeFolderSlot reserves a place among the folder downloads that may run
// at once, false when every place is taken. It never waits: a client told to
// try again later is better off than one held until another download ends.
func (s ArtifactoryAPI) takeFolderSlot() bool {
	if s.folderSlots == nil {
		return true
	}
	select {
	case s.folderSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s ArtifactoryAPI) releaseFolderSlot() {
	if s.folderSlots != nil {
		<-s.folderSlots
	}
}
