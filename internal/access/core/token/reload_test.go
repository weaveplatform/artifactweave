package token

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
)

// stallStore holds the first key listing after armed is closed until
// release is, as a reload waiting for a connection of a full pool does.
// The keys are read before the wait, so the held load returns what the
// store held when it started.
type stallStore struct {
	*inmem.Store
	once    sync.Once
	armed   bool
	entered chan struct{}
	release chan struct{}
}

func (s *stallStore) Keys() port.KeyStore { return stallKeys{s.Store.Keys(), s} }

type stallKeys struct {
	port.KeyStore
	s *stallStore
}

func (k stallKeys) SigningKeys(ctx context.Context) ([]model.SigningKey, error) {
	keys, err := k.KeyStore.SigningKeys(ctx)
	if !k.s.armed {
		return keys, err //nolint:wrapcheck // test fake
	}
	held := false
	k.s.once.Do(func() { held = true })
	if held {
		close(k.s.entered)
		<-k.s.release
	}
	return keys, err //nolint:wrapcheck // test fake
}

// A verification that reloads the keys does not hold the service's lock
// while it reads the store, so Issue, which runs inside transactions that
// hold a pool connection and the project authority guard, never waits for
// a reload that itself waits for a connection (#2061). A reload that
// started before a rotation and finishes after it leaves the rotated keys
// in place.
func TestUnitReloadHoldsNoLockAcrossTheStore(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	st := &stallStore{Store: newStore(t), entered: make(chan struct{}), release: make(chan struct{})}
	s := newService(t, st, c)
	before := s.current().active
	st.armed = true

	verified := make(chan error, 1)
	go func() {
		unknown := b64.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"nope"}`))
		_, err := s.Verify(ctx, unknown+".e30.eHh4")
		verified <- err
	}()
	<-st.entered

	issued := make(chan error, 1)
	go func() {
		_, err := s.Issue(ctx, Request{Username: "alice"})
		issued <- err
	}()
	select {
	case err := <-issued:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		close(st.release)
		t.Fatal("Issue waited for a reload that was waiting on the store")
	}

	c.add(time.Second) // a later key id
	if err := s.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	rotated := s.current().active
	if rotated == before {
		t.Fatalf("rotation kept key %s", before)
	}
	close(st.release)
	if err := <-verified; !errors.Is(err, authn.ErrInvalidToken) {
		t.Fatalf("verify of an unknown key: %v", err)
	}
	if got := s.current().active; got != rotated {
		t.Fatalf("the earlier reload installed key %s over the rotated %s", got, rotated)
	}
}
