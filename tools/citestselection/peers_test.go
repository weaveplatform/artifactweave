package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestUnitPeersLaneFollowsPeerAndFederationChanges: every peer job runs on
// every full run and on any change to the harness, the federation module,
// the access module or the releases module;
// a change elsewhere, or to documentation alone, leaves it out. A peer root
// also selects full, so the lane's coverage never joins a format run's
// affected-coverage count.
func TestUnitPeersLaneFollowsPeerAndFederationChanges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changes []change
		want    bool
	}{
		{"harness", []change{{status: "M", path: "test/peers/cluster.go"}}, true},
		{"new scenario", []change{{status: "A", path: "test/peers/pairing_test.go"}}, true},
		{"P15 qualification scenario", []change{{status: "A", path: "test/peers/release_bundle_qualification_test.go"}}, true},
		{"federation module", []change{{status: "M", path: "internal/federation/core/stream.go"}}, true},
		{"federation server suite", []change{{status: "M", path: "test/server/federation/push_test.go"}}, true},
		{"access module", []change{{status: "M", path: "internal/access/bind_identity_federation.go"}}, true},
		{"access adapter only", []change{{status: "M", path: "internal/access/adapters/sql/identity.go"}}, true},
		{"releases module", []change{{status: "M", path: "internal/releases/adapters/http/distribution.go"}}, true},
		{"moved out of the harness", []change{{status: "R100", old: "test/peers/old.go", path: "test/support/new.go"}}, true},
		{"harness guide only", []change{{status: "M", path: "test/peers/README.md"}}, false},
		{"one format", []change{{status: "M", path: "internal/artifacts/ecosystem/npm/http/routes.go"}}, false},
		{"deployment", []change{{status: "M", path: "test/terraform/run.sh"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := classify(tc.changes)
			p.changes = tc.changes
			p.candidate = proposeAffected(tc.changes)
			if p.profile == "full" && p.candidate.profile != "full" {
				p.profile = p.candidate.profile
			}
			if got := p.peersLane(); got != tc.want {
				t.Fatalf("%s profile: peers lane %t, want %t", p.profile, got, tc.want)
			}
			if tc.want && p.profile != "full" {
				t.Fatalf("a peer root selected the %s profile, whose coverage count leaves peers out", p.profile)
			}
			output := githubOutputs(p, kindSelection{})
			if !strings.Contains(output, "\npeers="+boolText(tc.want)+"\n") {
				t.Fatalf("impact outputs lack peers=%t:\n%s", tc.want, output)
			}
		})
	}
	for _, p := range []plan{forceFull(plan{}), selectPlan("", "", false), selectPlan("", "", true)} {
		if !p.peersLane() || p.peersReason() != "full qualification" {
			t.Errorf("%s run (%s) left acceptance-peers out", p.profile, p.reason)
		}
	}
}

// TestUnitPeersLaneKeepsAccessChangesOnANarrowProfile: an access module
// change selects full today, which hides whether the peer rule itself
// routes it. Under a profile narrower than full, as a format run's, an
// access change still selects the lane and a change elsewhere does not, so
// the Access Federation scenarios keep running if the format selector
// ever maps internal/access/.
func TestUnitPeersLaneKeepsAccessChangesOnANarrowProfile(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"internal/access/bind_identity_federation.go", true},
		{"internal/access/adapters/sql/identity.go", true},
		{"internal/accessibility/notes.go", false},
		{"internal/artifacts/ecosystem/npm/http/routes.go", false},
	} {
		p := plan{profile: "npm", changes: []change{{status: "M", path: tc.path}}}
		if got := p.peersLane(); got != tc.want {
			t.Errorf("%s on a narrow profile: peers lane %t, want %t", tc.path, got, tc.want)
		}
		if tc.want && p.peersReason() != "multi-instance harness, federation, access or releases module changed" {
			t.Errorf("%s: reason %q", tc.path, p.peersReason())
		}
	}
}

