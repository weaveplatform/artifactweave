package layout

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// The rules of a module root. A finding is a file and one of these, however
// often the file repeats the construct, so the lists below stay short and
// survive a renamed function.
const (
	ruleName      = "name"
	ruleAuthority = "authority"
	ruleHTTP      = "http"
	ruleTx        = "tx"
)

// rootFileName is what a root file may be called (ruling R21): the
// constructor and its further wiring, the bindings, the registration of the
// module's instruments, and the package documentation.
var rootFileName = regexp.MustCompile(
	`^(doc|module(_[a-z0-9_]+)?|bind_[a-z0-9_]+|metrics(_[a-z0-9_]+)?)\.go$`)

// authorityChecks are the kernel functions that decide who may act.
var authorityChecks = []string{"RequireAdmin", "RequireAuthenticated"}

// rootExemption excuses one finding for good: a construct that is not a
// rule on inspection.
type rootExemption struct{ file, rule, reason string }

// moduleRootExemptions is permanent, unlike the pending lists. An entry
// needs a reason a reviewer can check against the file, and an entry no
// finding uses fails TestUnitModuleRootsHoldNoRules.
var moduleRootExemptions = []rootExemption{}

// rootPending is a finding the roots hold today; removedBy is the ticket
// whose work removes it.
type rootPending struct{ file, rule, removedBy string }

// The pending lists only shrink. A ticket empties its own variable in the
// pull request that removes its findings; an entry no finding uses fails
// TestUnitModuleRootsHoldNoRules, and so does a finding in neither list.

// Federation root: what its ticket still has to move.
var pendingFederation = []rootPending{
	{"internal/federation/binaries.go", "name", "DRIFT-03b"},
	{"internal/federation/cleanup.go", "name", "DRIFT-03b"},
	{"internal/federation/distribution.go", "name", "DRIFT-03b"},
	{"internal/federation/edge.go", "name", "DRIFT-03b"},
	{"internal/federation/execution.go", "name", "DRIFT-03b"},
	{"internal/federation/gridmonitor.go", "name", "DRIFT-03b"},
	{"internal/federation/membership.go", "http", "DRIFT-03b"},
	{"internal/federation/membership.go", "name", "DRIFT-03b"},
	{"internal/federation/module.go", "authority", "DRIFT-03b"},
	{"internal/federation/monitor.go", "name", "DRIFT-03b"},
	{"internal/federation/pairing.go", "authority", "DRIFT-03b"},
	{"internal/federation/pairing.go", "name", "DRIFT-03b"},
	{"internal/federation/platformfed.go", "name", "DRIFT-03b"},
	{"internal/federation/pull.go", "name", "DRIFT-03b"},
	{"internal/federation/push.go", "name", "DRIFT-03b"},
	{"internal/federation/push.go", "tx", "DRIFT-03b"},
	{"internal/federation/status.go", "authority", "DRIFT-03b"},
	{"internal/federation/status.go", "name", "DRIFT-03b"},
	{"internal/federation/streams.go", "name", "DRIFT-03b"},
	{"internal/federation/topology.go", "name", "DRIFT-03b"},
	{"internal/federation/trusted_keys.go", "name", "DRIFT-03b"},
}

// Retention root: what its ticket still has to move.
var pendingRetention = []rootPending{
	{"internal/retention/module.go", "authority", "DRIFT-03c"},
	{"internal/retention/module.go", "tx", "DRIFT-03c"},
	{"internal/retention/module_archive_runs.go", "authority", "DRIFT-03c"},
	{"internal/retention/restore.go", "authority", "DRIFT-03c"},
	{"internal/retention/restore.go", "name", "DRIFT-03c"},
	{"internal/retention/restore_smart.go", "authority", "DRIFT-03c"},
	{"internal/retention/restore_smart.go", "name", "DRIFT-03c"},
	{"internal/retention/restore_smart.go", "tx", "DRIFT-03c"},
}

