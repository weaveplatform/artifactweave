package sql_test

import (
	"testing"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// The access clone hook drops the token records that came from peers and
// keeps this instance's own.
func TestAccPrepareClone(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accsql.Module}, accsql.New,
		func(t *testing.T, newStore func(*testing.T) *accsql.Store) {
			s := newStore(t)
			sqltest.Exec(t, s.DB(), "INSERT INTO tokens (id, subject, origin) VALUES "+
				"('own', 'jfac@a/users/u', ''), ('peer', 'jfac@p/users/u', 'jfrt@p')")
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err != nil {
				t.Fatal(err)
			}
			var ids []string
			rows, err := s.DB().QueryContext(t.Context(), "SELECT id FROM tokens ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			if len(ids) != 1 || ids[0] != "own" {
				t.Fatalf("tokens left %q", ids)
			}
			if n, ok := r.Counted(instance.CloneDiscarded, "tokens from peers"); !ok || n != 1 {
				t.Fatalf("counted %d %v", n, ok)
			}
		}, sqltest.WithPostgres())
}

func TestAccPrepareCloneFails(t *testing.T) {
	s := accsql.New(sqltest.OpenSQLite(t, accsql.Module))
	sqltest.Exec(t, s.DB(), sqltest.DropTable("tokens"))
	var r instance.CloneReport
	if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err == nil {
		t.Fatal("the hook did not fail")
	}
}
