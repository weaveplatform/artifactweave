package pairing_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// keyring stands in for the access module's token keys: own is what the
// instance shares, imported what it holds from each peer. A key with an
// empty kid is one the access module would refuse.
type keyring struct {
	mu       sync.Mutex
	own      []accessapi.TokenKey
	imported map[string][]accessapi.TokenKey
	fail     error
}

func newKeyring(kid string) *keyring {
	return &keyring{
		own:      []accessapi.TokenKey{{Kid: kid, PublicKey: "pem-" + kid}},
		imported: map[string][]accessapi.TokenKey{},
	}
}

func (k *keyring) Shared(context.Context) ([]accessapi.TokenKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.own), k.fail
}

func (k *keyring) Import(_ context.Context, peer string, keys []accessapi.TokenKey) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil {
		return k.fail
	}
	for _, key := range keys {
		if key.Kid == "" {
			return fmt.Errorf("bad kid: %w", kernel.ErrInvalid)
		}
	}
	k.imported[peer] = slices.Clone(keys)
	return nil
}

func (k *keyring) Drop(_ context.Context, peer string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.imported, peer)
	return k.fail
}

func (k *keyring) from(peer string) []accessapi.TokenKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.imported[peer]
}

// withKeys gives nd a keyring sharing the single key kid.
func withKeys(nd *node, kid string) *keyring {
	k := newKeyring(kid)
	nd.svc.Keys = k
	return k
}

func kids(keys []accessapi.TokenKey) string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Kid)
	}
	return fmt.Sprint(out)
}

// TestUnitPairAccessFederationSharesKeys: an access-federation pairing
// leaves each instance holding the other's token keys, and cancelling it
// drops them on both sides; platform-federation pairs without keys.
func TestUnitPairAccessFederationSharesKeys(t *testing.T) {
	net := newNetwork()
	a, b := net.add(t, "https://a.example.com"), net.add(t, "https://b.example.com")
	ak, bk := withKeys(a, "ka"), withKeys(b, "kb")
	aid, bid := a.store.identity().InstanceID, b.store.identity().InstanceID

	pair(t, a, b, model.UsePlatformFederation)
	if len(ak.imported)+len(bk.imported) != 0 {
		t.Fatal("platform-federation exchanged token keys")
	}
	pair(t, a, b, model.UseAccessFederation)
	if kids(ak.from(bid)) != "[kb]" || kids(bk.from(aid)) != "[ka]" {
		t.Fatalf("a holds %v, b holds %v", ak.imported, bk.imported)
	}
	for _, nd := range []*node{a, b} {
		got := nd.store.peers(t)
		if len(got) != 1 || fmt.Sprint(got[0].UseCases) != "[access-federation platform-federation]" {
			t.Fatalf("%s records %+v", nd.base, got)
		}
	}

	if err := b.svc.Unpair(t.Context(), model.UseAccessFederation, a.base, false); err != nil {
		t.Fatal(err)
	}
	if ak.from(bid) != nil || bk.from(aid) != nil {
		t.Fatalf("keys survive the unpair: a %v, b %v", ak.imported, bk.imported)
	}
	// The platform-federation trust stays.
	if got := must(a.svc.Pairings(t.Context(), model.UsePlatformFederation)); fmt.Sprint(got) != "["+b.base+"]" {
		t.Fatalf("platform-federation pairings %v", got)
	}
}

