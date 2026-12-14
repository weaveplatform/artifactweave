package app

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func scrapeArtifactory(t *testing.T, h http.Handler) observetest.Families {
	t.Helper()
	rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
	checkMetricsAnswer(t, rec, http.StatusOK)
	return observetest.Parse(t, rec.Body.String())
}

func assertJFrogFamiliesAreListed(t testing.TB, families observetest.Families, owner string) {
	t.Helper()
	f, err := os.Open(filepath.Join(repopath.Root(t), "docs/research/41-open-metrics-7x.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := make(map[string]string)
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line, ok := strings.CutPrefix(lines.Text(), "| `")
		if !ok {
			continue
		}
		name, _, ok := strings.Cut(line, "`")
		if ok {
			cells := strings.Split(strings.TrimSuffix(strings.TrimSpace(line), "|"), "|")
			rows[name] = strings.TrimSpace(cells[len(cells)-1])
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range families.Names() {
		// The Distribution reference lists the wire bucket sample rather
		// than the canonical histogram family in its name inventory.
		listed := rows[name]
		if listed == "" && families.Type(name) == "histogram" {
			listed = rows[name+"_bucket"]
		}
		prefix, _, _ := strings.Cut(name, "_")
		switch prefix {
		case "jfrt", "jfsh", "app", "jfwks", "jfds":
			if listed == owner {
				continue
			}
			t.Errorf("JFrog-named family %s has no %s name-list row", name, owner)
		}
	}
}
