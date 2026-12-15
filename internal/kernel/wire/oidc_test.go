package wire_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel/wire"
)

func TestUnitOIDCGroupPatternsJSON(t *testing.T) {
	patterns := wire.OIDCGroupPatterns{"old"}
	for _, tc := range []struct {
		body string
		want wire.OIDCGroupPatterns
	}{
		{`null`, nil},
		{`[]`, wire.OIDCGroupPatterns{}},
		{`[" {{actor}} "]`, wire.OIDCGroupPatterns{" {{actor}} "}},
	} {
		if err := json.Unmarshal([]byte(tc.body), &patterns); err != nil {
			t.Fatal(err)
		}
		if (patterns == nil) != (tc.want == nil) || !slices.Equal(patterns, tc.want) {
			t.Fatalf("decoded %s as %#v", tc.body, patterns)
		}
	}
	for _, tc := range []struct{ body, field string }{
		{`"{{actor}}"`, "groups_patterns"},
		{`["{{a}}",null]`, "groups_patterns[1]"},
		{`["{{a}}",42]`, "groups_patterns[1]"},
	} {
		err := json.Unmarshal([]byte(tc.body), &patterns)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Fatalf("%s: error = %v, want %q", tc.body, err, tc.field)
		}
	}
}
