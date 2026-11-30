package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// errIdentityFeedFailed stands for a feed that cannot take a change.
var errIdentityFeedFailed = errors.New("identity feed failed")

// identityFeed records what the composite publishes, or fails with err.
type identityFeed struct {
	mu      sync.Mutex
	changes []string
	err     error
}

func (f *identityFeed) IdentityChanged(_ context.Context, c accapi.IdentityChange) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.changes = append(f.changes, fmt.Sprintf("%s %s %s", c.Operation, c.Entity, c.Key))
	return nil
}

func (f *identityFeed) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.changes
	f.changes = nil
	return out
}

// testIdentityFeed checks that the composite publishes identity changes to
// its bound feed inside the write's transaction: once per entity, nothing
// for a rollback, a feed error rolling the write back, and nothing with no
// feed bound (access/core/identitysync).
func testIdentityFeed(t *testing.T, s Store) {
	ctx := t.Context()
	feed := &identityFeed{}
	s.SetIdentityFeed(feed)

	if err := s.Groups().Create(ctx, model.Group{Name: "devs"}); err != nil {
		t.Fatal(err)
	}
	err := s.Tx(ctx, func(ctx context.Context) error {
		if err := s.Users().Create(ctx, model.User{Name: "alice", Status: model.UserEnabled}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return s.Groups().AddMembers(ctx, "devs", "alice")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := feed.take(), []string{"upsert groups devs", "upsert users alice"}; !slices.Equal(got, want) {
		t.Fatalf("published %q, want %q", got, want)
	}

	boom := errIdentityFeedFailed
	err = s.Tx(ctx, func(ctx context.Context) error {
		if err := s.Users().Create(ctx, model.User{Name: "bob"}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v", err)
	}
	if got := feed.take(); len(got) != 0 {
		t.Fatalf("a rolled-back write published %q", got)
	}

	feed.err = boom
	if err := s.Users().Create(ctx, model.User{Name: "bob"}); !errors.Is(err, boom) {
		t.Fatalf("Create with a failing feed = %v", err)
	}
	if _, err := s.Users().Get(ctx, "bob"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the feed failed but the user stayed: %v", err)
	}

	feed.err = nil
	s.SetIdentityFeed(nil)
	if err := s.Users().Create(ctx, model.User{Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	if got := feed.take(); len(got) != 0 {
		t.Fatalf("an unbound feed heard %q", got)
	}
}
