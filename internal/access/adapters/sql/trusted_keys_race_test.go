package sql_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/access/core/trusted"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// armouredPublicKey is a fresh EdDSA OpenPGP public key, fast to make.
func armouredPublicKey(t *testing.T, name string) string {
	t.Helper()
	e, err := openpgp.NewEntity(name, "", name+"@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	storekit.Must(t, err)
	var out bytes.Buffer
	w, err := armor.Encode(&out, openpgp.PublicKeyType, nil)
	storekit.Must(t, err)
	storekit.Must(t, e.Serialize(w))
	storekit.Must(t, w.Close())
	return out.String()
}

// TestAccTrustedKeyEnsureRaceInsideTransaction: while one transaction holds
// an uncommitted Ensure of an alias, an Ensure of the same alias inside
// another transaction, as KEY-04's edge receive makes it, answers the held
// key for the same key and a conflict for another, and leaves its
// transaction able to commit. Before #2130 the second Ensure's unique
// violation aborted its PostgreSQL transaction and answered a store fault.
func TestAccTrustedKeyEnsureRaceInsideTransaction(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accsql.Module}, accsql.New,
		func(t *testing.T, newStore func(*testing.T) *accsql.Store) {
			same, other := armouredPublicKey(t, "edge"), armouredPublicKey(t, "other")
			for name, tc := range map[string]struct {
				key     string
				wantErr error
			}{
				"same key":    {key: same},
				"another key": {key: other, wantErr: kernel.ErrConflict},
			} {
				t.Run(name, func(t *testing.T) {
					st, ctx := newStore(t), t.Context()
					svc := trusted.New(st.Keys())
					inserted, release := make(chan struct{}), make(chan struct{})
					holder := make(chan error, 1)
					go func() {
						holder <- st.Tx(ctx, func(ctx context.Context) error {
							defer close(inserted)
							if _, _, err := svc.Ensure(ctx, "edge", same); err != nil {
								return err
							}
							inserted <- struct{}{}
							<-release
							return nil
						})
					}()
					<-inserted
					racer := make(chan error, 1)
					go func() {
						racer <- st.Tx(ctx, func(ctx context.Context) error {
							k, added, err := svc.Ensure(ctx, "edge", tc.key)
							if err != nil {
								return err
							}
							if added || k.Alias != "edge" {
								t.Errorf("racing Ensure = %+v, added %v; want the held key", k, added)
							}
							// The transaction must still be usable after it.
							_, err = svc.List(ctx)
							return err
						})
					}()
					// Long enough for the racer to wait on the held alias
					// (PostgreSQL) or the one writer (SQLite) first.
					time.Sleep(200 * time.Millisecond)
					close(release)
					storekit.Must(t, <-holder)
					err := <-racer
					if tc.wantErr == nil {
						storekit.Must(t, err)
					} else if !errors.Is(err, tc.wantErr) || errors.Is(err, kernel.ErrStore) {
						t.Fatalf("racing Ensure of another key: %v; want only %v", err, tc.wantErr)
					}
					if keys, err := svc.List(ctx); err != nil || len(keys) != 1 {
						t.Fatalf("trusted keys = %d, %v; want 1", len(keys), err)
					}
				})
			}
		}, sqltest.WithPostgres())
}
