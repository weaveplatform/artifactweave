//go:build darwin || linux

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const (
	scenario = "deploy/artifactweave/terraform/oidc"
	commit   = "owned-driver-regression"
	image    = "fixture:local"
)

type driver struct {
	root string
	work string
	port string
}

func setupDriver(t *testing.T) driver {
	t.Helper()
	d := driver{root: repopath.Root(t), work: t.TempDir()}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.port = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(d.work, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// Build from the checkout before installing the stub toolchain. Disable
	// VCS stamping even here so no Git process is needed by these tests.
	for name, pkg := range map[string]string{
		"server": "./test/terraform/testdata/server", "imagefixture": "./test/terraform/imagefixture",
	} {
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(d.work, name), pkg)
		cmd.Dir = d.root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, output)
		}
	}
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docker", "terraform", "go"} {
		script := repopath.Read(t, "test/terraform/imagefixture/testdata/"+name)
		if err := os.WriteFile(filepath.Join(bin, name), script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"uname": "echo \"$FIXTURE_OS\"",
		"git":   "echo owned-driver-regression",
		"curl":  "exec \"$REAL_CURL\" \"$@\"",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"PATH":             bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"DRIVER_TEST_ROOT": d.work, "DRIVER_TEST_APP": filepath.Join(d.work, "server"),
		"DRIVER_IMAGE_HELPER": filepath.Join(d.work, "imagefixture"), "DRIVER_TEST_BEHAVIOR": "success",
		"FIXTURE_OS": "Linux", "IMAGE_COMMIT": commit, "REAL_CURL": curl, "TERRAFORM_IMAGE": image,
		"TERRAFORM_WORK": filepath.Join(d.work, "retained"), "TERRAFORM_PORT": d.port,
		"TERRAFORM_PROVIDER_MIRROR": filepath.Join(d.work, "mirror"), "TERRAFORM_ACCESS_TOKEN": "",
		"GOCOVERDIR":                filepath.Join(d.work, "host-coverage"),
		"ARTIFACTWEAVE_TEST_MARKER": "ambient", "TERRAFORM_FIXTURE_ORIGINS": `["http://127.0.0.1:18082"]`,
		"LOCAL_IMAGE": "yes", "PID_RESULT": "running",
	} {
		t.Setenv(key, value)
	}
	return d
}

func (d driver) shell(t *testing.T, wantSuccess bool, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", args...)
	cmd.Dir = d.root
	output, err := cmd.CombinedOutput()
	if (err == nil) != wantSuccess {
		t.Fatalf("driver error = %v, want success %v\n%s", err, wantSuccess, output)
	}
	return string(output)
}

func (d driver) apply(t *testing.T, wantSuccess bool) string {
	t.Helper()
	return d.shell(t, wantSuccess, "test/terraform/run.sh", "apply", scenario)
}

func (d driver) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d.work, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (d driver) absent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(d.work, name)); !os.IsNotExist(err) {
		t.Fatalf("%s: want absent, got %v", name, err)
	}
}

func TestAccImageFixtureDefaultModeBuildsCoverBinary(t *testing.T) {
	d := setupDriver(t)
	if err := os.Unsetenv("TERRAFORM_IMAGE"); err != nil {
		t.Fatal(err)
	}
	d.apply(t, true)
	if calls := d.read(t, "go.calls"); !strings.Contains(calls, "build -cover -covermode=atomic") || !strings.Contains(calls, " ./cmd/artifactweave\n") {
		t.Fatalf("missing source build:\n%s", calls)
	}
	d.absent(t, "docker.calls")
}

