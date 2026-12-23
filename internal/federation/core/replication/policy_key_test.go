package replication_test

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// The persisted identities of the policy key: a stored installation reads
// them back, so a change here is a change of protocol state.
const (
	policyKeyKind   = configdoc.ConfigKind("replication_internal")
	policyKeyName   = "connection_policy"
	policyKeySecret = "revision_key"
	policyKeyLease  = "replication.internal_policy_key"
)

// TestUnitPushPolicyKeyIsCreatedOnceAndKept: the first call stores a random
// 32-byte key as a document secret, every later call returns that key, and
// the initialisation lease is released each time.
func TestUnitPushPolicyKeyIsCreatedOnceAndKept(t *testing.T) {
	store := inmem.New()
	first, err := replication.PushPolicyKey(t.Context(), store)
	if err != nil || len(first) != 32 {
		t.Fatalf("first key: %d bytes, %v", len(first), err)
	}
	document, err := store.Configs().Get(t.Context(), policyKeyKind, policyKeyName)
	if err != nil || document.Secrets[policyKeySecret] != base64.StdEncoding.EncodeToString(first) {
		t.Fatalf("stored key does not match the returned one: %v", err)
	}
	second, err := replication.PushPolicyKey(t.Context(), store)
	if err != nil || !slices.Equal(first, second) {
		t.Fatalf("second call changed the key: %v", err)
	}
	if leases, err := store.Leases().List(t.Context()); err != nil || len(leases) != 0 {
		t.Fatalf("initialisation lease kept: %v %v", leases, err)
	}
}

// TestUnitPushPolicyKeyRefusals: a stored key that is not 32 bytes is
// refused and left as it is, and a held initialisation lease is a conflict,
// not a second key.
func TestUnitPushPolicyKeyRefusals(t *testing.T) {
	for _, value := range []string{"", "invalid!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		t.Run("stored "+value, func(t *testing.T) {
			store := inmem.New()
			if err := store.Configs().Put(t.Context(), configdoc.ConfigDocument{
				Kind: policyKeyKind, Key: policyKeyName, Document: []byte(`{}`),
				Secrets: map[string]string{policyKeySecret: value},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := replication.PushPolicyKey(t.Context(), store); !errors.Is(err, kernel.ErrStore) {
				t.Fatalf("err = %v, want %v", err, kernel.ErrStore)
			}
			document, err := store.Configs().Get(t.Context(), policyKeyKind, policyKeyName)
			if err != nil || document.Secrets[policyKeySecret] != value {
				t.Fatalf("refused key was replaced: %v", err)
			}
		})
	}
	t.Run("busy", func(t *testing.T) {
		store := inmem.New()
		now := time.Now().UTC()
		held, err := store.Leases().Acquire(t.Context(), work.Lease{
			Name: policyKeyLease, Holder: "another node", Acquired: now, Expires: now.Add(time.Hour),
		}, now)
		if err != nil || !held {
			t.Fatalf("seed lease: %v %v", held, err)
		}
		if _, err := replication.PushPolicyKey(t.Context(), store); !errors.Is(err, kernel.ErrConflict) {
			t.Fatalf("err = %v, want %v", err, kernel.ErrConflict)
		}
		if _, err := store.Configs().Get(t.Context(), policyKeyKind, policyKeyName); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("a key was stored without the lease: %v", err)
		}
	})
}

// TestUnitProxyExists reads the proxy catalogue when it is asked, so a
// proxy added after the service was built is found.
func TestUnitProxyExists(t *testing.T) {
	store := inmem.New()
	exists := replication.ProxyExists(store)
	if err := exists(t.Context(), "corp"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("err = %v, want %v", err, kernel.ErrNotFound)
	}
	if err := store.Configs().Put(t.Context(), configdoc.ConfigDocument{
		Kind: configdoc.ConfigProxy, Key: "corp", Document: []byte(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := exists(context.WithoutCancel(t.Context()), "corp"); err != nil {
		t.Fatal(err)
	}
}
