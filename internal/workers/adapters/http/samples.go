package workershttp

import (
	"context"

	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
)

// ListWorkerCodeSamples answers JFrog's documented reply for a server with no
// samples source (listworkercodesamples.md: marketplace disabled, samples
// never fetched): dataStatus unavailable, an empty repoUrl and no samples.
// There is no marketplace to fetch from, so no other status can arise. It is
// authorised as v2/actions is: platform administrators, and project
// administrators who name their project.
func (s WorkersAPI) ListWorkerCodeSamples(
	ctx context.Context,
	req workergen.ListWorkerCodeSamplesRequestObject,
) (workergen.ListWorkerCodeSamplesResponseObject, error) {
	if err := s.served(); err != nil {
		return nil, err
	}
	if _, err := authorize(ctx, req.Params.ProjectKey); err != nil {
		return nil, err
	}
	// data is a non-nil empty slice: a nil one encodes as null, which a
	// client ranging over the required array would not expect.
	return workergen.ListWorkerCodeSamples200JSONResponse{
		DataStatus: workergen.Unavailable,
		RepoUrl:    "",
		Data:       []workergen.CodeSampleSummary{},
	}, nil
}
