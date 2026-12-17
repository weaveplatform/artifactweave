package sandbox_test

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// Model an outer service policy that prevents the confinement launcher from
// executing. The child test uses the real pool and cannot start the helper.
func checkNativeConfinementFailure(t *testing.T) {
	const marker = "ARTIFACTWEAVE_TEST_RESTRICTED_HOST"
	if os.Getenv(marker) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		const profile = `(version 1)(allow default)(deny process-exec (literal "/usr/bin/sandbox-exec"))`
		cmd := exec.CommandContext(t.Context(), "/usr/bin/sandbox-exec", "-p", profile, exe, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$")
		cmd.Env = []string{marker + "=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restricted test host: %v\n%s", err, out)
		}
		return
	}
	pool, events := newPool(t, relaxed(), "1")
	limitFailed(t, run(t, pool, compile(t, "export default () => 1"), "unavailable", ""), sandbox.CodeKilled)
	if err := pool.Ready(t.Context()); err == nil || !strings.Contains(err.Error(), "start macOS sandbox-exec") {
		t.Errorf("pool readiness after launcher denial: %v", err)
	}
	if n := len(events.find("start", "")) + len(events.find("send", "")); n != 0 {
		t.Fatalf("helper started or received a script after launcher denial: %v", events.all())
	}
}
