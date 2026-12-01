package acceptance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/clienttest"
)

// The registry's real clients (decision 0015): the runner's docker, whose
// daemon must reach the binary on 127.0.0.1, and crane, oras and cosign,
// pinned tool binaries named by ARTIFACTWEAVE_{CRANE,ORAS,COSIGN}_BIN. All
// keep their credentials in the scenario's own docker configuration, never
// the developer's.

// registryTools maps each pinned tool to the variable naming its binary.
var registryTools = map[string]string{
	"crane":  "ARTIFACTWEAVE_CRANE_BIN",
	"oras":   "ARTIFACTWEAVE_ORAS_BIN",
	"cosign": "ARTIFACTWEAVE_COSIGN_BIN",
}

func (w *world) registerDocker(sc *godog.ScenarioContext) {
	sc.Step(`^the Docker daemon can reach the registry$`, w.dockerReachable)
	sc.Step(`^I run docker login as "([^"]*)" with password "([^"]*)"$`, w.dockerLogin)
	sc.Step(`^I run crane login as "([^"]*)" with password "([^"]*)"$`, w.craneLogin)
	sc.Step(`^I use fresh anonymous registry credentials$`, w.anonymousRegistryCredentials)
	sc.Step(`^the registry served the pull as anonymous$`, w.anonymousRegistryPull)
	sc.Step(`^I run docker "([^"]*)"$`, w.runDocker)
	sc.Step(`^a buildx builder that pushes to the registry$`, w.buildxBuilder)
	sc.Step(`^(crane|oras|cosign) is available$`, w.toolAvailable)
	sc.Step(`^I run (crane|oras|cosign) "([^"]*)"$`, w.runTool)
	sc.Step(`^I keep the output as "([^"]*)"$`, w.keepOutput)
	sc.Step(`^the output is the kept value "([^"]*)"$`, w.outputIsKept)
	sc.Step(`^I keep the first layer digest as "([^"]*)"$`, w.keepFirstLayer)
	sc.Step(`^the push reused the kept layer "([^"]*)"$`, w.pushReusedLayer)
	sc.Step(`^the auth entry is keyed by the registry URL$`, w.authEntryKeyed)
	sc.Step(`^a layer "([^"]*)" holding "([^"]*)" with content "([^"]*)"$`, w.writeLayer)
	sc.Step(`^a file "([^"]*)" with expanded content:$`, w.writeExpandedFile)
	sc.Step(`^the JFrog CLI runs the pinned helm$`, w.jfRunsHelm)
}

func (w *world) keepFirstLayer(name string) error {
	var manifest struct{ Layers []struct{ Digest string } }
	if err := json.Unmarshal(w.body, &manifest); err != nil || len(manifest.Layers) == 0 {
		return fmt.Errorf("expected an image manifest with a layer: %s", w.body)
	}
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars[name] = manifest.Layers[0].Digest
	return nil
}

func (w *world) pushReusedLayer(name string) error {
	digest := w.vars[name]
	if digest == "" {
		return fmt.Errorf("no layer digest was kept as %q", name)
	}
	return w.auditLog(func(log string) error {
		for line := range strings.Lines(log) {
			var rec struct {
				Msg, Method, Path string
				Status            int
			}
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "request" && rec.Method == "HEAD" && rec.Status == 200 && strings.HasSuffix(rec.Path, "/blobs/"+digest) {
				return nil
			}
		}
		return fmt.Errorf("push did not reuse layer %s through a successful blob HEAD", digest)
	})
}

// jfRunsHelm puts the pinned helm first on the JFrog CLI's PATH, since jf
// helm runs whichever helm it finds there, with helm's configuration, cache
// and data and its HOME in the scenario's files: helm's defaults differ by
// OS and would be the developer's. It skips the scenario unless
// ARTIFACTWEAVE_HELM_BIN names the binary, which CI's registry clients
// install (#534).
func (w *world) jfRunsHelm() error {
	bin := os.Getenv("ARTIFACTWEAVE_HELM_BIN")
	if bin == "" {
		return godog.ErrSkip
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return err
	}
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	// jf runs "helm", whatever the variable's file is called.
	path := filepath.Join(dir, ".helm-bin")
	if err := os.MkdirAll(path, 0o750); err != nil {
		return err
	}
	if err := os.Symlink(bin, filepath.Join(path, "helm")); err != nil {
		return err
	}
	w.jfEnv = append(w.jfEnv,
		"PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+dir,
		"HELM_CONFIG_HOME="+filepath.Join(dir, ".config", "helm"),
		"HELM_CACHE_HOME="+filepath.Join(dir, ".cache", "helm"),
		"HELM_DATA_HOME="+filepath.Join(dir, ".local", "share", "helm"),
	)
	return nil
}

