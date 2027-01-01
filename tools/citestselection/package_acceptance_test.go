package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestUnitLinuxPackageAcceptancePartitions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Bash package acceptance step runs on Linux")
	}
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				If   string            `yaml:"if"`
				Run  string            `yaml:"run"`
				Env  map[string]string `yaml:"env"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	var script, artifactPath, logDir, logPath string
	for _, step := range workflow.Jobs["acceptance-go"].Steps {
		if step.Name == "Package TestAcc suites (coverage)" {
			script, logDir = step.Run, step.Env["ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR"]
		}
		if step.With["name"] == "accept-go-process-logs" && step.If == "failure()" {
			logPath = step.With["path"]
		}
		if step.With["name"] == "cover-accept-go" {
			artifactPath = step.With["path"]
		}
	}
	if script == "" || artifactPath != "cover/accept-go" {
		t.Fatal("package acceptance must produce the existing cover-accept-go artifact")
	}
	if logDir == "" || logPath != logDir {
		t.Errorf("a failed package acceptance must upload its process logs: written to %q, uploaded from %q", logDir, logPath)
	}

	const app = "./internal/app"
	full, err := selectKinds(plan{profile: "full"})
	if err != nil {
		t.Fatal(err)
	}
	npm := proposeAffected([]change{{status: "M", path: "internal/artifacts/ecosystem/npm/handler.go"}})
	if npm.profile != "format" || npm.owner != "npm" {
		t.Fatalf("npm plan = %+v", npm)
	}
	dependents, err := reverseDependentUnits(npm.changedPackages, npm.owner)
	if err != nil {
		t.Fatal(err)
	}
	npm.units = append(npm.units, dependents...)
	format, err := selectKinds(plan{profile: npm.profile, candidate: npm})
	if err != nil {
		t.Fatal(err)
	}
	others := func(packages []string) []string {
		t.Helper()
		if !slices.Contains(packages, app) || len(packages) < 2 {
			t.Fatalf("mixed selection needs app and other packages: %v", packages)
		}
		return slices.DeleteFunc(slices.Clone(packages), func(pkg string) bool { return pkg == app })
	}
	fullOthers, formatOthers := others(full.Acc), others(format.Acc)
	appOnly := []string{app}
	fixtures := packageAcceptanceCoverageFixtures(t)

	for _, tc := range []struct {
		name, profile, control string
		packages               []string
		wantBatches            [][]string
		wantExit               int
	}{
		{"full", "full", "", full.Acc, [][]string{appOnly, fullOthers}, 0},
		{"affected format", "format", "", format.Acc, [][]string{appOnly, formatOthers}, 0},
		{"app only", "format", "", appOnly, [][]string{appOnly}, 0},
		{"app free", "format", "", formatOthers, [][]string{formatOthers}, 0},
		{"app command fails", "full", "fail-app", full.Acc, [][]string{appOnly}, 42},
		{"other command fails", "full", "fail-other", full.Acc, [][]string{appOnly, fullOthers}, 42},
		{"app metadata missing", "full", "missing-app-meta", full.Acc, [][]string{appOnly}, 1},
		{"other counters missing", "full", "missing-other-counters", full.Acc, [][]string{appOnly, fullOthers}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePackageAcceptanceMake(t, root)
			run, coverpkg := full.runPattern("full", "acceptance"), "default"
			if tc.profile == "format" {
				run, coverpkg = format.runPattern(npm.profile, "acceptance"), npm.coverpkg
			}
			cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+root+string(os.PathListSeparator)+os.Getenv("PATH"),
				"PROFILE="+tc.profile, "ACC_RUN="+run, "ACC_PACKAGES="+strings.Join(tc.packages, " "),
				"FORMAT_COVERPKG="+npm.coverpkg, "FIXTURES="+fixtures, "CONTROL="+tc.control)
			out, err := cmd.CombinedOutput()
			if tc.wantExit == 0 {
				if err != nil {
					t.Fatalf("package acceptance: %v\n%s", err, out)
				}
			} else if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != tc.wantExit {
				t.Fatalf("package acceptance exit: %v, want %d\n%s", err, tc.wantExit, out)
			}
			if tc.wantExit == 1 && !strings.Contains(string(out), "missing package acceptance coverage") {
				t.Fatalf("missing input did not report a coverage failure:\n%s", out)
			}

			calls, err := os.ReadFile(filepath.Join(root, "invocations"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != len(tc.wantBatches) {
				t.Fatalf("make ran %d times, want %d:\n%s", len(lines), len(tc.wantBatches), calls)
			}
			usesDefaultRoot := slices.Equal(tc.packages, tc.wantBatches[0])
			roots := make(map[string]bool, len(lines))
			for i, line := range lines {
				fields := strings.Split(line, "\t")
				if len(fields) != 4 || !slices.Equal(strings.Fields(fields[0]), tc.wantBatches[i]) ||
					fields[1] != run || fields[2] != coverpkg {
					t.Fatalf("unexpected package set, run filter or coverage profile in call %d:\n%s", i+1, line)
				}
				if roots[fields[3]] || (fields[3] == "cover") != usesDefaultRoot {
					t.Fatalf("unexpected coverage root %q in call %d", fields[3], i+1)
				}
				roots[fields[3]] = true
			}
			t.Logf("%d invocation(s) for %d selected packages", len(lines), len(tc.packages))
			artifact := filepath.Join(root, filepath.FromSlash(artifactPath))
			if tc.wantExit != 0 {
				if _, err := os.Stat(artifact); !os.IsNotExist(err) {
					t.Fatalf("failed partition left an uploadable artifact: %v", err)
				}
				return
			}
			assertPackageAcceptanceCoverage(t, artifact, slices.Contains(tc.packages, app), !slices.Equal(tc.packages, appOnly))
		})
	}
}

// The stand-in records the workflow's actual Make arguments and copies real
// coverage so the merge runs unchanged without starting the repository suites.
func writePackageAcceptanceMake(t *testing.T, root string) {
	t.Helper()
	const script = `#!/usr/bin/env bash
