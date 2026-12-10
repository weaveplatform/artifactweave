//go:build !windows && !darwin && (!linux || (!amd64 && !arm64))

package sandbox_test

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

func checkNativeConfinementFailure(t *testing.T) {
	pool, _ := newPool(t, relaxed(), "1")
	limitFailed(t, run(t, pool, compile(t, "export default () => 1"), "unavailable", ""), sandbox.CodeKilled)
	if err := pool.Ready(t.Context()); err == nil || !strings.Contains(err.Error(), "worker-host confinement is unavailable") {
		t.Errorf("missing unsupported host diagnostic: %v", err)
	}
}
