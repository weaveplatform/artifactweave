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
	return r.before(ctx, artapi.ActionBeforeRemoteInfo, req, artapi.NewRemoteBeforePayload(req))
}

// BeforeRemoteDownload runs the BEFORE_REMOTE_DOWNLOAD workers.
func (r *Remote) BeforeRemoteDownload(ctx context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionBeforeRemoteDownload, req, artapi.NewRemoteBeforePayload(req))
}

// AltRemotePath runs the ALT_REMOTE_PATH workers (HOOK-11) with 7.x's
// {repoPath, repoType, userContext}. The first modifiedRepoPath in key
// order, {key, path} or "repo/path", is returned with its worker; the
// remote policy decides whether it can be used.
func (r *Remote) AltRemotePath(ctx context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionAltRemotePath, req, artapi.NewRemotePathPayload(req))
}

// AltAllResponses runs the ALT_ALL_RESPONSES workers with 7.x's
// {metadata, userContext, headers}, the headers being the response's.
func (r *Remote) AltAllResponses(
	ctx context.Context, req artapi.RemoteRequest, responseHeaders http.Header,
) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionAltAllResponses, req, artapi.NewRemoteResponsePayload(req, responseHeaders))
}

// AltResponse runs the ALT_RESPONSE workers, which 7.x deprecates from
// 7.119.0 and still accepts, with ALT_ALL_RESPONSES's payload [I]: JFrog
// publishes no sample of its own.
func (r *Remote) AltResponse(
	ctx context.Context, req artapi.RemoteRequest, responseHeaders http.Header,
) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionAltResponse, req, artapi.NewRemoteResponsePayload(req, responseHeaders))
}

// AltRemoteContent runs the ALT_REMOTE_CONTENT workers with 7.x's
// {repoPath, repoType, userContext}.
func (r *Remote) AltRemoteContent(ctx context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return r.before(ctx, artapi.ActionAltRemoteContent, req, artapi.NewRemotePathPayload(req))
}

// before runs action's workers through Before. Only the actions whose
// catalogue entry declares a result member return it (the engine reads
// the extras each action defines): headers for the before-remote actions,
// modifiedRepoPath for ALT_REMOTE_PATH.
func (r *Remote) before(
	ctx context.Context, action string, req artapi.RemoteRequest, payload any,
) (artapi.RemoteDecision, error) {
	d, err := r.g.Before(ctx, artapi.GateRequest{
		Action: action, RepoKey: req.RepoKey, Path: req.Path, Principal: req.Principal, Payload: payload,
	})
	out := artapi.RemoteDecision{
		Outcome: d.Outcome, Message: d.Message, Worker: d.Worker, Headers: d.RequestHeaders,
	}
	if action == artapi.ActionAltRemotePath && d.Outcome != artapi.GateRefuse && d.ModifiedRepoPath != "" {
		out.ModifiedRepoPath, out.Worker = d.ModifiedRepoPath, d.ModifiedBy
	}
	return out, err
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