// Artifacts root: what its ticket still has to move.
var pendingArtifacts = []rootPending{
	{"internal/artifacts/build_documents.go", "name", "DRIFT-03d"},
	{"internal/artifacts/bundle_items.go", "name", "DRIFT-03d"},
	{"internal/artifacts/bundle_queries.go", "name", "DRIFT-03d"},
	{"internal/artifacts/federated.go", "name", "DRIFT-03d"},
	{"internal/artifacts/module.go", "authority", "DRIFT-03d"},
	{"internal/artifacts/module.go", "tx", "DRIFT-03d"},
	{"internal/artifacts/project_sources.go", "name", "DRIFT-03d"},
	{"internal/artifacts/property_reader.go", "name", "DRIFT-03d"},
	{"internal/artifacts/pull.go", "name", "DRIFT-03d"},
	{"internal/artifacts/pull.go", "tx", "DRIFT-03d"},
	{"internal/artifacts/settings.go", "name", "DRIFT-03d"},
}

// Releases root: what its ticket still has to move.
var pendingReleases = []rootPending{
	{"internal/releases/bundles.go", "name", "DRIFT-03e"},
	{"internal/releases/clone.go", "name", "DRIFT-03e"},
}

// Access root: what its ticket still has to move.
var pendingAccess = []rootPending{
	{"internal/access/bind_anonymous_access.go", "tx", "DRIFT-03f"},
	{"internal/access/bind_authorizer.go", "tx", "DRIFT-03f"},
	{"internal/access/bind_bundle_keys.go", "tx", "DRIFT-03f"},
	{"internal/access/bind_mfa.go", "tx", "DRIFT-03f"},
	{"internal/access/bind_projects.go", "tx", "DRIFT-03f"},
	{"internal/access/bind_security_policy.go", "tx", "DRIFT-03f"},
	{"internal/access/module.go", "tx", "DRIFT-03f"},
}

// Configuration and notifications roots: what their ticket still has to move.
var pendingConfigurationNotifications = []rootPending{
	{"internal/configuration/clone.go", "name", "DRIFT-03g"},
	{"internal/configuration/module.go", "authority", "DRIFT-03g"},
	{"internal/configuration/module.go", "tx", "DRIFT-03g"},
	{"internal/notifications/module.go", "authority", "DRIFT-03g"},
	{"internal/notifications/module.go", "http", "DRIFT-03g"},
}

var moduleRootPending = slices.Concat(pendingFederation, pendingRetention, pendingArtifacts, pendingReleases, pendingAccess, pendingConfigurationNotifications)

// moduleRootsRule follows the failures: the guard is a proxy, so it says
// where the reader finds what it stands for.
const moduleRootsRule = "a module root constructs and binds; a business rule belongs in core " +
	"(docs/implementation/repo-layout.md, Where new code goes)"

func TestUnitModuleRootsHoldNoRules(t *testing.T) {
	problems := checkModuleRoots(repopath.Root(t), moduleRootExemptions, moduleRootPending)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) != 0 {
		t.Log(moduleRootsRule)
	}
}