// dockerReachable skips optional local scenarios without a Linux Docker daemon.
// CI's native-client jobs require Docker and fail rather than silently losing
// client coverage when an overloaded daemon misses its first probe.
func (w *world) dockerReachable() error {
	if runtime.GOOS != "linux" {
		if dockerRequired() {
			return fmt.Errorf("native client acceptance requires a Linux Docker host")
		}
		return godog.ErrSkip
	}
	if err := dockerAnswers(); err != nil {
		if dockerRequired() {
			return fmt.Errorf("native client acceptance requires Docker: %w", err)
		}
		w.t.Logf("skipping: %v", err)
		return godog.ErrSkip
	}
	return nil
}

var (
	dockerOnce sync.Once
	dockerErr  error
)

func dockerRequired() bool {
	return os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1"
}

// dockerAnswers probes once per test binary. Required CI runs give a busy
// daemon time to recover before caching the result for all client scenarios.
func dockerAnswers() error {
	dockerOnce.Do(func() {
		if dockerRequired() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			dockerErr = waitForDockerInfo(ctx, "docker", containertest.AnswerTimeout, 2*time.Second)
			return
		}
		dockerErr = dockerInfo(context.Background(), "docker", containertest.AnswerTimeout)
	})
	return dockerErr
}

func waitForDockerInfo(ctx context.Context, docker string, timeout, retry time.Duration) error {
	for {
		err := dockerInfo(ctx, docker, timeout)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s unavailable after retrying: %w", docker, err)
		case <-time.After(retry):
		}
	}
}

// dockerInfo runs docker info and returns why it failed, or that it did
// not answer within timeout. Without the deadline an engine that accepts
// connections and never answers, as Docker Desktop's can (#458), held
// every Docker scenario until the job's timeout (#497).
func dockerInfo(ctx context.Context, docker string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, "info")
	// docker info runs its CLI plugins for their metadata, and a plugin
	// left running would keep the output pipe open after docker itself is
	// killed, so Wait gives up on the pipe a second later.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s info did not answer within %s", docker, timeout)
	default:
		return fmt.Errorf("%s info: %w: %s", docker, err, firstLine(out))
	}
}

// firstLine is the first line of a command's output, which for docker info
// names the reason, such as the daemon socket it could not reach.
func firstLine(out []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}

// dockerLogin runs docker login against the binary, the password on stdin.
func (w *world) dockerLogin(user, password string) error {
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	cmd := exec.Command("docker", "--config", dir, "login", w.expand("{host}"),
		"-u", user, "--password-stdin")
	cmd.Stdin = strings.NewReader(w.expand(password))
	return w.runClient(cmd)
}

func (w *world) craneLogin(user, password string) error {
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	cmd := exec.Command(os.Getenv(registryTools["crane"]), "auth", "login", w.expand("{host}"),
		"-u", user, "--password-stdin")
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+dir)
	cmd.Stdin = strings.NewReader(w.expand(password))
	return w.runClient(cmd)
}

func (w *world) anonymousRegistryCredentials() error {
	// Keep the publisher's credentials in their original directory. Neither
	// client may borrow that login to satisfy the anonymous pull assertions.
	w.dockerConfig = ""
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auths":{}}`), 0o600)
}

func (w *world) anonymousRegistryPull() error {
	return w.auditLog(anonymousPullRoutes)
}

