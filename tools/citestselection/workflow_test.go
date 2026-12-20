package main

import (
	"context"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"gopkg.in/yaml.v3"
)

// unitJobs are the quality gate's Go unit test jobs, one per runner OS.
var unitJobs = []string{"unit-linux", "unit-macos", "unit-windows"}

func TestUnitTerraformModuleNativeAcceptanceIsRequired(t *testing.T) {
	const pkg, testName = "./test/server/artifacts/terraform", "TestAccTerraformModuleInit"
	candidate := proposeAffected([]change{{
		status: "M", path: "test/server/artifacts/terraform/terraform_registry_test.go",
	}})
	if candidate.profile != "format" || candidate.owner != "terraform" ||
		!slices.Contains(candidate.clients, "terraform") {
		t.Fatalf("module regression must select its native client: %+v", candidate)
	}
	for _, plan := range []plan{{profile: "full"}, {profile: "format", candidate: candidate}} {
		selected, err := selectKinds(plan)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(selected.Selected, func(entry selectedGo) bool {
			return entry.Package == pkg && entry.Name == testName && entry.Kind == "acceptance"
		}) {
			t.Fatalf("%s plan lost the native module regression", plan.profile)
		}
	}
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Uses string `yaml:"uses"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	var run string
	installed := false
	for _, step := range workflow.Jobs["acceptance"].Steps {
		if step.Uses == "./.github/actions/registry-clients" {
			installed = true
		}
		if step.Name == "Terraform module init and signed download native acceptance" && installed {
			run = step.Run
		}
	}
	if run == "" {
		t.Fatal("native module regression must run after the pinned registry client installation")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the native Actions Bash step uses POSIX executable fixtures")
	}
	bin := t.TempDir()
	for name, script := range map[string]string{
		"terraform": "#!/bin/sh\nexit 0\n",
		"go": "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$GO_CALLS\"\n" +
			"if [ \"$1\" = test ] && [ \"$2\" = -list ]; then printf '%s\\n' \"$LISTED_TEST\"; fi\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, binary, listed string
		wantCalls            int
		wantSuccess          bool
	}{
		{"installed pinned client", "terraform", testName, 2, true},
		{"missing client blocks", "missing", testName, 0, false},
		{"absent regression blocks", "terraform", "TestAccOther", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "go-calls")
			cmd := exec.CommandContext(t.Context(), "bash", "-ec", run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "GO_CALLS="+calls,
				"ARTIFACTWEAVE_TERRAFORM_BIN="+filepath.Join(bin, tc.binary), "LISTED_TEST="+tc.listed,
				"TERRAFORM_COVERPKG="+candidate.coverpkg, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantSuccess {
				t.Fatalf("native module step success=%t, want %t: %v\n%s", err == nil, tc.wantSuccess, err, output)
			}
			data, err := os.ReadFile(calls)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			commands := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(data) == 0 {
				commands = nil
			}
			if len(commands) != tc.wantCalls {
				t.Fatalf("go commands=%q, want %d calls", commands, tc.wantCalls)
			}
			if tc.wantSuccess && (!strings.Contains(commands[1], pkg+" -run ^"+testName+"$") ||
				!strings.Contains(commands[1], "-covermode=atomic") ||
				!strings.Contains(commands[1], "-test.gocoverdir="+filepath.Join(dir, "cover/accept"))) {
				t.Fatalf("native step did not run the owned regression with merged atomic coverage: %q", commands)
			}
		})
	}
}

func TestUnitAzureWorkflowUsesDeployerLoginAfterMetadataUnauthorized(t *testing.T) {
	// A hosted runner can answer IMDS with 401. The default chain then stops
	// before azure/login's CLI session, rather than treating IMDS as absent.
	for _, name := range []string{
		"AZURE_CLIENT_ID", "AZURE_TENANT_ID", "AZURE_FEDERATED_TOKEN_FILE",
		"IDENTITY_ENDPOINT", "IDENTITY_HEADER", "IDENTITY_SERVER_THUMBPRINT",
		"MSI_ENDPOINT", "MSI_SECRET", "IMDS_ENDPOINT", "AZURE_POD_IDENTITY_AUTHORITY_HOST",
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	cliName, cli := "az", "#!/bin/sh\nprintf '%s\\n' '{\"accessToken\":\"fixture-deployer\",\"expires_on\":4102444800}'\n"
	if runtime.GOOS == "windows" {
		cliName, cli = "az.cmd", "@echo off\r\necho {\"accessToken\":\"fixture-deployer\",\"expires_on\":4102444800}\r\n"
	}
	if err := os.WriteFile(filepath.Join(bin, cliName), []byte(cli), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name     string
		workflow string
		job      string
	}{
		{"default chain reproduces IMDS 401", "", ""},
		{"platform scenario", "platform-scenarios.yml", "run"},
		{"cloud conformance", "cloud-conformance.yml", "azure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AZURE_TOKEN_CREDENTIALS", "")
			if err := os.Unsetenv("AZURE_TOKEN_CREDENTIALS"); err != nil {
				t.Fatal(err)
			}
			if tc.workflow != "" {
				data, err := os.ReadFile(filepath.Join("../../.github/workflows", tc.workflow))
				if err != nil {
					t.Fatal(err)
				}
				var workflow struct {
					Jobs map[string]struct {
						Env map[string]string `yaml:"env"`
					} `yaml:"jobs"`
				}
				if err := yaml.Unmarshal(data, &workflow); err != nil {
					t.Fatal(err)
				}
				if selection, ok := workflow.Jobs[tc.job].Env["AZURE_TOKEN_CREDENTIALS"]; ok {
					t.Setenv("AZURE_TOKEN_CREDENTIALS", selection)
				}
			}
			metadata := &unauthorizedAzureMetadata{}
			credential, err := azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{
				ClientOptions: azcore.ClientOptions{Transport: metadata},
			})
			if err != nil {
				t.Fatal(err)
			}
			token, err := credential.GetToken(t.Context(), policy.TokenRequestOptions{
				Scopes: []string{"https://storage.azure.com/.default"},
			})
			if tc.workflow == "" {
				if err == nil || !strings.Contains(err.Error(), "ManagedIdentityCredential authentication failed") ||
					metadata.requests == 0 {
					t.Fatalf("default chain did not reproduce the hosted runner failure: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("workflow did not authenticate through the deployer CLI login: %v", err)
			}
			if token.Token != "fixture-deployer" || metadata.requests != 0 {
				t.Error("workflow must use the deployer CLI login without probing runner metadata")
			}
		})
	}
}

type unauthorizedAzureMetadata struct {
	requests int
}

func (m *unauthorizedAzureMetadata) Do(req *http.Request) (*http.Response, error) {
	m.requests++
	return &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     make(http.Header),
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

func TestUnitNativeImageFailureSurvivesUnwritableRunnerStatus(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the native Actions wrapper requires Linux setsid")
	}
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	job := workflow.Jobs["acceptance"]
	var build, monitor string
	for _, step := range job.Steps {
		switch step.Name {
		case "Client images (background)":
			build = step.Run
		case "Acceptance features (coverage-instrumented binary)":
			monitor = step.Run
		}
	}
	if build == "" || monitor == "" {
		t.Fatal("native image builder or acceptance monitor is missing")
	}
	runnerTemp, bin := t.TempDir(), t.TempDir()
	status := filepath.Join(t.TempDir(), "client-images.status")
	// A directory at the old temporary filename makes publishing status fail,
	// just as exhausted runner storage did after the image build failed.
	if err := os.Mkdir(filepath.Join(runnerTemp, "client-images.status.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"docker": "#!/bin/sh\necho 'no space left on device' >&2\nexit 17\n",
		"make":   "#!/bin/sh\nexec sleep 2\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "RUNNER_TEMP="+runnerTemp,
		"CLIENT_IMAGES_STATUS="+status, "CLIENTS=node", "PROFILE=full",
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-ec", build)
	cmd.Env = env
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start image builder: %v\n%s", err, output)
	}
	for deadline := time.Now().Add(time.Second); ; {
		result, err := os.ReadFile(status)
		if err == nil {
			if string(result) != "17\n" {
				t.Fatalf("image build status = %q, want 17", result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("image build failure was not published: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd = exec.CommandContext(ctx, "bash", "-ec", monitor)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil ||
		!strings.Contains(string(output), "Native client image build failed (exit 17)") {
		t.Fatalf("monitor did not report the failed image promptly: %v\n%s", err, output)
	}
	if !strings.HasPrefix(job.Env["CLIENT_IMAGES_STATUS"], "/dev/shm/") {
		t.Error("image status must use memory-backed storage independently of runner disk")
	}
	for _, tc := range []struct {
		name          string
		buildStatus   string
		npmClients    string
		preflightExit string
		acceptExit    string
		wantError     string
	}{
		{"images ready before acceptance", "0", "node,npm12", "0", "0", ""},
		{"image failure arrives before preflight", "17", "node", "0", "0", "Native client image build failed (exit 17)"},
		{"wrong npm image prevents acceptance", "0", "npm12", "1", "0", "wrong npm image"},
		{"acceptance failure after images are ready", "0", "node", "0", "23", "exit status 23"},
		{"non-npm selection skips preflight", "0", "maven", "0", "0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(status); err != nil {
				t.Fatal(err)
			}
			observed := t.TempDir()
			// Publish the build result on the monitor's first wait. Probing
			// an acceptance PID before that result also records an early
			// launch, independently of when the child is scheduled.
			for name, script := range map[string]string{
				"make": "#!/bin/sh\nif [ \"$EXPECT_PREFLIGHT\" = 1 ] && [ ! -f \"$OBSERVED/probed\" ]; then exit 99; fi\n" +
					"printf started > \"$OBSERVED/started\"\nexit \"$ACCEPT_EXIT\"\n",
				"go": "#!/bin/sh\nif [ \"$2\" != ./test/clienttest ]; then exec make \"$@\"; fi\n[ \"$(cat \"$CLIENT_IMAGES_STATUS\")\" = 0 ] || exit 98\n" +
					"touch \"$OBSERVED/probed\"\nif [ \"$PREFLIGHT_EXIT\" != 0 ]; then echo 'wrong npm image'; fi\nexit \"$PREFLIGHT_EXIT\"\n",
				"grep": "#!/bin/sh\ncat >/dev/null\n" +
					"if [ ! -f \"$CLIENT_IMAGES_STATUS\" ]; then touch \"$OBSERVED/premature\"; fi\nexit 1\n",
				"sleep": "#!/bin/sh\nprintf '%s\\n' \"$BUILD_STATUS\" > \"$CLIENT_IMAGES_STATUS.tmp\"\n" +
					"mv \"$CLIENT_IMAGES_STATUS.tmp\" \"$CLIENT_IMAGES_STATUS\"\n",
			} {
				if err := os.WriteFile(
					filepath.Join(bin, name),
					[]byte(script),
					0o700,
				); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "bash", "-ec", monitor)
			expectPreflight := "0"
			if tc.buildStatus == "0" && tc.npmClients != "maven" {
				expectPreflight = "1"
			}
			cmd.Dir = observed
			cmd.Env = append(env, "OBSERVED="+observed, "BUILD_STATUS="+tc.buildStatus,
				"ACCEPT_EXIT="+tc.acceptExit, "ARTIFACTWEAVE_NPM_PREFLIGHT_CLIENTS="+tc.npmClients,
				"EXPECT_PREFLIGHT="+expectPreflight, "PREFLIGHT_EXIT="+tc.preflightExit)
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("monitor did not finish promptly: %v\n%s", err, output)
			}
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("ready images prevented acceptance: %v\n%s", err, output)
				}
			} else if err == nil || !strings.Contains(string(output)+err.Error(), tc.wantError) {
				t.Fatalf("monitor did not preserve failure %q: %v\n%s", tc.wantError, err, output)
			}
			if _, err := os.Stat(filepath.Join(observed, "premature")); !os.IsNotExist(err) {
				t.Fatal("acceptance was launched before image builds completed")
			}
			_, probedErr := os.Stat(filepath.Join(observed, "probed"))
			if (expectPreflight == "1" && probedErr != nil) || (expectPreflight == "0" && !os.IsNotExist(probedErr)) {
				t.Fatalf("unexpected preflight execution: %v", probedErr)
			}
			_, startedErr := os.Stat(filepath.Join(observed, "started"))
			wantStarted := tc.buildStatus == "0" && tc.preflightExit == "0"
			if wantStarted && startedErr != nil {
				t.Fatalf("acceptance did not run after successful preflight: %v", startedErr)
			}
			if !wantStarted && !os.IsNotExist(startedErr) {
				t.Fatal("acceptance ran after image preparation failed")
			}
		})
	}
}

func TestUnitWorkflowKeepsOneRequiredGateForSelectedProfiles(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On   map[string]any `yaml:"on"`
		Jobs map[string]struct {
			Name  string   `yaml:"name"`
			Needs []string `yaml:"needs"`
			If    string   `yaml:"if"`
			Steps []struct {
				Name string            `yaml:"name"`
				Env  map[string]string `yaml:"env"`
				Run  string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	if _, ok := workflow.On["push"]; ok {
		t.Fatal("push-to-main would repeat the full gate after every merge")
	}
	if _, ok := workflow.On["pull_request"]; !ok {
		t.Fatal("PR trigger is required")
	}
	if !strings.Contains(string(data), "ready_for_review, labeled, unlabeled") {
		t.Error("label changes must rerun the required gate for ci:full override")
	}
	if _, ok := workflow.On["workflow_dispatch"]; !ok {
		t.Fatal("PR and manual full qualification triggers are required")
	}
	fullJobs := []string{
		"release-image",
		"vuln",
		"build",
		"sqlite-windows",
		"acceptance-gradle",
		"acceptance-jvm",
		"oci-conformance",
		"parity",
	}
	for _, name := range fullJobs {
		job := workflow.Jobs[name]
		if !contains(job.Needs, "impact") || job.If != "needs.impact.outputs.profile == 'full'" {
			t.Errorf("%s is not gated by the full impact profile", name)
		}
	}
	for _, name := range append([]string{"lint"}, unitJobs...) {
		job := workflow.Jobs[name]
		if !contains(job.Needs, "impact") || !strings.Contains(job.If, "profile == 'full'") ||
			!strings.Contains(job.If, "profile == 'format'") ||
			!strings.Contains(job.If, "profile == 'deployment'") {
			t.Errorf("%s is not gated by full, format or deployment", name)
		}
	}
	for name, flag := range map[string]string{
		"terraform": "terraform_provider", "deploy-terraform": "terraform_deployment",
	} {
		job := workflow.Jobs[name]
		if !contains(job.Needs, "impact") ||
			!strings.Contains(job.If, "needs.impact.outputs."+flag+" == 'true'") {
			t.Errorf("%s is not selected by its own Terraform impact flag", name)
		}
	}
	for _, id := range []string{"acceptance-peers", "acceptance-peers-distribution", "acceptance-peers-restore"} {
		peers := workflow.Jobs[id]
		if !contains(peers.Needs, "impact") || peers.If != "needs.impact.outputs.peers == 'true'" ||
			!contains(workflow.Jobs["coverage"].Needs, id) || !contains(workflow.Jobs["gate"].Needs, id) {
			t.Errorf("%s must be selected by the peers impact flag and feed both required gates", id)
		}
	}
	if job := workflow.Jobs["acceptance-go"]; !contains(job.Needs, "impact") ||
		!strings.Contains(job.If, "has_acceptance == 'true'") ||
		!strings.HasPrefix(job.Name, "Go acceptance tests") {
		t.Error("mixed-package TestAcc checks need a distinct selected Linux job")
	}
	for _, name := range unitJobs {
		job := workflow.Jobs[name]
		if !strings.HasPrefix(job.Name, "Go unit tests") {
			t.Errorf("%s: unit checks must expose their test kind", name)
		} else if !strings.Contains(job.If, "has_unit == 'true'") {
			t.Errorf("%s: an acceptance-only format must skip the unit jobs explicitly", name)
		}
		for _, step := range job.Steps {
			if step.Name == "Unit tests (race, shuffle, coverage)" {
				if _, overwritesDefault := step.Env["COVERPKG"]; overwritesDefault ||
					step.Env["FORMAT_COVERPKG"] == "" ||
					!strings.Contains(step.Run, `COVERPKG="$FORMAT_COVERPKG"`) {
					t.Errorf(
						"%s: full unit job must retain whole-module coverage; format job sets scoped coverage",
						name,
					)
				}
			}
		}
	}
	if !strings.HasPrefix(workflow.Jobs["terraform"].Name, "Terraform provider conformance") ||
		!strings.HasPrefix(workflow.Jobs["deploy-terraform"].Name, "Terraform deployment checks") {
		t.Error("the two Terraform checks need distinct visible names")
	}
	for _, name := range []string{"acceptance", "acceptance-conan", "acceptance-nuget"} {
		job := workflow.Jobs[name]
		if !contains(job.Needs, "impact") || !strings.Contains(job.If, "profile == 'full'") ||
			!strings.Contains(job.If, "profile == 'format'") {
			t.Errorf("%s is not gated by full or format", name)
		}
	}
	conan := workflow.Jobs["acceptance-conan"]
	if !strings.Contains(conan.If, "owner == 'conan'") ||
		!strings.Contains(conan.Name, "Conan 1 and 2 clients") ||
		!contains(workflow.Jobs["coverage"].Needs, "acceptance-conan") ||
		!contains(workflow.Jobs["affected-coverage"].Needs, "acceptance-conan") {
		t.Error("Conan client proof must run separately and feed both coverage gates")
	}
	var clientProof, upload bool
	for _, step := range conan.Steps {
		if step.Name == "Conan 1 and 2 native protocol acceptance (coverage)" &&
			strings.Contains(step.Run, "make conan-accept") {
			clientProof = true
		}
		if step.Name == "Upload Conan native client coverage" {
			upload = true
		}
	}
	if !clientProof || !upload {
		t.Error("Conan client job must run both clients and upload coverage")
	}
	for _, step := range workflow.Jobs["acceptance"].Steps {
		if strings.Contains(step.Name, "Conan") || strings.Contains(step.Run, "make conan-accept") {
			t.Error("Conan client proof must not consume the shared acceptance time limit")
		}
	}
	for _, tc := range []struct {
		job, step string
		full      bool
	}{
		{"acceptance", "Acceptance features (coverage-instrumented binary)", true},
		{"acceptance-nuget", "NuGet acceptance features (coverage-instrumented binary)", false},
		{"acceptance-jvm", "JVM recipe features (coverage-instrumented binary)", false},
		{"acceptance-gradle", "Gradle features (informational)", false},
	} {
		found := false
		for _, step := range workflow.Jobs[tc.job].Steps {
			if step.Name != tc.step {
				continue
			}
			found = true
			if !strings.Contains(step.Run, `^TestAccFeatures\z`) {
				t.Errorf("%s runs unrelated shared-package TestAcc suites", tc.job)
			}
			if tc.full && (!strings.Contains(step.Run, `if [ "$PROFILE" = full ]`) ||
				!strings.Contains(step.Run, "setsid go test -json -count=1 -timeout=45m") ||
				!strings.Contains(step.Run, `-run '^TestAcc' -skip "$NATIVE_TERRAFORM_TESTS" ./test/acceptance/...`) ||
				!strings.Contains(step.Run, `wait "$accept_pid"`)) {
				t.Error("full qualification must run the other native TestAcc entry points once")
			}
		}
		if !found {
			t.Errorf("%s is missing its selected native feature step", tc.job)
		}
	}
	if job := workflow.Jobs["docs"]; !contains(job.Needs, "impact") ||
		job.If != "needs.impact.outputs.profile == 'docs'" {
		t.Error("documentation checks are not gated by the docs profile")
	}
	coverage := workflow.Jobs["coverage"]
	if !contains(coverage.Needs, "impact") ||
		!strings.Contains(coverage.If, "needs.impact.outputs.profile == 'full'") {
		t.Error("full coverage does not depend on the impact plan")
	}
	affected := workflow.Jobs["affected-coverage"]
	if !contains(affected.Needs, "acceptance-go") ||
		!contains(affected.Needs, "acceptance") ||
		!contains(affected.Needs, "acceptance-conan") ||
		!contains(affected.Needs, "acceptance-nuget") ||
		!strings.Contains(affected.If, "profile == 'format'") {
		t.Error("affected coverage lacks selected same-run sources")
	}
	for _, name := range unitJobs {
		for _, consumer := range []string{"coverage", "affected-coverage"} {
			if !contains(workflow.Jobs[consumer].Needs, name) {
				t.Errorf("%s does not wait for the %s coverage it merges", consumer, name)
			}
		}
	}
	gate := workflow.Jobs["gate"]
	if gate.If != "always()" || !contains(gate.Needs, "impact") ||
		!contains(gate.Needs, "acceptance-go") ||
		!contains(gate.Needs, "acceptance-conan") ||
		!contains(gate.Needs, "docs") ||
		!contains(gate.Needs, "coverage") ||
		!contains(gate.Needs, "affected-coverage") {
		t.Error("stable required gate is missing a profile dependency")
	}
	required := slices.Concat(fullJobs, unitJobs, []string{
		"lint", "acceptance", "acceptance-conan", "acceptance-nuget",
		"terraform", "deploy-terraform",
	})
	for _, name := range required {
		if name != "acceptance-gradle" && !contains(gate.Needs, name) {
			t.Errorf("required gate does not await %s", name)
		}
	}
	if contains(gate.Needs, "acceptance-gradle") {
		t.Error("informational Gradle must not become required")
	}
	if len(gate.Steps) != 1 ||
		!strings.Contains(gate.Steps[0].Run, `require unselected "$result" skipped`) ||
		!strings.Contains(gate.Steps[0].Run, `require full-job "$result" success`) ||
		!strings.Contains(gate.Steps[0].Run, `require go-acceptance "$GO_ACCEPTANCE" success`) ||
		!strings.Contains(gate.Steps[0].Run, `require go-acceptance "$GO_ACCEPTANCE" skipped`) ||
		!strings.Contains(gate.Steps[0].Run, `require acceptance-conan "$CONAN" success`) ||
		!strings.Contains(gate.Steps[0].Run, `require acceptance-conan "$CONAN" skipped`) ||
		!strings.Contains(
			gate.Steps[0].Run,
			`require affected-coverage "$AFFECTED_COVERAGE" success`,
		) {
		t.Error("stable gate must distinguish skipped jobs from failed selected jobs")
	}
	impact := workflow.Jobs["impact"]
	if len(impact.Steps) == 0 {
		t.Fatal("impact planner is missing")
	}
	var releaseExpr string
	var overrideExpr string
	for _, step := range impact.Steps {
		if step.Name == "Select profile" {
			releaseExpr = step.Env["RELEASE_PR"]
			overrideExpr = step.Env["FULL_OVERRIDE"]
		}
	}
	if !strings.Contains(
		releaseExpr,
		"github.event.pull_request.head.repo.full_name == github.repository",
	) ||
		!strings.Contains(
			releaseExpr,
			"github.event.pull_request.head.ref == 'release-please--branches--main'",
		) {
		t.Error("release selection must use same-repository branch identity, not PR title")
	}
	if !strings.Contains(overrideExpr, "github.event.pull_request.labels.*.name") ||
		!strings.Contains(overrideExpr, "ci:full") {
		t.Error("full override must use the current PR label")
	}
}

// When the concurrency group cancels a run before its jobs start, each job
// reports a cancelled check under its literal name, and only a check of the
// same name from the run that replaces it clears it from the pull request. A
// matrix job, or a name built from an expression, has a literal name that no
// replacing check shares.
func TestUnitWorkflowCheckNamesSurviveACancelledRun(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Name     string   `yaml:"name"`
			RunsOn   any      `yaml:"runs-on"`
			Needs    []string `yaml:"needs"`
			If       string   `yaml:"if"`
			Strategy struct {
				Matrix any `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []map[string]any `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	for id, job := range workflow.Jobs {
		if job.Name == "" || strings.Contains(job.Name, "${{") {
			t.Errorf("%s: job name %q is not a fixed string", id, job.Name)
		}
		if job.Strategy.Matrix != nil {
			t.Errorf(
				"%s: a matrix job cancelled before it expands keeps a check no later run replaces",
				id,
			)
		}
	}
	first := workflow.Jobs[unitJobs[0]]
	runners := map[string]bool{}
	artifacts := map[string]bool{}
	for _, id := range unitJobs {
		job, ok := workflow.Jobs[id]
		if !ok {
			t.Fatalf("unit job %s is missing", id)
		}
		runner, _ := job.RunsOn.(string)
		if runner == "" || runners[runner] {
			t.Errorf("%s: runs-on %v must name a runner of its own", id, job.RunsOn)
		}
		runners[runner] = true
		if want := "Go unit tests (" + runner + ")"; job.Name != want {
			t.Errorf("%s: name = %q, want %q", id, job.Name, want)
		}
		if job.If != first.If || !reflect.DeepEqual(job.Needs, first.Needs) ||
			!reflect.DeepEqual(job.Steps, first.Steps) {
			t.Errorf("%s: the unit jobs must share one condition and one step list", id)
		}
		for _, step := range job.Steps {
			uses, _ := step["uses"].(string)
			if !strings.HasPrefix(uses, "actions/upload-artifact@") {
				continue
			}
			with, _ := step["with"].(map[string]any)
			name, _ := with["name"].(string)
			name = strings.ReplaceAll(name, "${{ github.job }}", id)
			if !strings.HasPrefix(name, "cover-unit-") || strings.Contains(name, "${{") ||
				artifacts[name] {
				t.Errorf("%s: coverage artifact %q needs a cover-unit- name of its own", id, name)
			}
			artifacts[name] = true
		}
	}
	if len(artifacts) != len(unitJobs) {
		t.Errorf("unit coverage artifacts = %d, want one per unit job", len(artifacts))
	}
}

func TestUnitRequiredGateExecutesTheFourLanePolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Actions Bash gate is exercised on Linux and macOS")
	}
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := workflow.Jobs["gate"].Steps
	if len(steps) != 1 || steps[0].Run == "" {
		t.Fatal("required gate shell step is missing")
	}
	base := map[string]string{
		"RELEASE_IMAGE": "skipped",
		"PROFILE":       "docs", "IMPACT": "success", "DOCS": "skipped", "HAS_UNIT": "false",
		"UNIT_LINUX": "skipped", "UNIT_MACOS": "skipped", "UNIT_WINDOWS": "skipped",
		"SQLITE_WINDOWS": "skipped",
		"GO_ACCEPTANCE":  "skipped", "HAS_ACCEPTANCE": "false",
		"LINT": "skipped", "VULN": "skipped", "BUILD": "skipped",
		"ACCEPTANCE": "skipped", "CONAN": "skipped", "NUGET": "skipped", "COVERAGE": "skipped",
		"AFFECTED_COVERAGE": "skipped", "PARITY": "skipped", "JVM": "skipped",
		"TERRAFORM": "skipped", "PROVIDER_SELECTED": "false", "OCI": "skipped",
		"DEPLOY": "skipped", "DEPLOY_SELECTED": "false",
		"PEERS": "skipped", "PEERS_DISTRIBUTION": "skipped", "PEERS_RESTORE": "skipped", "PEERS_SELECTED": "false",
	}
	full := map[string]string{
		"RELEASE_IMAGE": "success",
		"PROFILE":       "full", "HAS_UNIT": "true", "GO_ACCEPTANCE": "success",
		"SQLITE_WINDOWS": "success",
		"HAS_ACCEPTANCE": "true", "LINT": "success", "VULN": "success",
		"BUILD": "success", "ACCEPTANCE": "success", "CONAN": "success", "NUGET": "success",
		"JVM":      "success",
		"COVERAGE": "success", "PARITY": "success", "TERRAFORM": "success",
		"PROVIDER_SELECTED": "true", "OCI": "success", "DEPLOY": "success",
		"DEPLOY_SELECTED": "true", "PEERS": "success", "PEERS_DISTRIBUTION": "success", "PEERS_RESTORE": "success",
		"PEERS_SELECTED": "true",
	}
	fullWith := func(key, value string) map[string]string {
		values := maps.Clone(full)
		values[key] = value
		return values
	}
	for _, tc := range []struct {
		name string
		// unit is the result of every unit job; an override can then set
		// one OS's job apart from the other two.
		unit      string
		overrides map[string]string
		pass      bool
	}{
		{"docs", "", map[string]string{"DOCS": "success"}, true},
		{"docs rejects an unexpected unit job", "", map[string]string{
			"DOCS": "success", "UNIT_WINDOWS": "success",
		}, false},
		{"docs rejects unexpected Windows SQLite acceptance", "", map[string]string{
			"DOCS": "success", "SQLITE_WINDOWS": "success",
		}, false},
		// Every deployment run selects the harness guard tests and lint
		// (#1861).
		{"provider fixture only", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"PROVIDER_SELECTED": "true", "TERRAFORM": "success",
		}, true},
		{"deployment root only", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success",
		}, true},
		{"deployment rejects skipped harness guard tests", "", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success",
		}, false},
		{"deployment rejects one failed harness guard job", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"UNIT_WINDOWS": "failure", "DEPLOY_SELECTED": "true", "DEPLOY": "success",
		}, false},
		{"deployment rejects skipped lint", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success",
		}, false},
		{"deployment rejects an unexpected unit job", "", map[string]string{
			"PROFILE": "deployment", "LINT": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success", "UNIT_MACOS": "success",
		}, false},
		{"deployment rejects unexpected package acceptance", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success", "GO_ACCEPTANCE": "success",
		}, false},
		{"shared Terraform tooling", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"PROVIDER_SELECTED": "true", "TERRAFORM": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success",
		}, true},
		{"release full gate", "success", full, true},
		{"full rejects skipped release image", "success", fullWith("RELEASE_IMAGE", "skipped"), false},
		{"docs rejects unexpected release image", "", map[string]string{
			"DOCS": "success", "RELEASE_IMAGE": "success",
		}, false},
		{"format rejects unexpected release image", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true", "LINT": "success", "ACCEPTANCE": "success",
			"AFFECTED_COVERAGE": "success", "RELEASE_IMAGE": "success",
		}, false},
		{"deployment rejects unexpected release image", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success", "DEPLOY_SELECTED": "true",
			"DEPLOY": "success", "RELEASE_IMAGE": "success",
		}, false},
		{"full rejects failed multi-instance peers", "success", fullWith("PEERS", "failure"), false},
		{"full rejects skipped multi-instance peers", "success", fullWith("PEERS", "skipped"), false},
		{"full rejects cancelled multi-instance peers", "success", fullWith("PEERS", "cancelled"), false},
		{"full rejects failed peer distribution", "success", fullWith("PEERS_DISTRIBUTION", "failure"), false},
		{"full rejects skipped peer distribution", "success", fullWith("PEERS_DISTRIBUTION", "skipped"), false},
		{"full rejects cancelled peer distribution", "success", fullWith("PEERS_DISTRIBUTION", "cancelled"), false},
		{"docs rejects unexpected peer distribution", "", map[string]string{
			"DOCS": "success", "PEERS_DISTRIBUTION": "success",
		}, false},
		{"full rejects failed peer restores", "success", fullWith("PEERS_RESTORE", "failure"), false},
		{"full rejects skipped peer restores", "success", fullWith("PEERS_RESTORE", "skipped"), false},
		{"full rejects cancelled peer restores", "success", fullWith("PEERS_RESTORE", "cancelled"), false},
		{"docs rejects unexpected peer restores", "", map[string]string{
			"DOCS": "success", "PEERS_RESTORE": "success",
		}, false},
		{"full rejects an unselected multi-instance lane", "success", fullWith("PEERS_SELECTED", "false"), false},
		{"docs rejects unexpected multi-instance peers", "", map[string]string{
			"DOCS": "success", "PEERS": "success",
		}, false},
		{"format rejects unexpected multi-instance peers", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true", "LINT": "success",
			"ACCEPTANCE": "success", "AFFECTED_COVERAGE": "success", "PEERS": "success",
		}, false},
		{"selected multi-instance peers must run", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true", "LINT": "success",
			"ACCEPTANCE": "success", "AFFECTED_COVERAGE": "success", "PEERS_SELECTED": "true",
		}, false},
		{"full rejects failed Windows SQLite acceptance", "success", fullWith("SQLITE_WINDOWS", "failure"), false},
		{"full rejects skipped Windows SQLite acceptance", "success", fullWith("SQLITE_WINDOWS", "skipped"), false},
		{"full rejects cancelled Windows SQLite acceptance", "success", fullWith("SQLITE_WINDOWS", "cancelled"), false},
		{
			"cancelled release package acceptance", "success",
			fullWith("GO_ACCEPTANCE", "cancelled"), false,
		},
		{
			"release full gate rejects one cancelled unit job", "success",
			fullWith("UNIT_WINDOWS", "cancelled"), false,
		},
		{
			"release full gate rejects one skipped unit job", "success",
			fullWith("UNIT_LINUX", "skipped"), false,
		},
		{"affected format without package TestAcc", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true",
			"LINT":       "success",
			"ACCEPTANCE": "success", "AFFECTED_COVERAGE": "success",
		}, true},
		{"affected format rejects one failed unit job", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true", "UNIT_MACOS": "failure",
			"LINT":       "success",
			"ACCEPTANCE": "success", "AFFECTED_COVERAGE": "success",
		}, false},
		{"affected format with package TestAcc", "success", map[string]string{
			"PROFILE": "format", "HAS_ACCEPTANCE": "true", "GO_ACCEPTANCE": "success",
			"HAS_UNIT": "true", "LINT": "success",
			"ACCEPTANCE":        "success",
			"AFFECTED_COVERAGE": "success",
		}, true},
		{"Conan format requires separate clients", "success", map[string]string{
			"PROFILE": "format", "OWNER": "conan", "HAS_UNIT": "true",
			"LINT": "success", "ACCEPTANCE": "success", "CONAN": "success",
			"AFFECTED_COVERAGE": "success",
		}, true},
		{"Conan format rejects cancelled client job", "success", map[string]string{
			"PROFILE": "format", "OWNER": "conan", "HAS_UNIT": "true",
			"LINT": "success", "ACCEPTANCE": "success", "CONAN": "cancelled",
			"AFFECTED_COVERAGE": "success",
		}, false},
		{"other format rejects unexpected Conan job", "success", map[string]string{
			"PROFILE": "format", "HAS_UNIT": "true",
			"LINT": "success", "ACCEPTANCE": "success", "CONAN": "success",
			"AFFECTED_COVERAGE": "success",
		}, false},
		{"missing selected package TestAcc", "success", map[string]string{
			"PROFILE": "format", "HAS_ACCEPTANCE": "true", "GO_ACCEPTANCE": "skipped",
			"HAS_UNIT": "true", "LINT": "success",
			"ACCEPTANCE":        "success",
			"AFFECTED_COVERAGE": "success",
		}, false},
		{"acceptance-only format skips unit", "", map[string]string{
			"PROFILE": "format", "HAS_ACCEPTANCE": "true", "GO_ACCEPTANCE": "success",
			"LINT": "success", "ACCEPTANCE": "success", "AFFECTED_COVERAGE": "success",
		}, true},
		{"acceptance-only format rejects unexpected unit", "success", map[string]string{
			"PROFILE": "format", "HAS_ACCEPTANCE": "true",
			"GO_ACCEPTANCE": "success", "LINT": "success", "ACCEPTANCE": "success",
			"AFFECTED_COVERAGE": "success",
		}, false},
		{"acceptance-only format rejects one unexpected unit job", "", map[string]string{
			"PROFILE": "format", "HAS_ACCEPTANCE": "true", "UNIT_LINUX": "success",
			"GO_ACCEPTANCE": "success", "LINT": "success", "ACCEPTANCE": "success",
			"AFFECTED_COVERAGE": "success",
		}, false},
		{"cancelled selected provider", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"PROVIDER_SELECTED": "true", "TERRAFORM": "cancelled",
		}, false},
		{"unexpected provider on deployment only", "success", map[string]string{
			"PROFILE": "deployment", "HAS_UNIT": "true", "LINT": "success",
			"DEPLOY_SELECTED": "true", "DEPLOY": "success", "TERRAFORM": "success",
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{}
			for key, value := range base {
				values[key] = value
			}
			if tc.unit != "" {
				for _, key := range []string{"UNIT_LINUX", "UNIT_MACOS", "UNIT_WINDOWS"} {
					values[key] = tc.unit
				}
			}
			for key, value := range tc.overrides {
				values[key] = value
			}
			if tc.name == "release full gate" {
				for _, result := range []string{"failure", "cancelled", "skipped", ""} {
					values["JVM"] = result
					env := []string{"PATH=" + os.Getenv("PATH")}
					for key, value := range values {
						env = append(env, key+"="+value)
					}
					cmd := exec.Command("bash", "-e", "-c", steps[0].Run)
					cmd.Env = env
					out, err := cmd.CombinedOutput()
					if err == nil || !strings.Contains(string(out), "full-job: expected success") {
						t.Fatalf(
							"full gate accepted or misclassified JVM result %q: %v\n%s",
							result,
							err,
							out,
						)
					}
				}
				values["JVM"] = "success"
			}
			values["PATH"] = os.Getenv("PATH")
			values["GITHUB_STEP_SUMMARY"] = filepath.Join(t.TempDir(), "summary.md")
			env := make([]string, 0, len(values))
			for key, value := range values {
				env = append(env, key+"="+value)
			}
			cmd := exec.Command("bash", "-e", "-c", steps[0].Run)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("gate pass=%t, want %t: %v\n%s", err == nil, tc.pass, err, out)
			}
		})
	}
}

func TestUnitAffectedCoverageCountsOnlySelectedSameRunSources(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Actions coverage step uses Linux Bash mapfile")
	}
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	var countScript string
	for _, step := range workflow.Jobs["affected-coverage"].Steps {
		if step.Name == "Merge and enforce changed-package floor" {
			var ok bool
			countScript, _, ok = strings.Cut(step.Run, "joined=")
			if !ok {
				t.Fatal("affected coverage source count is missing")
			}
		}
	}
	if countScript == "" {
		t.Fatal("affected coverage merge step is missing")
	}
	for _, tc := range []struct {
		name       string
		owner      string
		unit, acc  bool
		omitSource bool
	}{
		{"unit and acceptance", "bower", true, true, false},
		{"unit only", "bower", true, false, false},
		{"acceptance only", "bower", false, true, false},
		{"native only", "bower", false, false, false},
		{"missing selected acceptance", "bower", false, true, true},
		{"Conan includes native client coverage", "conan", true, false, false},
		{"Conan rejects missing client coverage", "conan", true, false, true},
		{"Terraform includes snapshot coverage", "terraform", true, true, false},
		{"Terraform rejects missing snapshot coverage", "terraform", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			names := []string{"cover-accept"}
			if tc.unit {
				names = append(names, "cover-unit-linux", "cover-unit-macos", "cover-unit-windows")
			}
			if tc.acc && !tc.omitSource {
				names = append(names, "cover-accept-go")
			}
			if tc.owner == "conan" && !tc.omitSource {
				names = append(names, "cover-conan")
			}
			if tc.owner == "terraform" && !tc.omitSource {
				names = append(names, "cover-native-terraform")
			}
			for _, name := range names {
				if err := os.MkdirAll(filepath.Join(root, "cover", name), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.owner == "terraform" && !tc.omitSource {
				for _, file := range []string{"covmeta.fixture", "covcounters.fixture"} {
					if err := os.WriteFile(filepath.Join(root, "cover/cover-native-terraform", file), []byte("fixture"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			cmd := exec.Command("bash", "-e", "-c", countScript)
			cmd.Dir = root
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HAS_UNIT=" + boolText(tc.unit),
				"HAS_ACCEPTANCE=" + boolText(tc.acc),
				"OWNER=" + tc.owner,
				"NATIVE_TERRAFORM=" + boolText(tc.owner == "terraform"),
			}
			out, err := cmd.CombinedOutput()
			if (err == nil) == tc.omitSource {
				t.Fatalf("coverage source count result: %v\n%s", err, out)
			}
		})
	}
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func TestUnitMavenToolsStayInRequiredNativeOwners(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err = yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	action, err := os.ReadFile("../../.github/actions/maven-tools/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var preparation struct {
		Runs struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"runs"`
	}
	if err = yaml.Unmarshal(action, &preparation); err != nil {
		t.Fatal(err)
	}
	unitOwner := false
	for _, step := range preparation.Runs.Steps {
		if strings.Contains(step.Run, "go test -v -timeout=5m -race -shuffle=on -count=1 -run '^TestUnitMaven'") &&
			strings.Contains(step.Run, "grep -q '^--- PASS: TestUnitMaven'") {
			unitOwner = true
		}
	}
	if !unitOwner {
		t.Fatal("native Maven preparation lost its nonempty unit regression owner")
	}
	for job, acceptance := range map[string]string{
		"acceptance":     "Acceptance features (coverage-instrumented binary)",
		"acceptance-jvm": "JVM recipe features (coverage-instrumented binary)",
	} {
		prepared := false
		found := false
		for _, step := range workflow.Jobs[job].Steps {
			if step.Uses == "./.github/actions/maven-tools" {
				prepared = true
			}
			if step.Name == acceptance {
				found = true
				if !prepared {
					t.Errorf("%s starts native assertions without preparing Maven tools", job)
				}
			}
		}
		if !found {
			t.Errorf("%s lost its required native acceptance step", job)
		}
	}
}

