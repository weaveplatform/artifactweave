package api

import (
	"context"
	"encoding/json"
	"runtime"
	"time"
)

// API is the workers module's published contracts, which the module binds in
// its constructor. Worker administration and the gates arrive with the P17
// tickets that need them.
type API struct {
	// Workers queues after-actions; nil when the module runs no workers.
	Workers Workers
}

// Workers is what other modules ask of workers.
type Workers interface {
	// Dispatch queues the enabled workers of action (an alias included)
	// whose filter selects the artifact at path in repository repoKey of
	// class (an artifacts/api/repo.Class value, "local", "remote" or
	// "federated"), each to run later with payload as its input. It joins
	// the caller's transaction, so the runs are queued only if the
	// caller's change commits; without one it commits at once. It is for
	// after-actions whose producer is not an event (HOOK-09, HOOK-10);
	// kernel.ErrInvalid for an unknown action or an oversized payload.
	Dispatch(ctx context.Context, action, repoKey, class, path string, payload json.RawMessage) error
}

// Limits are the workers.* settings of the application configuration
// (decision 0026, baseline rule 9), JFrog's defaults unless an operator
// changed them. app's config validates them before the module sees them.
type Limits struct {
	// Timeout bounds one execution, awaited platform calls included.
	Timeout time.Duration
	// CallTimeout bounds one call a worker makes.
	CallTimeout time.Duration
	// MemoryLimit is the heap in bytes one execution may grow by.
	MemoryLimit int64
	// CPULimit is the CPU time one execution may use.
	CPULimit time.Duration
	// MaxCallDepth is how many worker executions one chain may nest; a
	// deeper worker is not run. 7.x's worker.execution.limits.maxCallDepth.
	MaxCallDepth int
	// PayloadLimit is the size in bytes of the JSON an execution takes in
	// and of the result it gives back.
	PayloadLimit int64
	// SourceLimit is how many characters a worker's source may hold; the
	// options document reports it as edition.maxCodeChars.
	SourceLimit int
	// Hosts is how many helper processes run executions, one each at a time.
	Hosts int
	// QueueTimeout is how long an execution may wait for a free helper.
	QueueTimeout time.Duration
	// HostRecycleAfter is how many executions a helper runs before it is
	// replaced.
	HostRecycleAfter int
	// HTTPAllowList holds the entries a worker's axios client may reach:
	// host, host:port, *.domain (its subdomains) and exact origins
	// (scheme://host[:port], which may resolve to private addresses).
	// Empty reaches none; loopback, link-local, metadata and this instance
	// are refused whatever it holds.
	HTTPAllowList []string
	// HistoryEnabled records executions in the history; off, nothing is
	// recorded. 7.x's worker.execution.history.enabled, false by default
	// on self-managed installations [D].
	HistoryEnabled bool
	// HistoryMaxAge is how long an entry is kept (streamTtlDurationSeconds).
	HistoryMaxAge time.Duration
	// HistoryMaxEntries is how many entries each worker keeps, the newest
	// (maxTrimLength).
	HistoryMaxEntries int
	// HistoryMaxEntrySize is the size in bytes an entry is truncated to,
	// its logs first and then its result (maxEntrySizeKb).
	HistoryMaxEntrySize int64
}

// JFrog's documented defaults (worker-yaml-configuration: memoryMB,
// cpuTimeMillis, callTimeMillis, maxCallDepth, jsonPayloadLimitKB,
// maxCodeChars, the history's maxTrimLength, maxEntrySizeKb and
// streamTtlDurationSeconds; workers-limitations: 20 s per execution and
// 30 s in the queue). The recycle count is artifactweave's own.
const (
	DefaultTimeout          = 20 * time.Second
	DefaultCallTimeout      = 5 * time.Second
	DefaultMemoryLimit      = 64 << 20
	DefaultCPULimit         = time.Second
	DefaultMaxCallDepth     = 5
	DefaultPayloadLimit     = 100 << 10
	DefaultSourceLimit      = 100000
	DefaultQueueTimeout     = 30 * time.Second
	DefaultHostRecycleAfter = 1000
	DefaultHistoryMaxAge    = 360 * time.Hour
	DefaultHistoryEntries   = 100
	DefaultHistoryEntrySize = 130 << 10
	// maxDefaultHosts caps the default helper count: a helper holds up to
	// twice the memory limit, and more helpers than cores only queue for CPU.
	maxDefaultHosts = 4
)

// DefaultLimits returns the defaults, with min(4, GOMAXPROCS) helpers.
func DefaultLimits() Limits {
	return Limits{
		Timeout:          DefaultTimeout,
		CallTimeout:      DefaultCallTimeout,
		MemoryLimit:      DefaultMemoryLimit,
		CPULimit:         DefaultCPULimit,
		MaxCallDepth:     DefaultMaxCallDepth,
		PayloadLimit:     DefaultPayloadLimit,
		SourceLimit:      DefaultSourceLimit,
		Hosts:            min(maxDefaultHosts, runtime.GOMAXPROCS(0)),
		QueueTimeout:     DefaultQueueTimeout,
		HostRecycleAfter: DefaultHostRecycleAfter,
		// HistoryEnabled stays false, as 7.x's default does.
		HistoryMaxAge:       DefaultHistoryMaxAge,
		HistoryMaxEntries:   DefaultHistoryEntries,
		HistoryMaxEntrySize: DefaultHistoryEntrySize,
	}
}
