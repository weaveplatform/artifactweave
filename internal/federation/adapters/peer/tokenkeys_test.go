package peer_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
)

// keyring stands in for the access module's token keys.
type keyring struct {
	mu       sync.Mutex
	own      []accessapi.TokenKey
	imported map[string][]accessapi.TokenKey
}

func (k *keyring) Shared(context.Context) ([]accessapi.TokenKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.own), nil
}

func (k *keyring) Import(_ context.Context, peer string, keys []accessapi.TokenKey) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.imported[peer] = slices.Clone(keys)
	return nil
}

func (k *keyring) Drop(_ context.Context, peer string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.imported, peer)
	return nil
}

func (k *keyring) from(peer string) []accessapi.TokenKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.imported[peer]
}

var until = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

func withKeys(n *instanceNode, kid string) *keyring {
	k := &keyring{
		own:      []accessapi.TokenKey{{Kid: kid, PublicKey: "pem-" + kid, ValidUntil: until}, {Kid: kid + "2", PublicKey: "pem"}},
		imported: map[string][]accessapi.TokenKey{},
	}
	n.svc.Keys = k
	return k
}

// TestUnitAccessFederationOverSignedTransport pairs two instances for
// access-federation through their signed peer APIs: each holds the
// other's keys, validity included; a re-share replaces them, a peer
// without access-federation is refused, and the unpair drops them.
func TestUnitAccessFederationOverSignedTransport(t *testing.T) {
	a, b, c := newNode(t), newNode(t), newNode(t)
	connect(t, a, b, c)
	ak, bk := withKeys(a, "ka"), withKeys(b, "kb")
	withKeys(c, "kc")
	aid, bid := a.id(t).InstanceID, b.id(t).InstanceID
	tok, err := a.svc.Issue(t.Context(), model.UseAccessFederation, a.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.svc.Redeem(t.Context(), model.UseAccessFederation, tok, b.srv.URL); err != nil {
		t.Fatal(err)
	}
	if got := ak.from(bid); !slices.Equal(got, bk.own) {
		t.Fatalf("the issuer holds %+v", got)
	}
	if got := bk.from(aid); !slices.Equal(got, ak.own) {
		t.Fatalf("the redeemer holds %+v", got)
	}

	// A rotation on a: the new set replaces b's.
	ak.own = []accessapi.TokenKey{{Kid: "ka3", PublicKey: "pem-ka3"}}
	a.svc.KeyRemote = a.remote
	if err := a.svc.ShareTokenKeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := bk.from(aid); !slices.Equal(got, ak.own) {
		t.Fatalf("after the re-share b holds %+v", got)
	}

	// c holds federated-repo/* with a, not access-federation: its signed
	// 403 comes back as the status.
	tok, err = a.svc.Issue(t.Context(), model.UseFederatedRepo, a.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Redeem(t.Context(), model.UseFederatedRepo, tok, c.srv.URL); err != nil {
		t.Fatal(err)
	}
	var cRecord model.Peer
	for _, p := range a.peers(t) {
		if p.BaseURL == c.srv.URL {
			cRecord = p
		}
	}
	var status *pairing.StatusError
	if err := a.remote.ShareTokenKeys(t.Context(), cRecord, ak.own); !errors.As(err, &status) || status.Status != 403 {
		t.Fatalf("a peer without access-federation: %v", err)
	}
	if err := a.remote.ShareTokenKeys(t.Context(), model.Peer{BaseURL: "ftp://peer.example"}, nil); !errors.Is(err, pairing.ErrUnreachable) {
		t.Fatalf("an unusable base URL: %v", err)
	}

	if err := b.svc.Unpair(t.Context(), model.UseAccessFederation, a.srv.URL, false); err != nil {
		t.Fatal(err)
	}
	if ak.from(bid) != nil || bk.from(aid) != nil {
		t.Fatal("keys survive the unpair")
	}
}

// redeemerBody is a redeem body and the context of its verified caller.
func redeemerBody(t *testing.T) (*peergen.RedeemPairingJSONRequestBody, context.Context) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := corepeer.WithCaller(t.Context(), model.Peer{InstanceID: "jfrt@b", PublicKey: pub})
	return &peergen.RedeemPairingJSONRequestBody{
		InstanceId: "jfrt@b", PublicKey: base64.StdEncoding.EncodeToString(pub),
	}, ctx
}

// fakeKeys is the receiving side with a fixed answer.
type fakeKeys struct{ err error }

func (f fakeKeys) ReceiveTokenKeys(context.Context, model.Peer, []accessapi.TokenKey) error {
	return f.err
}

func TestUnitTokenKeyServerRefusals(t *testing.T) {
	signed := corepeer.WithCaller(t.Context(), model.Peer{InstanceID: "jfrt@b"})
	body := &peergen.ShareTokenKeysJSONRequestBody{TokenKeys: peergen.TokenKeys{{Kid: "k", PublicKey: "pem"}}}
	share := func(s peeradapter.PairServer, ctx context.Context, b *peergen.ShareTokenKeysJSONRequestBody) (peergen.ShareTokenKeysResponseObject, error) {
		return s.ShareTokenKeys(ctx, peergen.ShareTokenKeysRequestObject{Body: b})
	}
	s := peeradapter.PairServer{Keys: fakeKeys{}}
	if _, err := share(s, t.Context(), body); statusOf(t, err) != 401 {
		t.Errorf("no verified caller: %v", err)
	}
	if _, err := share(s, signed, nil); statusOf(t, err) != 400 {
		t.Errorf("no body: %v", err)
	}
	if ans, err := share(s, signed, body); err != nil || ans != (peergen.ShareTokenKeys204Response{}) {
		t.Errorf("accepted: %v %v", ans, err)
	}
	for want, err := range map[int]error{403: pairing.ErrNotAccessPeer, 400: pairing.ErrInvalidTokenKeys} {
		if _, got := share(peeradapter.PairServer{Keys: fakeKeys{err: err}}, signed, body); statusOf(t, got) != want {
			t.Errorf("%v: %v, want %d", err, got, want)
		}
	}
	if _, err := share(peeradapter.PairServer{Keys: fakeKeys{err: kernel.ErrStore}}, signed, body); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("store fault: %v", err)
	}
	if _, err := share(peeradapter.PairServer{}, signed, body); err == nil {
		t.Error("no key service answered")
	}

	// The redeem's version and key refusals are 400s that say which.
	f := &fakePairing{}
	ps := peeradapter.PairServer{Pairing: f}
	callerBody, ctx := redeemerBody(t)
	for _, err := range []error{pairing.ErrMinorVersion, pairing.ErrInvalidTokenKeys} {
		f.err = err
		if _, got := ps.RedeemPairing(ctx, peergen.RedeemPairingRequestObject{Body: callerBody}); statusOf(t, got) != 400 {
			t.Errorf("%v: %v", err, got)
		}
	}
}
