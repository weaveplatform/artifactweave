package remote

import (
	"context"
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// edgeRefusal is, on an edge, the 403 for a read of q that would ask the
// upstream of a remote repository that is not a Smart Remote: one that
// predates the role stays defined and is blocked at use (decision 0023,
// "Edge role"). As 7.161.26's HttpRepo.interceptRequestIfNotSmartRepo
// (HttpRepo.java:806-820), a read the cache answers never gets here, and
// while the upstream is not responding (assumed offline) the read goes on
// as before. A state that cannot be read refuses, since the read cannot
// tell that the upstream is down.
func (p *Policy) edgeRefusal(ctx context.Context, q source.Request, revision string) error {
	if !p.EdgeRole || artapi.SmartRemote(q.Repo) {
		return nil
	}
	if state, err := p.State(ctx, q, revision); err == nil && p.assumedOffline(state) {
		return nil
	}
	return format.Rejectf(http.StatusForbidden, "%s", artapi.MsgEdgeRemote)
}

// admitUpstream refuses the read on an edge (edgeRefusal), then takes the
// repository's upstream slot (Acquire); release frees it.
func (p *Policy) admitUpstream(ctx context.Context, q source.Request, revision string) (release func(), err error) {
	if err := p.edgeRefusal(ctx, q, revision); err != nil {
		return nil, err
	}
	release, err = p.Acquire(ctx, q.Repo.Key)
	if err != nil {
		return nil, PolicyError(err)
	}
	return release, nil
}
