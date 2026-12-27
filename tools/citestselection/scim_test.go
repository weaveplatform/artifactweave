package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The SCIM scenario is required provider conformance: each fixture below
// removes one piece of it, and the checker's inventory must refuse every one
// rather than let the lane pass without the proof.
func TestUnitSCIMProviderScenarioIsRequired(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	const scenario = "deploy/artifactweave/terraform/scim"
	checker := filepath.Join(root, "test/terraform/check-scim.py")
	if out, err := exec.Command("python3", "-I", checker, "--inventory", root).CombinedOutput(); err != nil {
		t.Fatalf("required SCIM inventory: %v: %s", err, out)
	}
	for _, path := range []string{
		"test/terraform/check-scim.py",
		scenario + "/main.tf",
		scenario + "/.terraform.lock.hcl",
	} {
		provider, _ := terraformPathLanes(path)
		if !provider {
			t.Errorf("%s must select native provider conformance", path)
		}
	}
	files := []string{
		"Makefile", "test/terraform/run.sh",
		scenario + "/main.tf", scenario + "/versions.tf", scenario + "/.terraform.lock.hcl",
	}
	checkerCall := func(mode string) string {
		return `python3 -I "$here/check-scim.py" ` + mode
	}
	for _, tc := range []struct {
		name, file, before, after string
	}{
		{"omitted native scenario", "Makefile", scenario, "omitted-scim-scenario"},
		{"omitted apply handler", "test/terraform/run.sh", scenario + ") apply_scim ;;", "omitted-scim-handler"},
		{"omitted inventory call", "test/terraform/run.sh", checkerCall("--inventory"), "omitted-scim-inventory"},
		{"omitted effect checks", "test/terraform/run.sh", checkerCall("--check"), "omitted-scim-effect-checks"},
		{"omitted deletion checks", "test/terraform/run.sh", checkerCall("--deleted"), "omitted-scim-deletion-checks"},
		{"omitted first user resource", scenario + "/main.tf", `resource "platform_scim_user" "first"`, `resource "omitted_scim_user" "first"`},
		{"omitted second user resource", scenario + "/main.tf", `resource "platform_scim_user" "second"`, `resource "omitted_scim_user" "second"`},
		{"omitted group resource", scenario + "/main.tf", `resource "platform_scim_group" "this"`, `resource "omitted_scim_group" "this"`},
		{"wrong platform provider lock", scenario + "/.terraform.lock.hcl", `provider "registry.terraform.io/jfrog/platform"`, `provider "registry.terraform.io/jfrog/omitted-platform"`},
		{"unpinned platform release", "test/terraform/run.sh", "\nPLATFORM_VERSION=", "\nOMITTED_PLATFORM_VERSION="},
		{"omitted import", "test/terraform/run.sh", `tf import -state="$state" platform_scim_group.this`, `omitted-scim-group-import`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := t.TempDir()
			for _, file := range files {
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
				if err != nil {
					t.Fatal(err)
				}
				if file == tc.file {
					// Windows checkouts may convert to CRLF; the anchors match lines.
					before := strings.ReplaceAll(string(data), "\r\n", "\n")
					data = []byte(strings.ReplaceAll(before, tc.before, tc.after))
					if string(data) == before {
						t.Fatal("inventory refusal fixture no longer changes its input")
					}
				}
				path := filepath.Join(fixture, filepath.FromSlash(file))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if out, err := exec.Command("python3", "-I", checker, "--inventory", fixture).CombinedOutput(); err == nil {
				t.Fatalf("missing required provider proof became a pass: %s", out)
			}
		})
	}
}
