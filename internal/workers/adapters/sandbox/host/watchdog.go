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
	// metricAllocs is every byte allocated so far, garbage included.
	metricAllocs = "/gc/heap/allocs:bytes"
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
	// peak is the largest retained growth a collection measured; only the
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
// collects and measures retained growth before it interrupts: a script that
// drops what it allocates is not counted. Retained growth at twice the cap
// means the interrupt did not stop the script, perhaps inside one native
// call, and the helper exits.
func (w *watchdog) sample() {
	if lim := w.limits.CPULimit; lim > 0 && processCPU()-w.baseCPU > lim {
		w.x.breach(sandbox.BreachCPU)
	}
	limit := w.limits.MemoryLimit
	if limit <= 0 || read(metricObjects)-w.baseHeap <= limit {
		return
	}
	growth, allocated := w.collect()
	// The collector marks what the script allocates while it marks as
	// live, garbage or not, so a script churning garbage reads as live
	// growth of as much as it allocated during the mark: ubuntu-latest
	// under the race detector read 69 MiB for 1 MiB chunks dropped at once,
	// and a loaded runner read over 64 MiB in two collections in a row
	// (#2290). Less every byte allocated while the collection ran, the
	// reading is at most what the script held when it began: never garbage,
	// and memory retained since then at the next sample.
	retained := growth - allocated
	w.peak = max(w.peak, retained)
	if retained >= 2*limit {
		w.hardExit(retained)
	}
	if retained > limit {
		w.x.breach(sandbox.BreachMemory)
	}
}

// collect runs a collection and returns live heap's growth over the
// baseline, and the bytes allocated while the collection ran.
func (w *watchdog) collect() (growth, allocated int64) {
	before := read(metricAllocs)
	runtime.GC()
	// Live heap before the allocation count: a later collection that ends
	// in between has marked only allocations the count then holds. Small
	// objects are counted when their span leaves a processor's cache, at
	// the latest when a collection ends, so the difference may include a
	// few allocated just before this one but never misses one during it.
	growth = read(metricLive) - w.baseHeap
	return growth, read(metricAllocs) - before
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
	// marks: live growth is exact.
	growth, _ := w.collect()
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