// anonymousPullRoutes fails unless log, the server's log since the pull
// started, shows a successful token, manifest and blob request, and every
// request for the public image ran as anonymous.
func anonymousPullRoutes(log string) error {
	var token, manifest, blob bool
	for line := range strings.Lines(log) {
		var rec struct {
			Msg, Method, Path, User string
			Status                  int
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "request" ||
			rec.Method != http.MethodGet || rec.Status != http.StatusOK {
			continue
		}
		if strings.HasSuffix(rec.Path, "/v2/token") {
			token = true
		}
		if strings.HasPrefix(rec.Path, "/v2/docker-local/team/public/") {
			if rec.User != "anonymous" {
				return fmt.Errorf("native pull used a principal other than anonymous")
			}
			manifest = manifest || strings.Contains(rec.Path, "/manifests/")
			blob = blob || strings.Contains(rec.Path, "/blobs/")
		}
	}
	if !token || !manifest || !blob {
		return fmt.Errorf("native anonymous pull lacks successful token, manifest or blob request evidence")
	}
	return nil
}

// runDocker runs the docker client against the scenario's configuration,
// in the scenario's file directory, so a build context can be a relative
// path.
func (w *world) runDocker(args string) error {
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	cmd := clienttest.Docker(w.t.Context(), w.dir, dir, strings.Fields(w.expand(args)))
	return w.runClient(cmd)
}

// buildxBuilder creates a docker-container buildx builder in the
// scenario's docker configuration and selects it, so buildx build pushes
// multi-platform images, which the daemon's own builder does only with the
// containerd image store. Plain docker build keeps the default builder
// whatever is selected, so the builder's name is kept as {builder} for
// BUILDX_BUILDER. Its BuildKit shares the host's network to reach the
// binary on 127.0.0.1, speaking plain HTTP to it, and the scenario's end
// removes it.
func (w *world) buildxBuilder() error {
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	conf := filepath.Join(dir, "buildkitd.toml")
	if err := os.WriteFile(conf,
		fmt.Appendf(nil, "[registry.%q]\n  http = true\n", w.expand("{host}")), 0o600); err != nil {
		return err
	}
	name := "artifactweave-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	out, err := exec.Command("docker", "--config", dir, "buildx", "create", "--name", name,
		"--driver", "docker-container", "--driver-opt", "network=host",
		"--buildkitd-config", conf, "--use", "--bootstrap").CombinedOutput()
	if err != nil {
		return fmt.Errorf("buildx create: %w\n%s", err, out)
	}
	w.closers = append(w.closers, func() {
		_ = exec.Command("docker", "--config", dir, "buildx", "rm", "--force", name).Run()
	})
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["builder"] = name
	return nil
}

// toolAvailable skips the scenario unless the tool's pinned binary is
// named, so the features pass locally without the downloads CI performs.
func (w *world) toolAvailable(tool string) error {
	if os.Getenv(registryTools[tool]) == "" {
		return godog.ErrSkip
	}
	return nil
}

// runTool runs a pinned tool with its arguments expanded (expand), in the
// scenario's file directory. DOCKER_CONFIG gives crane, oras and cosign the
// scenario's credentials; cosign's key pair has an empty password, and
// COSIGN_YES answers its confirmation prompts.
func (w *world) runTool(tool, args string) error {
	dir, err := w.dockerConfigDir()
	if err != nil {
		return err
	}
	cmd := clienttest.Registry(w.t.Context(), w.dir, dir, os.Getenv(registryTools[tool]), strings.Fields(w.expand(args)))
	return w.runClient(cmd)
}

// authEntryKeyed checks the body of a Docker auth endpoint: one config.json
// entry, keyed by the registry's URL, with the auth string set. A JSON
// field step cannot name the key, whose dots and colon it would split.
func (w *world) authEntryKeyed() error {
	var doc map[string]struct {
		Auth string `json:"auth"`
	}
	if err := json.Unmarshal(w.body, &doc); err != nil {
		return fmt.Errorf("body is not a config.json entry: %w: %s", err, w.body)
	}
	if e, ok := doc[w.url]; len(doc) != 1 || !ok || e.Auth == "" {
		return fmt.Errorf("want one entry keyed %q with auth set, got %s", w.url, w.body)
	}
	return nil
}

