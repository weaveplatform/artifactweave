package capabilityinventory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const phaseGapsPage = "docs/implementation/phase-gaps.md"

// planTitles returns the title of each phase heading "## <phase>: <title>"
// of the committed plan.
func planTitles(t *testing.T) map[string]string {
	t.Helper()
	plan := strings.ReplaceAll(string(repopath.Read(t, planPath)), "\r\n", "\n")
	titles := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^## (P[0-9]+[a-z]?): (.+)$`).FindAllStringSubmatch(plan, -1) {
		titles[m[1]] = m[2]
	}
	return titles
}

// phaseGapsFixture writes the valid fixture with the committed plan, so
// that every phase from P21 to P41 has its heading, and generates it.
func phaseGapsFixture(t *testing.T) (root, dir, output string) {
	t.Helper()
	root, dir = validFixture().write(t)
	writeFile(t, root, planPath, strings.ReplaceAll(string(repopath.Read(t, planPath)), "\r\n", "\n"))
	output = filepath.Join(root, filepath.FromSlash(gapsMarkdown))
	if _, err := Generate(dir, output, root, nil); err != nil {
		t.Fatal(err)
	}
	return root, dir, output
}

func TestUnitRenderPhaseGaps(t *testing.T) {
	root, _, _ := phaseGapsFixture(t)
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(phaseGapsPage)))
	if err != nil {
		t.Fatalf("Generate wrote no %s: %v", phaseGapsPage, err)
	}
	page := string(data)
	titles := planTitles(t)
	headings := regexp.MustCompile(`(?m)^## .*$`).FindAllString(page, -1)
	var want []string
	for n := 21; n <= 41; n++ {
		phase := fmt.Sprintf("P%d", n)
		want = append(want, "## "+phase+": "+titles[phase])
	}
	if strings.Join(headings, "\n") != strings.Join(want, "\n") {
		t.Errorf("sections:\n%s\nwant:\n%s", strings.Join(headings, "\n"), strings.Join(want, "\n"))
	}
	section := func(phase string) string {
		_, rest, ok := strings.Cut(page, "## "+phase+": "+titles[phase]+"\n")
		if !ok {
			t.Fatalf("no section for %s", phase)
		}
		body, _, _ := strings.Cut(rest, "\n## ")
		return body
	}
	header := "| Gap | Title | Current behaviour | Depends on | Acceptance test |\n|---|---|---|---|---|\n"
	// The fixture's gaps: the open SCIM gap of P22, which depends on P21, the
	// closed gap of P21 and the format gap of P28.
	for phase, row := range map[string]string{
		"P22": "| " + gapOpen + " | SCIM user provisioning | The SCIM operations answer the generated 501. | P21 | " +
			"`An identity provider deactivates a user` in `" + featurePath + "`: " +
			"A SCIM client deactivates a user and the user's tokens stop working. |",
		"P21": "| " + gapClosed + " |",
		"P28": "| " + gapFormat + " |",
	} {
		body := section(phase)
		if !strings.Contains(body, header) || !strings.Contains(body, row) {
			t.Errorf("section %s lacks the table header or the row %q:\n%s", phase, row, body)
		}
	}
	for _, phase := range []string{"P23", "P41"} {
		if body := strings.TrimSpace(section(phase)); body != "None." {
			t.Errorf("section %s of a phase with no gap is %q, want None.", phase, body)
		}
	}
}

func TestUnitCheckPhaseGapsDrift(t *testing.T) {
	root, dir, output := phaseGapsFixture(t)
	page := filepath.Join(root, filepath.FromSlash(phaseGapsPage))
	for name, mutate := range map[string]func(){
		"edited":  func() { writeFile(t, root, phaseGapsPage, "# Phase gaps\n\nHand-written.\n") },
		"missing": func() { _ = os.Remove(page) },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Generate(dir, output, root, nil); err != nil {
				t.Fatal(err)
			}
			mutate()
			found := false
			for _, p := range Check(dir, output, root, nil) {
				found = found || p.File == phaseGapsPage
			}
			if !found {
				t.Errorf("Check reports no problem for %s when it is %s", phaseGapsPage, name)
			}
		})
	}
}

func TestUnitCommittedPhaseGapsGenerated(t *testing.T) {
	root, dir, output := roadmapRepo(t)
	if _, err := Generate(dir, output, root, nil); err != nil {
		t.Fatal(err)
	}
	rendered, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(phaseGapsPage)))
	if err != nil {
		t.Fatalf("Generate wrote no %s: %v", phaseGapsPage, err)
	}
	committed := strings.ReplaceAll(string(repopath.Read(t, phaseGapsPage)), "\r\n", "\n")
	if committed != string(rendered) {
		t.Errorf("the committed %s differs from its rendering; run make capability-inventory", phaseGapsPage)
	}
}
