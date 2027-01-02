package kernel_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestUnitStoredErrorText(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"valid", "caf\u00e9: no such host\n\ttry again", "caf\u00e9: no such host\n\ttry again"},
		{"already replaced", "said \uFFFD", "said \uFFFD"},
		{"NULs", "\x00a\x00\x00", "\uFFFDa\uFFFD\uFFFD"},
		{"invalid bytes", "a\xffb\xfe\xfdc", "a\uFFFDb\uFFFDc"},
		{"a character cut short", "caf\xc3", "caf\uFFFD"},
		{"both", "said \x00 and \xff", "said \uFFFD and \uFFFD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := kernel.StoredErrorText(tc.in)
			if got != tc.want {
				t.Fatalf("StoredErrorText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := kernel.StoredErrorText(got); again != got {
				t.Fatalf("a second pass changed %q to %q", got, again)
			}
		})
	}
}
