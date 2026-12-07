package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// Sandbox runs compiled worker programs outside the server process. It is
// the one entry point every caller uses to run a program: the engine's
// executions, test runs and reruns (decision 0026, Execution hosts).
// adapters/sandbox implements it with a pool of worker-host helpers, whose
// Close internal/app calls at shutdown.
type Sandbox interface {
	// Run executes p with in, answering the script's context calls with
	// svc. A failed execution, an oversized payload, a queue timeout and a
	// killed helper included, is a RunOutput with ErrorCode set; an error
	// means the sandbox could not answer at all, such as ctx ending first.
	Run(ctx context.Context, p model.Program, in model.RunInput, svc ContextServices) (model.RunOutput, error)
	// SetActive starts the helpers when true and drains and stops them when
	// false. The engine calls it as the count of enabled workers moves
	// between zero and non-zero; Run works either way, starting helpers on
	// demand while inactive.
	SetActive(active bool)
	// Ready reports why the sandbox cannot run executions: it is closing,
	// or its last helper starts all failed. An idle sandbox is ready.
	Ready(ctx context.Context) error
}
