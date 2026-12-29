package sql

import (
	"github.com/weaveplatform/artifactweave/internal/evidence/adapters/sql/migrations"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
)

// Store is the SQL implementation of the evidence module's stores. It is
// built over a shared dialect.Store, so every call joins the transaction
// that the caller's context carries, whichever module's store began it.
type Store struct {
	*dialect.Store
	// platform serves Events over the same dialect.Store, so a module event
	// joins the transaction of the write it describes. The composite store
	// answers Events itself and never reaches it.
	platform *platsql.Store
}

// New returns the evidence module's stores over db, which must hold the
// module stream's tables, and the platform stream's for Events.
func New(db *dialect.Store) *Store { return &Store{Store: db, platform: platsql.New(db)} }

// Events is the platform's module event stream over the same tables.
func (s *Store) Events() outbox.EventStore { return s.platform.Events() }

// Module registers the evidence module with the SQL layer: its migration
// stream, under the name that keys the stream's rows in schema_migrations.
// The module seals no column: a record holds digests, names and the
// verdict, none of them a secret (decision 0017).
var Module = dialect.Module{Name: "evidence", Migrations: migrations.FS}
