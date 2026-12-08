package build

import (
	"context"
	"errors"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrGateInTransaction is BEFORE_BUILD_INFO_SAVE asked while the store
// holds a metadata transaction open on ctx, which baseline rule 13 forbids:
// a worker may run for up to 20 s, and every writer queued behind the
// publish's run and item locks would wait for it. Publish asks before its
// transaction; the check keeps a change that moves the gate inside one
// failing its tests rather than slowing every writer.
var ErrGateInTransaction = errors.New("build: the build-info save gate was asked inside a metadata transaction")

// txProbe is a store that reports whether ctx is inside one of its
// transactions: both composite stores are.
type txProbe interface {
	InTx(ctx context.Context) bool
}

// msgSaveRefused is a refusal without a message [I], naming the run and
// the worker as the other gates' refusals do.
const msgSaveRefused = "Saving build '%s' number '%s' was refused by worker '%s'"

// gateSave runs BEFORE_BUILD_INFO_SAVE for a document about to be
// published to repoKey, once the publish is parsed and authorised and
// before its transaction (HOOK-07). Without a gate, or with no enabled
// worker of the action, it builds no payload. A STOP returns the
// *artapi.GateRefusal, which the HTTP layer answers 403 with the worker's
// message; a WARN is added to ctx's warning carrier. A gate that cannot
// decide lets the publish proceed, as a failing worker does [I] (HOOK-01).
//
// The workers see JFrog's DetailedBuildRun of the document, not the
// document itself (artapi.BuildInfoPayload). A run whose payload is over
// workers.payload_limit fails its execution with WORKER_PAYLOAD_TOO_LARGE,
// and the publish proceeds as for any failed worker [I].
func (s *Service) gateSave(ctx context.Context, repoKey string, doc []byte) error {
	if s.Gate == nil || !s.Gate.Wants(artapi.ActionBeforeBuildInfoSave, repoKey, "") {
		return nil
	}
	if probe, ok := s.Store.(txProbe); ok && probe.InTx(ctx) {
		return ErrGateInTransaction
	}
	run, err := artapi.NewDetailedBuildRun(doc, repoKey)
	if err != nil {
		// Parse read the same bytes, so this cannot fail for a document
		// that reached the gate.
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	principal, _ := kernel.FromContext(ctx)
	d, err := s.Gate.Before(ctx, artapi.GateRequest{
		Action: artapi.ActionBeforeBuildInfoSave, RepoKey: repoKey, Principal: principal,
		Payload: artapi.BuildInfoPayload{Build: &run},
	})
	if err != nil {
		return nil //nolint:nilerr // a gate that cannot decide proceeds [I]
	}
	switch d.Outcome {
	case artapi.GateRefuse:
		if d.Message == "" {
			d.Message = fmt.Sprintf(msgSaveRefused, run.Name, run.Number, d.Worker)
		}
		return d.Refusal(artapi.ActionBeforeBuildInfoSave) //nolint:wrapcheck // the refusal the HTTP layer finds with errors.As
	case artapi.GateWarn:
		artapi.AddGateWarning(ctx, d.Message)
	}
	return nil
}
