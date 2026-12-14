package port

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// WorkerFilter narrows worker listings.
type WorkerFilter struct {
	Action      model.WorkerAction
	ProjectKey  string
	EnabledOnly bool
	// Limit caps how many workers List returns, the first by key; zero
	// returns them all. The readiness probe lists one, so that asking
	// whether the store answers never reads every worker.
	Limit int
}

// ExecutionQuery narrows an execution history listing, as
// GET /worker/api/v1/execution_history's parameters do (EXE-02).
type ExecutionQuery struct {
	// Worker is one worker's key; empty lists every worker's.
	Worker string
	// ProjectKey keeps the executions of that project's workers.
	ProjectKey string
	// IncludeTests lists recorded test runs too (showTestRun).
	IncludeTests bool
	// MetadataOnly omits payload, result and logs for the public history listing.
	MetadataOnly bool
	// From and To bound Started, both inclusive; zero leaves a side open.
	From, To time.Time
	Page     kernel.Page
}

// ChainStore persists worker Chains with their members, properties and
// sealed secrets. Its reads never return a secret's value, except
// ChainSecrets, which an execution calls.
type ChainStore interface {
	// CreateChain stores c with its Members and Properties, and secrets,
	// sealed; c.SecretKeys and c.Revision are ignored. kernel.ErrConflict
	// when the key exists or a member belongs to a chain.
	CreateChain(ctx context.Context, c model.Chain, secrets map[string]string) error
	// Chain returns a chain with its members, properties and secret keys.
	Chain(ctx context.Context, key string) (model.Chain, error)
	// Chains returns the chains ordered by key, only those of project when
	// it is not empty.
	Chains(ctx context.Context, project string) ([]model.Chain, error)
	// MemberChain returns the chain worker belongs to; kernel.ErrNotFound
	// when it belongs to none.
	MemberChain(ctx context.Context, worker string) (model.Chain, error)
	// UpdateChain replaces the description and properties of c.Key, seals
	// and stores the secrets in put and removes those in remove, and moves
	// the revision on, provided the stored revision is still c.Revision:
	// kernel.ErrConflict when it moved, kernel.ErrNotFound when the chain
	// does not exist.
	UpdateChain(ctx context.Context, c model.Chain, put map[string]string, remove []string) error
	// DeleteChain removes a chain with its memberships, properties and
	// secrets; its workers stay.
	DeleteChain(ctx context.Context, key string) error
	// AddChainMember makes worker a member of chain, holding the chain's
	// row lock until the caller's transaction ends, so that a concurrent
	// removal of the last member cannot delete the chain under it.
	// kernel.ErrNotFound when the chain does not exist, kernel.ErrConflict
	// when the worker belongs to a chain.
	AddChainMember(ctx context.Context, chain, worker string) error
	// RemoveChainMember ends worker's membership of chain under the
	// chain's row lock; kernel.ErrNotFound when it is not a member.
	RemoveChainMember(ctx context.Context, chain, worker string) error
	// ChainSecrets returns a chain's secrets by name, unsealed;
	// kernel.ErrNotFound when the chain does not exist.
	ChainSecrets(ctx context.Context, key string) (map[string]string, error)
}

// WorkerStore persists Workers (decision 0026) with their key-value state,
// properties, sealed secrets and execution history, and the Chains that
// group them.
type WorkerStore interface {
	ChainStore

	// Create stores w with its properties; kernel.ErrConflict when the key
	// exists.
	Create(ctx context.Context, w model.Worker) error
	// Get returns the worker with its properties.
	Get(ctx context.Context, key string) (model.Worker, error)
	// Lock is Get holding the worker's row lock until the caller's
	// transaction ends, so a definition write to it waits for that
	// transaction; it requires one (kernel.ErrInvalid otherwise).
	Lock(ctx context.Context, key string) (model.Worker, error)
	// Update replaces the worker, its properties included.
	Update(ctx context.Context, w model.Worker) error
	// Delete removes the worker with its state, properties, secrets and
	// executions.
	Delete(ctx context.Context, key string) error
	// List returns matching workers, with their properties, ordered by key.
	List(ctx context.Context, f WorkerFilter) ([]model.Worker, error)

	// RecordFailure counts one failure of the worker at now with
	// model.Worker.Fail, under the worker's row lock so that concurrent
	// failures all count, and returns the worker as saved;
	// kernel.ErrNotFound when it does not exist.
	RecordFailure(ctx context.Context, key string, now time.Time) (model.Worker, error)
	// ClearFailures forgets the worker's failures, block and back-off
	// level (model.Worker.ClearFailures); kernel.ErrNotFound when it does
	// not exist.
	ClearFailures(ctx context.Context, key string) error

	// PutProperty creates or replaces one property; kernel.ErrNotFound when
	// the worker does not exist.
	PutProperty(ctx context.Context, worker, key, value string) error
	// Properties returns a worker's properties by key; kernel.ErrNotFound
	// when the worker does not exist.
	Properties(ctx context.Context, worker string) (map[string]string, error)
	// DeleteProperty removes a property; kernel.ErrNotFound when it does not
	// exist.
	DeleteProperty(ctx context.Context, worker, key string) error

	// State returns a worker's state entries; kernel.ErrNotFound when the
	// worker does not exist.
	State(ctx context.Context, worker string) (map[string]string, error)
	// SetState creates or replaces one entry; kernel.ErrNotFound when the
	// worker does not exist. The per-worker limits are the caller's to apply
	// (model.ValidateWorkerState).
	SetState(ctx context.Context, worker, key, value string) error
	// DeleteState removes one entry; removing a missing entry is not an
	// error.
	DeleteState(ctx context.Context, worker, key string) error

	// PutSecret creates or replaces a secret; kernel.ErrNotFound when the
	// worker does not exist.
	PutSecret(ctx context.Context, worker, name, value string) error
	// Secrets returns a worker's secrets by name; kernel.ErrNotFound when the
	// worker does not exist.
	Secrets(ctx context.Context, worker string) (map[string]string, error)
	// DeleteSecret removes a secret.
	DeleteSecret(ctx context.Context, worker, name string) error

	// AddExecution records an execution; kernel.ErrConflict when its ID, or
	// its non-empty TraceID, exists, kernel.ErrNotFound when its worker
	// does not.
	AddExecution(ctx context.Context, e model.WorkerExecution) error
	// Execution returns one execution.
	Execution(ctx context.Context, id string) (model.WorkerExecution, error)
	// ExecutionByTrace returns the execution with traceID.
	ExecutionByTrace(ctx context.Context, traceID string) (model.WorkerExecution, error)
	// Executions returns the executions q selects newest first, by
	// (Started, ID).
	Executions(ctx context.Context, q ExecutionQuery) ([]model.WorkerExecution, string, error)
	// PruneExecutions removes up to limit executions started before t, the
	// oldest first, and returns how many; limit zero removes them all.
	PruneExecutions(ctx context.Context, before time.Time, limit int) (int64, error)
	// TrimExecutions removes a worker's executions beyond its keep newest
	// and returns how many.
	TrimExecutions(ctx context.Context, worker string, keep int) (int64, error)
}
