package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The enterprise authentication scenario is required provider conformance:
// each fixture below removes one piece of it, and the checker's inventory
// must refuse every one rather than let the lane pass without the proof.
func TestUnitEnterpriseAuthenticationProviderScenarioIsRequired(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	const scenario = "deploy/artifactweave/terraform/enterprise-authentication"
	checker := filepath.Join(root, "test/terraform/check-enterprise-authentication.py")
	if out, err := exec.Command("python3", "-I", checker, "--inventory", root).CombinedOutput(); err != nil {
		t.Fatalf("required enterprise authentication inventory: %v: %s", err, out)
	}
	for _, path := range []string{
		"test/terraform/check-enterprise-authentication.py",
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
		return `python3 -I "$here/check-enterprise-authentication.py" ` + mode
	}
	for _, tc := range []struct {
		name, file, before, after string
	}{
		{"omitted native scenario", "Makefile", scenario, "omitted-enterprise-authentication-scenario"},
		{"omitted apply handler", "test/terraform/run.sh", scenario + ") apply_enterprise_authentication ;;", "omitted-enterprise-authentication-handler"},
		{"omitted inventory call", "test/terraform/run.sh", checkerCall("--inventory"), "omitted-enterprise-authentication-inventory"},
		{"omitted effect checks", "test/terraform/run.sh", checkerCall("--check"), "omitted-enterprise-authentication-effect-checks"},
		{"omitted deletion checks", "test/terraform/run.sh", checkerCall("--deleted"), "omitted-enterprise-authentication-deletion-checks"},
		{"omitted secret scan", "test/terraform/run.sh", checkerCall("--secrets"), "omitted-enterprise-authentication-secret-scan"},
		{"omitted import plan check", "test/terraform/run.sh", checkerCall("--import-plan"), "omitted-enterprise-authentication-import-plan"},
		{"omitted SAML resource", scenario + "/main.tf", `resource "platform_saml_settings" "this"`, `resource "omitted_saml_settings" "this"`},
		{"omitted OAuth resource", scenario + "/main.tf", `resource "artifactory_oauth_settings" "this"`, `resource "omitted_oauth_settings" "this"`},
		{"omitted Crowd resource", scenario + "/main.tf", `resource "platform_crowd_settings" "this"`, `resource "omitted_crowd_settings" "this"`},
		{"omitted HTTP SSO resource", scenario + "/main.tf", `resource "platform_http_sso_settings" "this"`, `resource "omitted_http_sso_settings" "this"`},
		{"wrong artifactory provider lock", scenario + "/.terraform.lock.hcl", `provider "registry.terraform.io/jfrog/artifactory"`, `provider "registry.terraform.io/jfrog/omitted-artifactory"`},
		{"wrong platform provider lock", scenario + "/.terraform.lock.hcl", `provider "registry.terraform.io/jfrog/platform"`, `provider "registry.terraform.io/jfrog/omitted-platform"`},
		{"unpinned artifactory release", "test/terraform/run.sh", "\nARTIFACTORY_VERSION=", "\nOMITTED_ARTIFACTORY_VERSION="},
		{"unpinned platform release", "test/terraform/run.sh", "\nPLATFORM_VERSION=", "\nOMITTED_PLATFORM_VERSION="},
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
