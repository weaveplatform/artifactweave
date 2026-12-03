package sql

import (
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/releases/adapters/sql/migrations"
)

// Store is the SQL implementation of the releases module's stores. It is
// built over a shared dialect.Store, so every call joins the transaction
// that the caller's context carries, whichever module's store began it.
type Store struct {
	*dialect.Store
	// platform serves Instance and Events over the same dialect.Store, so a
	// module event joins the transaction of the write it describes. The
	// composite store answers both itself and never reaches these.
	platform *platsql.Store
}

// New returns the releases module's stores over db, which must hold the
// module stream's tables, and the platform stream's for Instance and
// Events.
func New(db *dialect.Store) *Store { return &Store{Store: db, platform: platsql.New(db)} }

// Instance is the platform's instance identity store over the same tables.
func (s *Store) Instance() instance.InstanceStore { return s.platform.Instance() }

// Events is the platform's module event stream over the same tables.
func (s *Store) Events() outbox.EventStore { return s.platform.Events() }

// Module registers the releases module with the SQL layer: its migration
// stream, under the name that keys the stream's rows in schema_migrations.
// The module seals no column.
var Module = dialect.Module{Name: "releases", Migrations: migrations.FS}
