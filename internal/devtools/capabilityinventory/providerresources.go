package capabilityinventory

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// providerKind is the kind whose rows are the JFrog Terraform providers'
// resources and data sources, and the providers that are not pinned.
const providerKind = "provider-resource"

// JFrogProvidersFile is the list of every provider in the Terraform
// Registry's jfrog namespace, inside the inventory directory.
const JFrogProvidersFile = "sources/jfrog-providers.json"

// scenarioDir holds the Terraform scenarios whose apply, plan and destroy
// in the terraform job is the proof of a delivered provider row.
const scenarioDir = "deploy/artifactweave/terraform/"

// JFrogProviders is sources/jfrog-providers.json: the registry page the
// names were read from, the day they were, and the names, sorted.
type JFrogProviders struct {
	Source    string   `json:"source"`
	Retrieved string   `json:"retrieved"`
	Providers []string `json:"providers"`
}

var (
	// providerLevel is the subject form of a row for a whole provider that
	// is not pinned.
	providerLevel = regexp.MustCompile(`^jfrog/([a-z0-9]+(-[a-z0-9]+)*)$`)
	// providerType splits a resource or data source subject.
	providerType = regexp.MustCompile(`^jfrog/[a-z0-9]+/(resource|data)/([a-z0-9_]+)$`)
	// terraformAnchor is the anchor of a .tf evidence entry.
	terraformAnchor = regexp.MustCompile(`^(resource|data) "([^"]+)"$`)
	// checkerForm is a per-scenario checker that test/terraform/run.sh runs.
	checkerForm = regexp.MustCompile(`^test/terraform/check-[a-z0-9-]+\.py$`)
)

// resolveTerraform resolves `resource "<type>"` or `data "<type>"` in a .tf
// file: the file declares a block of that type. The terraform job applies,
// plans and destroys every scenario, which is what makes the block a proof.
func resolveTerraform(body []byte, anchor string, _ bool) string {
	m := terraformAnchor.FindStringSubmatch(anchor)
	if m == nil {
		return fmt.Sprintf(`anchor %q is not resource "<type>" or data "<type>"`, anchor)
	}
	// A block opens a line in the scenarios, as the checkers under
	// test/terraform read them too.
	block := regexp.MustCompile(`(?m)^\s*` + m[1] + `\s+"` + regexp.QuoteMeta(m[2]) + `"\s+"`)
	if !block.Match(body) {
		return fmt.Sprintf(`declares no block %s %q`, m[1], m[2])
	}
	return ""
}

// ProviderOwnerProblems holds the provider-level rows to the registry's
// list: every listed provider is pinned or has a row jfrog/<provider> whose
// gap has the phase phases gives it, and no provider-level row names a
// provider the list lacks.
func ProviderOwnerProblems(listed, pinned []string, rows []Row, gaps []Gap, phases map[string]string) []Problem {
	name := fileOf(providerKind)
	var problems []Problem
	report := func(subject, format string, args ...any) {
		problems = append(problems, Problem{File: name, Subject: subject, Message: fmt.Sprintf(format, args...)})
	}
	phaseOf := map[string]string{}
	for _, g := range gaps {
		phaseOf[g.ID] = g.Phase
	}
	levels := map[string]Row{}
	for _, r := range rows {
		if m := providerLevel.FindStringSubmatch(r.Subject); m != nil {
			levels[m[1]] = r
			if !slices.Contains(listed, m[1]) {
				report(r.Subject, "no provider %s in %s", m[1], JFrogProvidersFile)
			}
		}
	}
	for _, p := range listed {
		subject := "jfrog/" + p
		r, has := levels[p]
		switch {
		case slices.Contains(pinned, p):
		case !has:
			report(subject, "the provider is not pinned and has no provider-level row")
		case phases[p] == "":
			report(subject, "the provider has no expected phase")
		case phaseOf[r.Gap] != phases[p]:
			report(subject, "gap %s is owned by %s; the provider's phase is %s", r.Gap, phaseOf[r.Gap], phases[p])
		}
	}
	sortProblems(problems)
	return problems
}

// providerRows applies the rules of the provider-resource kind that the
// kind table cannot state: a provider-level row is never delivered, a
// delivered row is proved by its own block in a scenario, a checker is one
// of test/terraform's, and attribute resource names the resource row of a
// data source.
func (v *validator) providerRows() {
	file, ok := v.inv.Files[providerKind]
	if !ok {
		return
	}
	name := fileOf(providerKind)
	subjects := map[string]bool{}
	for _, r := range file.Rows {
		subjects[r.Subject] = true
	}
	for _, r := range file.Rows {
		typ := providerType.FindStringSubmatch(r.Subject)
		if providerLevel.MatchString(r.Subject) && r.Runtime == RuntimeDelivered {
			v.report(name, r.Subject, "a provider-level row is never delivered")
		}
		if r.Runtime == RuntimeDelivered && typ != nil {
			own := typ[1] + ` "` + typ[2] + `"`
			for _, e := range r.Evidence {
				switch {
				case !strings.HasPrefix(e.Path, scenarioDir) || !strings.HasSuffix(e.Path, ".tf"):
					v.report(name, r.Subject, "a delivered row's evidence is a .tf file under %s, not %s", scenarioDir, e.Path)
				case terraformAnchor.MatchString(e.Anchor) && e.Anchor != own:
					v.report(name, r.Subject, "evidence anchor %q is not %s, the row's own block", e.Anchor, own)
				}
			}
		}
		if checker, has := r.Attrs["checker"]; has && (!checkerForm.MatchString(checker) || !v.exists(checker)) {
			v.report(name, r.Subject, "attribute checker %q is not an existing test/terraform/check-*.py", checker)
		}
		resource, has := r.Attrs["resource"]
		switch {
		case !has:
		case typ == nil || typ[1] != "data":
			v.report(name, r.Subject, "attribute resource is for a data source row only")
		case !subjects[resource] || !strings.Contains(resource, "/resource/"):
			v.report(name, r.Subject, "attribute resource %q names no resource row", resource)
		}
	}
}
