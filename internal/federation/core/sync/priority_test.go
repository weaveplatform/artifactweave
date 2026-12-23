package sync_test

import (
	"context"
	"testing"

	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
)

// TestUnitComposePriority: each kind answers for its own streams and a
// kind without a priority ranks 0, so the repository kind's answers are
// what they were when it alone set the engine's.
func TestUnitComposePriority(t *testing.T) {
	if streamsync.ComposePriority(nil) != nil {
		t.Fatal("a priority with no kind's")
	}
	repo := func(_ context.Context, s string) int {
		if s == "repo:high" {
			return 1
		}
		return 0
	}
	dist := func(context.Context, string) int { return 2 }
	p := streamsync.ComposePriority(map[string]func(context.Context, string) int{"repo": repo, "distribution": dist})
	for stream, want := range map[string]int{
		"repo:high": 1, "repo:other": 0, "distribution:1:jfrt@e": 2, "access": 0, "test:s": 0,
	} {
		if got := p(t.Context(), stream); got != want {
			t.Errorf("priority of %s: %d, want %d", stream, got, want)
		}
	}
}
