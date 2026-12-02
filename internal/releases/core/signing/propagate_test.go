package signing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeEdges lists edges and answers each push with the error scripted for
// its edge, recording what every edge was sent.
type fakeEdges struct {
	edges   []fedapi.DistributionPeer
	listErr error
	fail    map[string]error

	mu   sync.Mutex
	sent map[string][]fedapi.PublicKey
}

func (f *fakeEdges) Edges(context.Context) ([]fedapi.DistributionPeer, error) {
	return f.edges, f.listErr
}

func (f *fakeEdges) Edge(context.Context, string) (fedapi.DistributionPeer, error) {
	return fedapi.DistributionPeer{}, kernel.ErrNotFound
}

func (f *fakeEdges) Self(context.Context) (fedapi.DistributionPeer, error) {
	return fedapi.DistributionPeer{}, nil
}

func (f *fakeEdges) Push(_ context.Context, id string, keys []fedapi.PublicKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent == nil {
		f.sent = map[string][]fedapi.PublicKey{}
	}
	f.sent[id] = append(f.sent[id], keys...)
	return f.fail[id]
}

func edge(id, name string) fedapi.DistributionPeer {
	return fedapi.DistributionPeer{InstanceID: id, SiteName: name, EdgeRole: true}
}

// keyStore is an access key store holding locked keys a and b.
func keyStore(t *testing.T) (accessapi.BundleSigningKeys, pgpKey) {
	t.Helper()
	k := newPGPKey(t, packet.PubKeyAlgoEdDSA, "edge secret")
	store := accesstest.New(t).API().BundleSigningKeys
	for _, alias := range []string{"a", "b"} {
		if _, err := store.Add(t.Context(), accessapi.BundleSigningKey{
			Alias: alias, PublicKey: k.public, PrivateKey: k.private, Passphrase: k.passphrase,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return store, k
}

// TestUnitEdgePropagatorStatus: every edge receives the selected public
// keys in one push, and the status aggregates them: SUCCESS when all took
// them, PARTIAL_SUCCESS when some did, FAILURE when none did. The message
// names each failed edge and its reason class and never a key; a
// conflict, a refusal and an unreachable edge each say which. A peer that
// did not report edge_role gets nothing.
func TestUnitEdgePropagatorStatus(t *testing.T) {
	store, k := keyStore(t)
	ctx := t.Context()
	all := []fedapi.DistributionPeer{
		edge("e1", "lisbon"), edge("e2", "porto"), edge("e3", "faro"),
		{InstanceID: "src", SiteName: "source"},
	}
	var logs bytes.Buffer
	for _, tc := range []struct {
		name    string
		fail    map[string]error
		status  string
		message string
	}{
		{"all", nil, StatusSuccess, ""},
		{
			"conflict",
			map[string]error{"e2": fmt.Errorf("push: %w: peer answered 409", fedapi.ErrPeerConflict)},
			StatusPartialSuccess,
			"propagation failed on 1 of 3 edges: porto (conflict: the edge trusts another key under the alias)",
		},
		{
			"none",
			map[string]error{
				"e1": fmt.Errorf("push: %w: dial tcp 10.0.0.1:443: refused", fedapi.ErrPeerUnreachable),
				"e2": fmt.Errorf("push: %w: peer answered 403", fedapi.ErrPeerRefused),
				"e3": fmt.Errorf("edge e3: %w", kernel.ErrNotFound),
			},
			StatusFailure,
			"propagation failed on 3 of 3 edges: lisbon (unreachable), porto (refused), faro (no longer an edge)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeEdges{edges: all, fail: tc.fail}
			p := EdgePropagator{Keys: store, Edges: f, Push: f, Log: slog.New(slog.NewTextHandler(&logs, nil))}
			r, err := p.Propagate(ctx, []string{"b", "missing", "a", "b"})
			if err != nil || r.Status != tc.status || r.Message != tc.message {
				t.Fatalf("report = %+v, %v", r, err)
			}
			if len(r.Details) != 6 || r.Details[0] != (ReportDetail{JPDID: "e1", Name: "lisbon", KeyAlias: "b", Status: statusOf(tc.fail, "e1")}) ||
				r.Details[3] != (ReportDetail{JPDID: "e2", Name: "porto", KeyAlias: "a", Status: statusOf(tc.fail, "e2")}) {
				t.Fatalf("details = %+v", r.Details)
			}
			if _, ok := f.sent["src"]; ok || len(f.sent) != 3 {
				t.Fatalf("sent to %v", f.sent)
			}
			for id, keys := range f.sent {
				if !slices.Equal(keys, []fedapi.PublicKey{{Alias: "b", PublicKey: k.public}, {Alias: "a", PublicKey: k.public}}) {
					t.Fatalf("%s got %+v", id, keys)
				}
			}
			for _, secret := range []string{k.private, k.passphrase, "10.0.0.1", "PRIVATE"} {
				if strings.Contains(fmt.Sprint(r), secret) {
					t.Fatalf("the report carries %.30q", secret)
				}
			}
		})
	}
	// The cause reaches the log, the key does not.
	if !strings.Contains(logs.String(), "10.0.0.1") || strings.Contains(logs.String(), "PRIVATE") ||
		strings.Contains(logs.String(), k.passphrase) {
		t.Fatalf("log = %s", logs.String())
	}
}

func statusOf(fail map[string]error, id string) string {
	if fail[id] != nil {
		return StatusFailure
	}
	return StatusSuccess
}

// TestUnitEdgePropagatorNothingToSend: no key to send is
// NO_GPG_KEY_TO_PROPAGATE, and no edge (none listed, or no listing or push
// at all) is FAILURE with no detail. A listing or key read that fails is
// an error.
func TestUnitEdgePropagatorNothingToSend(t *testing.T) {
	store, _ := keyStore(t)
	ctx := t.Context()
	f := &fakeEdges{edges: []fedapi.DistributionPeer{edge("e1", "lisbon")}}
	for name, p := range map[string]EdgePropagator{
		"unknown alias": {Keys: store, Edges: f, Push: f},
		"no key store":  {Edges: f, Push: f},
	} {
		if r, err := p.Propagate(ctx, []string{"missing"}); err != nil || r.Status != StatusNoKey || r.Message != MessageNoKey || r.Details != nil {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	for name, p := range map[string]EdgePropagator{
		"no edge":    {Keys: store, Edges: &fakeEdges{}, Push: f},
		"no listing": {Keys: store, Push: f},
		"no push":    {Keys: store, Edges: f},
	} {
		if r, err := p.Propagate(ctx, []string{"a"}); err != nil || r.Status != StatusFailure || r.Message != MessageNoEdge || len(r.Details) != 0 {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	cause := errors.New("store down")
	if _, err := (EdgePropagator{Keys: store, Edges: &fakeEdges{listErr: cause}, Push: f}).Propagate(ctx, []string{"a"}); !errors.Is(err, cause) {
		t.Errorf("listing fault = %v", err)
	}
	if _, err := (EdgePropagator{Keys: getFails{store}, Edges: f, Push: f}).Propagate(ctx, []string{"a"}); !errors.Is(err, errGet) {
		t.Errorf("key read fault = %v", err)
	}
}

var errGet = errors.New("key table unreadable")

type getFails struct{ accessapi.BundleSigningKeys }

func (getFails) Get(context.Context, string) (accessapi.BundleSigningKey, error) {
	return accessapi.BundleSigningKey{}, errGet
}

// TestUnitKeysPropagate: an alias selects one key and all=true every key,
// all winning over an alias; an unknown alias, no alias and no key at all
// answer NO_GPG_KEY_TO_PROPAGATE without calling the propagator. A list
// fault is an error.
func TestUnitKeysPropagate(t *testing.T) {
	store, _ := keyStore(t)
	ctx := t.Context()
	asked := &scriptedPropagator{report: Report{Status: StatusSuccess}}
	s := Keys{Store: store, Propagator: asked}
	if r, err := s.Propagate(ctx, "a", false); err != nil || r.Status != StatusSuccess || !slices.Equal(asked.aliases, []string{"a"}) {
		t.Fatalf("alias = %+v, %v, asked %v", r, err, asked.aliases)
	}
	asked.aliases = nil
	if _, err := s.Propagate(ctx, "a", true); err != nil || !slices.Equal(asked.aliases, []string{"a", "b"}) {
		t.Fatalf("all asked %v, %v", asked.aliases, err)
	}
	asked.aliases = nil
	if r, err := s.Propagate(ctx, "", false); err != nil || r.Status != StatusNoKey || asked.aliases != nil {
		t.Fatalf("no alias = %+v, %v", r, err)
	}
	empty := Keys{Store: accesstest.New(t).API().BundleSigningKeys, Propagator: asked}
	if r, err := empty.Propagate(ctx, "", true); err != nil || r.Status != StatusNoKey || asked.aliases != nil {
		t.Fatalf("no keys = %+v, %v", r, err)
	}
	// The default propagator reads the key and finds no edge.
	if r, err := (Keys{Store: store}).Propagate(ctx, "missing", false); err != nil || r.Status != StatusNoKey {
		t.Fatalf("unknown alias = %+v, %v", r, err)
	}
	if r, err := (Keys{Store: store}).Propagate(ctx, "a", false); err != nil || r.Status != StatusFailure || r.Message != MessageNoEdge {
		t.Fatalf("no edge = %+v, %v", r, err)
	}
	if _, err := (Keys{Store: listFails{store}}).Propagate(ctx, "", true); !errors.Is(err, errGet) {
		t.Fatalf("list fault = %v", err)
	}
}

type listFails struct{ accessapi.BundleSigningKeys }

func (listFails) List(context.Context) ([]accessapi.BundleSigningKey, error) { return nil, errGet }
