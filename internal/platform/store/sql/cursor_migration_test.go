package sql_test

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestAccPeerCursorSentSeqMigration upgrades a cursor written before 0004:
// it keeps its acknowledgement and error and reads as sent nothing, so Grid
// monitoring reports what it has not acknowledged as queued rather than in
// progress. Rolling 0004 back keeps the cursor and drops only what it added.
func TestAccPeerCursorSentSeqMigration(t *testing.T) {
	before := moduleThrough(t, 3)
	sqltest.RunModule(t, []dialect.Module{before}, func(db *dialect.Store) *dialect.Store { return db },
		func(t *testing.T, newStore func(*testing.T) *dialect.Store) {
			db, ctx := newStore(t), t.Context()
			at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			_, err := db.DB().ExecContext(ctx, db.Dialect().Rebind(
				"INSERT INTO peer_cursors (peer, stream, acked_seq, last_sent_at, last_error) VALUES (?, ?, ?, ?, ?)"),
				"peer-one", "access", 4, at.UnixMicro(), "connection refused")
			storekit.Must(t, err)
			_, err = dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{platsql.Module}, "platform")
			storekit.Must(t, err)
			st := platsql.New(db)
			want := outbox.PeerCursor{
				PeerInstanceID: "peer-one", Stream: "access", AckedSeq: 4, LastSent: at, LastError: "connection refused",
			}
			storekit.Same(t, "cursor after the upgrade", want,
				storekit.Get[outbox.PeerCursor](t)(st.Outbox().Cursor(ctx, "peer-one", "access")))
			want.SentSeq = 9
			storekit.Must(t, st.Outbox().RaiseCursorSent(ctx, want.PeerInstanceID, want.Stream, want.SentSeq))
			storekit.Same(t, "cursor with a sent sequence", want,
				storekit.Get[outbox.PeerCursor](t)(st.Outbox().Cursor(ctx, "peer-one", "access")))
			_, err = dialect.Rollback(ctx, db.DB(), db.Dialect(), []dialect.Module{platsql.Module}, "platform", 3)
			storekit.Must(t, err)
			var acked int64
			storekit.Must(t, db.DB().QueryRowContext(ctx, db.Dialect().Rebind(
				"SELECT acked_seq FROM peer_cursors WHERE peer = ? AND stream = ?"), "peer-one", "access").Scan(&acked))
			if acked != 4 {
				t.Fatalf("rollback changed the acknowledgement to %d", acked)
			}
		}, sqltest.WithPostgres())
}
