package peer_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
)

// trustedStore stands in for the access module's trusted keys: alias to
// key text.
type trustedStore struct {
	mu   sync.Mutex
	keys map[string]string
}

func (s *trustedStore) Ensure(_ context.Context, alias, key string) (accessapi.TrustedKey, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.keys[alias]; ok {
		if existing != key {
			return accessapi.TrustedKey{}, false, fmt.Errorf("alias %q: %w", alias, kernel.ErrConflict)
		}
		return accessapi.TrustedKey{Alias: alias}, false, nil
	}
	s.keys[alias] = key
	return accessapi.TrustedKey{Alias: alias}, true, nil
}

// bodies records the body of every PUT /trusted-keys a node receives.
func bodies(t *testing.T, n *instanceNode) *[]string {
	t.Helper()
	var (
		mu  sync.Mutex
		got []string
	)
	inner := n.srv.Config.Handler
	n.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/trusted-keys") {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			mu.Lock()
			got = append(got, string(b))
			mu.Unlock()
		}
		inner.ServeHTTP(w, r)
	})
	return &got
}

// TestUnitTrustedKeysOverSignedTransport pairs a source and an edge for
// distribution through their signed peer APIs. The source's push lands in
// the edge's trusted keys, a repeat is a success, and another key under a
// trusted alias comes back as a signed 409 the source reads as a conflict.
// The body on the wire holds aliases and public keys alone. A peer holding
// only federated-repo/* is refused with a signed 403.
func TestUnitTrustedKeysOverSignedTransport(t *testing.T) {
	src, edge, other := newNode(t), newNode(t), newNode(t)
	connect(t, src, edge, other)
	trust := &trustedStore{keys: map[string]string{}}
	edge.svc.TrustedKeys = trust
	other.svc.TrustedKeys = &trustedStore{keys: map[string]string{}}
	wire := bodies(t, edge)
	edge.svc.Site = model.DistributionSite{EdgeRole: true, SiteName: "edge-pt"}
	tok, err := src.svc.Issue(t.Context(), model.UseDistribution, src.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.svc.Redeem(t.Context(), model.UseDistribution, tok, edge.srv.URL); err != nil {
		t.Fatal(err)
	}
	tok, err = src.svc.Issue(t.Context(), model.UseFederatedRepo, src.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.svc.Redeem(t.Context(), model.UseFederatedRepo, tok, other.srv.URL); err != nil {
		t.Fatal(err)
	}
	src.svc.TrustedKeyRemote = src.remote
	edgeID, otherID := edge.id(t).InstanceID, other.id(t).InstanceID

	keys := []api.PublicKey{{Alias: "rb", PublicKey: "public-rb"}, {Alias: "rb2", PublicKey: "public-rb2"}}
	for range 2 {
		if err := src.svc.PushTrustedKeys(t.Context(), edgeID, keys); err != nil {
			t.Fatal(err)
		}
	}
	if len(trust.keys) != 2 || trust.keys["rb"] != "public-rb" {
		t.Fatalf("edge trusts %v", trust.keys)
	}
	want := `{"keys":[{"alias":"rb","public_key":"public-rb"},{"alias":"rb2","public_key":"public-rb2"}]}`
	if len(*wire) != 2 || strings.TrimSpace((*wire)[0]) != want {
		t.Fatalf("on the wire: %q", *wire)
	}

	err = src.svc.PushTrustedKeys(t.Context(), edgeID, []api.PublicKey{{Alias: "rb", PublicKey: "public-other"}})
	if !errors.Is(err, api.ErrPeerConflict) {
		t.Fatalf("conflict = %v", err)
	}
	if trust.keys["rb"] != "public-rb" {
		t.Fatal("the edge's key changed")
	}

	// The federated-repo/* peer: the source holds no distribution with it,
	// so a push is refused before any call; sent anyway, the peer
	// answers a signed 403.
	if err := src.svc.PushTrustedKeys(t.Context(), otherID, keys); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("push to a federated-repo peer = %v", err)
	}
	var record model.Peer
	for _, p := range src.peers(t) {
		if p.InstanceID == otherID {
			record = p
		}
	}
	var status *pairing.StatusError
	if err := src.remote.ShareTrustedKeys(t.Context(), record, keys); !errors.As(err, &status) || status.Status != 403 {
		t.Fatalf("federated-repo peer = %v", err)
	}
	if err := src.remote.ShareTrustedKeys(t.Context(), model.Peer{BaseURL: "ftp://peer.example"}, keys); !errors.Is(err, pairing.ErrUnreachable) {
		t.Fatalf("an unusable base URL: %v", err)
	}
}

// fakeTrust is the receiving side with a fixed answer.
type fakeTrust struct{ err error }

func (f fakeTrust) ReceiveTrustedKeys(context.Context, model.Peer, []api.PublicKey) error {
	return f.err
}

// TestUnitTrustedKeyServerRefusals: an unsigned caller is 401, a missing
// body 400; the service's refusals map to 403, 409 naming the alias and
// 400; a store fault passes to the 500 handler.
func TestUnitTrustedKeyServerRefusals(t *testing.T) {
	signed := corepeer.WithCaller(t.Context(), model.Peer{InstanceID: "jfrt@b"})
	body := &peergen.ShareTrustedKeysJSONRequestBody{Keys: []peergen.TrustedPublicKey{{Alias: "a", PublicKey: "k"}}}
	share := func(s peeradapter.PairServer, ctx context.Context, b *peergen.ShareTrustedKeysJSONRequestBody) (peergen.ShareTrustedKeysResponseObject, error) {
		return s.ShareTrustedKeys(ctx, peergen.ShareTrustedKeysRequestObject{Body: b})
	}
	s := peeradapter.PairServer{TrustedKeys: fakeTrust{}}
	if _, err := share(s, t.Context(), body); statusOf(t, err) != 401 {
		t.Errorf("no verified caller: %v", err)
	}
	if _, err := share(s, signed, nil); statusOf(t, err) != 400 {
		t.Errorf("no body: %v", err)
	}
	if ans, err := share(s, signed, body); err != nil || ans != (peergen.ShareTrustedKeys204Response{}) {
		t.Errorf("accepted: %v %v", ans, err)
	}
	for want, err := range map[int]error{
		403: pairing.ErrNotDistributionPeer,
		409: &pairing.TrustedKeyConflictError{Alias: "a"},
		400: fmt.Errorf("%w: the alias %q repeats", pairing.ErrInvalidTrustedKeys, "a"),
	} {
		_, got := share(peeradapter.PairServer{TrustedKeys: fakeTrust{err: err}}, signed, body)
		if statusOf(t, got) != want {
			t.Errorf("%v: %v, want %d", err, got, want)
		}
		if want == 409 && !strings.Contains(got.Error(), `"a"`) {
			t.Errorf("conflict names no alias: %v", got)
		}
	}
	if _, err := share(peeradapter.PairServer{TrustedKeys: fakeTrust{err: kernel.ErrStore}}, signed, body); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("store fault: %v", err)
	}
	if _, err := share(peeradapter.PairServer{}, signed, body); err == nil {
		t.Error("no trusted key service answered")
	}
}
