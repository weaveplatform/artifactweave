package openapi31

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
)

// The two variants of a trial run.
const (
	// VariantMinimal applies N1 to N4 only.
	VariantMinimal = "minimal"
	// VariantUnwrapped applies W1 as well.
	VariantUnwrapped = "unwrapped"
)

// The two verdicts of a run.
const (
	VerdictPass = "pass"
	VerdictFail = "fail"
)

// Variants lists the variants in the order a trial runs them.
func Variants() []string { return []string{VariantMinimal, VariantUnwrapped} }

// CriteriaIDs lists the seven criteria, fixed before the trial ran
// (EPIC-OAS, agreed behavior 4). H1: every fragment converts. H2:
// kin-openapi loads and validates every bundled document. H3: make generate
// succeeds. H4: the module builds and vets. H5: the tests that read the
// specs or use the generated clients pass. H6: the parity oracle loads the
// same operations and the operation table is byte-identical. H7: every
// service has the same unimplemented methods.
func CriteriaIDs() []string { return []string{"H1", "H2", "H3", "H4", "H5", "H6", "H7"} }

// Results is the committed record of one trial: the versions it used and one
// run per generator and variant.
type Results struct {
	GeneratedWith GeneratedWith `json:"generated_with"`
	// Services are the directories of api/src that hold an info.yaml.
	Services []string `json:"services"`
	// Generators are full module@version strings, the Makefile's pin first.
	// The check reruns exactly these and resolves no newest tag.
	Generators []string `json:"generators"`
	// KinOpenAPINewest is the tag the H2 retry uses.
	KinOpenAPINewest string `json:"kin_openapi_newest"`
	Runs             []Run  `json:"runs"`
}

// GeneratedWith names the tool versions that decide a run's outcome.
type GeneratedWith struct {
	Go         string `json:"go"`
	KinOpenAPI string `json:"kin_openapi"`
}

// Run is the outcome of one generator and variant.
type Run struct {
	Generator string `json:"generator"`
	Variant   string `json:"variant"`
	// Edits counts the rules fired per service; components-shared stands for
	// api/src/components-shared.yaml, which the bundler merges into each.
	Edits    map[string]Edits     `json:"edits"`
	Criteria map[string]Criterion `json:"criteria"`
	// H2WithNewestKinOpenAPI is set only when H2 failed: the same check with
	// Results.KinOpenAPINewest. H2 itself stays failed.
	H2WithNewestKinOpenAPI *Criterion `json:"h2_with_newest_kin_openapi,omitempty"`
	// GeneratedDiff is git diff --numstat over the generated code.
	GeneratedDiff []FileDiff `json:"generated_diff"`
	// ChangesRequired are the paths outside api/src that would need a hand
	// edit, each with the criterion that showed it.
	ChangesRequired []Change `json:"changes_required"`
	Verdict         string   `json:"verdict"`
}

// Criterion is the outcome of one criterion. FirstFailure is an identifier,
// never raw tool output, and empty when the criterion passes.
type Criterion struct {
	Pass         bool   `json:"pass"`
	FirstFailure string `json:"first_failure,omitempty"`
}

// FileDiff is the lines added to and removed from one generated file.
type FileDiff struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// Change is one repository path that would need a hand edit.
type Change struct {
	Path      string `json:"path"`
	Criterion string `json:"criterion"`
	Reason    string `json:"reason"`
}

// Passed reports a passing criterion.
func Passed() Criterion { return Criterion{Pass: true} }

// Failed reports a failing criterion by the identifier of its first failure.
func Failed(firstFailure string) Criterion { return Criterion{FirstFailure: firstFailure} }

// Finish sorts the run's lists and sets its verdict: pass exactly when every
// one of the seven criteria passes.
func (r *Run) Finish() {
	if r.GeneratedDiff == nil {
		r.GeneratedDiff = []FileDiff{}
	}
	if r.ChangesRequired == nil {
		r.ChangesRequired = []Change{}
	}
	sort.Slice(r.GeneratedDiff, func(a, b int) bool { return r.GeneratedDiff[a].Path < r.GeneratedDiff[b].Path })
	sort.Slice(r.ChangesRequired, func(a, b int) bool {
		x, y := r.ChangesRequired[a], r.ChangesRequired[b]
		if x.Path != y.Path {
			return x.Path < y.Path
		}
		if x.Criterion != y.Criterion {
			return x.Criterion < y.Criterion
		}
		return x.Reason < y.Reason
	})
	r.Verdict = VerdictPass
	for _, id := range CriteriaIDs() {
		if !r.Criteria[id].Pass {
			r.Verdict = VerdictFail
		}
	}
}

// WriteJSON writes the results as indented JSON with a final newline. Map
// keys are written in order, so equal results give equal bytes.
func (r Results) WriteJSON(w io.Writer) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// A generator path or an operation key must read as it is, not as &.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("openapi31: encode results: %w", err)
	}
	if _, err := w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("openapi31: write results: %w", err)
	}
	return nil
}

// ReadResults decodes a results file and refuses a field it does not know.
func ReadResults(r io.Reader) (Results, error) {
	var res Results
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		return Results{}, fmt.Errorf("openapi31: decode results: %w", err)
	}
	return res, nil
}
