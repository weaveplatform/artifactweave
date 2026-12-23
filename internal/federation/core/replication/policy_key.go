package replication

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// These private singleton identities are persisted protocol state. The random
// key lives in ConfigDocument.Secrets so ordinary config-secret sealing/reseal
// preserves its value across master-key rotation; active-key derivation cannot.
const (
	pushPolicyKeySetting                      = "replication.internal_policy_key"
	pushPolicyKeyKind    configdoc.ConfigKind = "replication_internal"
	pushPolicyKeyName                         = "connection_policy"
	pushPolicyKeySecret                       = "revision_key"
)

// PolicyKeyStore is what PushPolicyKey reads and writes: the lease that
// serialises initialisation and the document that holds the key, in one
// unit of work.
type PolicyKeyStore interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
	Leases() work.LeaseStore
	Configs() configdoc.ConfigStore
}

// PushPolicyKey returns the stable private key that binds a push
// connection's policy revision, creating it on first use. A stored key that
// is not 32 bytes is refused and never replaced.
func PushPolicyKey(ctx context.Context, store PolicyKeyStore) ([]byte, error) {
	var key []byte
	err := store.Tx(ctx, func(tx context.Context) error {
		holder := rand.Text()
		now := time.Now().UTC()
		held, err := store.Leases().Acquire(tx, work.Lease{Name: pushPolicyKeySetting, Holder: holder, Acquired: now, Expires: now.Add(time.Minute)}, now)
		if err != nil {
			return fmt.Errorf("lock replication policy key: %w", err)
		}
		if !held {
			return fmt.Errorf("replication policy key initializer is busy: %w", kernel.ErrConflict)
		}
		document, err := store.Configs().Get(tx, pushPolicyKeyKind, pushPolicyKeyName)
		if errors.Is(err, kernel.ErrNotFound) {
			key = make([]byte, 32)
			if _, err = rand.Read(key); err != nil {
				return fmt.Errorf("generate replication policy key: %w", err)
			}
			document = configdoc.ConfigDocument{
				Kind:     pushPolicyKeyKind,
				Key:      pushPolicyKeyName,
				Document: []byte(`{}`),
				Secrets:  map[string]string{pushPolicyKeySecret: base64.StdEncoding.EncodeToString(key)},
				Updated:  now,
			}
			err = store.Configs().Put(tx, document)
		}
		if err != nil {
			return fmt.Errorf("persist replication policy key: %w", err)
		}
		key, err = base64.StdEncoding.DecodeString(document.Secrets[pushPolicyKeySecret])
		if err != nil || len(key) != 32 {
			return fmt.Errorf("invalid replication policy key: %w", kernel.ErrStore)
		}
		if err := store.Leases().Release(tx, pushPolicyKeySetting, holder); err != nil {
			return fmt.Errorf("unlock replication policy key: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("replication policy key: %w", err)
	}
	return key, nil
}
