package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Run the hosted Terraform step against a tiny Go package so that -run,
// subtest skips, process failures and coverage files have Go's real semantics.
func TestUnitNativeTerraformQualification(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Env   map[string]string
			Steps []struct {
				Name, If, Run   string
				ContinueOnError bool `yaml:"continue-on-error"`
				With            map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	// acceptance-no-client-images shares these steps; only acceptance runs them.
	const selected = "github.job == 'acceptance' && (needs.impact.outputs.profile == 'full' || contains(format(',{0},', needs.impact.outputs.clients), ',terraform,'))"
	job := workflow.Jobs["acceptance"]
	var featureProof, snapshot, merge string
	var uploads bool
	for _, step := range job.Steps {
		switch step.Name {
		case "Require native feature coverage":
			if step.If != "needs.impact.outputs.profile == 'full'" || step.ContinueOnError {
				t.Fatal("full runs require passing feature evidence before later checks add counters")
			}

			featureProof = step.Run
		case "Terraform and OpenTofu GitHub snapshot native acceptance":
			if step.If != selected || step.ContinueOnError || !strings.Contains(step.Run, "-timeout=10m") {
				t.Fatal("both full runs and formats selecting Terraform require the bounded snapshot step")
			}
			snapshot = step.Run
		case "Upload native Terraform coverage":
			uploads = snapshot != "" && step.If == selected && !step.ContinueOnError && step.With["if-no-files-found"] == "error" &&
				step.With["name"] == "cover-native-terraform" && step.With["path"] == "cover/native-terraform"
		}
	}
	for _, step := range workflow.Jobs["coverage"].Steps {
		if step.Name == "Merge and enforce the gate" {
			merge = step.Run
		}
	}
	if !uploads || merge == "" || featureProof == "" {
		t.Fatal("the selected native Terraform coverage must reach the full merge")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the native Actions steps use Bash and POSIX paths")
	}
	root := t.TempDir()
	pkg := filepath.Join(root, "test", "acceptance")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod":                     "module fixture\n\ngo 1.27\n",
		"test/acceptance/fixture.go": "package fixture\nfunc exercised() bool { return true }\n",
		"test/acceptance/fixture_test.go": `package fixture

import (
	"os"
	"testing"
)

func leaf(t *testing.T) {
	if !exercised() || os.Getenv("FAIL_LEAF") == t.Name() {
		t.Fatal("deliberate native failure")
	}
	if os.Getenv("SKIP_LEAF") == t.Name() {
		t.Skip("deliberate native skip")
	}
}
func TestAccTerraformGitCloneDepthControl(t *testing.T) {
	for _, client := range []string{"Terraform", "OpenTofu"} {
		t.Run(client, leaf)
	}
}
func TestAccTerraformGitHubSnapshots(t *testing.T) {
	for _, client := range []string{"Terraform", "OpenTofu"} {
		for _, db := range []string{"sqlite", "postgres"} {
			for _, repo := range []string{"remote", "virtual"} {
				t.Run(client+"/"+db+"/"+repo, leaf)
			}
		}
	}
}
func TestAccFeatures(t *testing.T) {
	if os.Getenv("FEATURE_GROUP") != "1" {
		t.Fatal("feature suite scheduled with Terraform")
	}
	leaf(t)
}
`,
		"Makefile": ".PHONY: cover\ncover:\n\t@echo qualified\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(script string, env ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "-ec", script)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+root, "GOWORK=off", "SNAPSHOT_COVERPKG=fixture/...",
			"NATIVE_TERRAFORM_TESTS="+job.Env["NATIVE_TERRAFORM_TESTS"])
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	const skipped = "TestAccTerraformGitHubSnapshots/OpenTofu/postgres/virtual"
	if out, err := run(snapshot, "SKIP_LEAF="+skipped); err == nil || !strings.Contains(out, "SKIP: "+skipped) {
		t.Fatalf("skipped PostgreSQL fixture must block qualification: %v\n%s", err, out)
	}
	if out, err := run(snapshot, "FAIL_LEAF=TestAccTerraformGitCloneDepthControl/Terraform"); err == nil || !strings.Contains(out, "deliberate native failure") {
		t.Fatalf("deliberately failed clone control must block qualification: %v\n%s", err, out)
	}
	if out, err := run(snapshot); err != nil {
		t.Fatalf("both independent Terraform suites should pass: %v\n%s", err, out)
	}
	// Model the two downloaded artifact directories. The full gate must require
	// both even when make cover itself would succeed on a partial directory.
	const sources = `mv cover/native-terraform cover/cover-native-terraform`
	if out, err := run(sources + "\n" + merge); err == nil || !strings.Contains(out, "missing native coverage in cover/cover-accept") {
		t.Fatalf("missing feature counters must block qualification: %v\n%s", err, out)
	}
	const feature = `mkdir -p cover/accept
go test -json -count=1 -cover -covermode=atomic -run '^TestAccFeatures$' ./test/acceptance -args -test.gocoverdir="$PWD/cover/accept" > "$RUNNER_TEMP/native-features.jsonl"`
	if out, err := run(feature+"\n"+featureProof, "FEATURE_GROUP=1", "SKIP_LEAF=TestAccFeatures"); err == nil {
		t.Fatalf("a skipped feature suite supplied coverage: %s", out)
	}
	if out, err := run(feature+"\n"+featureProof, "FEATURE_GROUP=1"); err != nil {
		t.Fatalf("feature suite did not supply its own coverage: %v\n%s", err, out)
	}
	out, err := run(`mv cover/accept cover/cover-accept` + "\n" + merge)
	if err == nil || !strings.Contains(out, "missing native coverage in cover/cover-accept-no-client-images") {
		t.Fatalf("missing counters from the core half without client images must block qualification: %v\n%s", err, out)
	}
	if out, err := run(`cp -R cover/cover-accept cover/cover-accept-no-client-images` + "\n" + merge); err != nil || !strings.Contains(out, "qualified") {
		t.Fatalf("every contribution should reach the coverage merge: %v\n%s", err, out)
	}
	out, err = run(`mv cover/cover-native-terraform cover/absent` + "\n" + merge)
	if err == nil || !strings.Contains(out, "missing native coverage in cover/cover-native-terraform") {
		t.Fatalf("missing Terraform artifact must block qualification: %v\n%s", err, out)
	}
}
