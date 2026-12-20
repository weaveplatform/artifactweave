package openapi31

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// update rewrites the golden files from Convert's output:
// go test ./internal/devtools/openapi31/ -run '^TestUnitConvert$' -update.
var update = flag.Bool("update", false, "rewrite the golden files of TestUnitConvert")

func TestUnitConvert(t *testing.T) {
	// golden is the expected output under testdata; empty means the output is
	// the input, byte for byte.
	cases := []struct {
		name   string
		src    string
		opts   Options
		golden string
		edits  Edits
	}{
		{name: "info head", src: "info.yaml", golden: "info.golden.yaml", edits: Edits{N1: 1}},
		{
			name:   "type with nullable true",
			src:    "nullable-type.yaml",
			golden: "nullable-type.golden.yaml",
			edits:  Edits{N2: 4},
		},
		{
			name:   "nullable true beside $ref, allOf, oneOf and anyOf",
			src:    "nullable-composed.yaml",
			golden: "nullable-composed.golden.yaml",
			edits:  Edits{N2: 1, N3: 4},
		},
		{
			name:   "nullable true beside a wrapper, unwrapped",
			src:    "nullable-composed.yaml",
			opts:   Options{Unwrap: true},
			golden: "nullable-composed.unwrapped.golden.yaml",
			edits:  Edits{N2: 1, N3: 4, W1: 1},
		},
		{
			name:   "nullable false",
			src:    "nullable-false.yaml",
			golden: "nullable-false.golden.yaml",
			edits:  Edits{N4: 3},
		},
		{name: "flow style", src: "flow.yaml", golden: "flow.golden.yaml", edits: Edits{N2: 2, N3: 2}},
		{name: "untouched fragment", src: "untouched.yaml"},
		{name: "untouched fragment, unwrapped", src: "untouched.yaml", opts: Options{Unwrap: true}},
		{name: "schema and media-type example", src: "examples.yaml"},
		{
			name:   "wrappers without unwrap",
			src:    "unwrap.yaml",
			golden: "unwrap.minimal.golden.yaml",
			edits:  Edits{N3: 1},
		},
		{
			name:   "wrappers with unwrap",
			src:    "unwrap.yaml",
			opts:   Options{Unwrap: true},
			golden: "unwrap.golden.yaml",
			edits:  Edits{N3: 1, W1: 4},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := readFixture(t, tc.src)
			got, edits, err := Convert(src, tc.opts)
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			if diff := cmp.Diff(tc.edits, edits); diff != "" {
				t.Errorf("edits (-want +got):\n%s", diff)
			}
			want := src
			if tc.golden != "" {
				if *update {
					if err := os.WriteFile(filepath.Join("testdata", tc.golden), got, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				want = readFixture(t, tc.golden)
			}
			if diff := cmp.Diff(string(want), string(got)); diff != "" {
				t.Errorf("output (-want +got):\n%s", diff)
			}
			// Converting converted output changes nothing: the trial's check
			// and OAS-03 may both run the converter over a converted tree.
			again, edits, err := Convert(got, tc.opts)
			if err != nil {
				t.Fatalf("second Convert: %v", err)
			}
			if edits.Total() != 0 || string(again) != string(got) {
				t.Errorf("second Convert made %d edits:\n%s", edits.Total(), cmp.Diff(string(got), string(again)))
			}
		})
	}
	t.Run("refusals", testRefusals)
}

// The untouched fragments of a converted file keep their bytes: comments,
// key order, quoting and a missing final newline.
func TestUnitConvertKeepsUntouchedBytes(t *testing.T) {
	src := "# head\r\nopenapi: \"3.0.3\"   # version\r\ninfo: {title: 'T', version: \"1\"}\r\n" +
		"components:\r\n  schemas:\r\n    A:\r\n      nullable: true\r\n      oneOf:\r\n      - type: string\r\n" +
		"    B:\r\n      type: string   # kept\r\n      nullable: true"
	want := "# head\r\nopenapi: \"3.1.0\"   # version\r\ninfo: {title: 'T', version: \"1\"}\r\n" +
		"components:\r\n  schemas:\r\n    A:\r\n      anyOf:\r\n      - oneOf:\r\n        - type: string\r\n" +
		"      - type: \"null\"\r\n" +
		"    B:\r\n      type: [string, \"null\"]   # kept\r\n"
	got, edits, err := Convert([]byte(src), Options{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if diff := cmp.Diff(want, string(got)); diff != "" {
		t.Errorf("output (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(Edits{N1: 1, N2: 1, N3: 1}, edits); diff != "" {
		t.Errorf("edits (-want +got):\n%s", diff)
	}
}

func testRefusals(t *testing.T) {
	// One case per construct Convert detects and has no rule for. line is
	// the fixture line of the key.
	cases := []struct {
		src  string
		line int
		key  string
	}{
		{"refuse/exclusive-minimum.yaml", 6, "exclusiveMinimum"},
		{"refuse/exclusive-maximum.yaml", 6, "exclusiveMaximum"},
		{"refuse/nullable-value.yaml", 6, "nullable"},
		{"refuse/nullable-type-list.yaml", 6, "nullable"},
		{"refuse/nullable-enum.yaml", 7, "nullable"},
		{"refuse/nullable-alone.yaml", 7, "nullable"},
	}
	for _, tc := range cases {
		for _, opts := range []Options{{}, {Unwrap: true}} {
			t.Run(fmt.Sprintf("%s unwrap=%t", tc.src, opts.Unwrap), func(t *testing.T) {
				got, edits, err := Convert(readFixture(t, tc.src), opts)
				if err == nil {
					t.Fatalf("Convert returned no error and %d bytes", len(got))
				}
				if got != nil || edits.Total() != 0 {
					t.Errorf("Convert returned %d bytes and %d edits with its error", len(got), edits.Total())
				}
				for _, want := range []string{fmt.Sprintf("line %d:", tc.line), tc.key} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not hold %q", err, want)
					}
				}
				var refusal *RefusalError
				if !errors.As(err, &refusal) || refusal.Line != tc.line || refusal.Key != tc.key {
					t.Errorf("error %#v is not a RefusalError for line %d, key %s", err, tc.line, tc.key)
				}
			})
		}
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}
