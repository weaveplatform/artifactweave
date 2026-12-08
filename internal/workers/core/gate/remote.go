package gate

import (
	"context"
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// Remote is the workers module's artapi.RemoteHooks (HOOK-10) over the
// gate's index of enabled workers: Wants answers from memory, the two
// before-actions run the matching workers synchronously through Before, so
// they share its order, fail-open rule and combination, and
// AFTER_REMOTE_DOWNLOAD is staged through the after-download hook
// (afteraction.Downloads), off the request.
type Remote struct {
	g *Gate
	// after stages AFTER_REMOTE_DOWNLOAD; nil stages nothing.
	after artapi.AfterHook
}

var _ artapi.RemoteHooks = (*Remote)(nil)

// Remote returns the remote hooks over g's index, staging
// AFTER_REMOTE_DOWNLOAD through after.
func (g *Gate) Remote(after artapi.AfterHook) *Remote { return &Remote{g: g, after: after} }

// Wants reports whether an enabled, unblocked worker of action could
// select path in repoKey; with an empty repoKey, whether any enabled
// worker of action exists. Either is a map lookup.
func (r *Remote) Wants(action, repoKey, path string) bool {
	if repoKey == "" {
		return r.g.Has(action)
	}
	return r.g.Wants(action, repoKey, path)
}

// BeforeRemoteInfo runs the BEFORE_REMOTE_INFO workers, those saved under
// its alias BEFORE_REMOTE_INFO_REQUEST included (the index holds them
// under the canonical name).
func (r *Remote) BeforeRemoteInfo(ctx context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionBeforeRemoteInfo, req)
}

// BeforeRemoteDownload runs the BEFORE_REMOTE_DOWNLOAD workers.
func (r *Remote) BeforeRemoteDownload(ctx context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionBeforeRemoteDownload, req)
}

func (r *Remote) before(ctx context.Context, action string, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	d, err := r.g.Before(ctx, artapi.GateRequest{
		Action: action, RepoKey: req.RepoKey, Path: req.Path, Principal: req.Principal,
		Payload: artapi.NewRemoteBeforePayload(req),
	})
	return artapi.RemoteDecision{
		Outcome: d.Outcome, Message: d.Message, Worker: d.Worker, Headers: d.RequestHeaders,
	}, err
}

// AfterRemoteDownload stages one AFTER_REMOTE_DOWNLOAD run per matching
// worker, with the upstream's response headers.
func (r *Remote) AfterRemoteDownload(ctx context.Context, req artapi.RemoteRequest, responseHeaders http.Header) {
	if r.after == nil {
		return
	}
	r.after.After(ctx, artapi.AfterRequest{
		Action: artapi.ActionAfterRemoteDownload, RepoKey: req.RepoKey, Path: req.Path, Class: repo.Remote,
		Principal: req.Principal, Payload: artapi.NewAfterRemoteDownloadPayload(req, responseHeaders),
	})
}
