package workershttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

// The run operations (EXE-02): execute, rerun, the three tests and the
// history. Each answers 200 on success, as the pinned client requires
// (baseline rule 4); a refusal or a failed run uses the Access envelope the
// /worker prefix selects.

// runsServed answers 501 unless the module runs workers.
func (s WorkersAPI) runsServed() error {
	if err := s.served(); err != nil {
		return err
	}
	if s.Runs == nil {
		return apierror.ErrNotImplemented
	}
	return nil
}

// runError maps a runs error to its answer: the typed 401 and 403 keep
// their status; a refusal or a failed run is 400 and a worker or entry
// that is not there 404, each with the service's message; anything else
// is a server fault whose cause only the access log sees.
func runError(ctx context.Context, err error) error {
	var (
		typed   *apierror.Error
		refusal *runs.Error
	)
	switch {
	case errors.As(err, &typed):
		return err
	case errors.As(err, &refusal) && errors.Is(refusal.Kind, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, refusal.Msg)
	case errors.As(err, &refusal):
		return apierror.New(http.StatusBadRequest, refusal.Msg)
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}

// executionResult is a successful run on the wire: the script's value,
// unchanged, as data, and STATUS_SUCCESS. A script that returned nothing
// leaves data out.
func executionResult(out model.Outcome) workergen.WorkerExecutionResult {
	r := workergen.WorkerExecutionResult{ExecutionStatus: httpkit.PtrTo(model.StatusSuccess)}
	if len(out.Value) > 0 {
		r.Data = out.Value
	}
	return r
}

// runAnswer writes a successful run through the struct tags, so a run
// without a value leaves data out. The generated 200 responses of execute
// and rerun delegate to WorkerExecutionResult.MarshalJSON since
// oapi-codegen v2.9.0, and that writes "data":null for a nil value
// (OAS-04, #2595); a defined type carries none of those methods.
type runAnswer workergen.WorkerExecutionResult

func (a runAnswer) VisitExecuteHttpTriggeredWorkerResponse(w http.ResponseWriter) error {
	return a.write(w)
}

func (a runAnswer) VisitRerunWorkerResponse(w http.ResponseWriter) error { return a.write(w) }

func (a runAnswer) write(w http.ResponseWriter) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(a); err != nil {
		return fmt.Errorf("encode the run: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := buf.WriteTo(w); err != nil {
		return fmt.Errorf("write the run: %w", err)
	}
	return nil
}

// ExecuteHttpTriggeredWorker runs a GENERIC_EVENT worker with the body as
// its data, {} when none was sent.
func (s WorkersAPI) ExecuteHttpTriggeredWorker(
	ctx context.Context,
	req workergen.ExecuteHttpTriggeredWorkerRequestObject,
) (workergen.ExecuteHttpTriggeredWorkerResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	payload := json.RawMessage(`{}`)
	if req.Body != nil {
		b, err := json.Marshal(*req.Body)
		if err != nil {
			return nil, apierror.New(http.StatusBadRequest, "the body is not a JSON object")
		}
		payload = b
	}
	out, err := s.Runs.Execute(ctx, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey), payload)
	if err != nil {
		return nil, runError(ctx, err)
	}
	return runAnswer(executionResult(out)), nil
}

// RerunWorker runs a worker's current source again with a recorded
// execution's payload, found by its traceId.
func (s WorkersAPI) RerunWorker(
	ctx context.Context,
	req workergen.RerunWorkerRequestObject,
) (workergen.RerunWorkerResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	var id string
	if req.Body != nil {
		id = req.Body.HistoryEntryId
	}
	out, err := s.Runs.Rerun(ctx, req.WorkerKey, httpkit.Deref(req.Params.ProjectKey), id,
		httpkit.Deref(req.Params.ForceRecord))
	if err != nil {
		return nil, runError(ctx, err)
	}
	return runAnswer(executionResult(out)), nil
}
