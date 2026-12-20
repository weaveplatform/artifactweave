package openapi31

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestUnitConvertErrors(t *testing.T) {
	if _, _, err := Convert([]byte("a: [unclosed\n"), Options{}); !errors.Is(err, errParse) {
		t.Errorf("a fragment that does not parse: error %v, want errParse", err)
	}
	// Layouts the rules match but the rewriting cannot place. Each is
	// reported by line and key, as a refusal is, and gives no output.
	cases := []struct {
		name string
		src  string
		opts Options
		line int
		key  string
	}{
		{"a tagged type", "type: !!str string\nnullable: true\n", Options{}, 1, "type"},
		{"a tagged nullable", "type: string\nnullable: !!bool true\n", Options{}, 2, "nullable"},
		{"a tagged version", "openapi: !!str 3.0.3\n", Options{}, 1, "openapi"},
		{
			"a comment before the last flow key",
			"a: {type: string, # why\n  nullable: false}\n",
			Options{},
			2,
			"nullable",
		},
		{"a value on the next line", "nullable:\n  true\n$ref: '#/a'\n", Options{}, 1, "nullable"},
		{"a flow value on the next line", "a: {$ref: '#/a', nullable: !!bool true}\n", Options{}, 1, "nullable"},
		{"a flow member without braces", "allOf: [$ref: '#/a']\n", Options{Unwrap: true}, 1, "allOf"},
		{"a tagged reference", "allOf: [{$ref: !!str '#/a'}]\n", Options{Unwrap: true}, 1, "$ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := Convert([]byte(tc.src), tc.opts)
			var refusal *RefusalError
			if !errors.As(err, &refusal) || got != nil {
				t.Fatalf("Convert returned %q, %v; want a RefusalError and no output", got, err)
			}
			if refusal.Line != tc.line || refusal.Key != tc.key {
				t.Errorf("refusal at line %d, key %s; want line %d, key %s", refusal.Line, refusal.Key, tc.line, tc.key)
			}
		})
	}
}

// Shapes the fixtures do not hold: an empty fragment, a document that is not
// a mapping, an alias, and positions after a character wider than a byte.
func TestUnitConvertEdges(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"empty", "", ""},
		{"a list", "- nullable: true\n  type: string\n", "- type: [string, \"null\"]\n"},
		{"an alias", "a: &s {type: string}\nb: *s\n", "a: &s {type: string}\nb: *s\n"},
		{
			"after a wide character",
			"a: {description: \"±\", type: string, nullable: true}\n",
			"a: {description: \"±\", type: [string, \"null\"]}\n",
		},
		{
			"quotes in a flow schema",
			"a: {description: 'it''s } here', pattern: \"\\\"}\", $ref: '#/a', nullable: true}\n",
			"a: {anyOf: [{description: 'it''s } here', pattern: \"\\\"}\", $ref: '#/a'}, {type: \"null\"}]}\n",
		},
		{
			"a comment above the schema's first key",
			"a:\n  nullable: true\n  # the reference\n\n  $ref: '#/a'\nb: 1\n",
			"a:\n  anyOf:\n    # the reference\n\n  - $ref: '#/a'\n  - type: \"null\"\nb: 1\n",
		},
		{
			"an unwrapped flow member of a block list",
			"a:\n  allOf:\n  - {$ref: '#/a'}\n  x-order: 1\n",
			"a:\n  $ref: '#/a'\n  x-order: 1\n",
		},
		{"a single-quoted type", "type: 'string'\nnullable: true\n", "type: ['string', \"null\"]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := Convert([]byte(tc.src), Options{Unwrap: true})
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			if diff := cmp.Diff(tc.want, string(got)); diff != "" {
				t.Errorf("output (-want +got):\n%s", diff)
			}
		})
	}
}

