package sql_test

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/sql/migrations"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestAccIdentityPagingAtScale runs identityPaging on SQLite and, unlike the
// module's contract run, on PostgreSQL too: each engine plans the late
// page's seek in its own way.
func TestAccIdentityPagingAtScale(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accsql.Module}, accsql.New,
		func(t *testing.T, newStore func(*testing.T) *accsql.Store) {
			identityPaging(t, newStore(t))
		}, sqltest.WithPostgres())
}

// identityPaging exercises small first/late pages over a larger data set and
// retains the query plan for the name continuation used by ListSummaries.
func identityPaging(t *testing.T, s *accsql.Store) {
	t.Helper()
	ctx := t.Context()
	const count = 5000
	err := s.Tx(ctx, func(ctx context.Context) error {
		for i := range count {
			name := fmt.Sprintf("user-%05d", i)
			if err := s.Users().Create(ctx, model.User{Name: name}); err != nil {
				return fmt.Errorf("seed identity page: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, first := range []int{0, count - 11} {
		page := kernel.Page{Limit: 10}
		if first > 0 {
			page.After = kernel.Cursor(fmt.Sprintf("user-%05d", first-1))
		}
		start := time.Now()
		rows, next, err := s.Users().ListSummaries(ctx, port.UserFilter{}, page)
		if err != nil || len(rows) != 10 || next == "" {
			t.Fatalf("page at %d = %v, %q, %v", first, rows, next, err)
		}
		for i, row := range rows {
			if row.Name != fmt.Sprintf("user-%05d", first+i) {
				t.Fatalf("page at %d has wrong identity %q", first, row.Name)
			}
		}
		t.Logf(
			"%s: 10 of %d users, start %d: %s",
			s.Dialect().Name,
			count,
			first,
			time.Since(start),
		)
	}
	query := "SELECT i.name, i.realm, COALESCE(NULLIF(i.status, ''), 'enabled') " +
		"FROM users i WHERE i.name > ? ORDER BY i.name ASC LIMIT ?"
	explain := "EXPLAIN QUERY PLAN "
	if s.Dialect().Dollar {
		explain = "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) "
	}
	rows, err := s.DB().QueryContext(ctx, s.Dialect().Rebind(explain+query), "user-04988", 11)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if s.Dialect().Dollar {
			err = rows.Scan(&line)
		} else {
			var id, parent, unused int
			err = rows.Scan(&id, &parent, &unused, &line)
		}
		if err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("late-page query plan:\n%s", plan.String())
	if !strings.Contains(strings.ToLower(plan.String()), "index") {
		t.Fatal("late page did not seek using an index")
	}
}

// TestAccIdentitySearchUpgrade checks that the access module's AfterMigrate
// hook fills the search names of rows written without one, so the name
// filters find them.
func TestAccIdentitySearchUpgrade(t *testing.T) {
	ctx := t.Context()
	db := sqltest.OpenSQLite(t, accsql.Module)
	// Rows with no search name, which the hook fills when it next runs, as
	// every open runs it.
	sqltest.Exec(t, db.DB(),
		"INSERT INTO users (name) VALUES ('ÉLODIE_%')",
		"INSERT INTO user_groups (name) VALUES ('ÉQUIPE_%')",
	)
	s := accsql.New(db)
	// A second run also proves completed backfills are repeatable.
	for range 2 {
		if err := accsql.Module.AfterMigrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		users, _, err := s.Users().ListSummaries(ctx, port.UserFilter{
			IdentityFilter: port.IdentityFilter{NameContains: "élodie_%"},
		}, kernel.Page{Limit: 1})
		if err != nil || len(users) != 1 || users[0].Name != "ÉLODIE_%" {
			t.Fatalf("upgraded users = %v, %v", users, err)
		}
		groups, _, err := s.Groups().
			ListNames(ctx, port.IdentityFilter{NameContains: "équipe_%"}, kernel.Page{Limit: 1})
		if err != nil || len(groups) != 1 || groups[0] != "ÉQUIPE_%" {
			t.Fatalf("upgraded groups = %v, %v", groups, err)
		}
	}
}

// accessThrough is the access module with its migrations cut at head, as a
// process of that version ran them. The backfills are left out: they belong
// to the current code, which may read columns the cut schema lacks.
func accessThrough(t *testing.T, head int) dialect.Module {
	t.Helper()
	module := accsql.Module
	module.AfterMigrate = nil
	files := fstest.MapFS{}
	for _, backend := range []string{"sqlite", "postgres"} {
		for _, entry := range storekit.Get[[]fs.DirEntry](t)(fs.ReadDir(migrations.FS, backend)) {
			var version int
			if _, err := fmt.Sscanf(entry.Name(), "%d_", &version); err != nil || version > head {
				continue
			}
			path := backend + "/" + entry.Name()
			files[path] = &fstest.MapFile{Data: storekit.Get[[]byte](t)(fs.ReadFile(migrations.FS, path))}
		}
	}
	module.Migrations = files
	return module
}

// TestAccSignInPendingUpgrade checks that 0015_user_sign_in_pending leaves
// every user stored before it not pending (P22 owner decision 47): such a
// user signed in or was created by an administrator, and a user wrongly
// marked could no longer sign in while scim.sign_in_provider is unset.
func TestAccSignInPendingUpgrade(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accessThrough(t, 14)}, func(db *dialect.Store) *dialect.Store { return db },
		func(t *testing.T, newDB func(*testing.T) *dialect.Store) {
			db, ctx := newDB(t), t.Context()
			// Written through the old columns: Users().Create names the one
			// this version does not have yet.
			sqltest.Exec(t, db.DB(),
				"INSERT INTO users (name) VALUES ('before-one')",
				"INSERT INTO users (name, internal_password_disabled) VALUES ('before-two', TRUE)",
				"INSERT INTO users (name, admin) VALUES ('before-admin', TRUE)",
			)
			if _, err := db.DB().ExecContext(ctx, "SELECT sign_in_pending FROM users"); err == nil {
				t.Fatal("the column exists before its migration: the test starts too late")
			}
			_, err := dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			storekit.Must(t, accsql.Module.AfterMigrate(ctx, db))
			us := accsql.New(db).Users()
			users, _, err := us.List(ctx, kernel.Page{})
			storekit.Must(t, err)
			if len(users) != 3 {
				t.Fatalf("users after the upgrade = %d, want 3", len(users))
			}
			for _, u := range users {
				if u.SignInPending {
					t.Errorf("user %q is pending after the upgrade", u.Name)
				}
			}
			// The upgraded store carries the mark both ways.
			storekit.Must(t, us.Create(ctx, model.User{Name: "after", SignInPending: true}))
			after := storekit.Get[model.User](t)(us.Get(ctx, "after"))
			if !after.SignInPending {
				t.Fatal("a pending user created after the upgrade reads not pending")
			}
			after.SignInPending = false
			storekit.Must(t, us.Update(ctx, after))
			if storekit.Get[model.User](t)(us.Get(ctx, "after")).SignInPending {
				t.Fatal("a cleared mark reads set")
			}
			// Down removes exactly the column, and up restores it cleared.
			_, err = dialect.Rollback(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access", 14)
			storekit.Must(t, err)
			if _, err := db.DB().ExecContext(ctx, "SELECT sign_in_pending FROM users"); err == nil {
				t.Fatal("the down migration kept the column")
			}
			_, err = dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			if storekit.Get[model.User](t)(us.Get(ctx, "before-two")).SignInPending {
				t.Fatal("down then up marked a user pending")
			}
		}, sqltest.WithPostgres())
}

// TestAccUserExternalIDUpgrade checks that 0018_user_external_id leaves every
// user stored before it without an identifier and otherwise as it was, that
// the upgraded store keeps one, and that the migration rolls back.
func TestAccUserExternalIDUpgrade(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accessThrough(t, 17)}, func(db *dialect.Store) *dialect.Store { return db },
		func(t *testing.T, newDB func(*testing.T) *dialect.Store) {
			db, ctx := newDB(t), t.Context()
			// Written through the old columns: Users().Create names the one
			// this version does not have yet.
			sqltest.Exec(t, db.DB(), "INSERT INTO users (name, email, sign_in_pending) VALUES ('before', 'before@example.com', TRUE)")
			const read = "SELECT external_id FROM users"
			if _, err := db.DB().ExecContext(ctx, read); err == nil {
				t.Fatal("the column exists before its migration: the test starts too late")
			}
			_, err := dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			storekit.Must(t, accsql.Module.AfterMigrate(ctx, db))
			us := accsql.New(db).Users()
			before := storekit.Get[model.User](t)(us.Get(ctx, "before"))
			if before.ExternalID != "" || before.Email != "before@example.com" || !before.SignInPending {
				t.Fatalf("after the upgrade = %+v", before)
			}
			before.ExternalID = "ext-1"
			storekit.Must(t, us.Update(ctx, before))
			storekit.Must(t, us.Create(ctx, model.User{Name: "after", ExternalID: "ext-1"}))
			for _, name := range []string{"before", "after"} {
				if got := storekit.Get[model.User](t)(us.Get(ctx, name)); got.ExternalID != "ext-1" {
					t.Fatalf("%s reads %q", name, got.ExternalID)
				}
			}
			// Down removes exactly the column, and up restores it empty.
			_, err = dialect.Rollback(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access", 17)
			storekit.Must(t, err)
			if _, err := db.DB().ExecContext(ctx, read); err == nil {
				t.Fatal("the down migration kept the column")
			}
			_, err = dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			if got := storekit.Get[model.User](t)(us.Get(ctx, "before")); got.ExternalID != "" || got.Email != "before@example.com" {
				t.Fatalf("after down and up = %+v", got)
			}
		}, sqltest.WithPostgres())
}
