package pairing_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// followerToken is a platform-federation pairing token issued by n.
func followerToken(t *testing.T, n *node) string {
	t.Helper()
	return must(n.svc.Issue(t.Context(), model.UsePlatformFederation, n.base))
}

// peerOf is n's record of other; ok is false when there is none.
func peerOf(t *testing.T, n, other *node) (model.Peer, bool) {
	t.Helper()
	p, err := n.store.Peers().Get(t.Context(), other.store.identity().InstanceID)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Peer{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return p, true
}

// TestUnitAddFollower: a follower added with a fresh token is recorded on
// the controller under its id and records the controller without one; a
// replayed, expired or foreign token is refused, and so are a taken id,
// checked before the token is spent, and an instance that already
// follows.
func TestUnitAddFollower(t *testing.T) {
	net := newNetwork()
	c := net.add(t, "https://controller.example.com")
	f1, f2 := net.add(t, "https://f1.example.com"), net.add(t, "https://f2.example.com")
	ctx := t.Context()

	tok := followerToken(t, f1)
	if err := c.svc.AddFollower(ctx, "one", f1.base+"/", tok, c.base); err != nil {
		t.Fatal(err)
	}
	got, ok := peerOf(t, c, f1)
	if !ok || got.FollowerID != "one" || !got.Has(model.UsePlatformFederation) || got.BaseURL != f1.base {
		t.Fatalf("the controller's record of the follower: %+v", got)
	}
	back, ok := peerOf(t, f1, c)
	if !ok || back.FollowerID != "" || !back.Has(model.UsePlatformFederation) {
		t.Fatalf("the follower's record of the controller: %+v", back)
	}

	refusal(t, c.svc.AddFollower(ctx, "again", f1.base, tok, c.base), "The pairing token was already used")

	// A taken id is refused before f2's token is spent: f2 is never called
	// and the token still adds it under a free id.
	tok2 := followerToken(t, f2)
	calls := len(net.calls)
	if err := c.svc.AddFollower(ctx, "one", f2.base, tok2, c.base); !errors.Is(err, pairing.ErrFollowerExists) {
		t.Fatalf("a taken id: %v", err)
	}
	if len(net.calls) != calls {
		t.Fatalf("a taken id reached the follower: %v", net.calls[calls:])
	}
	if err := c.svc.AddFollower(ctx, "two", f2.base, tok2, c.base); err != nil {
		t.Fatal(err)
	}

	// f1 already follows: the refusal leaves both sides' trust as it was.
	if err := c.svc.AddFollower(ctx, "uno", f1.base, followerToken(t, f1), c.base); !errors.Is(err, pairing.ErrAlreadyFollower) {
		t.Fatalf("an instance that already follows: %v", err)
	}
	if p, _ := peerOf(t, c, f1); p.FollowerID != "one" {
		t.Errorf("the refused id replaced the follower's: %+v", p)
	}
	if p, ok := peerOf(t, f1, c); !ok || !p.Has(model.UsePlatformFederation) {
		t.Errorf("the refusal took the follower's trust away: %+v", p)
	}

	// The follower is called at the URL the administrator gives.
	refusal(t, c.svc.AddFollower(ctx, "three", "https://nowhere.example.com", followerToken(t, f1), c.base),
		"Error exchanging token due to network failure")

	expired := followerToken(t, f1)
	*c.clock = c.clock.Add(model.PairingTokenTTL)
	refusal(t, c.svc.AddFollower(ctx, "late", f1.base, expired, c.base), "Attempt to pair instances with an expired token")
	other := must(f1.svc.Issue(ctx, model.UseFederatedRepo, f1.base))
	refusal(t, c.svc.AddFollower(ctx, "other", f1.base, other, c.base), "The pairing token was issued for use case federated-repo/*")
	refusal(t, c.svc.AddFollower(ctx, "x", f1.base, "not-a-token", c.base), "The pairing token is malformed")

	for _, bad := range []struct{ id, url, reason string }{
		{"", f1.base, "id is required"},
		{"a/b", f1.base, "id must be at most 255 characters, without '/', control characters or surrounding spaces"},
		{" a", f1.base, "id must be at most 255 characters, without '/', control characters or surrounding spaces"},
		{"a\x00", f1.base, "id must be at most 255 characters, without '/', control characters or surrounding spaces"},
		{string(make([]byte, 256)), f1.base, "id must be at most 255 characters, without '/', control characters or surrounding spaces"},
		{"a", "f1.example.com", "pair the instances using a verified HTTPS peer URL"},
		{"a", "https://", "pair the instances using a verified HTTPS peer URL"},
		{"a", "https://bad host/%zz", "pair the instances using a verified HTTPS peer URL"},
	} {
		refusal(t, c.svc.AddFollower(ctx, bad.id, bad.url, "t", c.base), bad.reason)
	}
}

// TestUnitAddFollowerRaces: an id taken, or a follower removed, while the
// follower is called leaves no trust on either side.
func TestUnitAddFollowerRaces(t *testing.T) {
	net := newNetwork()
	c := net.add(t, "https://controller.example.com")
	f1, f2 := net.add(t, "https://f1.example.com"), net.add(t, "https://f2.example.com")
	ctx := t.Context()
	if err := c.svc.AddFollower(ctx, "one", f1.base, followerToken(t, f1), c.base); err != nil {
		t.Fatal(err)
	}

	// Another add takes "two" while f2 answers this one.
	net.answer = func(a pairing.Answer) pairing.Answer {
		net.answer = nil
		taken := must(c.store.Peers().Get(context.Background(), f1.store.identity().InstanceID))
		taken.FollowerID = "two"
		if err := c.store.Peers().Put(context.Background(), taken); err != nil {
			t.Error(err)
		}
		return a
	}
	if err := c.svc.AddFollower(ctx, "two", f2.base, followerToken(t, f2), c.base); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("an id taken meanwhile: %v", err)
	}
	if _, ok := peerOf(t, c, f2); ok {
		t.Error("the controller recorded a follower whose id was taken")
	}
	if _, ok := peerOf(t, f2, c); ok {
		t.Error("the follower kept a record of a refused controller")
	}

	// "two" (f1) is removed while f1 answers its update.
	net.answer = func(a pairing.Answer) pairing.Answer {
		net.answer = nil
		if err := c.store.Peers().Delete(context.Background(), f1.store.identity().InstanceID); err != nil {
			t.Error(err)
		}
		return a
	}
	if err := c.svc.UpdateFollower(ctx, "two", f1.base, followerToken(t, f1), c.base); !errors.Is(err, pairing.ErrNoFollower) {
		t.Fatalf("a follower removed meanwhile: %v", err)
	}
	if _, ok := peerOf(t, c, f1); ok {
		t.Error("an update recorded a removed follower again")
	}
	if _, ok := peerOf(t, f1, c); ok {
		t.Error("the removed follower kept its record of the controller")
	}
}

