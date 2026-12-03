package inmem

import (
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	platinmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// Store is the in-memory implementation of the releases module's stores. It
// keeps its rows in tables of a shared memtx.Store, under the names of the
// SQL tables, so every call joins the transaction that the caller's context
// carries, whichever module's store began it.
type Store struct {
	*memtx.Store
	// platform serves Instance and Events over the same memtx.Store, so a
	// module event joins the transaction of the write it describes. The
	// composite store answers both itself and never reaches these.
	platform *platinmem.Store
}

// New returns the releases module's stores over db.
func New(db *memtx.Store) *Store { return &Store{Store: db, platform: platinmem.New(db)} }

// Instance is the platform's instance identity store over the same rows.
func (s *Store) Instance() instance.InstanceStore { return s.platform.Instance() }

// Events is the platform's module event stream over the same rows.
func (s *Store) Events() outbox.EventStore { return s.platform.Events() }
