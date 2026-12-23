package topology_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
)

// listed answers List with fixed repositories, or err.
type listed struct {
	artifactsapi.Repositories
	repos []repo.Config
	err   error
}

func (l listed) List(context.Context, artifactsapi.RepoFilter) ([]repo.Config, error) {
	return l.repos, l.err
}

// TestUnitLinkingLinked: the repositories that keep a topology are the ones
// whose gridTopologyId names it, whatever their class; a failed listing
// fails the read, and without the artifacts contract nothing links.
func TestUnitLinkingLinked(t *testing.T) {
	boom := errors.New("boom")
	repos := []repo.Config{
		{Key: "a", GridTopologyID: "eu"},
		{Key: "b", GridTopologyID: "us"},
		{Key: "c", GridTopologyID: "eu", Class: repo.Federated},
	}
	got, err := topology.Linking{Repositories: listed{repos: repos}}.Linked(t.Context(), "eu")
	if err != nil || !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("linked = %v, %v", got, err)
	}
	if _, err := (topology.Linking{Repositories: listed{err: boom}}).Linked(t.Context(), "eu"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if got, err := (topology.Linking{}).Linked(t.Context(), "eu"); err != nil || got != nil {
		t.Fatalf("without repositories: %v, %v", got, err)
	}
}

// TestUnitLinkingFollowHasNothingToFollow: without the artifacts contract
// or a membership store no repository follows a topology, so the update is
// not refused; a failed listing fails it, and a repository of another
// class or another topology is never admitted.
func TestUnitLinkingFollowHasNothingToFollow(t *testing.T) {
	boom := errors.New("boom")
	unavailable := func() (federated.Membership, error) { return federated.Membership{}, boom }
	// A zero Membership has no store: admitting through it would panic, so
	// passing proves the repositories below are skipped.
	zero := func() (federated.Membership, error) { return federated.Membership{}, nil }
	others := listed{repos: []repo.Config{
		{Key: "local", GridTopologyID: "eu", Class: repo.Local},
		{Key: "elsewhere", GridTopologyID: "us", Class: repo.Federated},
	}}
	for name, l := range map[string]topology.Linking{
		"no repositories": {Membership: zero},
		"no membership":   {Repositories: others, Membership: unavailable},
		"nothing linked":  {Repositories: others, Membership: zero},
	} {
		if err := l.Follow(t.Context(), "eu"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	failing := topology.Linking{Repositories: listed{err: boom}, Membership: zero}
	if err := failing.Follow(t.Context(), "eu"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

// TestUnitStaleAfterInterval: the stale window follows the probe interval
// the module holds, and an interval not set yet is the default one.
func TestUnitStaleAfterInterval(t *testing.T) {
	if got, want := topology.StaleAfterInterval(time.Minute), pairing.StaleAfterProbes(time.Minute); got != want {
		t.Fatalf("stale window = %v, want %v", got, want)
	}
	for _, unset := range []time.Duration{0, -time.Second} {
		if got, want := topology.StaleAfterInterval(unset), pairing.StaleAfterProbes(pairing.DefaultProbeInterval); got != want {
			t.Fatalf("stale window for %v = %v, want %v", unset, got, want)
		}
	}
}
