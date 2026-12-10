package layout

import (
	"errors"
	"testing"
)

func TestUnitCompileFolderValuesChecksNestedTokens(t *testing.T) {
	// Check the standalone validation directly, independently of the
	// whole-pattern validator that also rejects an unmatched parenthesis.
	nodes := []node{{group: []node{{token: TokenFolderItegRev, regex: "("}}}}
	if err := compileFolderValues(nodes); !errors.Is(err, ErrPattern) {
		t.Fatalf("invalid nested token: got %v, want ErrPattern", err)
	}
}
