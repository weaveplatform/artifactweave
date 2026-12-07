package workershttp

import (
	"context"

	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runs"
)

// GetWorkerExecutionHistory lists recorded executions, newest first, as the
// bare array `jf worker execution-history` decodes (baseline rule 3). An
// entry carries no payload, result or logs.
func (s WorkersAPI) GetWorkerExecutionHistory(
	ctx context.Context,
	req workergen.GetWorkerExecutionHistoryRequestObject,
) (workergen.GetWorkerExecutionHistoryResponseObject, error) {
	if err := s.runsServed(); err != nil {
		return nil, err
	}
	p := req.Params
	list, err := s.Runs.History(ctx, runs.HistoryQuery{
		Worker: httpkit.Deref(p.WorkerKey), Project: httpkit.Deref(p.ProjectKey),
		IncludeTests: httpkit.Deref(p.ShowTestRun), Start: p.Start, End: p.End, MaxItems: httpkit.Deref(p.MaxItems),
	})
	if err != nil {
		return nil, runError(ctx, err)
	}
	out := make(workergen.GetWorkerExecutionHistory200JSONResponse, 0, len(list))
	for _, e := range list {
		out = append(out, historyEntry(e))
	}
	return out, nil
}

// historyEntry is one recorded execution on the wire. Every field the
// pinned client reads is sent, empty or false included; errorCode and
// errorMessage only for a failed run.
func historyEntry(e model.WorkerExecution) workergen.WorkerExecutionHistoryEntry {
	out := workergen.WorkerExecutionHistoryEntry{
		WorkerKey: e.WorkerKey, WorkerType: httpkit.PtrTo(string(e.Action)),
		WorkerProjectKey: httpkit.PtrTo(e.ProjectKey), ExecutionStatus: e.Status,
		StartTimeMillis: e.Started.UnixMilli(), EndTimeMillis: httpkit.PtrTo(e.Ended.UnixMilli()),
		TriggeredBy: httpkit.PtrTo(e.TriggeredBy), TestRun: httpkit.PtrTo(e.TestRun),
		ExecutedVersion: httpkit.PtrTo(e.ExecutedVersion), TraceId: httpkit.PtrTo(e.TraceID),
	}
	if e.ErrorCode != "" {
		out.ErrorCode = httpkit.PtrTo(workergen.WorkerExecutionHistoryEntryErrorCode(e.ErrorCode))
		out.ErrorMessage = httpkit.PtrTo(e.Error)
	}
	return out
}