// keepOutput keeps the last command's output, trimmed, for {name} in later
// steps: a digest crane printed, for example.
func (w *world) keepOutput(name string) error {
	v := strings.TrimSpace(string(w.body))
	if v == "" || strings.ContainsAny(v, "\n ") {
		return fmt.Errorf("want one word of output to keep, got:\n%s", w.body)
	}
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars[name] = v
	return nil
}

func (w *world) outputIsKept(name string) error {
	want, ok := w.vars[name]
	got := strings.TrimSpace(string(w.body))
	if !ok || got != want {
		return fmt.Errorf("output %q differs from kept %s: %q", got, name, want)
	}
	return nil
}

// runClient runs a client, keeping its output and exit code for the
// command steps.
func (w *world) runClient(cmd *exec.Cmd) error {
	w.markCommand()
	out, err := cmd.CombinedOutput()
	w.body, w.lastRC = out, 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		w.lastRC = exitErr.ExitCode()
		return nil
	}
	return err
}

// dockerConfigDir is the scenario's docker configuration directory.
func (w *world) dockerConfigDir() (string, error) {
	if w.dockerConfig == "" {
		dir, err := os.MkdirTemp("", "docker-config-")
		if err != nil {
			return "", err
		}
		w.t.Cleanup(func() { _ = os.RemoveAll(dir) })
		w.dockerConfig = dir
	}
	return w.dockerConfig, nil
}

// writeLayer writes a gzipped tar holding one file, a layer crane can
// append to build an image without pulling a base from the network.
func (w *world) writeLayer(name, entry, content string) error {
	content = w.expand(content)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: entry, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, content); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return w.writeFile(name, &godog.DocString{Content: buf.String()})
}

// writeExpandedFile writes a scenario file with {host}, {digest} and the
// other placeholders expanded, such as the image file
// jf rt build-docker-create reads.
func (w *world) writeExpandedFile(name string, content *godog.DocString) error {
	return w.writeFile(name, &godog.DocString{Content: w.expand(content.Content)})
}

// TestAccDockerInfo checks the probe against stand-ins for the docker client:
// an engine that never answers costs the deadline and reads as unreachable,
// even when a plugin it started holds the output open past it (#497); one
// that fails says why; one that answers is reachable.
func TestAccDockerInfo(t *testing.T) {
	dir := t.TempDir()
	fake := func(name, script string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The stand-ins that hang get a short deadline and outlast the bound
	// checked below, so only the deadline, and WaitDelay for the pipe, can
	// end them in time. The others get the real one: starting a fresh
	// script can itself take a few hundred milliseconds on macOS.
	const short = 300 * time.Millisecond
	for name, c := range map[string]struct {
		script  string
		timeout time.Duration
		want    string
	}{
		"never-answers": {"exec sleep 10", short, "did not answer within 300ms"},
		// The background sleep stands for a plugin that outlives docker:
		// it holds the output open after docker is killed.
		"plugin-holds-output": {"sleep 10 &\nexec sleep 10", short, "did not answer within 300ms"},
		"daemon-down": {
			"echo 'Cannot connect to the Docker daemon at unix:///x.sock.' >&2\nexit 1",
			containertest.AnswerTimeout,
			"exit status 1: Cannot connect to the Docker daemon at unix:///x.sock.",
		},
		"answers": {"echo 'Server Version: 28.0.0'", containertest.AnswerTimeout, ""},
	} {
		start := time.Now()
		err := dockerInfo(context.Background(), fake(name, c.script), c.timeout)
		took := time.Since(start)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		case took > 5*time.Second:
			t.Errorf("%s: took %s, past the deadline and the pipe's grace", name, took)
		}
	}
	marker := filepath.Join(dir, "busy-once")
	retryClient := fake("busy-then-answers", fmt.Sprintf(
		"if [ ! -e %q ]; then touch %q; echo busy >&2; exit 1; fi\necho 'Server Version: 28.0.0'",
		marker, marker,
	))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitForDockerInfo(
		ctx,
		retryClient,
		200*time.Millisecond,
		10*time.Millisecond,
	); err != nil {
		t.Fatalf("transient Docker probe must recover: %v", err)
	}
}
