package inmem

import (
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	platinmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// Store is the in-memory implementation of the evidence module's stores. It
// keeps its rows in a table of a shared memtx.Store, under the name of the
// SQL table, so every call joins the transaction that the caller's context
// carries, whichever module's store began it.
type Store struct {
	*memtx.Store
	// platform serves Events over the same memtx.Store, so a module event
	// joins the transaction of the write it describes. The composite store
	// answers Events itself and never reaches it.
	platform *platinmem.Store
}

// New returns the evidence module's stores over db.
func New(db *memtx.Store) *Store { return &Store{Store: db, platform: platinmem.New(db)} }

// Events is the platform's module event stream over the same rows.
func (s *Store) Events() outbox.EventStore { return s.platform.Events() }
