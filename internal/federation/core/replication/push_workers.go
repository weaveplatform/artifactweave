package replication

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ReasonWorkerRefused is the outcome reason of an item a replication
// before-action stopped (HOOK-12) [I]. The worker's own message is free
// text from a script, so it stays in the worker's execution history and
// never reaches the replication status.
const ReasonWorkerRefused = "worker_refused"

// askWorkers runs action's workers for item before the push changes the
// target at targetURL, and reports whether one refused it. It must run
// outside every metadata transaction, as the push's network calls do
// (baseline rule 13): a worker may run for seconds. With no gate, or no
// enabled worker whose filter could select the item, it reads nothing and
// answers at once, so a push without replication workers costs one map
// lookup per item.
//
// A gate that cannot decide lets the item through, as a failed worker does
// (fail-open): only a cancelled step returns the error, and the step is then
// retried as any interrupted one is. Nothing records that the gate was
// asked, so a crash before the mutation asks again on the next attempt.
func (p Push) askWorkers(ctx context.Context, run model.PushRun, item model.PushItem, action, targetURL string) (bool, error) {
	source := run.Binding.Source.Key
	if p.Gate == nil || !p.Gate.Wants(action, source, item.Path) {
		return false, nil
	}
	if p.Store.InTx(ctx) {
		return false, fmt.Errorf("replication worker asked inside a metadata transaction: %w", kernel.ErrInvalid)
	}
	folder := item.Source != nil && item.Source.Folder
	payload := artifactsapi.ReplicationPayload{
		Metadata: artifactsapi.ReplicationMetadata{
			RepoPath: artifactsapi.NewGateRepoPath(source, item.Path, folder),
			RepoType: artifactsapi.GateRepoTypeLocal,
		},
	}
	// The restored caller is the run's verified author: the configuration's
	// schedule author, or whoever started a manual run [I].
	principal, _ := kernel.FromContext(ctx)
	payload.UserContext = artifactsapi.NewGateUserContext(principal)
	if endpoint, err := NewPushEndpoint(targetURL); err == nil {
		payload.TargetInfo = artifactsapi.ReplicationTargetInfo{InstanceURL: endpoint.InstanceURL(), RepoKey: endpoint.Repository()}
	}
	decision, err := p.Gate.Before(ctx, artifactsapi.GateRequest{
		Action: action, RepoKey: source, Path: item.Path, Principal: principal, Payload: payload,
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return false, fmt.Errorf("replication worker gate: %w", err)
	case err != nil:
		p.log().WarnContext(ctx, "replication worker gate did not decide; the item proceeds",
			"action", action, "repository", source, "path", item.Path, "error", err)
		return false, nil
	}
	switch decision.Outcome {
	case artifactsapi.GateRefuse:
		return true, nil
	case artifactsapi.GateWarn:
		p.log().WarnContext(ctx, "replication worker warned; the item proceeds",
			"action", action, "repository", source, "path", item.Path,
			"worker", strings.Join(decision.Warned, ","), "message", decision.Message)
	}
	return false, nil
}

// refusedItem settles an item askWorkers stopped as skipped with
// ReasonWorkerRefused, so the run goes on with the next item and never
// retries it; err, a cancelled gate, is returned as it is.
func (p Push) refusedItem(ctx context.Context, run model.PushRun, item model.PushItem, fence PushFence, refused bool, err error) error {
	if err != nil || !refused {
		return err
	}
	return p.outcome(ctx, run, item, fence, model.PushSkipped, ReasonWorkerRefused)
}

func (p Push) log() *slog.Logger {
	if p.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.Log
}

// replicationAction is the before-action of an upload item: a folder's or a
// file's.
func replicationAction(item model.PushItem) string {
	if item.Source != nil && item.Source.Folder {
		return artifactsapi.ActionBeforeDirectoryReplication
	}
	return artifactsapi.ActionBeforeFileReplication
}
