package host

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// The limit tests each run a helper in a child process (startChild), so
// the CPU time and heap they measure are the helper's alone. They run in
// parallel; their wall-clock upper bounds leave room for a loaded runner,
// and each checks the next execution on the same helper.

// cpuOnly are the default limits with the call timeout and deadline at 60 s,
// for the CPU test: a runner busy with other packages can give the helper
// less than 1 s of CPU in the 5 s call timeout, which would then stop the
// script first. The 1 s CPU cap the ticket fixes is kept.
func cpuOnly() sandbox.Limits {
	l := defaults()
	l.CallTimeout = time.Minute
	l.Deadline = time.Now().Add(time.Minute)
	return l
}

// memoryOnly are the default limits with every time and CPU limit at 60 s,
// for the memory tests: they assert memory accounting, not timing, and a slow
// Windows runner under the race detector needed over 6 s to allocate the
// 1 GiB of TestUnitHostGarbageIsNotCounted, past the 5 s call timeout. The
// 64 MiB cap the ticket fixes is kept.
func memoryOnly() sandbox.Limits {
	l := cpuOnly()
	l.CPULimit = time.Minute
	return l
}

// breached fails the test unless out carries one Breach of kind.
func breached(t *testing.T, out outcome, kind string) {
	t.Helper()
	if len(out.breaches) != 1 || out.breaches[0].Kind != kind || out.breaches[0].ExecutionID != out.res.ExecutionID {
		t.Fatalf("breaches = %+v, want one %s breach for %s", out.breaches, kind, out.res.ExecutionID)
	}
}

func TestUnitHostCPULimit(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	busy := compile(t, "export default () => { while (true) {} }")
	out := c.execute(busy, "", cpuOnly(), false)
	limitFailed(t, out, sandbox.CodeCPULimit)
	breached(t, out, sandbox.BreachCPU)
	// The ticket's "within 1.2 s" is measured in the helper's own CPU time,
	// which a loaded runner cannot stretch the way it stretches wall time.
	if out.res.CPU < time.Second || out.res.CPU > 1200*time.Millisecond {
		t.Fatalf("CPU used %s, want 1000-1200ms", ms(out.res.CPU))
	}
	healthy(t, c)
}

func TestUnitHostCallTimeout(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	busy := compile(t, "export default () => { while (true) {} }")
	lim := defaults()
	lim.CPULimit = 10 * time.Second
	out := c.execute(busy, "", lim, false)
	limitFailed(t, out, sandbox.CodeExecutionTimeout)
	breached(t, out, sandbox.BreachTime)
	if out.elapsed < 5*time.Second || out.elapsed > 9*time.Second {
		t.Fatalf("call timeout after %s, want 5-9s", ms(out.elapsed))
	}
	// Each continuation after an await gets its own call time: three runs
	// of 2 s, 6 s in all, pass a 5 s call timeout.
	spin := compile(t, `export default async (context) => {
		for (let i = 0; i < 3; i++) {
			const end = Date.now() + 2000;
			while (Date.now() < end) {}
			await context.wait(1);
		}
		return "done";
	}`)
	succeeded(t, c.execute(spin, "", lim, false), `"done"`)
	healthy(t, c)
}

func TestUnitHostDeadline(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	waiting := compile(t, "export default async (context) => { for (;;) await context.wait(100) }")
	out := c.execute(waiting, "", defaults(), false)
	limitFailed(t, out, sandbox.CodeExecutionTimeout)
	breached(t, out, sandbox.BreachTime)
	if out.elapsed < 20*time.Second-100*time.Millisecond || out.elapsed > 24*time.Second {
		t.Fatalf("deadline after %s, want 20-24s", ms(out.elapsed))
	}
	if out.res.CPU > 500*time.Millisecond {
		t.Fatalf("an awaiting loop used %s of CPU, want little", ms(out.res.CPU))
	}
	healthy(t, c)
}

