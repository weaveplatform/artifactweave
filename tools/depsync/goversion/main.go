// Command goversion preserves the module's Go minimum during dependency refreshes.
package main

import (
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"golang.org/x/mod/modfile"
)

var stableToolchain = regexp.MustCompile(`^go[0-9]+\.[0-9]+\.[0-9]+$`)

func main() {
	installed := runtime.Version()
	before, after, err := updateGoDirective("go.mod", installed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("Installed %s, go directive %s -> %s\n", installed, before, after)
}

func updateGoDirective(path, installed string) (before, after string, err error) {
	if !stableToolchain.MatchString(installed) || !version.IsValid(installed) {
		return "", "", fmt.Errorf("expected a stable Go toolchain with a patch version, got %q", installed)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("read module minimum: %w", err)
	}
	module, err := modfile.Parse(path, data, nil)
	if err != nil {
		return "", "", fmt.Errorf("parse module minimum: %w", err)
	}
	if module.Go == nil {
		return "", "", fmt.Errorf("%s has no go directive", path)
	}
	before = module.Go.Version
	if version.Compare(installed, "go"+before) <= 0 {
		return before, before, nil
	}

	after = strings.TrimPrefix(installed, "go")
	cmd := exec.Command("go", "mod", "edit", "-go="+after, path)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("edit module minimum: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return before, after, nil
}