func TestUnitResults(t *testing.T) {
	run := Run{
		Generator: "example.com/gen@v1.2.3",
		Variant:   VariantUnwrapped,
		Edits:     map[string]Edits{"b": {N2: 2}, "a": {N1: 1, W1: 3}},
		Criteria:  map[string]Criterion{},
		ChangesRequired: []Change{
			{Path: "b_test.go", Criterion: "H5", Reason: "b TestB"},
			{Path: "a.go", Criterion: "H5", Reason: "a TestA"},
			{Path: "a.go", Criterion: "H4", Reason: "a.go:9"},
			{Path: "a.go", Criterion: "H4", Reason: "a.go:3"},
		},
		GeneratedDiff: []FileDiff{{Path: "z.gen.go", Added: 1}, {Path: "a.gen.go", Removed: 2}},
	}
	for _, id := range CriteriaIDs() {
		run.Criteria[id] = Passed()
	}
	run.Criteria["H5"] = Failed("a TestA & <more>")
	retry := Passed()
	run.H2WithNewestKinOpenAPI = &retry
	run.Finish()
	if run.Verdict != VerdictFail {
		t.Errorf("verdict %q with H5 failed, want %q", run.Verdict, VerdictFail)
	}
	wantChanges := []Change{
		{Path: "a.go", Criterion: "H4", Reason: "a.go:3"},
		{Path: "a.go", Criterion: "H4", Reason: "a.go:9"},
		{Path: "a.go", Criterion: "H5", Reason: "a TestA"},
		{Path: "b_test.go", Criterion: "H5", Reason: "b TestB"},
	}
	if diff := cmp.Diff(wantChanges, run.ChangesRequired); diff != "" {
		t.Errorf("changes_required order (-want +got):\n%s", diff)
	}
	if run.GeneratedDiff[0].Path != "a.gen.go" {
		t.Errorf("generated_diff is not sorted by path: %v", run.GeneratedDiff)
	}

	passing := Run{Generator: "example.com/gen@v1.2.3", Variant: VariantMinimal, Criteria: map[string]Criterion{}}
	for _, id := range CriteriaIDs() {
		passing.Criteria[id] = Passed()
	}
	passing.Finish()
	if passing.Verdict != VerdictPass || passing.GeneratedDiff == nil || passing.ChangesRequired == nil {
		t.Errorf("a passing run: verdict %q, lists %v %v", passing.Verdict, passing.GeneratedDiff, passing.ChangesRequired)
	}

	res := Results{
		GeneratedWith:    GeneratedWith{Go: "go1.0.0", KinOpenAPI: "v0.1.0"},
		Services:         []string{"a", "b"},
		Generators:       []string{"example.com/gen@v1.2.3"},
		KinOpenAPINewest: "v0.2.0",
		Runs:             []Run{passing, run},
	}
	var first, second bytes.Buffer
	if err := res.WriteJSON(&first); err != nil {
		t.Fatal(err)
	}
	if err := res.WriteJSON(&second); err != nil {
		t.Fatal(err)
	}
	if first.String() != second.String() {
		t.Error("two writes of the same results differ")
	}
	text := first.String()
	for _, want := range []string{`"first_failure": "a TestA & <more>"`, `"variant": "minimal"`, "}\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the JSON does not hold %q:\n%s", want, text)
		}
	}
	total := Edits{N1: 1, N2: 2}
	total.Add(Edits{N1: 1, N2: 1, N3: 3, N4: 4, W1: 5})
	if want := (Edits{N1: 2, N2: 3, N3: 3, N4: 4, W1: 5}); total != want || total.Total() != 17 {
		t.Errorf("Add gave %+v, total %d; want %+v, total 17", total, total.Total(), want)
	}
	if diff := cmp.Diff(Variants(), []string{"minimal", "unwrapped"}); diff != "" {
		t.Errorf("variants (-got +want):\n%s", diff)
	}
	back, err := ReadResults(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(res, back); diff != "" {
		t.Errorf("round trip (-want +got):\n%s", diff)
	}

	if _, err := ReadResults(strings.NewReader(`{"services": [], "surprise": 1}`)); err == nil {
		t.Error("ReadResults accepted an unknown field")
	}
	if err := res.WriteJSON(failingWriter{}); err == nil {
		t.Error("WriteJSON hid a write error")
	}
}

type failingWriter struct{}

var errWrite = errors.New("write failed")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }
