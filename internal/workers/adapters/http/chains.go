package workershttp

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// The seven Chain operations (#2311), served by the definitions service.
// Errors use the Access envelope the /worker prefix selects, as the worker
// operations' do.

// chainError maps a Chain operation's error to its answer: a refusal of
// the body 400 with its message, a missing chain or member 404, a key that
// exists, a worker in another chain or a concurrent update 409. The typed
// 401 and 403 keep their status, and anything else is a server fault whose
// cause only the access log sees.
func chainError(ctx context.Context, err error) error {
	var (
		typed   *apierror.Error
		refusal definitions.Refusal
	)
	switch {
	case errors.As(err, &typed):
		return err
	case errors.Is(err, model.ErrInvalidWorker):
		msg := err.Error()
		if _, after, ok := strings.Cut(msg, model.ErrInvalidWorker.Error()+": "); ok {
			msg = after
		}
		return apierror.New(http.StatusBadRequest, msg)
	case errors.As(err, &refusal) && errors.Is(refusal.Kind, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, refusal.Msg)
	case errors.As(err, &refusal) && errors.Is(refusal.Kind, kernel.ErrConflict):
		return apierror.New(http.StatusConflict, refusal.Msg)
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}

// errNoBody refuses a request sent without the body the operation needs.
var errNoBody = apierror.New(http.StatusBadRequest, "a JSON body is required")

// ListChains lists the chains ordered by key, every one or one project's.
func (s WorkersAPI) ListChains(
	ctx context.Context,
	req workergen.ListChainsRequestObject,
) (workergen.ListChainsResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	list, err := s.Definitions.ListChains(ctx, httpkit.Deref(req.Params.ProjectKey))
	if err != nil {
		return nil, chainError(ctx, err)
	}
	out := make(workergen.ListChains200JSONResponse, 0, len(list))
	for _, c := range list {
		out = append(out, chainOut(c))
	}
	return out, nil
}

// CreateChain creates a chain from existing workers and answers it, 201.
func (s WorkersAPI) CreateChain(
	ctx context.Context,
	req workergen.CreateChainRequestObject,
) (workergen.CreateChainResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	b := req.Body
	c, err := s.Definitions.CreateChain(ctx, definitions.ChainCreate{
		Key: b.Key, ProjectKey: b.ProjectKey, Description: b.Description, Workers: b.Workers,
		Properties: sharedIn(b.Properties), Secrets: sharedIn(b.Secrets),
	})
	if err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.CreateChain201JSONResponse(chainOut(c)), nil
}

// GetChain returns one chain.
func (s WorkersAPI) GetChain(
	ctx context.Context,
	req workergen.GetChainRequestObject,
) (workergen.GetChainResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	c, err := s.Definitions.GetChain(ctx, req.ChainKey)
	if err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.GetChain200JSONResponse(chainOut(c)), nil
}

// UpdateChain changes a chain's description and merges its shared keys.
func (s WorkersAPI) UpdateChain(
	ctx context.Context,
	req workergen.UpdateChainRequestObject,
) (workergen.UpdateChainResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	in := definitions.ChainUpdate{Key: req.ChainKey, Description: req.Body.Description}
	// A null or absent list leaves the stored keys unchanged, and an empty
	// one changes nothing either: both reach the service as no entries.
	if p := req.Body.Properties; p != nil {
		in.Properties = httpkit.PtrTo(sharedIn(p))
	}
	if p := req.Body.Secrets; p != nil {
		in.Secrets = httpkit.PtrTo(sharedIn(p))
	}
	c, err := s.Definitions.UpdateChain(ctx, in)
	if err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.UpdateChain200JSONResponse(chainOut(c)), nil
}

// DeleteChain deletes a chain; its workers are kept.
func (s WorkersAPI) DeleteChain(
	ctx context.Context,
	req workergen.DeleteChainRequestObject,
) (workergen.DeleteChainResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if err := s.Definitions.DeleteChain(ctx, req.ChainKey); err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.DeleteChain204Response{}, nil
}

// AddChainMember adds an existing worker to a chain.
func (s WorkersAPI) AddChainMember(
	ctx context.Context,
	req workergen.AddChainMemberRequestObject,
) (workergen.AddChainMemberResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	if err := s.Definitions.AddChainMember(ctx, req.ChainKey, req.Body.WorkerKey); err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.AddChainMember204Response{}, nil
}

// RemoveChainMember removes a worker from a chain, deleting the chain with
// its last member.
func (s WorkersAPI) RemoveChainMember(
	ctx context.Context,
	req workergen.RemoveChainMemberRequestObject,
) (workergen.RemoveChainMemberResponseObject, error) {
	if err := s.definitionsServed(); err != nil {
		return nil, err
	}
	if err := s.Definitions.RemoveChainMember(ctx, req.ChainKey, req.WorkerKey); err != nil {
		return nil, chainError(ctx, err)
	}
	return workergen.RemoveChainMember204Response{}, nil
}

func sharedIn(p *[]workergen.ChainSharedEntry) []definitions.SharedEntry {
	if p == nil {
		return nil
	}
	out := make([]definitions.SharedEntry, 0, len(*p))
	for _, e := range *p {
		out = append(out, definitions.SharedEntry{
			Key: e.Key, Value: e.Value, Remove: httpkit.Deref(e.MarkedForRemoval),
			Recover: httpkit.Deref(e.MarkedForRecovery),
		})
	}
	return out
}

// chainOut is a stored chain on the wire: the lists are never null, the
// properties sorted by key and the secrets as their keys alone.
func chainOut(c model.Chain) workergen.Chain {
	out := workergen.Chain{
		Key: c.Key, Description: c.Description, ProjectKey: c.ProjectKey, Workers: append([]string{}, c.Members...),
	}
	out.Properties = make([]struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}, 0, len(c.Properties))
	for _, k := range slices.Sorted(maps.Keys(c.Properties)) {
		out.Properties = append(out.Properties, struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}{k, c.Properties[k]})
	}
	out.Secrets = make([]struct {
		Key string `json:"key"`
	}, 0, len(c.SecretKeys))
	for _, k := range c.SecretKeys {
		out.Secrets = append(out.Secrets, struct {
			Key string `json:"key"`
		}{k})
	}
	return out
}
