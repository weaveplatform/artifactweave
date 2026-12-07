package model_test

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitWorkerBackoff: ten failures within ten minutes block the worker
// for 2 s; each later block doubles up to 1,024 s; a failure after the
// window starts a new count; 24 hours after the counting began, the
// counters and the level start again.
func TestUnitWorkerBackoff(t *testing.T) {
	var w model.Worker
	now := t0
	fail := func(n int) bool {
		blocked := false
		for range n {
			blocked = w.Fail(now)
		}
		return blocked
	}
	if fail(model.BackoffFailures - 1) {
		t.Fatal("nine failures blocked the worker")
	}
	if w.Failures != 9 || !w.FailureWindowStart.Equal(t0) || !w.BackoffResetAt.Equal(t0) {
		t.Fatalf("after nine: %+v", w)
	}
	if !fail(1) || w.BackoffLevel != 1 || !w.BlockedUntil.Equal(now.Add(2*time.Second)) || w.Failures != 0 {
		t.Fatalf("the tenth failure: %+v", w)
	}
	// Each further block doubles, up to 2^10 s.
	for level := 2; level <= 12; level++ {
		now = now.Add(time.Second)
		if !fail(model.BackoffFailures) {
			t.Fatalf("level %d: not blocked", level)
		}
		want := time.Duration(1<<min(level, model.MaxBackoffLevel)) * time.Second
		if w.BlockedUntil.Sub(now) != want {
			t.Fatalf("level %d: blocked for %v, want %v", level, w.BlockedUntil.Sub(now), want)
		}
	}
	if w.BlockedUntil.Sub(now) != 1024*time.Second {
		t.Fatalf("cap: %v", w.BlockedUntil.Sub(now))
	}
	// Failures spread wider than the window never block.
	w.ClearFailures()
	for range 3 * model.BackoffFailures {
		now = now.Add(model.BackoffWindow / 5)
		if w.Fail(now) {
			t.Fatalf("failures five per window blocked: %+v", w)
		}
	}
	// A day after the counting began, the level starts at 1 again.
	w.ClearFailures()
	now = t0
	fail(model.BackoffFailures)
	now = now.Add(time.Second)
	fail(model.BackoffFailures)
	if w.BackoffLevel != 2 {
		t.Fatalf("level %d, want 2", w.BackoffLevel)
	}
	now = t0.Add(model.BackoffReset)
	if !fail(model.BackoffFailures) || w.BackoffLevel != 1 || !w.BackoffResetAt.Equal(now) {
		t.Fatalf("after 24 hours: %+v", w)
	}
	w.ClearFailures()
	if w.Failures != 0 || w.BackoffLevel != 0 || !w.BlockedUntil.IsZero() || !w.FailureWindowStart.IsZero() ||
		!w.BackoffResetAt.IsZero() {
		t.Fatalf("ClearFailures left %+v", w)
	}
}

func TestUnitDecisionAndOutcome(t *testing.T) {
	for d, want := range map[model.Decision]string{
		model.Proceed: "PROCEED", model.Stop: "STOP", model.Warn: "WARN", 0: "",
	} {
		if d.String() != want {
			t.Errorf("%d = %q, want %q", d, d.String(), want)
		}
	}
	if (model.Outcome{}).Failed() || !(model.Outcome{ErrorCode: model.CodeKilled}).Failed() {
		t.Error("Failed")
	}
}

// TestUnitModelErrorCodesCarryJFrogMessages: each code with a fixed message in the
// spec carries it; the others carry none, so the caller supplies its own.
func TestUnitModelErrorCodesCarryJFrogMessages(t *testing.T) {
	for code, want := range map[string]string{
		model.CodeMemoryLimit:      "Worker used too much memory",
		model.CodeCPULimit:         "Worker used too much cpu time",
		model.CodeExecutionTimeout: "Worker execution timeout",
		model.CodeQueueTimeout:     "Worker waited for too long in the queue",
		model.CodeKilled:           "The worker has been killed unexpectedly",
		model.CodeFloatingPromise:  "Floating promises are not allowed. Make sure to await all promises",
		model.CodeScriptError:      "",
		model.CodePayloadTooLarge:  "",
		"WORKER_UNKNOWN":           "",
	} {
		if c, m := model.ErrorFor(code); c != code || m != want {
			t.Errorf("ErrorFor(%s) = (%s, %q), want %q", code, c, m, want)
		}
	}
}
