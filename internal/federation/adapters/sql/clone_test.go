package sql_test

import (
	"database/sql"
	"slices"
	"testing"

	fedsql "github.com/weaveplatform/artifactweave/internal/federation/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
)

// cloneSeed puts one row in every table the federation clone hook empties
// or keeps, and two replications with their schedules.
var cloneSeed = []string{
	"INSERT INTO peers (instance_id, base_url) VALUES ('jfrt@p', 'https://p')",
	"INSERT INTO peer_use_cases (peer, use_case) VALUES ('jfrt@p', 'FEDERATION')",
	"INSERT INTO pairing_nonces (nonce_hash, use_case) VALUES ('n1', 'FEDERATION')",
	"INSERT INTO peer_request_nonces (nonce_hash, expires_at) VALUES ('n2', 1)",
	"INSERT INTO federation_members (repo_key, peer) VALUES ('fed', 'jfrt@p')",
	"INSERT INTO full_sync_runs (repo_key, peer) VALUES ('fed', 'jfrt@p')",
	"INSERT INTO stream_resyncs (origin, receiver, stream) VALUES ('a', 'b', 'repo:fed')",
	"INSERT INTO stream_snapshots (stream, receiver) VALUES ('repo:fed', 'jfrt@p')",
	"INSERT INTO stream_snapshot_entries (snapshot_id, item_key, hlc_wall, hlc_logical, origin) VALUES (1, 'k', 1, 1, 'o')",
	"INSERT INTO federated_cleanup_intents (id, revision, document) VALUES ('i', 1, '{}')",
	"INSERT INTO access_federation_held (origin, entity, entity_key, reason, change) VALUES ('o', 'users', 'u', 'pending', '{}')",
	"INSERT INTO access_federation_sources (origin) VALUES ('o')",
	"INSERT INTO access_federation_targets (name, peer) VALUES ('t', 'jfrt@p')",
	"INSERT INTO platform_federations (id) VALUES ('f')",
	"INSERT INTO topologies (key) VALUES ('top')",
	"INSERT INTO topology_sites (topology_key, site_name, peer) VALUES ('top', 's', 'jfrt@p')",
	"INSERT INTO distribution_streams (stream, peer, role) VALUES ('dist:1', 'jfrt@p', 'source')",
	"INSERT INTO federation_item_stamps (repo_key, path, hlc_wall, hlc_logical, origin) VALUES ('fed', 'a', 1, 1, 'o')",
	"INSERT INTO replications (replication_key, repo_key, url, enabled) VALUES " +
		"('r1', 'libs', 'https://t/libs', TRUE), ('r2', 'libs', 'https://u/libs', FALSE)",
	"INSERT INTO schedules (kind, key, revision, expression, timezone, enabled, next_fire) VALUES " +
		"('replication:single', 'r1', '1', '0 0 * * * ?', 'UTC', TRUE, 5), " +
		"('workers.scheduled', 'w', '1', '0 0 * * * ?', 'UTC', TRUE, 5)",
}

func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// The federation clone hook drops the original's peer trust and federation
// state, keeps the local conflict history, and switches every enabled
// replication off with its schedule.
func TestAccPrepareClone(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{platsql.Module, fedsql.Module}, fedsql.New,
		func(t *testing.T, newStore func(*testing.T) *fedsql.Store) {
			s := newStore(t)
			sqltest.Exec(t, s.DB(), cloneSeed...)
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{
				"peers", "peer_use_cases", "pairing_nonces", "peer_request_nonces", "federation_members",
				"full_sync_runs", "stream_resyncs", "stream_snapshots", "stream_snapshot_entries",
				"federated_cleanup_intents", "access_federation_held", "access_federation_sources",
				"access_federation_targets", "platform_federations", "topologies", "topology_sites",
				"distribution_streams",
			} {
				if n := count(t, s.DB(), "SELECT COUNT(*) FROM "+table); n != 0 {
					t.Errorf("%s keeps %d rows", table, n)
				}
			}
			if n := count(t, s.DB(), "SELECT COUNT(*) FROM federation_item_stamps"); n != 1 {
				t.Errorf("the conflict history lost its stamp: %d", n)
			}
			if n := count(t, s.DB(), "SELECT COUNT(*) FROM replications WHERE enabled"); n != 0 {
				t.Errorf("%d replications still enabled", n)
			}
			if n := count(t, s.DB(), "SELECT COUNT(*) FROM schedules WHERE kind = 'replication:single' AND (enabled OR next_fire IS NOT NULL)"); n != 0 {
				t.Errorf("%d replication schedules still fire", n)
			}
			if n := count(t, s.DB(), "SELECT COUNT(*) FROM schedules WHERE kind = 'workers.scheduled' AND enabled"); n != 1 {
				t.Errorf("another module's schedule changed: %d enabled", n)
			}
			if got := r.Names(instance.CloneDisabled); !slices.Equal(got, []string{"replication r1 of libs to https://t/libs"}) {
				t.Errorf("disabled %q", got)
			}
			for label, want := range map[string]int64{"peers": 1, "peer use cases": 1, "topologies": 1, "distribution streams": 1} {
				if n, ok := r.Counted(instance.CloneDiscarded, label); !ok || n != want {
					t.Errorf("%s: %d (%v), want %d", label, n, ok, want)
				}
			}
		}, sqltest.WithPostgres())
}

// Each failing statement stops the hook with its error.
func TestAccPrepareCloneFails(t *testing.T) {
	for _, stmt := range []string{
		sqltest.DropTable("topology_sites"),
		"DROP INDEX replications_repo",
		sqltest.FailTrigger("UPDATE", "replications"),
		sqltest.DropTable("schedules"),
	} {
		t.Run(stmt, func(t *testing.T) {
			db := sqltest.OpenSQLite(t, platsql.Module, fedsql.Module)
			s := fedsql.New(db)
			sqltest.Exec(t, s.DB(), "INSERT INTO replications (replication_key, repo_key, url, enabled) VALUES ('r1', 'libs', 'u', TRUE)")
			sqltest.Exec(t, s.DB(), stmt)
			if stmt == "DROP INDEX replications_repo" {
				sqltest.Exec(t, s.DB(), "ALTER TABLE replications RENAME COLUMN url TO address")
			}
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err == nil {
				t.Fatal("the hook did not fail")
			}
		})
	}
}
