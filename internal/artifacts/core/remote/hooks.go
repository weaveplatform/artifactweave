package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ExchangeHooks are the remote Workers of the read one upstream exchange
// serves (HOOK-10), which the transport calls just before it sends the
// request they concern, so a worker runs only for a request that is
// really sent: BeforeInfo before an info request (the HEAD preflight of a
// download, a HEAD sent as it is, or an exchange Request.Info marks),
// BeforeDownload before the GET that downloads the content. Each returns
// the headers to add to that request, after the credential preparation
// (AddWorkerHeaders), or an error that ends the exchange before anything
// is sent: a worker's refusal, which the transport returns as it is. A nil
// hook adds nothing. Each runs its workers at most once per read and
// gives the same answer when asked again, as a registry's retry after an
// authentication challenge asks.
type ExchangeHooks struct {
	BeforeInfo     func(context.Context) (http.Header, error)
	BeforeDownload func(context.Context) (http.Header, error)
}

// AddWorkerHeaders sets each header of h that a worker may set
// (artapi.RemoteHeaderAllowed) on dst, replacing the values dst holds for
// it; the others are left out. A transport calls it after the request's
// credential preparation, which drops every header it was not given.
func AddWorkerHeaders(dst, h http.Header) {
	for name, values := range h {
		if artapi.RemoteHeaderAllowed(name) && len(values) > 0 {
			dst[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
}

// readHooks is one read's remote Workers. Read makes it only when a
// worker of a before-remote or alternative action could select the read
// (hooksFor), and such a read takes an exchange of its own rather than
// share a flight, so the workers' headers, alternative path and refusals
// are its own [I].
type readHooks struct {
	hooks artapi.RemoteHooks
	repo  string
	path  string
	q     source.Request
	log   *slog.Logger
	// info, download, altPath, allResponses, response and content are
	// whether a worker of each action wants the read.
	info, download, altPath, allResponses, response, content bool
	exchange                                                 *ExchangeHooks

	mu                     sync.Mutex
	infoRan, downloadRan   bool
	infoHeader, downHeader http.Header
	infoErr, downErr       error
	// pathRan, upstream and pathErr are ALT_REMOTE_PATH's one answer:
	// upstream is the escaped alternative path, empty for none, and
	// modified the same path unescaped, for the later payloads.
	pathRan            bool
	upstream, modified string
	pathErr            error
}

type readHooksKey struct{}

// hooksFor returns q's remote Workers, nil when no hooks are registered or
// no worker of a before-remote or alternative action wants q: six map
// lookups, no allocation.
func (p *Policy) hooksFor(q source.Request) *readHooks {
	if p.Hooks == nil {
		return nil
	}
	wants := func(action string) bool { return p.Hooks.Wants(action, q.Repo.Key, q.Resource.Path) }
	info, download := wants(artapi.ActionBeforeRemoteInfo), wants(artapi.ActionBeforeRemoteDownload)
	altPath, allResponses := wants(artapi.ActionAltRemotePath), wants(artapi.ActionAltAllResponses)
	response, content := wants(artapi.ActionAltResponse), wants(artapi.ActionAltRemoteContent)
	if !info && !download && !altPath && !allResponses && !response && !content {
		return nil
	}
	h := &readHooks{
		hooks: p.Hooks, repo: q.Repo.Key, path: q.Resource.Path, q: q, log: p.Log,
		info: info, download: download, altPath: altPath, allResponses: allResponses,
		response: response, content: content,
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	h.exchange = &ExchangeHooks{BeforeInfo: h.beforeInfo, BeforeDownload: h.beforeDownload}
	return h
}

// withHooks returns ctx carrying h for the read's exchanges; ctx itself
// for none.
func withHooks(ctx context.Context, h *readHooks) context.Context {
	if h == nil {
		return ctx
	}
	return context.WithValue(ctx, readHooksKey{}, h)
}

// hooksFrom returns the read hooks ctx carries, nil without.
func hooksFrom(ctx context.Context) *readHooks {
	h, _ := ctx.Value(readHooksKey{}).(*readHooks)
	return h
}

func (h *readHooks) beforeInfo(ctx context.Context) (http.Header, error) {
	if !h.info {
		return nil, nil //nolint:nilnil // no worker of the action adds no header
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.infoRan {
		h.infoRan = true
		h.infoHeader, h.infoErr = h.run(ctx, artapi.ActionBeforeRemoteInfo, h.hooks.BeforeRemoteInfo)
	}
	return h.infoHeader, h.infoErr
}

func (h *readHooks) beforeDownload(ctx context.Context) (http.Header, error) {
	if !h.download {
		return nil, nil //nolint:nilnil // no worker of the action adds no header
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.downloadRan {
		h.downloadRan = true
		h.downHeader, h.downErr = h.run(ctx, artapi.ActionBeforeRemoteDownload, h.hooks.BeforeRemoteDownload)
	}
	return h.downHeader, h.downErr
}

// run asks one before-action. A STOP is a *WorkerRefusal, a 409 with the
// worker's message, the edge refusal's path; a WARN adds its message to
// the request's warning carrier; hooks that cannot decide let the
// exchange proceed, as a failing worker does [I].
func (h *readHooks) run(
	ctx context.Context, action string,
	before func(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error),
) (http.Header, error) {
	d, err := before(ctx, h.request(ctx))
	if err != nil {
		return nil, nil //nolint:nilerr,nilnil // a hook that cannot decide never refuses (baseline rule 8)
	}
	if err = h.outcome(ctx, action, d); err != nil {
		return nil, err
	}
	return d.Headers, nil
}

// outcome applies d, action's combined answer: a STOP is a *WorkerRefusal,
// a WARN adds its message to the request's warning carrier.
func (h *readHooks) outcome(ctx context.Context, action string, d artapi.RemoteDecision) error {
	switch d.Outcome {
	case artapi.GateRefuse:
		msg := d.Message
		if msg == "" {
			msg = fmt.Sprintf("Download of '%s/%s' was refused by worker '%s'", h.repo, h.path, d.Worker)
		}
		return &WorkerRefusal{
			Action: action, Worker: d.Worker,
			RejectionError: format.Rejectf(http.StatusConflict, "%s", msg),
		}
	case artapi.GateWarn:
		artapi.AddGateWarning(ctx, d.Message)
	}
	return nil
}

// alternativePath runs ALT_REMOTE_PATH once per read, just before the
// read's first upstream request (HOOK-11), and points r, a request of the
// read, at the alternative path it chose: the HEAD, the GET and a
// revalidation all ask for it, while the cache key, the item and the
// answer keep the requested path. A STOP is the read's *WorkerRefusal.
func (h *readHooks) alternativePath(ctx context.Context, r *Request) error {
	if !h.altPath {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.pathRan {
		h.pathRan = true
		d, err := h.hooks.AltRemotePath(ctx, h.request(ctx))
		if err == nil {
			h.pathErr = h.outcome(ctx, artapi.ActionAltRemotePath, d)
			if h.pathErr == nil && d.ModifiedRepoPath != "" {
				h.usePath(ctx, d)
			}
		}
	}
	if h.pathErr != nil {
		return h.pathErr
	}
	if h.upstream != "" {
		r.Path = h.upstream + r.Matrix
	}
	return nil
}

// usePath takes d's modifiedRepoPath as the read's upstream path when it
// names a file of the same repository that the transport would send as it
// is, and logs and ignores it otherwise, so the read asks for the
// requested path [I]. Kept within the repository, the path resolves under
// the remote's configured URL, on its host: a worker cannot point the read
// at another repository's upstream or another host. A read whose format
// maps the path to its own upstream address (Docker, Go, a Maven layout
// mapping) or names an absolute URL has no repository path to replace,
// and ignores it too [I].
func (h *readHooks) usePath(ctx context.Context, d artapi.RemoteDecision) {
	key, p, _ := strings.Cut(d.ModifiedRepoPath, "/")
	reason := ""
	switch r := h.q.Resource; {
	case key != h.repo:
		reason = "it names another repository"
	case p == h.path:
		// JFrog's sample returns data.repoPath: no change, nothing to log.
		return
	case !cleanRepoPath(p):
		reason = "it is not a clean file path"
	case r.UpstreamPath != "" || r.ExternalURL != "" || r.CocoaPodsGit != nil || r.PostBody != nil:
		reason = "the format maps this read to an upstream address of its own"
	}
	if reason != "" {
		h.log.WarnContext(ctx, "ALT_REMOTE_PATH worker's modifiedRepoPath ignored; the requested path is fetched",
			"worker", d.Worker, "repo", h.repo, "path", h.path, "modified_repo_path", d.ModifiedRepoPath,
			"reason", reason)
		return
	}
	h.modified, h.upstream = p, (&url.URL{Path: p}).EscapedPath()
}

// cleanRepoPath reports whether p is a file path the transport sends as
// it is (requestURL's checks): relative, not empty, without empty or dot
// segments, a trailing "/", or a backslash, NUL or line break.
func cleanRepoPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\\\x00\r\n") {
		return false
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// responded runs ALT_ALL_RESPONSES and, for a 200 or 206, ALT_RESPONSE on
// res, the upstream's response to q's exchange, before the policy acts on
// it (HOOK-11). A STOP returns the 409 the read answers; its caller
// returns it with the body unread, and records no response, failure or
// cache entry, since the upstream is not at fault [I]. Nothing runs, and
// nothing is allocated, without a worker of either action.
func responded(ctx context.Context, res *http.Response) error {
	h := hooksFrom(ctx)
	if h == nil || !h.allResponses && !h.response {
		return nil
	}
	if h.allResponses {
		if err := h.respond(ctx, artapi.ActionAltAllResponses, h.hooks.AltAllResponses, res.Header); err != nil {
			return err
		}
	}
	if h.response && (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusPartialContent) {
		return h.respond(ctx, artapi.ActionAltResponse, h.hooks.AltResponse, res.Header)
	}
	return nil
}

func (h *readHooks) respond(
	ctx context.Context, action string,
	hook func(context.Context, artapi.RemoteRequest, http.Header) (artapi.RemoteDecision, error),
	header http.Header,
) error {
	d, err := hook(ctx, h.lockedRequest(ctx), header)
	if err != nil {
		return nil //nolint:nilerr // a hook that cannot decide never refuses (baseline rule 8)
	}
	return workerRefusal(h.outcome(ctx, action, d))
}

// admitContent runs ALT_REMOTE_CONTENT on a 200 to a content GET, before
// any of its body is read (HOOK-11). A STOP returns the 409 the read
// answers, as responded's does.
func admitContent(ctx context.Context, q source.Request) error {
	h := hooksFrom(ctx)
	if h == nil || !h.content || q.Resource.Method == http.MethodHead {
		return nil
	}
	d, err := h.hooks.AltRemoteContent(ctx, h.lockedRequest(ctx))
	if err != nil {
		return nil //nolint:nilerr // a hook that cannot decide never refuses (baseline rule 8)
	}
	return workerRefusal(h.outcome(ctx, artapi.ActionAltRemoteContent, d))
}

// lockedRequest is request for a caller that does not hold h.mu.
func (h *readHooks) lockedRequest(ctx context.Context) artapi.RemoteRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.request(ctx)
}

// request describes the read's exchange for its hooks, with h.mu held:
// once ALT_REMOTE_PATH chose an alternative path, metadata.repoPath names
// it and metadata.originalRepoPath the requested path, the two members
// 7.x's download metadata has for a changed path [I].
func (h *readHooks) request(ctx context.Context) artapi.RemoteRequest {
	req := remoteRequest(ctx, h.q)
	if h.modified != "" {
		req.Metadata.RepoPath = artapi.NewGateRepoPath(h.repo, h.modified, false)
		req.Metadata.Name = path.Base(h.modified)
	}
	return req
}

// WorkerRefusal is a remote worker's STOP: the exchange it refused was
// never sent or, for a response action, its response was never used. The
// read answers its 409 and records nothing: no cache entry, no negative
// entry and no upstream response or failure, since the upstream is not at
// fault, and no expired copy is served in its place, as 7.161.26's
// RemoteRepoBase.getRemoteResource rethrows a WorkerStopException past its
// missed-retrieval and expired-cache handling.
type WorkerRefusal struct {
	*format.RejectionError
	Action, Worker string
}

// Unwrap lets errors.As find the 409 that every route answers.
func (e *WorkerRefusal) Unwrap() error { return e.RejectionError }

// workerRefusal returns the refusal err carries, nil for any other error.
func workerRefusal(err error) error {
	var refused *WorkerRefusal
	if errors.As(err, &refused) {
		return refused.RejectionError
	}
	return nil
}

// remoteRequest describes q's exchange for its hooks: the remote file, the
// caller and the downstream request the HTTP layer put in ctx
// (artapi.WithGateClient), if any.
func remoteRequest(ctx context.Context, q source.Request) artapi.RemoteRequest {
	client := artapi.GateClientFrom(ctx)
	principal, ok := kernel.FromContext(ctx)
	if !ok {
		principal = kernel.Principal{Name: q.Subject.Name}
	}
	repoPath := artapi.NewGateRepoPath(q.Repo.Key, q.Resource.Path, false)
	m := artapi.DownloadMetadata{
		RepoPath: repoPath, OriginalRepoPath: repoPath, Name: path.Base(q.Resource.Path),
		HeadOnly: client.Method == http.MethodHead, ServletContextURL: client.ServletContextURL,
		URI: client.URI, ClientAddress: client.ClientAddress, RepoType: artapi.GateRepoTypeRemote,
		Checksum: q.Resource.ChecksumRequest,
	}
	if since, err := http.ParseTime(client.Header.Get("If-Modified-Since")); err == nil {
		m.IfModifiedSince = since.UnixMilli()
	}
	return artapi.RemoteRequest{
		RepoKey: q.Repo.Key, Path: q.Resource.Path, Principal: principal, Metadata: m, Header: client.Header,
	}
}

// afterDownload stages AFTER_REMOTE_DOWNLOAD for q, whose fill has just
// committed the content res carried: once per committed fill, with the
// context of the read that made it (a flight's leader) [I]. A map lookup
// when no worker wants it.
func (p *Policy) afterDownload(ctx context.Context, q source.Request, res *http.Response) {
	if p.Hooks == nil || !p.Hooks.Wants(artapi.ActionAfterRemoteDownload, q.Repo.Key, q.Resource.Path) {
		return
	}
	req := remoteRequest(ctx, q)
	if h := hooksFrom(ctx); h != nil {
		req = h.lockedRequest(ctx)
	}
	p.Hooks.AfterRemoteDownload(ctx, req, res.Header)
}