// TestUnitAccessFederationRefusals: an older minor version, missing or
// refused keys, and an instance without a token service are refused, and
// leave no trust behind.
func TestUnitAccessFederationRefusals(t *testing.T) {
	setup := func(t *testing.T) (*network, *node, *node, *keyring, *keyring) {
		net := newNetwork()
		a, b := net.add(t, "https://a.example.com"), net.add(t, "https://b.example.com")
		return net, a, b, withKeys(a, "ka"), withKeys(b, "kb")
	}
	request := func(t *testing.T, a, b *node, use model.UseCase, version string) pairing.Request {
		tok := must(pairing.Parse(must(a.svc.Issue(t.Context(), use, a.base))))
		bid := b.store.identity()
		return pairing.Request{
			Nonce: tok.Nonce, InstanceID: bid.InstanceID, BaseURL: b.base, PublicKey: bid.PublicKey,
			ProtocolVersion: version, TokenKeys: []accessapi.TokenKey{{Kid: "kb", PublicKey: "pem-kb"}},
		}
	}
	noTrust := func(t *testing.T, nodes ...*node) {
		t.Helper()
		for _, nd := range nodes {
			if got := nd.store.peers(t); len(got) != 0 {
				t.Fatalf("%s kept %+v", nd.base, got)
			}
		}
	}

	t.Run("redeemer on 1.0", func(t *testing.T) {
		_, a, b, ak, _ := setup(t)
		for _, use := range []model.UseCase{model.UseAccessFederation, model.UsePlatformFederation} {
			req := request(t, a, b, use, "1.0")
			if _, err := a.svc.Accept(t.Context(), req, a.base); !errors.Is(err, pairing.ErrMinorVersion) ||
				!errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("%s from 1.0: %v", use, err)
			}
			for _, p := range a.store.peers(t) {
				if p.Has(use) {
					t.Fatalf("a refused %s redeem granted it", use)
				}
			}
			// The nonce was not spent: the same token pairs once the
			// redeemer speaks 1.1.
			req.ProtocolVersion = "1.1"
			if _, err := a.svc.Accept(t.Context(), req, a.base); err != nil {
				t.Fatalf("%s from 1.1 after a refusal: %v", use, err)
			}
		}
		if len(ak.imported) != 1 {
			t.Fatalf("a holds %v", ak.imported)
		}
		// federated-repo/* pairs with a 1.0 redeemer as before.
		if _, err := a.svc.Accept(t.Context(), request(t, a, b, model.UseFederatedRepo, "1.0"), a.base); err != nil {
			t.Fatalf("federated-repo/* from 1.0: %v", err)
		}
	})

	t.Run("issuer on 1.0", func(t *testing.T) {
		net, a, b, _, _ := setup(t)
		net.answer = func(ans pairing.Answer) pairing.Answer { ans.ProtocolVersion = "1.0"; return ans }
		tok := must(a.svc.Issue(t.Context(), model.UseAccessFederation, a.base))
		refusal(t, b.svc.Redeem(t.Context(), model.UseAccessFederation, tok, b.base),
			"The issuing instance speaks peer protocol 1.0, which cannot pair access-federation")
		noTrust(t, a, b)
	})

	t.Run("redeemer without keys", func(t *testing.T) {
		_, a, b, _, _ := setup(t)
		req := request(t, a, b, model.UseAccessFederation, "1.1")
		req.TokenKeys = nil
		if _, err := a.svc.Accept(t.Context(), req, a.base); !errors.Is(err, pairing.ErrInvalidTokenKeys) {
			t.Fatalf("no keys: %v", err)
		}
		req.TokenKeys = []accessapi.TokenKey{{PublicKey: "pem"}}
		if _, err := a.svc.Accept(t.Context(), req, a.base); !errors.Is(err, pairing.ErrInvalidTokenKeys) {
			t.Fatalf("refused keys: %v", err)
		}
		noTrust(t, a)
	})

	t.Run("issuer without keys", func(t *testing.T) {
		net, a, b, _, bk := setup(t)
		net.answer = func(ans pairing.Answer) pairing.Answer { ans.TokenKeys = nil; return ans }
		tok := must(a.svc.Issue(t.Context(), model.UseAccessFederation, a.base))
		refusal(t, b.svc.Redeem(t.Context(), model.UseAccessFederation, tok, b.base),
			"The issuing instance did not share valid token keys")
		noTrust(t, a, b)
		if len(bk.imported) != 0 {
			t.Fatalf("b imported %v", bk.imported)
		}
	})

	t.Run("no token service", func(t *testing.T) {
		_, a, b, _, _ := setup(t)
		b.svc.Keys = nil
		tok := must(a.svc.Issue(t.Context(), model.UseAccessFederation, a.base))
		if err := b.svc.Redeem(t.Context(), model.UseAccessFederation, tok, b.base); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("redeemer without keys: %v", err)
		}
		a.svc.Keys = nil
		if _, err := a.svc.Accept(t.Context(), request(t, a, b, model.UseAccessFederation, "1.1"), a.base); !errors.Is(err, kernel.ErrStore) {
			t.Fatalf("issuer without keys: %v", err)
		}
		noTrust(t, a, b)
	})
}

