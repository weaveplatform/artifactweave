package api_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/weaveplatform/artifactweave/api"
	"github.com/weaveplatform/artifactweave/internal/devtools/specoracle"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// specFiles must match tools/specoracle so the test and the report agree.
// specFiles is every bundled service spec; a new service is compared
// without editing this test.
var specFiles = api.SpecFiles

// TestAccSpecParity fails when the authored specs lose parity with JFrog's
// documented operations beyond what api/parity-baseline.json accepts. The
// oracle cache is gitignored, so without it the test skips; CI fetches it in
// the parity job (docs/testing/ci.md).
func TestAccSpecParity(t *testing.T) {
	root := repopath.Root(t)
	cache := filepath.Join(root, ".specoracle")
	if _, err := os.Stat(filepath.Join(cache, specoracle.ManifestFile)); err != nil {
		t.Skip("no oracle cache: run make oracle-fetch")
	}
	// A family the fetch could not reach has nothing in the cache, so the
	// comparison below would pass over its regressions and log its baseline
	// entries as improvements (#1308). In CI the failure also keeps such a
	// crawl out of the week's cache, which actions/cache saves only when the
	// job succeeds.
	if err := specoracle.CheckFamilies(cache); err != nil {
		t.Errorf("the oracle cache cannot be compared in full; rerun make oracle-fetch, "+
			"and never run make parity-baseline on this cache:\n%v", err)
	}
	// JFrog adds API families without notice, and a family that is in
	// neither the index list nor the catalogue is compared by nothing. Add a
	// row to api/oracle-sources.json, and the index to tools/specoracle's
	// Indexes if a page of it has a definition (docs/testing/ci.md). A
	// withdrawn family the site lists again fails here too: make its row
	// fetched.
	cat, err := specoracle.ReadSources(filepath.Join(root, "api", "oracle-sources.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := specoracle.CheckListed(cache, cat.Catalogued()); err != nil {
		t.Errorf("docs.jfrog.com lists an API family api/oracle-sources.json does not:\n%v", err)
	}
	theirs, err := specoracle.Load(cache)
	if err != nil {
		t.Fatal(err)
	}
	// This fails rather than logs: a passing job's log is not read, and an
	// operation our specs define would otherwise match again in silence
	// while its row still called it withdrawn. The remedy is one edit: take
	// the operation, or the whole row, out of api/oracle-sources.json.
	if err := cat.CheckWithdrawn(theirs); err != nil {
		t.Errorf("api/oracle-sources.json has a stale withdrawn row; correct it, then run "+
			"make oracle-inventory and make parity-baseline:\n%v", err)
	}
	paths := make([]string, 0, len(specFiles))
	for _, f := range specFiles {
		paths = append(paths, filepath.Join(root, "api", f))
	}
	ours, err := specoracle.LoadOurs(paths...)
	if err != nil {
		t.Fatal(err)
	}
	report := specoracle.Compare(theirs, ours)
	for _, e := range report.Errors {
		t.Logf("parse problem: %s", e)
	}
	baseline, err := specoracle.ReadBaseline(filepath.Join(root, "api", "parity-baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := report.Diff(baseline)
	for _, imp := range d.Improvements {
		t.Logf("improvement (shrink the baseline with make parity-baseline): %s", imp)
	}
	for _, reg := range d.Regressions {
		t.Errorf("parity regression: %s", reg)
	}
	t.Logf("\n%s", report.String())
}
