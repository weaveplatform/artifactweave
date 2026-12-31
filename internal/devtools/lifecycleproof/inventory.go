package lifecycleproof

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// scenario is the reference's path from the repository root, which is also its
// name in the Makefile and in run.sh.
const scenario = "deploy/artifactweave/terraform/lifecycle"

var errInventory = errors.New("the lifecycle reference is not fully wired")

// Inventory requires the repository at root to run the lifecycle reference:
// the reference declares both resource types, the Makefile's
// TERRAFORM_SCENARIOS lists it and run.sh has its case line. Without the check
// a reference dropped from the list would leave the conformance job green.
func Inventory(root string) error {
	read := func(path string) ([]string, error) {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return nil, fmt.Errorf("inventory: %w", err)
		}
		// Git checks the files out with CRLF on Windows.
		return strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), nil
	}
	config, err := read(scenario + "/main.tf")
	if err != nil {
		return err
	}
	makefile, err := read("Makefile")
	if err != nil {
		return err
	}
	runner, err := read("test/terraform/run.sh")
	if err != nil {
		return err
	}
	var missing []string
	for _, kind := range []string{"platform_lifecycle_stage", "platform_lifecycle"} {
		// Unindented, as terraform fmt writes a block; a commented one is not.
		if !slices.ContainsFunc(config, func(line string) bool { return strings.HasPrefix(line, `resource "`+kind+`" "`) }) {
			missing = append(missing, "resource "+kind+" in "+scenario+"/main.tf")
		}
	}
	if !slices.Contains(scenarios(makefile), scenario) {
		missing = append(missing, scenario+" in TERRAFORM_SCENARIOS of the Makefile")
	}
	if !slices.ContainsFunc(runner, func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), scenario+") ") }) {
		missing = append(missing, "the case line of "+scenario+" in test/terraform/run.sh")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: missing %s", errInventory, strings.Join(missing, "; "))
	}
	return nil
}

// scenarios returns the paths the Makefile assigns to TERRAFORM_SCENARIOS,
// whose value continues over lines that end in a backslash.
func scenarios(makefile []string) []string {
	var paths []string
	in := false
	for _, line := range makefile {
		if strings.HasPrefix(line, "TERRAFORM_SCENARIOS ") {
			in = true
		}
		if !in {
			continue
		}
		body, more := strings.CutSuffix(line, `\`)
		paths = append(paths, strings.Fields(body)...)
		if !more {
			return paths
		}
	}
	return paths
}