func TestUnitHostMemoryLimit(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	// Retained while the script keeps running: the watchdog interrupts it.
	running := compile(t, `export default async (context) => {
		const keep = [];
		for (let i = 0; i < 80; i++) keep.push(new ArrayBuffer(1 << 20));
		for (;;) await context.wait(10);
	}`)
	out := c.execute(running, "", memoryOnly(), false)
	limitFailed(t, out, sandbox.CodeMemoryLimit)
	breached(t, out, sandbox.BreachMemory)
	if out.res.PeakHeap < 64<<20 {
		t.Fatalf("peak heap growth %d, want over the 64 MiB cap", out.res.PeakHeap)
	}
	if out.elapsed > 30*time.Second {
		t.Fatalf("memory limit after %s, want well before the deadline", ms(out.elapsed))
	}
	healthy(t, c)
	// Retained by a global and returned before any sample: the final check
	// at the end of the execution catches it.
	returned := compile(t, `export default () => {
		globalThis.keep = [];
		for (let i = 0; i < 80; i++) globalThis.keep.push(new ArrayBuffer(1 << 20));
		return 1;
	}`)
	limitFailed(t, c.execute(returned, "", memoryOnly(), false), sandbox.CodeMemoryLimit)
	healthy(t, c)
}

func TestUnitHostGarbageIsNotCounted(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	churn := compile(t, `export default () => {
		let total = 0;
		for (let i = 0; i < 1024; i++) {
			const chunk = new ArrayBuffer(1 << 20);
			total += chunk.byteLength;
		}
		return total;
	}`)
	out := c.execute(churn, "", memoryOnly(), false)
	succeeded(t, out, "1073741824")
	if len(out.breaches) != 0 || out.res.PeakHeap >= 64<<20 {
		t.Fatalf("breaches %+v, peak heap growth %d: garbage was counted", out.breaches, out.res.PeakHeap)
	}
	healthy(t, c)
}

func TestUnitHostHardMemoryExit(t *testing.T) {
	t.Parallel()
	c := startChild(t)
	lim := defaults()
	lim.CPULimit = time.Minute
	lim.CallTimeout = time.Minute
	lim.Deadline = time.Now().Add(2 * time.Minute)
	// Array(1e7) and its fill are native calls of 160 MiB each: the memory
	// interrupt cannot land inside them, so only the hard limit at twice the
	// cap stops the script, by ending the helper.
	hog := compile(t, `export default () => {
		const keep = [];
		for (;;) keep.push(Array(1e7).fill(0));
	}`)
	c.next++
	c.send(&sandbox.Load{Hash: hog.Hash, JS: string(hog.JS)})
	c.send(&sandbox.Run{ExecutionID: "hog", Hash: hog.Hash, Limits: lim})
	for m := c.receive(2 * time.Minute); m != nil; m = c.receive(2 * time.Minute) {
		if r, ok := m.(*sandbox.Result); ok {
			t.Fatalf("a Result from a helper over its hard limit: %+v", r)
		}
	}
	if code := c.wait(); code != sandbox.ExitMemory {
		t.Fatalf("exit code %d, want %d; stderr:\n%s", code, sandbox.ExitMemory, c.stderr())
	}
	// The helper exits at the first sample that finds live growth at twice
	// the cap; what it reports is that sample, so at most one allocation
	// past the limit.
	var growth, limit int64
	if _, err := fmt.Sscanf(hardLimitLine(c.stderr()), "worker-host: execution hog grew live heap by %d bytes, over the hard limit of %d",
		&growth, &limit); err != nil {
		t.Fatalf("stderr = %q, want the hard-limit line: %v", c.stderr(), err)
	}
	if limit != 2*lim.MemoryLimit || growth < limit || growth > limit+256<<20 {
		t.Fatalf("exited at growth %d with hard limit %d, want growth from %d to one allocation past it", growth, limit, 2*lim.MemoryLimit)
	}
}

// hardLimitLine returns the helper's hard-limit line from its standard
// error, where the race detector or the coverage runtime may also write.
func hardLimitLine(stderr string) string {
	for line := range strings.Lines(stderr) {
		if strings.HasPrefix(line, "worker-host: ") {
			return line
		}
	}
	return ""
}
