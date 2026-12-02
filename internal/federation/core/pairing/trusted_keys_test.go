package pairing_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// trustStore stands in for the access module's trusted keys: alias to
// key, a key starting "bad" refused as access refuses one that does not
// parse.
type trustStore struct {
	keys map[string]string
	fail error
}

func (s *trustStore) Ensure(_ context.Context, alias, key string) (accessapi.TrustedKey, bool, error) {
	switch existing, ok := s.keys[alias]; {
	case s.fail != nil:
		return accessapi.TrustedKey{}, false, s.fail
	case strings.HasPrefix(key, "bad"):
		return accessapi.TrustedKey{}, false, fmt.Errorf("%w: %s does not parse", kernel.ErrInvalid, key)
	case ok && existing != key:
		return accessapi.TrustedKey{}, false, fmt.Errorf("alias %q: %w", alias, kernel.ErrConflict)
	case ok:
		return accessapi.TrustedKey{Alias: alias}, false, nil
	}
	s.keys[alias] = key
	return accessapi.TrustedKey{Alias: alias}, true, nil
}

// TestUnitReceiveTrustedKeys: a distribution peer's keys are trusted, a
// repeat changes nothing; a caller without distribution, an empty, too
// long, blank or repeating list, and a key access refuses are refused by
// class, the refusals naming an alias and never a key. A conflict names
// the alias.
func TestUnitReceiveTrustedKeys(t *testing.T) {
	nd := newNetwork().add(t, "https://edge.example")
	trust := &trustStore{keys: map[string]string{"edge-own": "k0"}}
	nd.svc.TrustedKeys = trust
	ctx := t.Context()
	src := model.Peer{InstanceID: "jfrt@src", UseCases: []model.UseCase{model.UseDistribution}}
	keys := []api.PublicKey{{Alias: "a", PublicKey: "ka"}, {Alias: "b", PublicKey: "kb"}}
	for range 2 {
		if err := nd.svc.ReceiveTrustedKeys(ctx, src, keys); err != nil {
			t.Fatal(err)
		}
	}
	if len(trust.keys) != 3 || trust.keys["a"] != "ka" {
		t.Fatalf("trusted = %v", trust.keys)
	}
	fed := model.Peer{InstanceID: "jfrt@fed", UseCases: []model.UseCase{model.UseFederatedRepo}}
	if err := nd.svc.ReceiveTrustedKeys(ctx, fed, keys); !errors.Is(err, pairing.ErrNotDistributionPeer) {
		t.Fatalf("federated-repo caller = %v", err)
	}
	many := make([]api.PublicKey, api.MaxPushedKeys+1)
	for i := range many {
		many[i] = api.PublicKey{Alias: fmt.Sprint(i), PublicKey: "k"}
	}
	for name, list := range map[string][]api.PublicKey{
		"none":      nil,
		"too many":  many,
		"blank":     {{Alias: " ", PublicKey: "k"}},
		"repeat":    {{Alias: "a", PublicKey: "ka"}, {Alias: "a", PublicKey: "ka"}},
		"blank key": {{Alias: "c", PublicKey: ""}},
		"not a key": {{Alias: "c", PublicKey: "bad-secret-material"}},
	} {
		err := nd.svc.ReceiveTrustedKeys(ctx, src, list)
		if !errors.Is(err, pairing.ErrInvalidTrustedKeys) || strings.Contains(err.Error(), "secret-material") {
			t.Errorf("%s: %v", name, err)
		}
	}
	err := nd.svc.ReceiveTrustedKeys(ctx, src, []api.PublicKey{{Alias: "edge-own", PublicKey: "other"}})
	var conflict *pairing.TrustedKeyConflictError
	if !errors.As(err, &conflict) || conflict.Alias != "edge-own" || !errors.Is(err, kernel.ErrConflict) ||
		err.Error() != `the alias "edge-own" holds another key` {
		t.Fatalf("conflict = %v", err)
	}
	trust.fail = kernel.ErrStore
	if err := nd.svc.ReceiveTrustedKeys(ctx, src, keys); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("store fault = %v", err)
	}
	nd.svc.TrustedKeys = nil
	if err := nd.svc.ReceiveTrustedKeys(ctx, src, keys); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("no trusted keys = %v", err)
	}
}

// keyRemote answers every push with its error, recording the peers sent to.
type keyRemote struct {
	err  error
	sent []string
}

func (r *keyRemote) ShareTrustedKeys(_ context.Context, p model.Peer, _ []api.PublicKey) error {
	r.sent = append(r.sent, p.InstanceID)
	return r.err
}

// TestUnitPushTrustedKeys: a push goes only to a peer paired for
// distribution that this instance calls; the remote's failures map to the
// reasons a report names: unreachable, refused (a status or an unverified
// answer) and conflict (409).
func TestUnitPushTrustedKeys(t *testing.T) {
	nd := newNetwork().add(t, "https://src.example")
	ctx := t.Context()
	for _, p := range []model.Peer{
		{InstanceID: "jfrt@edge", BaseURL: "https://edge.example", UseCases: []model.UseCase{model.UseDistribution}},
		{InstanceID: "jfrt@fed", BaseURL: "https://fed.example", UseCases: []model.UseCase{model.UseFederatedRepo}},
		{InstanceID: "jfrt@pulled", BaseURL: "https://pulled.example", UseCases: []model.UseCase{model.UseDistribution}, Delivery: model.DeliveryPulled},
	} {
		if err := nd.store.Peers().Put(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	keys := []api.PublicKey{{Alias: "a", PublicKey: "ka"}}
	if err := nd.svc.PushTrustedKeys(ctx, "jfrt@edge", keys); !errors.Is(err, api.ErrPeerUnreachable) {
		t.Fatalf("no transport = %v", err)
	}
	r := &keyRemote{}
	nd.svc.TrustedKeyRemote = r
	if err := nd.svc.PushTrustedKeys(ctx, "jfrt@edge", keys); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"jfrt@fed", "jfrt@none"} {
		if err := nd.svc.PushTrustedKeys(ctx, id, keys); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if err := nd.svc.PushTrustedKeys(ctx, "jfrt@pulled", keys); !errors.Is(err, api.ErrPeerUnreachable) {
		t.Errorf("pulled: %v", err)
	}
	if fmt.Sprint(r.sent) != "[jfrt@edge]" {
		t.Fatalf("sent to %v", r.sent)
	}
	for want, cause := range map[error]error{
		api.ErrPeerConflict:    &pairing.StatusError{Status: 409},
		api.ErrPeerRefused:     &pairing.StatusError{Status: 403},
		api.ErrPeerUnreachable: fmt.Errorf("%w: dial", pairing.ErrUnreachable),
	} {
		r.err = cause
		if err := nd.svc.PushTrustedKeys(ctx, "jfrt@edge", keys); !errors.Is(err, want) || !errors.Is(err, cause) {
			t.Errorf("%v: %v", cause, err)
		}
	}
	r.err = fmt.Errorf("%w: bad signature", pairing.ErrUnverified)
	if err := nd.svc.PushTrustedKeys(ctx, "jfrt@edge", keys); !errors.Is(err, api.ErrPeerRefused) {
		t.Errorf("unverified: %v", err)
	}
}
