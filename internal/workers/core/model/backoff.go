package model

import "time"

// The back-off of a worker that keeps failing (decision 0026, baseline rule
// 9): JFrog's errorRateLimiter, rateLimit 10 and maxExponentBackoff 10,
// "around 17 minutes", reset every 24 hours [D] (worker-yaml-configuration).
const (
	// BackoffFailures counted failures within BackoffWindow block the
	// worker.
	BackoffFailures = 10
	BackoffWindow   = 10 * time.Minute
	// MaxBackoffLevel caps a block at 2^10 s, 1,024 s.
	MaxBackoffLevel = 10
	// BackoffReset after BackoffResetAt, the counters and the level start
	// again.
	BackoffReset = 24 * time.Hour
)

// Fail counts one failure at now and reports whether it blocked the
// worker. The BackoffFailures'th failure within BackoffWindow of the
// window's first blocks the worker for 2^level seconds, the level rising by
// one per block from 1 up to MaxBackoffLevel, and starts a new window. A
// success changes none of it. The stores call it under the worker's row
// lock (WorkerStore.RecordFailure), so concurrent failures all count.
func (w *Worker) Fail(now time.Time) bool {
	if !w.BackoffResetAt.IsZero() && !now.Before(w.BackoffResetAt.Add(BackoffReset)) {
		w.Failures, w.FailureWindowStart, w.BackoffLevel, w.BackoffResetAt = 0, time.Time{}, 0, time.Time{}
	}
	if w.BackoffResetAt.IsZero() {
		w.BackoffResetAt = now
	}
	if w.FailureWindowStart.IsZero() || !now.Before(w.FailureWindowStart.Add(BackoffWindow)) {
		w.FailureWindowStart, w.Failures = now, 0
	}
	w.Failures++
	if w.Failures < BackoffFailures {
		return false
	}
	w.BackoffLevel = min(w.BackoffLevel+1, MaxBackoffLevel)
	w.BlockedUntil = now.Add(time.Duration(1<<w.BackoffLevel) * time.Second)
	w.Failures, w.FailureWindowStart = 0, time.Time{}
	return true
}

// ClearFailures forgets the worker's failures, its block and its level.
func (w *Worker) ClearFailures() {
	w.Failures, w.FailureWindowStart, w.BlockedUntil = 0, time.Time{}, time.Time{}
	w.BackoffLevel, w.BackoffResetAt = 0, time.Time{}
}
