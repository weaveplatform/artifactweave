package virtual_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
)

// counting counts the reads of each key.
type counting struct {
	virtual.Configs
	reads map[string]int
}

func (c counting) Get(ctx context.Context, key string) (repo.Config, error) {
	c.reads[key]++
	return c.Configs.Get(ctx, key)
}

// at asks patterns about a download of path.
func at(path string) func(repo.RepoPatterns) bool {
	return func(p repo.RepoPatterns) bool { return p.AcceptsRequest(path, false) }
}

func excluding(c repo.Config, pattern string) repo.Config {
	c.ExcludesPattern = &pattern
	return c
}

// A graph of two virtual repositories a layer, each listing both of the next
// layer, has over a million routes at this depth and is read in 42 reads
// (#2883).
func TestUnitGraphReadsEachConfigurationOnce(t *testing.T) {
	const layers = 20
	rs := configs(local("leaf", false), virt("root", "a0", "b0", "gone"))
	for i := range layers {
		below := []string{"leaf", "gone", "root"}
		if i < layers-1 {
			below = []string{fmt.Sprintf("a%d", i+1), fmt.Sprintf("b%d", i+1)}
		}
		for _, side := range []string{"a", "b"} {
			key := fmt.Sprintf("%s%d", side, i)
			rs[key] = excluding(virt(key, below...), "no/**")
		}
	}
	c := counting{rs, map[string]int{}}
	g, err := virtual.ReadGraph(t.Context(), c, rs["root"])
	if err != nil {
		t.Fatal(err)
	}
	if !g.Serves("leaf", at("yes/f")) || g.Serves("leaf", at("no/f")) {
		t.Error("the leaf serves yes/f and not no/f")
	}
	ms, err := virtual.Members(t.Context(), g, rs["root"], virtual.Options{Order: virtual.Stored})
	if err != nil || steps(ms) != "leaf" {
		t.Errorf("members %q, %v", steps(ms), err)
	}
	// Both of each layer, the leaf and the key no repository has.
	if len(c.reads) != 2*layers+2 {
		t.Errorf("read %d keys: %v", len(c.reads), c.reads)
	}
	for key, n := range c.reads {
		if n != 1 {
			t.Errorf("%s was read %d times", key, n)
		}
	}
}

// Serves finds a member for a path exactly where Members does with that
// path, through diamonds, cycles and nested patterns; and nowhere when the
// virtual repository's own patterns reject it, which Members leaves to its
// caller.
func TestUnitGraphServesAsMembers(t *testing.T) {
	rs := configs(
		local("one", false), local("two", false), remote("far", false),
		excluding(virt("root", "left", "right", "one", "root"), "own/**"),
		excluding(virt("left", "deep", "far", "root"), "l/**"),
		excluding(virt("right", "deep", "gone"), "r/**"),
		excluding(virt("deep", "two", "left"), "d/**"),
	)
	g, err := virtual.ReadGraph(t.Context(), rs, rs["root"])
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"f", "l/f", "r/f", "d/f"} {
		ms, err := virtual.Members(t.Context(), rs, rs["root"],
			virtual.Options{Order: virtual.Stored, Path: path})
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"one", "two", "far", "left"} {
			want := slices.ContainsFunc(ms, func(m virtual.Member) bool { return m.Repo.Key == key })
			if got := g.Serves(key, at(path)); got != want {
				t.Errorf("%s serves %s: %t, and Members says %t", key, path, got, want)
			}
		}
	}
	if g.Serves("one", at("own/f")) {
		t.Error("the root's own patterns reject own/f")
	}
}

func TestUnitGraphStoreError(t *testing.T) {
	rs := configs(virt("inner", "broken"), virt("outer", "inner"))
	if _, err := virtual.ReadGraph(t.Context(), failing{rs, "broken"}, rs["outer"]); !errors.Is(err, errStore) {
		t.Fatalf("error %v", err)
	}
}
