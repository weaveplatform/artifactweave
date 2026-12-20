package openapi31

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// committedResults states the form of the committed results file on its own,
// apart from the types that write it, so a change to those types cannot
// quietly change what the file must hold: the seven criteria were fixed
// before the trial ran (EPIC-OAS, agreed behavior 4).
type committedResults struct {
	GeneratedWith struct {
		Go         string `json:"go"`
		KinOpenAPI string `json:"kin_openapi"`
	} `json:"generated_with"`
	Services         []string       `json:"services"`
	Generators       []string       `json:"generators"`
	KinOpenAPINewest string         `json:"kin_openapi_newest"`
	Runs             []committedRun `json:"runs"`
}

type committedRun struct {
	Generator string                        `json:"generator"`
	Variant   string                        `json:"variant"`
	Edits     map[string]map[string]int     `json:"edits"`
	Criteria  map[string]committedCriterion `json:"criteria"`
	// Present only when H2 failed: the same check with the newest kin-openapi.
	H2WithNewestKinOpenAPI *committedCriterion `json:"h2_with_newest_kin_openapi,omitempty"`
	GeneratedDiff          []struct {
		Path    string `json:"path"`
		Added   int    `json:"added"`
		Removed int    `json:"removed"`
	} `json:"generated_diff"`
	ChangesRequired []struct {
		Path      string `json:"path"`
		Criterion string `json:"criterion"`
		Reason    string `json:"reason"`
	} `json:"changes_required"`
	Verdict string `json:"verdict"`
}

type committedCriterion struct {
	Pass         *bool  `json:"pass"`
	FirstFailure string `json:"first_failure,omitempty"`
}

var (
	generatorForm = regexp.MustCompile(`^[a-z0-9./_-]+@v[0-9]+\.[0-9]+\.[0-9]+$`)
	versionForm   = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	// A failure is an identifier. These catch raw tool output: a path from
	// the machine that ran the trial, and go test's "(0.01s)".
	absolutePath = regexp.MustCompile(`(^|[\s"'=(])(/(Users|home|tmp|var|private|opt|root|runner|github)/|[A-Za-z]:\\)`)
	duration     = regexp.MustCompile(`(^|[^A-Za-z0-9])[0-9]+(\.[0-9]+)?(ns|µs|ms|s|m|h)($|[^A-Za-z0-9])`)
)

func TestUnitTrialResultsCommitted(t *testing.T) {
	raw, err := os.ReadFile(repopath.Path(t, "docs/research/evidence/openapi-3.1-trial.json"))
	if err != nil {
		t.Fatalf("the trial results are not committed (make openapi31-trial writes them): %v", err)
	}
	var res committedResults
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		t.Fatalf("decode: %v", err)
	}

	infos, err := filepath.Glob(filepath.Join(repopath.Path(t, "api/src"), "*", "info.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	services := make([]string, 0, len(infos))
	for _, p := range infos {
		services = append(services, filepath.Base(filepath.Dir(p)))
	}
	sort.Strings(services)
	if diff := cmp.Diff(services, res.Services); diff != "" {
		t.Errorf("services are not the directories of api/src with an info.yaml (-want +got):\n%s", diff)
	}

	if len(res.Generators) == 0 {
		t.Error("generators is empty")
	}
	for i, g := range res.Generators {
		if !generatorForm.MatchString(g) {
			t.Errorf("generator %q is not module@vN.N.N", g)
		}
		if slices.Contains(res.Generators[:i], g) {
			t.Errorf("generator %q is listed twice", g)
		}
	}
	if !versionForm.MatchString(res.KinOpenAPINewest) {
		t.Errorf("kin_openapi_newest %q is not vN.N.N", res.KinOpenAPINewest)
	}

	type runKey struct{ generator, variant string }
	var want, got []runKey
	for _, g := range res.Generators {
		for _, v := range []string{"minimal", "unwrapped"} {
			want = append(want, runKey{g, v})
		}
	}
	for _, run := range res.Runs {
		got = append(got, runKey{run.Generator, run.Variant})
		checkRun(t, run)
	}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(runKey{})); diff != "" {
		t.Errorf("runs are not one per generator and variant, in order (-want +got):\n%s", diff)
	}
}

func checkRun(t *testing.T, run committedRun) {
	t.Helper()
	name := run.Generator + " " + run.Variant
	criteria := []string{"H1", "H2", "H3", "H4", "H5", "H6", "H7"}
	got := make([]string, 0, len(run.Criteria))
	for id := range run.Criteria {
		got = append(got, id)
	}
	sort.Strings(got)
	if diff := cmp.Diff(criteria, got); diff != "" {
		t.Errorf("%s: criteria are not H1 to H7 (-want +got):\n%s", name, diff)
	}
	all := len(got) == len(criteria)
	check := func(id string, c committedCriterion) {
		switch {
		case c.Pass == nil:
			t.Errorf("%s %s: no pass", name, id)
		case *c.Pass && c.FirstFailure != "":
			t.Errorf("%s %s: passes with first_failure %q", name, id, c.FirstFailure)
		case *c.Pass:
		case strings.TrimSpace(c.FirstFailure) == "":
			t.Errorf("%s %s: fails with no first_failure", name, id)
		case absolutePath.MatchString(c.FirstFailure):
			t.Errorf("%s %s: first_failure %q holds an absolute path", name, id, c.FirstFailure)
		case duration.MatchString(c.FirstFailure):
			t.Errorf("%s %s: first_failure %q holds a duration", name, id, c.FirstFailure)
		}
	}
	for _, id := range criteria {
		c := run.Criteria[id]
		check(id, c)
		all = all && c.Pass != nil && *c.Pass
	}
	if c := run.H2WithNewestKinOpenAPI; c != nil {
		check("h2_with_newest_kin_openapi", *c)
	}
	if want := map[bool]string{true: "pass", false: "fail"}[all]; run.Verdict != want {
		t.Errorf("%s: verdict %q, want %q", name, run.Verdict, want)
	}
}