set -eu
[ "$1" = accept-go ] || exit 98
shift
coverpkg=default
root=cover
for arg in "$@"; do
  case "$arg" in
    ACC_PKGS=*) packages=${arg#*=} ;;
    ACC_RUN=*) run=${arg#*=} ;;
    COVERPKG=*) coverpkg=${arg#*=} ;;
    COVER_DIR=cover|COVER_DIR=cover/*) root=${arg#*=} ;;
    *) exit 99 ;;
  esac
done
printf '%s\t%s\t%s\t%s\n' "$packages" "$run" "$coverpkg" "$root" >> invocations
part=other
if [ "$packages" = ./internal/app ]; then part=app; fi
if [ "$CONTROL" = "fail-$part" ]; then exit 42; fi
out="$root/accept-go"
mkdir -p "$out"
cp "$FIXTURES/$part"/cov* "$out/"
case "$CONTROL:$part" in
  missing-app-meta:app) rm "$out"/covmeta.* ;;
  missing-other-counters:other) rm "$out"/covcounters.* ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "make"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func packageAcceptanceCoverageFixtures(t *testing.T) string {
	t.Helper()
	const source = `package main
import "os"
func fromApp() { println("app") }
func fromOther() { println("other") }
func main() {
  if os.Args[1] == "app" { fromApp() } else { fromOther() }
}
`
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/acceptancefixture\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-cover", "-covermode=atomic", "-o", "fixture", ".")
	build.Dir = root
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build coverage fixture: %v\n%s", err, out)
	}
	for _, part := range []string{"app", "other"} {
		dir := filepath.Join(root, part)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), filepath.Join(root, "fixture"), part)
		cmd.Env = append(os.Environ(), "GOCOVERDIR="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("write %s coverage fixture: %v\n%s", part, err, out)
		}
	}
	return root
}

func assertPackageAcceptanceCoverage(t *testing.T, path string, app, other bool) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "tool", "covdata", "func", "-i="+path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect acceptance coverage artifact: %v\n%s", err, out)
	}
	covered := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[2] == "100.0%" {
			covered[fields[1]] = true
		}
	}
	if covered["fromApp"] != app || covered["fromOther"] != other {
		t.Fatalf("acceptance artifact coverage does not match the selected partitions:\n%s", out)
	}
}
