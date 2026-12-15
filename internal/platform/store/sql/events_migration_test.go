package sql_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/store/sql/migrations"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestAccModuleEventMigrationPreservesPeerStreams(t *testing.T) {
	eventModule := moduleThrough(t, 2)
	baseline := platsql.Module
	files := fstest.MapFS{}
	for _, backend := range []string{"sqlite", "postgres"} {
		name := backend + "/0001_baseline.sql"
		files[name] = &fstest.MapFile{Data: storekit.Get[[]byte](t)(fs.ReadFile(migrations.FS, name))}
	}
	baseline.Migrations = files
	sqltest.RunModule(t, []dialect.Module{baseline}, func(db *dialect.Store) *dialect.Store { return db },
		func(t *testing.T, newStore func(*testing.T) *dialect.Store) {
			db, ctx := newStore(t), t.Context()
			st := platsql.New(db)
			at := time.Date(2026, 11, 19, 13, 0, 0, 0, time.UTC)
			// Write and read the historical columns used by the application at
			// this migration. Current outbox operations also require migration 0007.
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := db.DB().ExecContext(ctx, db.Dialect().Rebind(query), args...)
				storekit.Must(t, err)
			}
			origin, stream := "legacy-origin", "repo:libs"
			exec("INSERT INTO outbox_sequences(origin, stream, last_seq) VALUES(?,?,?)", origin, stream, 1)
			before := outbox.OutboxEntry{
				Origin: origin, Stream: stream, Seq: 1, EventType: "deployed", Created: at,
				Time: outbox.HLC{Wall: at.UnixMilli(), Logical: 42}, Payload: []byte(`{"path":"a.jar"}`),
			}
			exec("INSERT INTO outbox(origin, stream, seq, hlc_wall, hlc_logical, event_type, payload, created_at) VALUES(?,?,?,?,?,?,?,?)",
				origin, stream, before.Seq, before.Time.Wall, before.Time.Logical, before.EventType, before.Payload, at.UnixMicro())
			readEntry := func() outbox.OutboxEntry {
				t.Helper()
				var row outbox.OutboxEntry
				var created int64
				storekit.Must(t, db.DB().QueryRowContext(ctx, db.Dialect().Rebind(
					"SELECT origin, stream, seq, hlc_wall, hlc_logical, event_type, payload, created_at FROM outbox WHERE origin=? AND stream=?"),
					origin, stream).Scan(&row.Origin, &row.Stream, &row.Seq, &row.Time.Wall, &row.Time.Logical, &row.EventType, &row.Payload, &created))
				row.Created = time.UnixMicro(created).UTC()
				return row
			}
			exec("INSERT INTO peer_cursors(peer, stream, acked_seq, last_error) VALUES(?,?,?,?)", "peer-one", stream, before.Seq, "")
			exec("INSERT INTO applied_markers(origin, stream, last_seq) VALUES(?,?,?)", "peer-one", stream, 7)
			sequence := func(query string) int64 {
				t.Helper()
				var seq int64
				storekit.Must(t, db.DB().QueryRowContext(ctx, db.Dialect().Rebind(query), "peer-one", stream).Scan(&seq))
				return seq
			}
			// Fail after the additive DDL. Neither a half-applied schema nor a
			// history row claiming success may survive the failed migration.
			broken := platsql.Module
			brokenFiles := fstest.MapFS{}
			for _, backend := range []string{"sqlite", "postgres"} {
				for _, name := range []string{"0001_baseline.sql", "0002_module_event_consumers.sql"} {
					path := backend + "/" + name
					data := string(storekit.Get[[]byte](t)(fs.ReadFile(migrations.FS, path)))
					if strings.HasPrefix(name, "0002") {
						data = strings.Replace(data, "-- +down", "INSERT INTO missing_event_migration_table VALUES (1);\n-- +down", 1)
					}
					brokenFiles[path] = &fstest.MapFile{Data: []byte(data)}
				}
			}
			broken.Migrations = brokenFiles
			if _, err := dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{broken}, "platform"); !errors.Is(err, dialect.ErrMigration) {
				t.Fatalf("injected migration failure: %v", err)
			}
			versions := storekit.Get[[]dialect.StreamVersion](t)(dialect.Version(ctx, db.DB(), db.Dialect(), []dialect.Module{eventModule}))
			if len(versions) != 1 || versions[0].Current != 1 {
				t.Fatalf("failed migration advanced history: %+v", versions)
			}
			for range 2 {
				_, err := dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{eventModule}, "platform")
				storekit.Must(t, err)
				storekit.Same(t, "legacy event after upgrade", before, readEntry())
				storekit.Same(t, "peer cursor after upgrade", before.Seq, sequence("SELECT acked_seq FROM peer_cursors WHERE peer=? AND stream=?"))
				storekit.Same(t, "peer applied marker after upgrade", int64(7), sequence("SELECT last_seq FROM applied_markers WHERE origin=? AND stream=?"))

			}
			// Rolling back the additive, not-yet-used consumer schema preserves
			// the old application's stream/HLC/cursor data and next sequence.
			_, err := dialect.Rollback(ctx, db.DB(), db.Dialect(), []dialect.Module{eventModule}, "platform", 1)
			storekit.Must(t, err)
			storekit.Same(t, "legacy event after rollback", before, readEntry())
			var next int64
			storekit.Must(t, db.DB().QueryRowContext(ctx, db.Dialect().Rebind(
				"UPDATE outbox_sequences SET last_seq = last_seq + 1 WHERE origin=? AND stream=? RETURNING last_seq"),
				origin, stream).Scan(&next))
			if next != 2 {
				t.Fatalf("rollback reset peer sequence: %d", next)
			}
			// Run the current application only after upgrading its schema.
			_, err = dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{platsql.Module}, "platform")
			storekit.Must(t, err)
			p := storekit.Get[outbox.Position](t)(st.Events().RegisterConsumer(ctx, "legacy-origin", "new-consumer"))
			if p.Seq != 0 {
				t.Fatalf("new event consumer inherited a peer acknowledgement: %+v", p)
			}
			_, _, err = st.Events().Next(ctx, "legacy-origin", "new-consumer", 0)
			storekit.Must(t, err)
		}, sqltest.WithPostgres())
}
