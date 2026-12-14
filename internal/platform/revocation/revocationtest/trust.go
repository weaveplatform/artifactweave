package revocationtest

import (
	"crypto/x509"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// WithSystemTrust runs a single test in its own process with the fixture CA as
// its trust store. This also works on systems where SSL_CERT_FILE is ignored.
func WithSystemTrust(t *testing.T, run func(*Fixture)) {
	t.Helper()
	const marker = "ARTIFACTWEAVE_TEST_CRL_TRUST"
	if os.Getenv(marker) == t.Name() {
		f := New(t)
		x509.SetFallbackRoots(f.Roots)
		run(f)
		return
	}
	exe, err := os.Executable()
	must(t, err)
	cmd := exec.CommandContext(
		t.Context(),
		exe,
		"-test.run",
		"^"+regexp.QuoteMeta(t.Name())+"$",
		"-test.v",
	) //nolint:gosec // Re-execute the current test binary with a literal test name.
	cmd.Env = append(os.Environ(), marker+"="+t.Name(), "GODEBUG="+strings.Trim(os.Getenv("GODEBUG"), ",")+",x509usefallbackroots=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated trust process: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
