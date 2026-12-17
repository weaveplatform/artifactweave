package sql_test

import (
	"testing"

	artsql "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// The artifacts clone hook moves the original's archives to the clone's
// namespace and leaves each federated repository with only its own member.
func TestAccPrepareClone(t *testing.T) {
	sqltest.RunModule(t, mods, artsql.New,
		func(t *testing.T, newStore func(*testing.T) *artsql.Store) {
			s := newStore(t)
			ctx := t.Context()
			sqltest.Exec(t, s.DB(),
				"INSERT INTO archived_items (namespace, repo_key, path, name, item) VALUES "+
					"('ns-old', 'libs', 'a', 'a.jar', '{}'), ('ns-other', 'libs', 'b', 'b.jar', '{}')")
			on := repo.Flex(true)
			for _, c := range []repo.Config{
				{Key: "fed", Class: repo.Federated, PackageType: repo.Generic, Members: []repo.Member{
					{URL: "https://peer/artifactory/fed", Enabled: on},
					{URL: repo.SelfMemberURL("fed"), Mode: repo.ModeReceiver, Enabled: on},
				}},
				{
					Key: "grid", Class: repo.Federated, PackageType: repo.Generic, GridTopologyID: "top",
					Members: []repo.Member{{URL: repo.SelfMemberURL("grid"), Enabled: on}},
				},
				{
					Key: "alone", Class: repo.Federated, PackageType: repo.Generic,
					Members: []repo.Member{{URL: repo.SelfMemberURL("alone"), Enabled: on}},
				},
				{Key: "libs", Class: repo.Local, PackageType: repo.Generic},
			} {
				if err := s.Repos().Create(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			var r instance.CloneReport
			c := instance.Clone{
				Old: instance.InstanceIdentity{NamespaceID: "ns-old"}, New: instance.InstanceIdentity{NamespaceID: "ns-new"},
			}
			if err := s.PrepareClone(ctx, c, &r); err != nil {
				t.Fatal(err)
			}
			if n := count(t, s, "SELECT COUNT(*) FROM archived_items WHERE namespace = 'ns-new' AND path = 'a'"); n != 1 {
				t.Fatalf("archived item in the new namespace: %d", n)
			}
			if n := count(t, s, "SELECT COUNT(*) FROM archived_items WHERE namespace = 'ns-other'"); n != 1 {
				t.Fatalf("another namespace's item moved: %d left", n)
			}
			fed, err := s.Repos().Get(ctx, "fed")
			if err != nil || len(fed.Members) != 1 || fed.Members[0].URL != repo.SelfMemberURL("fed") || fed.Members[0].Mode != repo.ModeReceiver {
				t.Fatalf("fed after the clone: %+v %v", fed.Members, err)
			}
			if grid, err := s.Repos().Get(ctx, "grid"); err != nil || grid.GridTopologyID != "" || len(grid.Members) != 1 {
				t.Fatalf("grid after the clone: %+v %v", grid, err)
			}
			for label, want := range map[string]int64{
				"archived items moved to the new namespace":              1,
				"federated repositories left with only their own member": 2,
			} {
				if n, ok := r.Counted(instance.CloneChanged, label); !ok || n != want {
					t.Fatalf("%s: %d (%v), want %d", label, n, ok, want)
				}
			}
		}, sqltest.WithPostgres())
}

// A failing statement stops the hook with its error.
func TestAccPrepareCloneFails(t *testing.T) {
	for _, stmt := range []string{
		sqltest.DropTable("archived_items"),
		"ALTER TABLE repositories RENAME COLUMN doc TO renamed",
		sqltest.FailTrigger("UPDATE", "repositories"),
	} {
		t.Run(stmt, func(t *testing.T) {
			s := artsql.New(sqltest.OpenSQLite(t, mods...))
			err := s.Repos().Create(t.Context(), repo.Config{
				Key: "fed", Class: repo.Federated, PackageType: repo.Generic,
				Members: []repo.Member{{URL: "https://peer/artifactory/fed"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			sqltest.Exec(t, s.DB(), stmt)
			var r instance.CloneReport
			if err := s.PrepareClone(t.Context(), instance.Clone{}, &r); err == nil {
				t.Fatal("the hook did not fail")
			}
		})
	}
}

func count(t *testing.T, s *artsql.Store, q string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}
