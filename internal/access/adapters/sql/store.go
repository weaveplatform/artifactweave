package sql

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/sql/migrations"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// Store is the SQL implementation of the access module's stores. It is
// built over a shared dialect.Store, so every call joins the transaction
// that the caller's context carries, whichever module's store began it.
type Store struct {
	*dialect.Store
	storagePolicy func(context.Context, string) error
}

// New returns the access module's stores over db, which must hold the
// module stream's tables.
func New(db *dialect.Store) *Store { return &Store{Store: db} }

// NewWithStorageWatch binds project quota-policy changes to the application's
// root accounting transaction. Standalone access stores have no artifact totals.
func NewWithStorageWatch(db *dialect.Store, changed func(context.Context, string) error) *Store {
	return &Store{Store: db, storagePolicy: changed}
}

func (s *Store) storageChanged(ctx context.Context, key string) error {
	if s.storagePolicy == nil {
		return nil
	}
	return s.storagePolicy(ctx, key) //nolint:wrapcheck // the root accounting watch names its failure
}

// Module registers the access module with the SQL layer: its migration
// stream, under the name that keys the stream's rows in schema_migrations;
// the identity-search and project-authority backfills, run after migration; and the
// sealed columns its token and key stores write. Each column keeps the
// purpose and the row id the store seals with, because both are
// authenticated with every value (decision 0017): a change to either makes
// the stored secrets unreadable.
var Module = dialect.Module{
	Name:       "access",
	Migrations: migrations.FS,
	// Go fills the lowercase search names that a row lacks, because
	// the engines fold case by their own rules (decision 0043), then allocates
	// the missing project lifetime and policy/share authority values.
	AfterMigrate: func(ctx context.Context, s *dialect.Store) error {
		store := New(s)
		if err := store.backfillIdentitySearch(ctx); err != nil {
			return err
		}
		return store.backfillProjectAuthority(ctx)
	},
	Sealed: []dialect.SealedColumn{
		{
			Table: "keypairs", Column: "private_key", Purpose: purposeKeypairPrivate,
			Keys: []string{"name"}, RowID: dialect.FirstKey,
		},
		{
			Table: "keypairs", Column: "passphrase", Purpose: purposeKeypairPassphrase,
			Keys: []string{"name"}, RowID: dialect.FirstKey,
		},
		{
			Table: "signing_keys", Column: "private_key", Purpose: purposeSigningPrivate,
			Keys: []string{"alias"}, RowID: dialect.FirstKey,
		},
		{
			Table: "signing_keys", Column: "passphrase", Purpose: purposeSigningPassphrase,
			Keys: []string{"alias"}, RowID: dialect.FirstKey,
		},
		{
			Table: "bundle_signing_keys", Column: "private_key", Purpose: purposeBundlePrivate,
			Keys: []string{"alias"}, RowID: dialect.FirstKey,
		},
		{
			Table: "bundle_signing_keys", Column: "passphrase", Purpose: purposeBundlePassphrase,
			Keys: []string{"alias"}, RowID: dialect.FirstKey,
		},
		{
			Table: "certificates", Column: "private_key", Purpose: purposeCertificateKey,
			Keys: []string{"alias"}, RowID: dialect.FirstKey,
		},
		{
			Table: "tokens", Column: "secret", Purpose: purposeTokenSecret,
			Keys: []string{"id"}, RowID: dialect.FirstKey,
		},
		{
			Table: "user_mfa", Column: "secret", Purpose: purposeMFASecret,
			Keys: []string{"user_name"}, RowID: dialect.FirstKey,
		},
	},
}
