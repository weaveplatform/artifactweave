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

func TestUnitJFrogFamiliesAreListed(t *testing.T) {
	t.Run("OBS-04", assertStorageFamiliesAreListed)
	t.Run("OBS-05", assertRemoteFamiliesAreListed)
	t.Run("OBS-06", assertWorkerFamiliesAreListed)
	t.Run("OBS-07", assertDistributionFamiliesAreListed)
}

func scrapeArtifactory(t *testing.T, h http.Handler) observetest.Families {
	t.Helper()
	rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
	checkMetricsAnswer(t, rec, http.StatusOK)
	return observetest.Parse(t, rec.Body.String())
}

func jfrogFamilyRows(t testing.TB) map[string]string {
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
	return rows
}

func assertArtifactoryFamiliesAreListed(t testing.TB, families observetest.Families) {
	t.Helper()
	rows := jfrogFamilyRows(t)
	for _, name := range families.Names() {
		prefix, _, _ := strings.Cut(name, "_")
		var owner string
		switch prefix {
		case "jfrt", "jfsh", "app":
			owner = "OBS-04"
		case "jfwks":
			owner = "OBS-06"
		case "jfds":
			t.Errorf("Distribution family %s in the Artifactory scrape", name)
			continue
		default:
			continue
		}
		if listed := rows[name]; listed != owner {
			t.Errorf("JFrog-named family %s belongs to %q, want %s", name, listed, owner)
		}
	}
}

func assertDistributionFamilyRows(t testing.TB, families observetest.Families) {
	t.Helper()
	rows := jfrogFamilyRows(t)
	for _, name := range families.Names() {
		// The reference lists the histogram's wire bucket sample.
		listed := rows[name]
		if listed == "" && families.Type(name) == "histogram" {
			listed = rows[name+"_bucket"]
		}
		if listed != "OBS-07" {
			t.Errorf("Distribution family %s belongs to %q, want OBS-07", name, listed)
		}
	}
}
