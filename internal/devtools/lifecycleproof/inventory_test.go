package lifecycleproof

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func TestUnitInventoryRequiresTheScenario(t *testing.T) {
	const config, makefile, runner = scenario + "/main.tf", "Makefile", "test/terraform/run.sh"
	repository := repopath.Root(t)
	if err := Inventory(repository); err != nil {
		t.Fatalf("this repository: %v", err)
	}
	// copied returns a root holding the repository's three files, with old
	// replaced in one of them.
	copied := func(t *testing.T, file, old, replacement string) string {
		t.Helper()
		root := t.TempDir()
		for _, path := range []string{config, makefile, runner} {
			data, err := os.ReadFile(filepath.Join(repository, filepath.FromSlash(path)))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			if path == file {
				if !strings.Contains(text, old) {
					t.Fatalf("%s does not hold %q", path, old)
				}
				text = strings.ReplaceAll(text, old, replacement)
			}
			target := filepath.Join(root, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	for name, tc := range map[string]struct{ file, old, replacement, want string }{
		"no stage resource": {
			config, `resource "platform_lifecycle_stage" `, `resource "platform_group" `, "resource platform_lifecycle_stage in " + config,
		},
		"no lifecycle resource": {
			config, `resource "platform_lifecycle" `, `# resource "platform_lifecycle" `, "resource platform_lifecycle in " + config,
		},
		"not in the scenario list": {makefile, scenario, scenario + "-other", scenario + " in TERRAFORM_SCENARIOS"},
		"no case line":             {runner, scenario + ") ", scenario + "-other) ", "the case line of " + scenario},
	} {
		t.Run(name, func(t *testing.T) {
			err := Inventory(copied(t, tc.file, tc.old, tc.replacement))
			if !errors.Is(err, errInventory) || !strings.Contains(err.Error(), "missing "+tc.want) || strings.Contains(err.Error(), ";") {
				t.Fatalf("error = %v, want only %q missing", err, tc.want)
			}
		})
	}
	for _, file := range []string{config, makefile, runner} {
		t.Run("without "+file, func(t *testing.T) {
			root := copied(t, "", "", "")
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(file))); err != nil {
				t.Fatal(err)
			}
			if err := Inventory(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("error = %v, want os.ErrNotExist", err)
			}
		})
	}
}

func TestUnitScenariosStopAtTheEndOfTheList(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"value ends":      {[]string{"TERRAFORM_SCENARIOS ?= a \\", "\tb", "c"}, "TERRAFORM_SCENARIOS ?= a b"},
		"file ends":       {[]string{"TERRAFORM_SCENARIOS ?= a \\"}, "TERRAFORM_SCENARIOS ?= a"},
		"no such setting": {[]string{"OTHER = a"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := strings.Join(scenarios(tc.lines), " "); got != tc.want {
				t.Fatalf("scenarios = %q, want %q", got, tc.want)
			}
		})
	}
}
