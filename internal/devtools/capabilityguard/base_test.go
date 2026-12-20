package capabilityguard

import "testing"

func TestUnitBaseMode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		given   bool
		value   string
		compare bool
		notice  string
	}{
		{"a commit", true, "0123abc", true, ""},
		{"flag absent", false, "", false, "capabilityinventory: no -base; comparisons with the base skipped"},
		{"flag given, empty value", true, "", false, "capabilityinventory: empty -base; comparisons with the base skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compare, notice, err := BaseMode(tc.given, tc.value)
			if err != nil {
				t.Fatalf("BaseMode returned an error: %v", err)
			}
			if compare != tc.compare || notice != tc.notice {
				t.Errorf("BaseMode(%t, %q) = %t, %q; want %t, %q", tc.given, tc.value, compare, notice, tc.compare, tc.notice)
			}
		})
	}
}