// TestUnitUpdateFollower: an update moves the follower to the URL given and
// renews its trust with a fresh token from the same instance; a token from
// another instance is refused before it is spent, and an unknown id is
// ErrNoFollower.
func TestUnitUpdateFollower(t *testing.T) {
	net := newNetwork()
	c := net.add(t, "https://controller.example.com")
	f1, f2 := net.add(t, "https://f1.example.com"), net.add(t, "https://f2.example.com")
	ctx := t.Context()
	if err := c.svc.AddFollower(ctx, "one", f1.base, followerToken(t, f1), c.base); err != nil {
		t.Fatal(err)
	}
	moved := "https://f1-moved.example.com"
	net.nodes[moved] = f1
	if err := c.svc.UpdateFollower(ctx, "one", moved+"/artifactory/", followerToken(t, f1), c.base); err != nil {
		t.Fatal(err)
	}
	if p, _ := peerOf(t, c, f1); p.BaseURL != moved || p.FollowerID != "one" ||
		!slices.Equal(p.UseCases, []model.UseCase{model.UsePlatformFederation}) {
		t.Fatalf("the moved follower: %+v", p)
	}

	foreign := followerToken(t, f2)
	refusal(t, c.svc.UpdateFollower(ctx, "one", f2.base, foreign, c.base),
		"The pairing token was issued by an instance other than follower one")
	if err := c.svc.AddFollower(ctx, "two", f2.base, foreign, c.base); err != nil {
		t.Fatalf("the refused update spent the token: %v", err)
	}
	refusal(t, c.svc.UpdateFollower(ctx, "one", moved, "not-a-token", c.base), "The pairing token is malformed")
	refusal(t, c.svc.UpdateFollower(ctx, "one", "ftp://f1.example.com", followerToken(t, f1), c.base),
		"pair the instances using a verified HTTPS peer URL")
	if err := c.svc.UpdateFollower(ctx, "none", f1.base, followerToken(t, f1), c.base); !errors.Is(err, pairing.ErrNoFollower) {
		t.Fatalf("an unknown follower: %v", err)
	}
}