// sent records the key sets a KeyRemote delivered, by peer base URL.
type sent struct {
	mu   sync.Mutex
	got  map[string]string
	fail map[string]bool
}

func (s *sent) ShareTokenKeys(_ context.Context, p model.Peer, keys []accessapi.TokenKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail[p.BaseURL] {
		return pairing.ErrUnreachable
	}
	s.got[p.BaseURL] = kids(keys)
	return nil
}

// TestUnitShareTokenKeys: a re-share reaches every reachable
// access-federation peer and no other, a failed peer fails the share so the
// queue retries it, and only an access-federation peer's keys are taken.
func TestUnitShareTokenKeys(t *testing.T) {
	net := newNetwork()
	a := net.add(t, "https://a.example.com")
	b, c, d := net.add(t, "https://b.example.com"), net.add(t, "https://c.example.com"), net.add(t, "https://d.example.com")
	ak := withKeys(a, "ka")
	withKeys(b, "kb")
	withKeys(c, "kc")
	pair(t, a, b, model.UseAccessFederation)
	pair(t, a, c, model.UseAccessFederation)
	pair(t, a, d, model.UseFederatedRepo)
	// c can reach a but not the other way round: a never pushes to it.
	cid := c.store.identity().InstanceID
	rec := must(a.store.Peers().Get(t.Context(), cid))
	rec.Delivery = model.DeliveryPulled
	if err := a.store.Peers().Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}

	if err := a.svc.ShareTokenKeys(t.Context()); err != nil {
		t.Fatalf("without a transport: %v", err)
	}
	out := &sent{got: map[string]string{}, fail: map[string]bool{}}
	a.svc.KeyRemote = out
	ak.own = append(ak.own, accessapi.TokenKey{Kid: "ka2", PublicKey: "pem-ka2"})
	if err := a.svc.ShareTokenKeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out.got) != "map["+b.base+":[ka ka2]]" {
		t.Fatalf("shared %v", out.got)
	}
	out.fail[b.base] = true
	if err := a.svc.ShareTokenKeys(t.Context()); !errors.Is(err, pairing.ErrUnreachable) {
		t.Fatalf("an unreachable peer: %v", err)
	}
	ak.fail = errors.New("store down")
	if err := a.svc.ShareTokenKeys(t.Context()); err == nil {
		t.Fatal("a share without keys to send succeeded")
	}
	ak.fail = nil

	// Receiving: only an access-federation caller's keys are taken.
	aid := a.store.identity().InstanceID
	bk := b.svc.Keys.(*keyring)
	caller := must(b.store.Peers().Get(t.Context(), aid))
	if err := b.svc.ReceiveTokenKeys(t.Context(), caller, ak.own); err != nil || kids(bk.from(aid)) != "[ka ka2]" {
		t.Fatalf("receive: %v, holds %v", err, bk.imported)
	}
	if err := b.svc.ReceiveTokenKeys(t.Context(), caller, []accessapi.TokenKey{{}}); !errors.Is(err, pairing.ErrInvalidTokenKeys) {
		t.Fatalf("refused keys: %v", err)
	}
	stranger := must(d.store.Peers().Get(t.Context(), aid))
	d.svc.Keys = newKeyring("kd")
	if err := d.svc.ReceiveTokenKeys(t.Context(), stranger, ak.own); !errors.Is(err, pairing.ErrNotAccessPeer) ||
		!errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a federated-repo peer's keys: %v", err)
	}
}
