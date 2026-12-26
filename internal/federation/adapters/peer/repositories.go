package peer

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// ConfigurationReceiver applies a configuration a member sends under stamp
// (federated.Receiver), and returns the stamp it holds when it declined a
// forced one.
type ConfigurationReceiver interface {
	Apply(
		ctx context.Context, caller model.Peer, repoKey string, cfg map[string]any, stamp model.ConfigStamp, forced bool,
	) (model.ConfigStamp, error)
}

// RepositoryServer serves PUT /artifactweave/peer/v1/repositories/{repoKey},
// configSync's receiving side (decision 0022). Server.Middleware has
// verified the caller's signature before it gets here.
type RepositoryServer struct {
	Receiver ConfigurationReceiver
	Reader   interface {
		Configuration(context.Context, model.Peer, string) (map[string]any, error)
	}
	Cleanup CleanupReceiver
}

// PutRepositoryConfiguration creates or updates this instance's copy of the
// federated repository the caller sends.
func (s RepositoryServer) PutRepositoryConfiguration(
	ctx context.Context,
	req peergen.PutRepositoryConfigurationRequestObject,
) (peergen.PutRepositoryConfigurationResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if req.Body == nil || req.Body.Configuration == nil {
		return nil, apierror.New(http.StatusBadRequest, "The body must carry the configuration")
	}
	// A request with neither header is the zero stamp: a member that
	// predates stamps, or a configuration nothing has stamped. Apply refuses
	// a counter without its origin and the reverse.
	var stamp model.ConfigStamp
	if req.Params.ArtifactweaveConfigCounter != nil {
		stamp.Counter = *req.Params.ArtifactweaveConfigCounter
	}
	if req.Params.ArtifactweaveConfigOrigin != nil {
		stamp.Origin = *req.Params.ArtifactweaveConfigOrigin
	}
	forced := req.Params.ArtifactweaveConfigForce != nil && *req.Params.ArtifactweaveConfigForce
	held, err := s.Receiver.Apply(ctx, caller, req.RepoKey, req.Body.Configuration, stamp, forced)
	var refusal *federated.RefusalError
	switch {
	case err == nil && held.Stamped():
		// The middleware signs the answer after these are set, and its
		// signature covers them (corepeer.SignResponse).
		return peergen.PutRepositoryConfiguration204Response{Headers: peergen.PutRepositoryConfiguration204ResponseHeaders{
			ArtifactweaveConfigCounter: &held.Counter, ArtifactweaveConfigOrigin: &held.Origin,
		}}, nil
	case err == nil:
		return peergen.PutRepositoryConfiguration204Response{}, nil
	case errors.As(err, &refusal):
		return nil, apierror.New(http.StatusBadRequest, refusal.Message)
	case errors.Is(err, kernel.ErrForbidden):
		return nil, apierror.New(http.StatusForbidden,
			"The caller holds no federated-repo/* trust with this instance")
	case errors.Is(err, kernel.ErrConflict):
		return nil, apierror.New(http.StatusConflict,
			"A repository with this key exists here and is not a federated repository of the same package type")
	default:
		return nil, err //nolint:wrapcheck // the strict error handler answers 500 and logs the cause
	}
}

// GetRepositoryConfiguration reads only configurations the current peer's
// membership permits; the signed response never carries unmasked secrets.
func (s RepositoryServer) GetRepositoryConfiguration(
	ctx context.Context,
	req peergen.GetRepositoryConfigurationRequestObject,
) (peergen.GetRepositoryConfigurationResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if s.Reader == nil {
		return nil, apierror.ErrNotImplemented
	}
	cfg, err := s.Reader.Configuration(ctx, caller, req.RepoKey)
	if errors.Is(err, kernel.ErrForbidden) {
		return nil, apierror.New(http.StatusForbidden, "The caller is not a current federation member")
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the strict handler logs the private cause
	}
	return peergen.GetRepositoryConfiguration200JSONResponse{Stream: model.RepositoryStream(req.RepoKey), Configuration: cfg}, nil
}