// TestUnitRemoveFollower: removing a follower ends its platform-federation
// trust on both sides and nothing else; a follower paired for nothing else
// is forgotten, and one that cannot be told is removed all the same.
func TestUnitRemoveFollower(t *testing.T) {
	net := newNetwork()
	c := net.add(t, "https://controller.example.com")
	f1, f2 := net.add(t, "https://f1.example.com"), net.add(t, "https://f2.example.com")
	ctx := t.Context()
	for id, f := range map[string]*node{"one": f1, "two": f2} {
		if err := c.svc.AddFollower(ctx, id, f.base, followerToken(t, f), c.base); err != nil {
			t.Fatal(err)
		}
	}
	pair(t, f1, c, model.UseFederatedRepo)

	if err := c.svc.RemoveFollower(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if p, ok := peerOf(t, c, f1); !ok || p.FollowerID != "" ||
		!slices.Equal(p.UseCases, []model.UseCase{model.UseFederatedRepo}) {
		t.Fatalf("the controller's record after the removal: %+v", p)
	}
	if p, ok := peerOf(t, f1, c); !ok || !slices.Equal(p.UseCases, []model.UseCase{model.UseFederatedRepo}) {
		t.Fatalf("the follower's record after the removal: %+v", p)
	}
	if err := c.svc.RemoveFollower(ctx, "one"); !errors.Is(err, pairing.ErrNoFollower) {
		t.Fatalf("a removed follower: %v", err)
	}
	// The id is free again.
	if err := c.svc.AddFollower(ctx, "one", f1.base, followerToken(t, f1), c.base); err != nil {
		t.Fatal(err)
	}

	net.down[f2.base] = true
	if err := c.svc.RemoveFollower(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	if _, ok := peerOf(t, c, f2); ok {
		t.Error("a follower paired for nothing else is still recorded")
	}

	// A follower whose answer does not verify is removed and shows
	// UNAUTHORIZED for what it is still paired for.
	unverified := *c.svc
	unverified.Remote = failingRemote{err: pairing.ErrUnverified}
	if err := unverified.RemoveFollower(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if p, _ := peerOf(t, c, f1); p.Status != model.PeerUnauthorized || p.Has(model.UsePlatformFederation) {
		t.Errorf("after an unverified removal: %+v", p)
	}
	if err := c.svc.AddFollower(ctx, "one", f1.base, followerToken(t, f1), c.base); err != nil {
		t.Fatal(err)
	}
	local := *c.svc
	local.Remote = nil
	if err := local.RemoveFollower(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if p, _ := peerOf(t, c, f1); p.Has(model.UsePlatformFederation) {
		t.Errorf("a removal without a transport kept the trust: %+v", p)
	}
}

// TestUnitFollowerRefusals: a caller who is not an administrator is refused
// before anything else, and a store failure is the store's error.
func TestUnitFollowerRefusals(t *testing.T) {
	net := newNetwork()
	c, f := net.add(t, "https://controller.example.com"), net.add(t, "https://f.example.com")
	ctx := t.Context()
	refused := *c.svc
	refused.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	for i, err := range []error{
		refused.AddFollower(ctx, "", "", "", c.base),
		refused.UpdateFollower(ctx, "", "", "", c.base),
		refused.RemoveFollower(ctx, "one"),
	} {
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	faulty := *c.svc
	faulty.Store = faultStore{c.store, map[string]bool{"List": true}}
	for i, err := range []error{
		faulty.AddFollower(ctx, "one", f.base, followerToken(t, f), c.base),
		faulty.UpdateFollower(ctx, "one", f.base, followerToken(t, f), c.base),
		faulty.RemoveFollower(ctx, "one"),
	} {
		if !errors.Is(err, kernel.ErrStore) {
			t.Errorf("store call %d: %v", i, err)
		}
	}
	if len(net.calls) != 0 {
		t.Errorf("refused calls reached the follower: %v", net.calls)
	}
}
