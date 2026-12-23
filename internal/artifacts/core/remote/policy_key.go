package remote

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// PolicyKeySetting names the stored remote policy key.
//
// This internal setting has no public settings endpoint or descriptor mapping.
// Without a master key the database already holds unencrypted authentication
// signing keys. Keep the same posture while preserving cache identity on restart.
// The name is persisted: renamed, the next start would mint a new key and
// change every remote cache identity.
const PolicyKeySetting = "remote.internal_policy_key"

// PolicyKeyStore is what PolicyKey reads and writes without a master key:
// the setting, and the lease that serializes its first creation.
type PolicyKeyStore interface {
	platformtx.Runner
	Leases() work.LeaseStore
	Settings() settings.SettingsStore
}

// PolicyKey is the key every remote cache identity derives from
// (Policy.Key): derived from keys when there is a master key, and otherwise
// the 32 bytes st holds under PolicyKeySetting, minted on the first start.
func PolicyKey(ctx context.Context, keys *crypt.Keyring, st PolicyKeyStore) ([]byte, error) {
	if keys != nil {
		return keys.Derive("remote-cache-variants"), nil
	}
	var key []byte
	err := st.Tx(ctx, func(tx context.Context) error {
		// Serialize first-start initialization even on PostgreSQL where a missing
		// settings row cannot be locked. The lease is released in this transaction.
		holder := rand.Text()
		now := time.Now().UTC()
		held, err := st.Leases().
			Acquire(tx, work.Lease{Name: PolicyKeySetting, Holder: holder, Acquired: now, Expires: now.Add(time.Minute)}, now)
		if err != nil {
			return fmt.Errorf("lock remote key: %w", err)
		}
		if !held {
			return source.ErrUnavailable
		}
		err = st.Settings().Get(tx, PolicyKeySetting, &key)
		if errors.Is(err, kernel.ErrNotFound) {
			key = make([]byte, 32)
			if _, err = rand.Read(key); err != nil {
				return fmt.Errorf("generate remote key: %w", err)
			}
			err = st.Settings().Put(tx, PolicyKeySetting, key)
		}
		if err != nil {
			return fmt.Errorf("persist remote key: %w", err)
		}
		if len(key) != 32 {
			return source.ErrUnavailable
		}
		return st.Leases().Release(tx, PolicyKeySetting, holder)
	})
	if err != nil {
		return nil, fmt.Errorf("remote policy key: %w", err)
	}
	return key, nil
}
