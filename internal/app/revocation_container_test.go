package app

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

const crlFixtureEnv = "ARTIFACTWEAVE_TEST_PRIVATE_CRL_NETWORK"

// The worker refuses loopback unconditionally. The test runtime and its TLS
// listener share an internal Docker network with no published ports. This
// leaves address policy and the host's network interfaces untouched.
func runPrivateCRLFixture(t *testing.T) {
	t.Helper()
	storekit.Must(t, containertest.CheckLinux(t.Context()))
	dir := t.TempDir()
	binary := filepath.Join(dir, "crl.test")
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", binary, "./internal/app")
	build.Dir = repopath.Root(t)
	build.Env = append(os.Environ(), "GOWORK=off", "GOOS=linux", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build private fixture: %s: %v", out, err)
	}
	nw := storekit.Get[*testcontainers.DockerNetwork](t)(network.New(t.Context(), network.WithInternal()))
	t.Cleanup(func() { storekit.Must(t, nw.Remove(context.WithoutCancel(t.Context()))) })
	// Its image contains only the test executable and exposes no ports.
	const dockerfile = "FROM scratch\nWORKDIR /tmp\nCOPY crl.test /crl.test\nENTRYPOINT [\"/crl.test\", \"-test.run=^TestAccRevocationConfigured$\", \"-test.v\"]\n"
	storekit.Must(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600))
	c, err := testcontainers.Run(t.Context(), "", network.WithNetwork(nil, nw),
		testcontainers.WithDockerfile(testcontainers.FromDockerfile{Context: dir}),
		testcontainers.WithEnv(map[string]string{crlFixtureEnv: "1"}),
		testcontainers.WithWaitStrategy(wait.ForExit().WithExitTimeout(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storekit.Must(t, testcontainers.TerminateContainer(c)) })
	r := storekit.Get[io.ReadCloser](t)(c.Logs(t.Context()))
	defer r.Close()
	output := storekit.Get[[]byte](t)(io.ReadAll(r))
	state, err := c.State(t.Context())
	storekit.Must(t, err)
	if state.ExitCode != 0 {
		t.Fatalf("private fixture exit %d\n%s", state.ExitCode, output)
	}
	t.Logf("%s", output)
}

func privateFixtureIP(t *testing.T) net.IP {
	t.Helper()
	for _, addr := range storekit.Get[[]net.Addr](t)(net.InterfaceAddrs()) {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && ip.To4() != nil && ip.IsPrivate() && !ip.IsLoopback() {
			return ip
		}
	}
	t.Fatal("private fixture has no IPv4 interface")
	return nil
}
