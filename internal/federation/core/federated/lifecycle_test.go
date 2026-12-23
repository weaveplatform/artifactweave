package federated_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// configurations records the replication calls a lifecycle makes before it
// reaches the members.
type configurations struct {
	calls []string
	err   error
}

func (c *configurations) RefreshRepository(_ context.Context, key string) error {
	c.calls = append(c.calls, "refresh "+key)
	return c.err
}

func (c *configurations) ResetRepository(_ context.Context, key string) error {
	c.calls = append(c.calls, "reset "+key)
	return c.err
}

func lifecycle(s store, repos *repositories, cfg *configurations) federated.RepositoryLifecycle {
	return federated.RepositoryLifecycle{
		Configurations: func() federated.Configurations { return cfg },
		Membership:     func() (federated.Membership, error) { return membership(s), nil },
		Repositories:   repos,
		Guard:          func(context.Context) error { return nil },
	}
}

// TestUnitRepositoryLifecycle follows a federated repository through its
// write: admitted members are rewritten to their stored form, a created or
// refreshed repository gets its membership rows after replication was
// refreshed, and a reset clears them after replication was reset.
func TestUnitRepositoryLifecycle(t *testing.T) {
	s := newStore(t)
	repos := newRepositories()
	cfg := &configurations{}
	l := lifecycle(s, repos, cfg)

	c := fed("fed", bBase+"/fedb")
	if err := l.AdmitRepository(t.Context(), &c); err != nil {
		t.Fatal(err)
	}
	if got, want := urls(c), []string{bBase + "/fedb", "{self}/fed"}; !slices.Equal(got, want) {
		t.Fatalf("admitted members = %v, want %v", got, want)
	}
	repos.values["fed"] = c
	if err := l.CreatedRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if got := s.members(t, "fed"); len(got) != 1 || got[0].PeerInstanceID != "b" {
		t.Fatalf("members after create = %v", got)
	}
	if err := l.RefreshRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if err := l.ResetRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if got := s.members(t, "fed"); len(got) != 0 {
		t.Fatalf("members after reset = %v", got)
	}
	if want := []string{"refresh fed", "reset fed"}; !slices.Equal(cfg.calls, want) {
		t.Fatalf("replication calls = %v, want %v", cfg.calls, want)
	}
}

// TestUnitRepositoryLifecycleRefusals: a refusal leaves core as the typed
// *RefusalError, which the binding converts, and replication's failure
// stops the lifecycle before the members are touched.
func TestUnitRepositoryLifecycleRefusals(t *testing.T) {
	boom := errors.New("boom")
	s := newStore(t)

	t.Run("unpaired member", func(t *testing.T) {
		c := fed("fed", "https://d.example/artifactory/fed")
		err := lifecycle(s, newRepositories(), &configurations{}).AdmitRepository(t.Context(), &c)
		refusal(t, err, "is not a paired peer")
	})
	t.Run("stored repository unreadable at admission", func(t *testing.T) {
		repos := newRepositories()
		repos.getErr = boom
		c := fed("fed", bBase+"/fedb")
		if err := lifecycle(s, repos, &configurations{}).AdmitRepository(t.Context(), &c); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
	t.Run("refused members at reconcile", func(t *testing.T) {
		repos := newRepositories(fed("fed", "https://d.example/artifactory/fed"))
		refusal(t, lifecycle(s, repos, &configurations{}).CreatedRepository(t.Context(), "fed"), "is not a paired peer")
	})
	t.Run("repository unreadable at reconcile", func(t *testing.T) {
		repos := newRepositories()
		repos.getErr = boom
		if err := lifecycle(s, repos, &configurations{}).CreatedRepository(t.Context(), "fed"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
	t.Run("replication refresh fails", func(t *testing.T) {
		repos := newRepositories()
		repos.getErr = errors.New("members were read")
		if err := lifecycle(s, repos, &configurations{err: boom}).RefreshRepository(t.Context(), "fed"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
	t.Run("replication reset fails", func(t *testing.T) {
		if err := lifecycle(s, newRepositories(), &configurations{err: boom}).ResetRepository(t.Context(), "fed"); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
	t.Run("reset without the project guard", func(t *testing.T) {
		cfg := &configurations{}
		l := lifecycle(s, newRepositories(), cfg)
		l.Guard = nil
		if err := l.ResetRepository(t.Context(), "fed"); !errors.Is(err, kernel.ErrStore) || len(cfg.calls) != 0 {
			t.Fatalf("err = %v after %v, want %v before replication is reset", err, cfg.calls, kernel.ErrStore)
		}
	})
}

// TestUnitRepositoryLifecycleWithoutMembership: a store that keeps no
// federated members admits every other class, refuses a federated
// repository with the store's error and has nothing to reconcile or clear.
func TestUnitRepositoryLifecycleWithoutMembership(t *testing.T) {
	unavailable := errors.New("membership store unavailable")
	cfg := &configurations{}
	l := federated.RepositoryLifecycle{
		Configurations: func() federated.Configurations { return cfg },
		Membership:     func() (federated.Membership, error) { return federated.Membership{}, unavailable },
		Repositories:   newRepositories(),
		Guard:          func(context.Context) error { return nil },
	}
	local := repo.Config{Key: "l", Class: repo.Local}
	if err := l.AdmitRepository(t.Context(), &local); err != nil {
		t.Fatal(err)
	}
	c := fed("fed")
	if err := l.AdmitRepository(t.Context(), &c); !errors.Is(err, unavailable) {
		t.Fatalf("err = %v, want %v", err, unavailable)
	}
	if err := l.CreatedRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if err := l.ResetRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}

	// Without the artifacts contract there is no repository to read.
	l = lifecycle(newStore(t), nil, cfg)
	l.Repositories = nil
	if err := l.RefreshRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
}

// TestUnitMembershipLifecycle is the same lifecycle over a store alone, as
// config apply and the bootstrap descriptor run it.
func TestUnitMembershipLifecycle(t *testing.T) {
	boom := errors.New("boom")
	s := newStore(t)
	repos := newRepositories()
	l := federated.MembershipLifecycle{Membership: membership(s), Get: repos.Get}

	c := fed("fed", bBase+"/fedb")
	if err := l.AdmitRepository(t.Context(), &c); err != nil {
		t.Fatal(err)
	}
	repos.values["fed"] = c
	if err := l.CreatedRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if err := l.RefreshRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if got := s.members(t, "fed"); len(got) != 1 || got[0].PeerInstanceID != "b" {
		t.Fatalf("members = %v", got)
	}
	if err := l.ResetRepository(t.Context(), "fed"); err != nil {
		t.Fatal(err)
	}
	if got := s.members(t, "fed"); len(got) != 0 {
		t.Fatalf("members after reset = %v", got)
	}

	unpaired := fed("other", "https://d.example/artifactory/other")
	refusal(t, l.AdmitRepository(t.Context(), &unpaired), "is not a paired peer")
	repos.getErr = boom
	if err := l.AdmitRepository(t.Context(), &c); !errors.Is(err, boom) {
		t.Fatalf("admit: err = %v, want %v", err, boom)
	}
	if err := l.RefreshRepository(t.Context(), "fed"); !errors.Is(err, boom) {
		t.Fatalf("refresh: err = %v, want %v", err, boom)
	}
}