// checkModuleRoots judges the non-test Go files directly in each module
// root of the repository at dir. A module root is a directory under root
// with a core subdirectory: a flat module has no core to move a rule into,
// so the rule itself leaves it out and no list has to. It returns, sorted,
// each finding that neither exempt nor pending covers, each entry of either
// that no finding uses, and each exemption without a reason.
func checkModuleRoots(dir string, exempt []rootExemption, pending []rootPending) []string {
	var problems []string
	usedExempt := make([]bool, len(exempt))
	usedPending := make([]bool, len(pending))
	// report records a finding unless a list covers it. An entry of each
	// list is marked when both cover one finding, so neither reads as unused
	// while the finding is still there.
	report := func(file, rule, text string) {
		covered := false
		for i, e := range exempt {
			if e.file == file && e.rule == rule {
				usedExempt[i], covered = true, true
			}
		}
		for i, p := range pending {
			if p.file == file && p.rule == rule {
				usedPending[i], covered = true, true
			}
		}
		if !covered {
			problems = append(problems, file+": "+text)
		}
	}

	fset := token.NewFileSet()
	mods, err := os.ReadDir(filepath.Join(dir, root))
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, m := range mods {
		modDir := filepath.Join(dir, root, m.Name())
		if core, err := os.Stat(filepath.Join(modDir, "core")); err != nil || !core.IsDir() {
			continue
		}
		files, err := os.ReadDir(modDir)
		if err != nil {
			problems = append(problems, err.Error())
		}
		for _, f := range files {
			name := f.Name()
			if f.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			// path, not filepath: the lists name a file the same way on
			// every OS.
			rel := path.Join(root, m.Name(), name)
			if !rootFileName.MatchString(name) {
				report(rel, ruleName,
					"a module root holds module.go, module_*.go, bind_*.go, metrics*.go and doc.go")
			}
			parsed, err := parseGoFile(fset, dir, rel, true)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			for rule, text := range rootConstructs(parsed) {
				report(rel, rule, text)
			}
		}
	}

	for i, e := range exempt {
		if !usedExempt[i] {
			problems = append(problems, fmt.Sprintf(
				"unused exemption %s %s: no such finding; remove it", e.file, e.rule))
		}
		if e.reason == "" {
			problems = append(problems, fmt.Sprintf(
				"exemption %s %s has no reason", e.file, e.rule))
		}
	}
	for i, p := range pending {
		if !usedPending[i] {
			problems = append(problems, fmt.Sprintf(
				"unused pending entry %s %s (%s): no such finding; remove it",
				p.file, p.rule, p.removedBy))
		}
	}
	slices.Sort(problems)
	return problems
}

// rootConstructs returns the problem text of each construct rule f breaks,
// by rule. The rules are syntactic, as the other guards': a kernel call is
// recognised through the name f imports the kernel under, and a transaction
// by the method name Tx on any receiver, the store's or a schedule
// backend's alike. A dot import of the kernel is not followed: its calls
// carry no package name to recognise them by.
func rootConstructs(f *ast.File) map[string]string {
	found := map[string]string{}
	imports := importNames(f)
	for _, p := range imports {
		if p == modulePath+"/"+root+"/platform/httpkit/apierror" {
			found[ruleHTTP] = "imports apierror; a root shapes no HTTP error"
		}
	}
	var checks []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Tx" {
			found[ruleTx] = "opens a transaction; multi-step logic belongs in core"
		}
		pkg, fn := calledFunc(call, imports)
		if pkg == modulePath+"/"+root+"/kernel" && slices.Contains(authorityChecks, fn) {
			checks = append(checks, "kernel."+fn)
		}
		return true
	})
	if len(checks) != 0 {
		slices.Sort(checks)
		found[ruleAuthority] = "calls " + strings.Join(slices.Compact(checks), " and ") +
			"; an authority check belongs in core"
	}
	return found
}

