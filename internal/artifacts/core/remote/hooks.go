package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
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
// before-remote worker could select the read (hooksFor), and such a read
// takes an exchange of its own rather than share a flight, so the
// workers' headers and refusals are its own [I].
type readHooks struct {
	hooks artapi.RemoteHooks
	repo  string
	path  string
	q     source.Request
	// info and download are whether a worker of each action wants the
	// read.
	info, download bool
	exchange       *ExchangeHooks

	mu                     sync.Mutex
	infoRan, downloadRan   bool
	infoHeader, downHeader http.Header
	infoErr, downErr       error
}

type readHooksKey struct{}

// hooksFor returns q's remote Workers, nil when no hooks are registered or
// no worker of either before-action wants q: two map lookups, no
// allocation.
func (p *Policy) hooksFor(q source.Request) *readHooks {
	if p.Hooks == nil {
		return nil
	}
	info := p.Hooks.Wants(artapi.ActionBeforeRemoteInfo, q.Repo.Key, q.Resource.Path)
	download := p.Hooks.Wants(artapi.ActionBeforeRemoteDownload, q.Repo.Key, q.Resource.Path)
	if !info && !download {
		return nil
	}
	h := &readHooks{hooks: p.Hooks, repo: q.Repo.Key, path: q.Resource.Path, q: q, info: info, download: download}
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

// run asks one before-action. A STOP is a *WorkerRefusal, a 403 with the
// worker's message, the edge refusal's path; a WARN adds its message to
// the request's warning carrier; hooks that cannot decide let the
// exchange proceed, as a failing worker does [I].
func (h *readHooks) run(
	ctx context.Context, action string,
	before func(context.Context, artapi.RemoteRequest) (artapi.RemoteDecision, error),
) (http.Header, error) {
	d, err := before(ctx, remoteRequest(ctx, h.q))
	if err != nil {
		return nil, nil //nolint:nilerr,nilnil // a hook that cannot decide never refuses (baseline rule 8)
	}
	switch d.Outcome {
	case artapi.GateRefuse:
		msg := d.Message
		if msg == "" {
			msg = fmt.Sprintf("Download of '%s/%s' was refused by worker '%s'", h.repo, h.path, d.Worker)
		}
		return nil, &WorkerRefusal{
			Action: action, Worker: d.Worker,
			RejectionError: format.Rejectf(http.StatusForbidden, "%s", msg),
		}
	case artapi.GateWarn:
		artapi.AddGateWarning(ctx, d.Message)
	}
	return d.Headers, nil
}

// WorkerRefusal is a before-remote worker's STOP: the exchange it refused
// was never sent. The read answers its 403 and records nothing: no cache
// entry, no negative entry and no upstream failure, since the upstream is
// not at fault, and no expired copy is served in its place [I].
type WorkerRefusal struct {
	*format.RejectionError
	Action, Worker string
}

// Unwrap lets errors.As find the 403 that every route answers.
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
	p.Hooks.AfterRemoteDownload(ctx, remoteRequest(ctx, q), res.Header)
}
