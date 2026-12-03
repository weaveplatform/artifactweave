package sql_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	relsql "github.com/weaveplatform/artifactweave/internal/releases/adapters/sql"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// TestAccContract runs the releases contract on SQLite in memory and in a
// file and on PostgreSQL. The platform stream is migrated first, as the
// application orders it, for the instance identity and the module event
// stream the Events case reads.
func TestAccContract(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{platsql.Module, relsql.Module}, relsql.New,
		func(t *testing.T, newStore func(*testing.T) *relsql.Store) {
			relstoretest.Run(t, func(t *testing.T) port.Store { return newStore(t) })
		}, sqltest.WithPostgres())
}