func TestUnitModuleRootRuleDetectsViolations(t *testing.T) {
	const (
		kernelPath = modulePath + "/" + root + "/kernel"
		// every breaks the three construct rules at once, for the cases
		// that prove where the guard does not look.
		every = "package m\n\nimport (\n\t\"" + kernelPath + "\"\n\t\"" + modulePath + "/" + root +
			"/platform/httpkit/apierror\"\n)\n\n" +
			"func f(st store) error {\n\t_ = apierror.New\n\t_ = kernel.RequireAdmin(nil)\n" +
			"\treturn st.Tx(nil, nil)\n}\n"
		plain = "package m\n"
	)
	// A root is one only beside a core directory, which each case but
	// no_core plants.
	core := map[string]string{"internal/m/core/doc.go": "package core\n"}

	for _, tc := range []struct {
		name    string
		files   map[string]string
		noCore  bool
		exempt  []rootExemption
		pending []rootPending
		want    []string
	}{
		{
			name:  "name",
			files: map[string]string{"internal/m/rules.go": plain},
			want: []string{
				"internal/m/rules.go: a module root holds module.go, module_*.go, bind_*.go, " +
					"metrics*.go and doc.go",
			},
		},
		{
			name: "authority",
			files: map[string]string{
				"internal/m/module.go": "package m\n\nimport \"" + kernelPath + "\"\n\n" +
					"func f() error { return kernel.RequireAdmin(nil) }\n",
			},
			want: []string{
				"internal/m/module.go: calls kernel.RequireAdmin; an authority check belongs in core",
			},
		},
		{
			// The problem names the kernel's function, not the alias: the
			// reader looks for what was called.
			name: "authority_alias",
			files: map[string]string{
				"internal/m/module.go": "package m\n\nimport k \"" + kernelPath + "\"\n\n" +
					"func f() error { return k.RequireAdmin(nil) }\n",
			},
			want: []string{
				"internal/m/module.go: calls kernel.RequireAdmin; an authority check belongs in core",
			},
		},
		{
			name: "http",
			files: map[string]string{
				"internal/m/bind_x.go": "package m\n\nimport \"" + modulePath + "/" + root +
					"/platform/httpkit/apierror\"\n\nvar _ = apierror.New\n",
			},
			want: []string{"internal/m/bind_x.go: imports apierror; a root shapes no HTTP error"},
		},
		{
			name: "tx",
			files: map[string]string{
				"internal/m/bind_x.go": "package m\n\nfunc f(st store) error { return st.Tx(nil, nil) }\n",
			},
			want: []string{
				"internal/m/bind_x.go: opens a transaction; multi-step logic belongs in core",
			},
		},
		{
			name: "test_files",
			files: map[string]string{
				"internal/m/module_test.go": every,
				"internal/m/rules_test.go":  every,
			},
		},
		{
			name:   "no_core",
			noCore: true,
			files: map[string]string{
				"internal/m/module.go": every,
				"internal/m/rules.go":  every,
			},
		},
		{
			name:    "pending_covers",
			files:   map[string]string{"internal/m/rules.go": plain},
			pending: []rootPending{{"internal/m/rules.go", ruleName, "TEST-1"}},
		},
		{
			// The entry names another rule than the one the file breaks, so
			// the finding stays and the entry is reported with it.
			name:    "unused_pending",
			files:   map[string]string{"internal/m/rules.go": plain},
			pending: []rootPending{{"internal/m/rules.go", ruleTx, "TEST-1"}},
			want: []string{
				"internal/m/rules.go: a module root holds module.go, module_*.go, bind_*.go, " +
					"metrics*.go and doc.go",
				"unused pending entry internal/m/rules.go tx (TEST-1): no such finding; remove it",
			},
		},
		{
			name:   "unused_exemption",
			files:  map[string]string{"internal/m/module.go": plain},
			exempt: []rootExemption{{"internal/m/module.go", ruleTx, "the backend's own Tx"}},
			want:   []string{"unused exemption internal/m/module.go tx: no such finding; remove it"},
		},
		{
			name:   "exemption_without_reason",
			files:  map[string]string{"internal/m/rules.go": plain},
			exempt: []rootExemption{{"internal/m/rules.go", ruleName, ""}},
			want:   []string{"exemption internal/m/rules.go name has no reason"},
		},
		{
			// module.go holds what only resembles a finding: another kernel
			// function, the checks' names on another package, and a field
			// named Tx that is read and not called.
			name: "clean_root",
			files: map[string]string{
				"internal/m/doc.go": "// Package m is a module.\npackage m\n",
				"internal/m/module.go": "package m\n\nimport (\n\t\"" + kernelPath + "\"\n" +
					"\t\"example.com/other\"\n)\n\n" +
					"func f(d Deps) {\n\t_ = kernel.PrincipalFrom(nil)\n" +
					"\t_ = other.RequireAdmin(nil)\n\t_ = d.Tx\n}\n",
				"internal/m/module_part.go":  plain,
				"internal/m/bind_a.go":       plain,
				"internal/m/metrics.go":      plain,
				"internal/m/metrics_part.go": plain,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for f, content := range tc.files {
				write(t, filepath.Join(dir, filepath.FromSlash(f)), content)
			}
			if !tc.noCore {
				for f, content := range core {
					write(t, filepath.Join(dir, filepath.FromSlash(f)), content)
				}
			}
			problems := checkModuleRoots(dir, tc.exempt, tc.pending)
			if !slices.Equal(problems, tc.want) {
				t.Fatalf("problems = %q; want %q", problems, tc.want)
			}
		})
	}
}
