package host

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// sampleInterval is how often the watchdog reads CPU and heap (decision
// 0026, Limits).
const sampleInterval = 10 * time.Millisecond

// The runtime/metrics the watchdog reads.
const (
	// metricObjects is heap held by objects, garbage included: cheap to
	// read, and an upper bound on live heap.
	metricObjects = "/memory/classes/heap/objects:bytes"
	// metricLive is the heap the last collection marked live.
	metricLive = "/gc/heap/live:bytes"
	// metricTotal and metricReleased give the memory the runtime holds in
	// the units debug.SetMemoryLimit counts: all of it, less what it
	// returned to the operating system.
	metricTotal    = "/memory/classes/total:bytes"
	metricReleased = "/memory/classes/heap/released:bytes"
)

// usage is what an execution used.
type usage struct {
	cpu  time.Duration
	peak int64
}

// watchdog enforces one execution's CPU and memory limits from its own
// goroutine. Because a helper runs one execution at a time and nothing
// else, the process's CPU time and heap growth are the execution's,
// garbage collection included.
type watchdog struct {
	x         *execution
	limits    sandbox.Limits
	baseHeap  int64
	baseCPU   time.Duration
	prevLimit int64
	// peak is the largest growth a collection confirmed; only the
	// watchdog's goroutine writes it until stop.
	peak int64
	done chan struct{}
	wg   sync.WaitGroup
}

// startWatchdog takes the execution's baselines after a collection, so the
// heap baseline is live heap only, sets the soft memory limit and starts
// sampling.
func startWatchdog(x *execution) *watchdog {
	w := &watchdog{x: x, limits: x.run.Limits, done: make(chan struct{})}
	runtime.GC()
	w.baseHeap = read(metricLive)
	w.baseCPU = processCPU()
	w.prevLimit = debug.SetMemoryLimit(-1)
	if w.limits.MemoryLimit > 0 {
		// Baseline plus twice the cap, the baseline measured as
		// SetMemoryLimit counts: the runtime's memory beyond live heap
		// (stacks, metadata, free spans) is already inside it, so the
		// collector works hard only as growth nears twice the cap.
		held := read(metricTotal) - read(metricReleased)
		debug.SetMemoryLimit(held + 2*w.limits.MemoryLimit)
	}
	w.wg.Add(1)
	go w.loop()
	return w
}

func (w *watchdog) loop() {
	defer w.wg.Done()
	t := time.NewTicker(sampleInterval)
	defer t.Stop()
	for {
		select {
		case <-w.done:
			return
		case <-t.C:
			w.sample()
		}
	}
}

// sample checks CPU, then memory. Heap over the cap may be garbage, so it
// collects and rereads live heap before it interrupts: a script that drops
// what it allocates is not counted. Live heap at twice the cap means the
// interrupt did not stop the script, perhaps inside one native call, and the
// helper exits.
func (w *watchdog) sample() {
	if lim := w.limits.CPULimit; lim > 0 && processCPU()-w.baseCPU > lim {
		w.x.breach(sandbox.BreachCPU)
	}
	limit := w.limits.MemoryLimit
	if limit <= 0 || read(metricObjects)-w.baseHeap <= limit {
		return
	}
	growth := w.collect()
	if growth > limit {
		// The collector marks what the script allocates while it marks
		// as live, so a script churning garbage fast enough can push one
		// reading over the cap (ubuntu-latest under the race detector
		// reported 69 MiB for 1 MiB chunks the script dropped at once).
		// Retained memory is over the cap in a second collection too;
		// churn has to be caught mid-mark twice.
		growth = min(growth, w.collect())
	}
	w.peak = max(w.peak, growth)
	if growth >= 2*limit {
		w.hardExit(growth)
	}
	if growth > limit {
		w.x.breach(sandbox.BreachMemory)
	}
}

// collect runs a collection and returns live heap's growth over the
// baseline.
func (w *watchdog) collect() int64 {
	runtime.GC()
	return read(metricLive) - w.baseHeap
}

// hardExit ends the helper with sandbox.ExitMemory and no Result; RT-03
// fails the execution with WORKER_MEMORY_LIMIT and starts a new helper.
func (w *watchdog) hardExit(growth int64) {
	// The line is for the server's log of the helper's standard error.
	_, _ = fmt.Fprintf(w.x.h.opts.stderr,
		"worker-host: execution %s grew live heap by %d bytes, over the hard limit of %d\n",
		w.x.run.ExecutionID, growth, 2*w.limits.MemoryLimit)
	w.x.h.opts.exit(sandbox.ExitMemory)
}

// stop ends sampling and returns the execution's usage. Its final check
// measures CPU, then live heap while the runtime still holds what the
// script retained, and records a limit the samples missed. It restores the
// memory limit.
func (w *watchdog) stop() usage {
	close(w.done)
	w.wg.Wait()
	cpu := processCPU() - w.baseCPU
	// The script has stopped, so nothing is allocated while this collection
	// marks: one reading is exact.
	growth := w.collect()
	w.peak = max(w.peak, growth)
	if lim := w.limits.CPULimit; lim > 0 && cpu > lim {
		w.x.limit(sandbox.BreachCPU)
	}
	if lim := w.limits.MemoryLimit; lim > 0 && growth > lim {
		w.x.limit(sandbox.BreachMemory)
	}
	debug.SetMemoryLimit(w.prevLimit)
	return usage{cpu: cpu, peak: max(w.peak, 0)}
}

// read returns one runtime/metrics value in bytes.
func read(name string) int64 {
	s := []metrics.Sample{{Name: name}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64()) //nolint:gosec // heap sizes fit int64
}
