package sqltest_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

func openPostgres(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := postgres.OpenDB(dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// keyValue rewrites a postgres:// URL in the key=value form of a DSN.
func keyValue(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	kv := []string{
		"host=" + u.Hostname(), "port=" + u.Port(), "user=" + u.User.Username(),
		"password=" + password, "dbname=" + strings.TrimPrefix(u.Path, "/"),
	}
	for k, vs := range u.Query() {
		kv = append(kv, k+"="+vs[0])
	}
	return strings.Join(kv, " ")
}

// TestAccPostgresDSN checks that every call in the process returns the one
// shared server, which answers.
func TestAccPostgresDSN(t *testing.T) {
	dsn := sqltest.PostgresDSN(t)
	if again := sqltest.PostgresDSN(t); again != dsn {
		t.Fatalf("a second call returned %q; want the shared server %q", again, dsn)
	}
	db := openPostgres(t, dsn)
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ARTIFACTWEAVE_TEST_POSTGRES_DSN") == "" {
		var database, user string
		const query = "SELECT current_database(), current_user, current_setting('max_connections')::integer"
		var maxConnections int
		err := db.QueryRowContext(t.Context(), query).Scan(&database, &user, &maxConnections)
		if err != nil || database != "artifactweave" || user != "aw" || maxConnections != 256 {
			t.Fatalf("shared server database/user/connections = %q/%q/%d (%v), want artifactweave/aw/256",
				database, user, maxConnections, err)
		}
	}
}

// TestAccScratchDSN checks, for a DSN in URL and in key=value form, that
// each call gives an empty schema of its own, which every connection of a
// pool opened with the result starts in, and that the schema is gone once
// the test that asked for it has ended.
func TestAccScratchDSN(t *testing.T) {
	dsn := sqltest.PostgresDSN(t)
	admin := openPostgres(t, dsn)
	forms := []struct{ name, dsn string }{{"url", dsn}, {"key-value", keyValue(t, dsn)}}
	for _, form := range forms {
		var schemas []string
		t.Run(form.name, func(t *testing.T) {
			ctx := t.Context()
			for range 2 {
				db := openPostgres(t, sqltest.ScratchDSN(t, form.dsn))
				var seen []string
				for range 2 {
					// Both connections stay held, so the pool opens a second.
					c, err := db.Conn(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = c.Close() }()
					var schema string
					row := c.QueryRowContext(ctx, "SELECT current_schema()")
					if err := row.Scan(&schema); err != nil {
						t.Fatal(err)
					}
					seen = append(seen, schema)
				}
				fresh := !slices.Contains(schemas, seen[0])
				if seen[0] != seen[1] || !fresh || !strings.HasPrefix(seen[0], "scratch_") {
					t.Fatalf("schemas %v after %v; want one new scratch schema", seen, schemas)
				}
				schemas = append(schemas, seen[0])
				var n int
				err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables "+
					"WHERE table_schema = current_schema()").Scan(&n)
				if err != nil || n != 0 {
					t.Fatalf("the scratch schema holds %d tables (%v); want none", n, err)
				}
			}
		})
		for _, schema := range schemas {
			var n int
			q := "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = $1"
			err := admin.QueryRowContext(t.Context(), q, schema).Scan(&n)
			if err != nil || n != 0 {
				t.Fatalf("schema %s outlived its test (%d, %v)", schema, n, err)
			}
		}
	}
}

// TestAccTemplate checks, for a DSN in URL and in key=value form, that each
// copy holds what prepare wrote to the template and nothing another copy
// wrote, and that every copy is gone once the test that asked for it has
// ended and the template once the test that made it has.
func TestAccTemplate(t *testing.T) {
	dsn := sqltest.PostgresDSN(t)
	admin := openPostgres(t, dsn)
	exists := func(t *testing.T, name string) bool {
		t.Helper()
		var n int
		q := "SELECT COUNT(*) FROM pg_database WHERE datname = $1"
		if err := admin.QueryRowContext(t.Context(), q, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	database := func(t *testing.T, db *sql.DB) string {
		t.Helper()
		var name string
		if err := db.QueryRowContext(t.Context(), "SELECT current_database()").Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}
	for _, form := range []struct{ name, dsn string }{{"url", dsn}, {"key-value", keyValue(t, dsn)}} {
		var template string
		var copies []string
		t.Run(form.name, func(t *testing.T) {
			copyOf := sqltest.Template(t, form.dsn, func(ctx context.Context, dsn string) error {
				db, err := postgres.OpenDB(dsn, postgres.Options{})
				if err != nil {
					return err
				}
				defer func() { _ = db.Close() }()
				if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&template); err != nil {
					return err
				}
				_, err = db.ExecContext(ctx, "CREATE TABLE seed (v text); INSERT INTO seed VALUES ('template')")
				return err
			})
			for i := range 2 {
				t.Run("copy", func(t *testing.T) {
					db := openPostgres(t, copyOf(t))
					name := database(t, db)
					copies = append(copies, name)
					if !strings.HasPrefix(name, "copy_") || name == template {
						t.Fatalf("copy %d is database %q of template %q; want a copy_ database of its own", i, name, template)
					}
					var rows []string
					r, err := db.QueryContext(t.Context(), "SELECT v FROM seed ORDER BY v")
					if err != nil {
						t.Fatal(err)
					}
					for r.Next() {
						var v string
						if err := r.Scan(&v); err != nil {
							t.Fatal(err)
						}
						rows = append(rows, v)
					}
					if err := r.Err(); err != nil || !slices.Equal(rows, []string{"template"}) {
						t.Fatalf("copy %d holds %v (%v); want only the template's row", i, rows, err)
					}
					// The next copy must not see this row.
					if _, err := db.ExecContext(t.Context(), "INSERT INTO seed VALUES ('copy')"); err != nil {
						t.Fatal(err)
					}
				})
				if exists(t, copies[len(copies)-1]) {
					t.Fatalf("copy %s outlived its test", copies[len(copies)-1])
				}
			}
			if !exists(t, template) {
				t.Fatalf("template %s is gone before the test that made it ended", template)
			}
		})
		if !strings.HasPrefix(template, "template_") || exists(t, template) {
			t.Fatalf("template %q outlived its test, or is not a template_ database", template)
		}
	}
}