// The capability guards compare the unmapped lists with the merge base, which
// only the impact job computes (the output merge_base of its step plan). The
// step takes that value as it is: an empty one skips the comparisons and
// nothing else, so a fallback expression would compare with the wrong commit.
func TestUnitWorkflowRunsCapabilityGuards(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			If    string `yaml:"if"`
			Steps []struct {
				ID   string            `yaml:"id"`
				Name string            `yaml:"name"`
				If   string            `yaml:"if"`
				Env  map[string]string `yaml:"env"`
				Run  string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	impact, ok := workflow.Jobs["impact"]
	if !ok {
		t.Fatal("the impact job is missing")
	}
	if impact.If != "" {
		t.Errorf("the impact job has if: %q; the guards run on every profile", impact.If)
	}
	plan, guard := -1, -1
	for i, step := range impact.Steps {
		if step.ID == "plan" {
			plan = i
		}
		if strings.Contains(step.Run, "tools/capabilityinventory -check") {
			if guard != -1 {
				t.Errorf("steps %q and %q both run the capability check; it has one step", impact.Steps[guard].Name, step.Name)
			}
			guard = i
		}
	}
	if plan == -1 || guard == -1 {
		t.Fatalf("the impact job lacks the plan step (index %d) or the capability check (index %d)", plan, guard)
	}
	step := impact.Steps[guard]
	if step.Name != "Verify capability inventory and guards" {
		t.Errorf("the capability check's step is named %q", step.Name)
	}
	if got, want := strings.TrimSpace(step.Run), `go run ./tools/capabilityinventory -check -base "$MERGE_BASE"`; got != want {
		t.Errorf("the capability check runs %q, want %q", got, want)
	}
	if got, want := step.Env["MERGE_BASE"], "${{ steps.plan.outputs.merge_base }}"; got != want {
		t.Errorf("MERGE_BASE is %q, want %q with no fallback", got, want)
	}
	if step.If != "" {
		t.Errorf("the capability check has if: %q", step.If)
	}
	if guard < plan {
		t.Error("the capability check runs before the step that computes the merge base")
	}
}
