package sql_test

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	wrksql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
)

// The workers clone hook switches off the workers that run on their own,
// a stored alias included, and leaves those a request runs.
func TestAccPrepareClone(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{wrksql.Module}, wrksql.New,
		func(t *testing.T, newStore func(*testing.T) *wrksql.Store) {
			s := newStore(t)
			sqltest.Exec(t, s.DB(), "INSERT INTO workers (key, action, enabled) VALUES "+
				"('nightly', 'SCHEDULED_EVENT', TRUE), ('notify', 'AFTER_CREATE', TRUE), ('saved', 'AFTER_SAVE', TRUE), "+
				"('gate', 'BEFORE_DOWNLOAD', TRUE), ('call', 'GENERIC_EVENT', TRUE), ('moved', 'AFTER_MOVE', FALSE)")
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err != nil {
				t.Fatal(err)
			}
			want := []string{"worker nightly (SCHEDULED_EVENT)", "worker notify (AFTER_CREATE)", "worker saved (AFTER_SAVE)"}
			if got := r.Names(instance.CloneDisabled); !slices.Equal(got, want) {
				t.Fatalf("disabled %q, want %q", got, want)
			}
			var enabled []string
			rows, err := s.DB().QueryContext(t.Context(), "SELECT key FROM workers WHERE enabled ORDER BY key")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var k string
				if err := rows.Scan(&k); err != nil {
					t.Fatal(err)
				}
				enabled = append(enabled, k)
			}
			if !slices.Equal(enabled, []string{"call", "gate"}) {
				t.Fatalf("still enabled %q", enabled)
			}
		}, sqltest.WithPostgres())
}

// A failing statement stops the hook with its error.
func TestAccPrepareCloneFails(t *testing.T) {
	for _, stmt := range []string{"ALTER TABLE workers RENAME COLUMN action TO renamed", sqltest.FailTrigger("UPDATE", "workers")} {
		t.Run(stmt, func(t *testing.T) {
			s := wrksql.New(sqltest.OpenSQLite(t, wrksql.Module))
			sqltest.Exec(t, s.DB(), "INSERT INTO workers (key, action, enabled) VALUES ('nightly', 'SCHEDULED_EVENT', TRUE)", stmt)
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err == nil {
				t.Fatal("the hook did not fail")
			}
		})
	}
}