func TestAccImageFixtureStartsContainer(t *testing.T) {
	d := setupDriver(t)
	output := d.apply(t, true)
	if !strings.Contains(output, "Terraform provider conformance: image "+image+" fixture-image-id") ||
		!strings.HasSuffix(strings.TrimSpace(output), "Terraform provider conformance: 1 scenarios applied, planned empty and destroyed against image "+image) {
		t.Fatal(output)
	}
	runs, err := filepath.Glob(filepath.Join(d.work, "retained", "run.*"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %v: %v", runs, err)
	}
	work := runs[0]
	name, err := os.ReadFile(filepath.Join(work, "container"))
	if err != nil {
		t.Fatal(err)
	}
	container := strings.TrimSpace(string(name))
	data, config := filepath.Join(work, "data"), filepath.Join(work, "artifactweave.json")
	want := []string{
		"run", "--rm", "--pull=never", "--name", container, "--network", "host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", data + ":" + data, "-v", config + ":" + config + ":ro", image, "serve", "--config", config, "--listen", "127.0.0.1:0", "--base-url", "http://127.0.0.1:" + d.port,
	}
	args := strings.Split(strings.TrimSuffix(d.read(t, "serve.args"), "\x00"), "\x00")
	if !slices.Equal(args, want) {
		t.Fatalf("serve args: %q, want %q", args, want)
	}
	calls := d.read(t, "docker.calls")
	if !strings.Contains(calls, "run --rm --pull=never "+image+" version\n") || strings.Count(calls, " serve --config ") != 1 || !strings.Contains(calls, "rm -f "+container+"\n") {
		t.Fatal(calls)
	}
	if calls := d.read(t, "go.calls"); strings.Contains(calls, "./cmd/artifactweave") {
		t.Fatal(calls)
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(d.read(t, "child-env.json")), &env); err != nil {
		t.Fatal(err)
	}
	for key := range env {
		if strings.HasPrefix(key, "ARTIFACTWEAVE_") || key == "GOCOVERDIR" {
			t.Fatalf("inherited %s", key)
		}
	}
	if calls := d.read(t, "terraform.calls"); calls != "init\nproviders\ninit\nvalidate\napply\nplan\ndestroy\n" {
		t.Fatal(calls)
	}
}

func TestAccImageFixtureUsesContainerPID(t *testing.T) {
	d := setupDriver(t)
	d.apply(t, true)
	if strings.TrimSpace(d.read(t, "launcher-pid")) == strings.TrimSpace(d.read(t, "child-pid")) {
		t.Fatal("Docker client and server must be distinct processes")
	}
	if !strings.Contains(d.read(t, "docker.calls"), "inspect --format {{.State.Pid}} ") {
		t.Fatal("missing server PID inspection")
	}
	// Only the chi child's PID can pass the real forwarder's socket check.
	if !strings.Contains(d.read(t, "requests.jsonl"), "/access/api/v1/tokens") {
		t.Fatal("no verified token request reached the child")
	}
}

func TestAccImageFixtureFailsClosedWithoutContainerPID(t *testing.T) {
	for _, result := range []string{"missing", "zero"} {
		t.Run(result, func(t *testing.T) {
			d := setupDriver(t)
			t.Setenv("PID_RESULT", result)
			if output := d.apply(t, false); !strings.Contains(output, "did not become ready with owned listener evidence") {
				t.Fatal(output)
			}
			d.absent(t, "requests.jsonl")
			if calls := d.read(t, "terraform.calls"); calls != "init\nproviders\ninit\nvalidate\n" {
				t.Fatal(calls)
			}
		})
	}
}

func TestAccImageFixtureRefusesOtherCommit(t *testing.T) {
	d := setupDriver(t)
	t.Setenv("IMAGE_COMMIT", "other")
	if output := d.apply(t, false); !strings.Contains(output, "image commit does not match checkout") {
		t.Fatal(output)
	}
	d.absent(t, "serve.args")
	d.absent(t, "child-pid")
}

func TestAccImageFixtureRefusesOutsideLinux(t *testing.T) {
	d := setupDriver(t)
	t.Setenv("FIXTURE_OS", "Darwin")
	if output := d.apply(t, false); !strings.Contains(output, "image mode needs Linux") {
		t.Fatal(output)
	}
	d.absent(t, "docker.calls")
	d.absent(t, "child-pid")
}

func TestAccImageFixtureCleansUpPeerContainers(t *testing.T) {
	d := setupDriver(t)
	d.shell(t, true, "-c", `
set -eu
here="$PWD/test/terraform"
work="$TERRAFORM_WORK/run.peers"
mkdir -p "$work"
cp "$DRIVER_IMAGE_HELPER" "$work/imagefixture"
source "$here/federated-driver.sh"
require_server() { require_federated_servers; }
trap federated_cleanup EXIT
read -r first second < <(python3 -I "$here/check-p13.py" --ports "$TERRAFORM_PORT")
"$work/imagefixture" certificate "$work"
export TERRAFORM_PEER_CERT="$work/peer.pem"
read -r first_tls second_tls unused < <("$work/imagefixture" ports "$first" "$second" "$TERRAFORM_PORT")
start_federated_fixture 1 "$first"
start_federated_fixture 2 "$second"
start_federated_https "${peer_dirs[0]}" "$first_tls" "${peer_servers[0]}"
start_federated_https "${peer_dirs[1]}" "$second_tls" "${peer_servers[1]}"
`)
	calls := d.read(t, "docker.calls")
	if strings.Count(calls, "rm -f ") != 2 || strings.Count(calls, " serve --config ") != 2 {
		t.Fatal(calls)
	}
	for _, peer := range []string{"federation-peer-1", "federation-peer-2"} {
		path := filepath.Join("retained", "run.peers", peer)
		name := strings.TrimSpace(d.read(t, filepath.Join(path, "container")))
		if !strings.Contains(calls, "rm -f "+name+"\n") {
			t.Fatal(calls)
		}
		if strings.Count(d.read(t, filepath.Join(path, "requests.jsonl")), "/system/readiness") < 2 ||
			!strings.Contains(d.read(t, filepath.Join(path, "serve.args")), "SSL_CERT_FILE=/tmp/artifactweave-peer.pem") ||
			!strings.HasPrefix(d.read(t, filepath.Join(path, "https.ready")), "https://127.0.0.1:") {
			t.Fatal("peer failed to handle a verified request")
		}
	}
	d.absent(t, "go.calls")
}

func TestAccImageFixtureRefusesMissingLocalImage(t *testing.T) {
	d := setupDriver(t)
	t.Setenv("LOCAL_IMAGE", "no")
	if output := d.apply(t, false); !strings.Contains(output, "image must exist locally") {
		t.Fatal(output)
	}
	if strings.Contains(d.read(t, "docker.calls"), "run ") {
		t.Fatal("attempted to start a missing image")
	}
	d.absent(t, "child-pid")
}

// The schema step holds the committed provider name list to the pinned
// providers before any scenario runs. It is the terraform job's check, not
// the impact job's, so it passes no -base; TERRAFORM_SCHEMA=write rewrites
// the list instead, and TERRAFORM_GO_ROOT names the module to run the reducer
// from when the tree is a partial copy.
func TestAccProviderSchemaStep(t *testing.T) {
	script := string(repopath.Read(t, "test/terraform/run.sh"))
	var pins []string
	for _, provider := range []string{"artifactory", "platform", "project"} {
		_, rest, found := strings.Cut(script, "\n"+strings.ToUpper(provider)+"_VERSION=")
		if !found {
			t.Fatalf("run.sh pins no %s version", provider)
		}
		version, _, _ := strings.Cut(rest, "\n")
		pins = append(pins, provider+"="+strings.TrimSpace(version))
	}
	for _, tc := range []struct {
		name, schema string
		goRoot       bool
		wantCheck    bool
	}{
		{name: "check", wantCheck: true},
		{name: "write", schema: "write"},
		{name: "another module", goRoot: true, wantCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setupDriver(t)
			if err := os.Unsetenv("TERRAFORM_IMAGE"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TERRAFORM_SCHEMA", tc.schema)
			module := d.root
			if tc.goRoot {
				module = t.TempDir()
				t.Setenv("TERRAFORM_GO_ROOT", module)
			}
			d.shell(t, true, "test/terraform/run.sh", "validate", scenario)

			// One init and one schema call, in the generated root, before
			// the scenario's own init.
			if calls := d.read(t, "terraform.calls"); calls != "init\nproviders\ninit\nvalidate\n" {
				t.Fatal(calls)
			}
			schema := strings.TrimSpace(d.read(t, "terraform.schema"))
			chdir, call, _ := strings.Cut(schema, " ")
			if call != "providers schema -json" || !strings.HasPrefix(chdir, "-chdir=") || !strings.HasSuffix(chdir, "/schema") ||
				strings.Contains(chdir, "/scenarios/") {
				t.Fatalf("schema call %q is not providers schema -json in the generated root", schema)
			}
			var reducer string
			for line := range strings.SplitSeq(d.read(t, "go.calls"), "\n") {
				if strings.Contains(line, "./tools/capabilityinventory") {
					if reducer != "" {
						t.Fatalf("the reducer ran twice:\n%s\n%s", reducer, line)
					}
					reducer = line
				}
			}
			want := "-C " + module + " run ./tools/capabilityinventory -root " + d.root +
				" -provider-schema " + strings.TrimPrefix(chdir, "-chdir=") + "/schema.json" +
				" -provider-versions " + strings.Join(pins, ",")
			if tc.wantCheck {
				want += " -check"
			}
			if reducer != want {
				t.Fatalf("reducer call\n got %s\nwant %s", reducer, want)
			}
			if strings.Contains(reducer, "-base") {
				t.Fatal("the schema step passes -base")
			}
		})
	}
}
