package item

import (
	"context"
	"errors"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// betweenStore runs between once, after a transfer's plan and before its
// transaction.
type betweenStore struct {
	*inmem.Store
	between func()
}

func (s *betweenStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	if run := s.between; run != nil {
		s.between = nil
		run()
	}
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // test double
}

// meanwhile makes the next transfer's transaction find what change did
// after its plan.
func (w *world) meanwhile(change func(*Service)) {
	plain := *w.svc
	w.svc.Store = &betweenStore{Store: w.db, between: func() { change(&plain) }}
}

// The right to replace is asked on what is at the target when the transfer
// writes, not when it was planned, and the content it replaces is released.
func TestUnitTransferTargetCreatedSincePlan(t *testing.T) {
	always := func(string) bool { return true }
	for _, c := range []struct {
		name    string
		t       Transfer
		mayLive bool // the right CheckCurrent finds at that moment
		want    error
	}{
		{"API, with the right", Transfer{CanOverwritePath: always}, true, nil},
		{"API, without it now", Transfer{CanOverwritePath: always}, false, kernel.ErrForbidden},
		{"API, without it", Transfer{CanOverwritePath: func(string) bool { return false }}, true, ErrOverwriteDenied},
		{"server, with the right", Transfer{CanOverwrite: true}, true, nil},
		{"server, without it", Transfer{}, true, ErrOverwriteDenied},
		{"only where nothing is", Transfer{CanOverwrite: true, IfAbsent: true}, true, kernel.ErrConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			w.must("x.txt", "new")
			w.meanwhile(func(s *Service) {
				if _, err := s.Deploy(t.Context(), Deploy{
					Target: Target{Repo: other, Path: "x.txt"}, Body: strings.NewReader("late"),
				}); err != nil {
					t.Error(err)
				}
			})
			tr := c.t
			tr.From = Target{Repo: w.loc, Path: "x.txt"}
			tr.To = Target{Repo: other, Path: "x.txt", CheckCurrent: func(
				_ context.Context, _ string, _ bool, want accessapi.Actions,
			) error {
				if want.Has(accessapi.ActionDelete) && !c.mayLive {
					return kernel.ErrForbidden
				}
				return nil
			}}
			_, err := w.svc.Transfer(t.Context(), tr)
			body, refs := "new", int64(0)
			if c.want != nil {
				body, refs = "late", 1
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if it, _ := w.get(other, "x.txt"); it.Actual.SHA256 != sums(body).SHA256 {
				t.Errorf("the target holds %s, want the bytes %q", it.Actual.SHA256, body)
			}
			if got := w.refs(sums("late").SHA256); got != refs {
				t.Errorf("%d references to the later file's content, want %d", got, refs)
			}
		})
	}
}

// A folder created since the plan is one that exists: the API asks the
// right to replace it, and a server's own transfer merges into it.
func TestUnitTransferFolderCreatedSincePlan(t *testing.T) {
	for name, c := range map[string]struct {
		may  func(string) bool
		want error
	}{
		"API, with the right": {func(string) bool { return true }, nil},
		"API, without it":     {func(string) bool { return false }, ErrOverwriteDenied},
		"server":              {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			w.must("d/x.txt", "new")
			w.meanwhile(func(s *Service) {
				if _, err := s.MakeFolder(t.Context(), Target{Repo: other, Path: "d"}, nil, ""); err != nil {
					t.Error(err)
				}
			})
			_, err := w.svc.Transfer(t.Context(), Transfer{
				From: Target{Repo: w.loc, Path: "d"}, To: Target{Repo: other, Path: "d"}, CanOverwritePath: c.may,
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			w.has(other, c.want == nil, "d/x.txt")
		})
	}
}

// What changed at the target since the plan in another way: an item of the
// other kind refuses the transfer, and a file that is gone is not released
// a second time.
func TestUnitTransferTargetChangedSincePlan(t *testing.T) {
	w := newWorld(t)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	w.must("x.txt", "new")
	tr := Transfer{
		From: Target{Repo: w.loc, Path: "x.txt"}, To: Target{Repo: other, Path: "x.txt"}, CanOverwrite: true,
	}
	w.meanwhile(func(s *Service) {
		if _, err := s.MakeFolder(t.Context(), tr.To, nil, ""); err != nil {
			t.Error(err)
		}
	})
	if _, err := w.svc.Transfer(t.Context(), tr); !errors.Is(err, ErrConflict) {
		t.Fatalf("a folder put in the way: %v", err)
	}

	// Another file shares the content, which one release too many would
	// take from it.
	for _, p := range []string{"y.txt", "shared.txt"} {
		if _, err := w.svc.Deploy(t.Context(), Deploy{
			Target: Target{Repo: other, Path: p}, Body: strings.NewReader("old"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	tr.To.Path = "y.txt"
	w.meanwhile(func(s *Service) {
		if _, err := s.Purge(t.Context(), tr.To); err != nil {
			t.Error(err)
		}
	})
	w.transfer(tr)
	if got := w.refs(sums("old").SHA256); got != 1 {
		t.Errorf("%d references to the shared content, want 1", got)
	}
	w.has(other, true, "y.txt", "shared.txt")
}

// A format's move never lands over an item put there after it looked.
func TestUnitEnvMoveTargetCreatedSincePlan(t *testing.T) {
	w := newWorld(t)
	w.must("work/x.tgz", "x")
	w.meanwhile(func(s *Service) {
		if _, err := s.Deploy(t.Context(), Deploy{
			Target: Target{Repo: w.loc, Path: "pkg/x.tgz"}, Body: strings.NewReader("late"),
		}); err != nil {
			t.Error(err)
		}
	})
	reason, err := w.svc.Env().Move(t.Context(), w.loc, "work/x.tgz", "pkg/x.tgz", "format")
	if err != nil || reason != "libs:pkg/x.tgz is taken" {
		t.Fatalf("%q, %v", reason, err)
	}
	w.content("work/x.tgz", "x")
	w.content("pkg/x.tgz", "late")
}
