package releases

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// TestUnitPrepareClone: the root's hook reaches core/distribution's, whose
// TestAccPrepareClone holds what a clone keeps and resets. A store with no
// job still reports both counts, which only the core hook writes.
func TestUnitPrepareClone(t *testing.T) {
	var r instance.CloneReport
	if err := PrepareClone(t.Context(), inmem.New(), nil, &r); err != nil {
		t.Fatal(err)
	}
	if n, ok := r.Counted(instance.CloneChanged, "distribution jobs failed as Instance was cloned"); !ok || n != 0 {
		t.Fatalf("failed jobs counted %d %v", n, ok)
	}
	if n, ok := r.Counted(instance.CloneDiscarded, "unfinished received distribution jobs"); !ok || n != 0 {
		t.Fatalf("discarded jobs counted %d %v", n, ok)
	}
}