// Check the hosted commands against the actual peer test declarations. A
// top-level pattern keeps every subtest with its parent, including future
// cases. Go's -skip selects the complement without an allowlist to maintain.
func TestUnitPeerWorkflowPartitions(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	type step struct {
		Name, Run, If, Uses string
		Env, With           map[string]string
		ContinueOnError     bool `yaml:"continue-on-error"`
	}
	var workflow struct {
		Jobs map[string]struct {
			Timeout         int  `yaml:"timeout-minutes"`
			ContinueOnError bool `yaml:"continue-on-error"`
			Env             map[string]string
			Steps           []step
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	required := func(job, name string) step {
		t.Helper()
		for _, s := range workflow.Jobs[job].Steps {
			if s.Name == name && !s.ContinueOnError && s.If == "" {
				return s
			}
		}
		t.Fatalf("%s lacks required step %q", job, name)
		return step{}
	}
	check := required("coverage", "Required coverage sources succeeded")
	gate := required("gate", "Required jobs match the selected profile")
	guard := pinnedGuard{root: "../..", names: map[packageRef][]string{}}
	tests, err := guard.testNames(packageRef{dir: "test/peers", recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	restore := []string{
		"TestAccAccessFederationRestorePostgres", "TestAccAccessFederationRestoreSQLite",
		"TestAccFederatedClonePostgres", "TestAccFederatedCloneSQLite",
		"TestAccFederatedRestorePostgres", "TestAccFederatedRestoreSQLite",
	}
	for _, tc := range []struct{ id, result, filter, label, dir, logs string }{
		{
			"acceptance-peers", "PEERS", `-skip "$PEER_RESTORE_TESTS|$PEER_DISTRIBUTION_TESTS"`,
			"Multi-instance scenarios", "accept-peers", "peer-logs",
		},
		{
			"acceptance-peers-distribution", "PEERS_DISTRIBUTION", `-run "$PEER_DISTRIBUTION_TESTS"`,
			"Peer protocol and distribution scenarios", "accept-peers-distribution", "peer-distribution-logs",
		},
		{
			"acceptance-peers-restore", "PEERS_RESTORE", `-run "$PEER_RESTORE_TESTS"`,
			"Peer restore scenarios", "accept-peers-restore", "peer-restore-logs",
		},
	} {
		job := workflow.Jobs[tc.id]
		if job.Timeout != 45 || job.ContinueOnError {
			t.Errorf("%s must be blocking with a 45-minute limit", tc.id)
		}
		run := required(tc.id, tc.label+" (race, shuffle, coverage)")
		want := "mkdir -p cover/" + tc.dir + " go test -race -shuffle=on -count=1 -timeout=30m -v " +
			"-cover -covermode=atomic -coverpkg=github.com/weaveplatform/artifactweave/... " +
			tc.filter + ` ./test/peers/... -args -test.gocoverdir="$PWD/cover/` + tc.dir + `"`
		if got := strings.Join(strings.Fields(strings.ReplaceAll(run.Run, "\\\n", " ")), " "); got != want ||
			run.Env["ARTIFACTWEAVE_REQUIRE_DOCKER"] != "1" || run.Env["ARTIFACTWEAVE_TEST_PROCESS_LOG_DIR"] != "${{ runner.temp }}/"+tc.logs {
			t.Errorf("%s lost direct peer execution, coverage or diagnostics: %+v", tc.id, run)
		}
		filter := regexp.MustCompile(job.Env["PEER_RESTORE_TESTS"])
		var matched []string
		for _, name := range tests {
			if filter.MatchString(name) {
				matched = append(matched, name)
			}
		}
		slices.Sort(matched)
		if !slices.Equal(matched, restore) || len(tests) <= len(restore) || strings.Contains(filter.String(), "/") {
			t.Fatalf("%s: restore filter matched %v in %d tests", tc.id, matched, len(tests))
		}
		upload := required(tc.id, "Upload multi-instance coverage")
		if !strings.HasPrefix(upload.Uses, "actions/upload-artifact@") || upload.With["name"] != "cover-"+tc.dir ||
			upload.With["path"] != "cover/"+tc.dir || upload.With["if-no-files-found"] != "error" {
			t.Errorf("%s lacks mandatory coverage upload: %+v", tc.id, upload)
		}
		result := "${{ needs['" + tc.id + "'].result }}"
		if gate.Env[tc.result] != result || check.Env[tc.result+"_RESULT"] != result {
			t.Errorf("both gates must read %s", result)
		}
	}
	t.Logf("%d top-level tests, %d restores and %d other peers", len(tests), len(restore), len(tests)-len(restore))
	download := required("coverage", "Download every coverage directory")
	if download.With["pattern"] != "cover-*" || download.With["path"] != "cover" ||
		!strings.Contains(required("coverage", "Merge and enforce the gate").Run, "make cover") {
		t.Fatal("the coverage merge must include every peer artifact")
	}
	artifacts := required("coverage", "Require every peer coverage artifact")
	if runtime.GOOS != "windows" {
		checkPeerCoverage(t, check.Run, check.Env, artifacts.Run)
	}
}

func checkPeerCoverage(t *testing.T, results string, env map[string]string, artifacts string) {
	t.Helper()
	dir := t.TempDir()
	run := func(script string, want bool, overrides ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "bash", "-ec", script)
		cmd.Dir, cmd.Env = dir, os.Environ()
		for key := range env {
			cmd.Env = append(cmd.Env, key+"=success")
		}
		cmd.Env = append(cmd.Env, overrides...)
		if out, err := cmd.CombinedOutput(); (err == nil) != want {
			t.Fatalf("coverage check %v: success=%t, want %t: %v\n%s", overrides, err == nil, want, err, out)
		}
	}
	run(results, true)
	for _, key := range []string{"PEERS_RESULT", "PEERS_DISTRIBUTION_RESULT", "PEERS_RESTORE_RESULT"} {
		for _, result := range []string{"failure", "cancelled", "skipped"} {
			run(results, false, key+"="+result)
		}
	}
	var files []string
	for _, name := range []string{"cover-accept-peers", "cover-accept-peers-distribution", "cover-accept-peers-restore"} {
		path := filepath.Join(dir, "cover", name)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"covmeta.test", "covcounters.test"} {
			files = append(files, filepath.Join(path, file))
		}
	}
	for _, missing := range append(files, "") {
		for _, path := range files {
			if path == missing {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte("present"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		run(artifacts, missing == "")
	}
}

// peerFilterFlag finds a go test -run or -skip argument and its quoted
// pattern in a workflow step.
var peerFilterFlag = regexp.MustCompile(`(?:^|\s)-(run|skip)\s+(?:"([^"]*)"|'([^']*)')`)

// TestUnitPeerJobsRunEachTestOnce: the peer jobs divide test/peers between
// them by top-level name, so a pattern that matches no job loses a scenario
// without any red row, and one two jobs match starts its clusters twice and
// spends both jobs' budgets. Every job whose id starts acceptance-peers is
// read from the workflow, its -run and -skip patterns expanded from its env,
// and each top-level test must be selected by exactly one of them.
//
// The suite at one job reached its 30-minute -timeout on run 50544906421
// (#2574): 1814.809s for 111 tests whose own times add to 6323.86s, about
// 3.5 running at once. The slowest of them are pinned to the job that keeps
// each job's share near half of that, at most 75% of its -timeout. A
// rename that moves one of them must rebalance the jobs, not drift.
func TestUnitPeerJobsRunEachTestOnce(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Env   map[string]string
			Steps []struct{ Run string }
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	type selection struct{ run, skip *regexp.Regexp }
	jobs := map[string]selection{}
	for id, job := range workflow.Jobs {
		if !strings.HasPrefix(id, "acceptance-peers") {
			continue
		}
		for _, step := range job.Steps {
			if !strings.Contains(step.Run, "go test") || !strings.Contains(step.Run, "./test/peers/...") {
				continue
			}
			if _, twice := jobs[id]; twice {
				t.Fatalf("%s runs test/peers in more than one step", id)
			}
			var sel selection
			for _, m := range peerFilterFlag.FindAllStringSubmatch(step.Run, -1) {
				pattern := os.Expand(m[2]+m[3], func(name string) string {
					value, ok := job.Env[name]
					if !ok {
						t.Fatalf("%s: -%s names $%s, which the job's env lacks", id, m[1], name)
					}
					return value
				})
				// go test splits a pattern at each slash into one level of
				// subtest names; matching whole names here holds only for
				// top-level patterns.
				if strings.Contains(pattern, "/") {
					t.Fatalf("%s: -%s %q reaches below top-level tests", id, m[1], pattern)
				}
				re := regexp.MustCompile(pattern)
				if m[1] == "run" {
					sel.run = re
				} else {
					sel.skip = re
				}
			}
			jobs[id] = sel
		}
	}
	guard := pinnedGuard{root: "../..", names: map[packageRef][]string{}}
	tests, err := guard.testNames(packageRef{dir: "test/peers", recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	owner := map[string]string{}
	counts := map[string]int{}
	for _, name := range tests {
		var owners []string
		for id, sel := range jobs {
			if (sel.run == nil || sel.run.MatchString(name)) && (sel.skip == nil || !sel.skip.MatchString(name)) {
				owners = append(owners, id)
			}
		}
		slices.Sort(owners)
		if len(owners) != 1 {
			t.Errorf("%s runs in %d peer jobs %v, want exactly one", name, len(owners), owners)
			continue
		}
		owner[name] = owners[0]
		counts[owners[0]]++
	}
	// Test times in seconds from job 155961563100 of run 50544906421.
	for name, want := range map[string]string{
		"TestAccPeersProtocolFailureDiagnostics": "acceptance-peers",              // 351.77
		"TestAccFederatedFullSyncSQLite":         "acceptance-peers",              // 175.37
		"TestAccFederatedAPIExitSQLite":          "acceptance-peers",              // 162.90
		"TestAccFederatedFullSyncPostgres":       "acceptance-peers",              // 143.53
		"TestAccPeerClientsSQLite":               "acceptance-peers-distribution", // 220.37
		"TestAccPeerStreamSQLite":                "acceptance-peers-distribution", // 192.55
		"TestAccPeerClientsPostgres":             "acceptance-peers-distribution", // 171.66
		"TestAccPeerStreamPostgres":              "acceptance-peers-distribution", // 168.94
		"TestAccDistributionStreamLostSQLite":    "acceptance-peers-distribution", // 138.73
		"TestAccDistributionResetStopAllSQLite":  "acceptance-peers-distribution", // 120.75
		"TestAccFederatedCloneSQLite":            "acceptance-peers-restore",      // 102.15 in its job
	} {
		if !slices.Contains(tests, name) {
			t.Errorf("%s is no longer a test/peers test; rebalance the peer jobs from fresh times", name)
		} else if owner[name] != want {
			t.Errorf("%s runs in %q, want %s", name, owner[name], want)
		}
	}
	for _, id := range []string{"acceptance-peers", "acceptance-peers-distribution", "acceptance-peers-restore"} {
		if counts[id] == 0 {
			t.Errorf("%s runs no test/peers test", id)
		}
	}
	t.Logf("%d top-level tests: %v", len(tests), counts)
}
