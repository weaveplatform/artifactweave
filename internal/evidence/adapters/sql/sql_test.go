package sql_test

import (
	"context"
	"testing"
	"time"

	evsql "github.com/weaveplatform/artifactweave/internal/evidence/adapters/sql"
	evstoretest "github.com/weaveplatform/artifactweave/internal/evidence/adapters/storetest"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

var streams = []dialect.Module{platsql.Module, evsql.Module}

// TestAccContract runs the evidence contract on SQLite in memory and in a
// file and on PostgreSQL. The platform stream is migrated first, as the
// application orders it, for the module event stream the store offers.
func TestAccContract(t *testing.T) {
	sqltest.RunModule(t, streams, evsql.New,
		func(t *testing.T, newStore func(*testing.T) *evsql.Store) {
			evstoretest.Run(t, func(t *testing.T) port.Store { return newStore(t) })
		}, sqltest.WithPostgres())
}

// TestAccStoreFailuresAreStoreErrors: a statement the database refuses is
// the store's own failure (kernel.ErrStore), at each of the three tables a
// record is written to and read from, never a missing record or a
// half-written one. The tables are dropped from the last a write reaches to
// the first, so each run fails at a different statement.
func TestAccStoreFailuresAreStoreErrors(t *testing.T) {
	record := func(id string) evidenceapi.Evidence {
		return evidenceapi.Evidence{
			ID: id, Subject: evidenceapi.Subject{Type: evidenceapi.SubjectArtifact}, CreatedAt: time.Unix(1, 0),
			Attachments: []evidenceapi.Attachment{{Name: "note.txt"}},
		}
	}
	tables := []string{"evidence_attachments", "evidence_verdicts", "evidence_records"}
	sqltest.RunModule(t, streams, evsql.New, func(t *testing.T, newStore func(*testing.T) *evsql.Store) {
		for dropped := 1; dropped <= len(tables); dropped++ {
			t.Run(tables[dropped-1], func(t *testing.T) {
				ctx := context.Background()
				s := newStore(t)
				recs := s.EvidenceRecords()
				storekit.Must(t, recs.Create(ctx, record("kept")))
				for _, table := range tables[:dropped] {
					if _, err := s.DB().ExecContext(ctx, "DROP TABLE "+table); err != nil {
						t.Fatal(err)
					}
				}
				storekit.WantErr(t, recs.Create(ctx, record("new")), kernel.ErrStore)
				_, err := recs.ByID(ctx, "kept")
				storekit.WantErr(t, err, kernel.ErrStore)
				_, _, err = recs.Search(ctx, evidenceapi.Query{}, kernel.Page{})
				storekit.WantErr(t, err, kernel.ErrStore)
				if dropped < len(tables) {
					// The record's own table still answers: the failed create
					// left no row behind.
					known, err := s.Exists(ctx, "probe", "SELECT 1 FROM evidence_records WHERE id = ?", "new")
					if err != nil || known {
						t.Fatalf("a create that failed part of the way left its record: %v, %v", known, err)
					}
					return
				}
				storekit.WantErr(t, recs.Revoke(ctx, "kept", "bob", time.Unix(2, 0)), kernel.ErrStore)
				storekit.WantErr(t, recs.Delete(ctx, "kept"), kernel.ErrStore)
			})
		}
	}, sqltest.WithPostgres())
}
