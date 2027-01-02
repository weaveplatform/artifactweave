package sqltest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

var (
	pgOnce sync.Once
	pgDSN  string
	pgErr  error
)

// PostgresDSN returns the DSN of the PostgreSQL server that every test of the
// process shares: ARTIFACTWEAVE_TEST_POSTGRES_DSN when it is set, or else that
// of a digest-pinned PostgreSQL 17 container, database artifactweave with user and
// password aw, which the first call starts and later calls reuse. Without the
// variable it skips t in a -short run and where Docker cannot run Linux
// containers, and it fails t when the container does not start; a failed
// start is not retried, so every later call fails too. Tables a test creates
// in the server's public schema are seen by every other test of the process;
// ScratchDSN gives a test a schema of its own.
func PostgresDSN(t *testing.T) string {
	t.Helper()
	if dsn := os.Getenv("ARTIFACTWEAVE_TEST_POSTGRES_DSN"); dsn != "" {
		return dsn
	}
	containertest.RequireLinux(t)
	pgOnce.Do(func() {
		ctx := context.Background()
		image, err := containertest.ResolvePostgresImage(ctx)
		if err != nil {
			pgErr = err
			return
		}
		c, err := tcpostgres.Run(ctx, image,
			tcpostgres.WithDatabase("artifactweave"),
			tcpostgres.WithUsername("aw"),
			tcpostgres.WithPassword("aw"),
			// Federation scenarios share this server across parallel tests, each
			// with scratch schemas and multiple application connection pools. A
			// server keeps 25 connections from its start (#2902), so four
			// scenarios at once, each with three servers, hold 300.
			testcontainers.WithCmdArgs("-c", "max_connections=512"),
			tcpostgres.BasicWaitStrategies(),
		)
		if err != nil {
			pgErr = err
			return
		}
		pgDSN, pgErr = c.ConnectionString(ctx, "sslmode=disable")
	})
	if pgErr != nil {
		t.Fatalf("postgres container: %v", pgErr)
	}
	return pgDSN
}

// ScratchDSN creates an empty schema of its own on the server that dsn
// names and returns dsn with that schema as its search_path. pgx passes an
// unknown DSN parameter such as search_path to the server as a run-time
// parameter, so every connection of a pool opened with the result starts in
// the schema: unqualified tables are created and read there, and
// current_schema(), which the migrator's legacy-history check reads, names
// it. dsn is a postgres:// or postgresql:// URL or key=value pairs. The
// schema is dropped when t ends, after the cleanups registered later, such
// as closing a pool opened with the result, because one server serves every
// test of the process and may serve other processes too.
func ScratchDSN(t *testing.T, dsn string) string {
	t.Helper()
	admin := postgresDB(t, dsn)
	name := "scratch_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(t.Context(), "CREATE SCHEMA "+name); err != nil {
		t.Fatalf("create schema %s: %v", name, err)
	}
	t.Cleanup(func() {
		// Registered after admin's own cleanup, so it runs before admin closes;
		// t's context is already cancelled here.
		_, err := admin.ExecContext(context.Background(), "DROP SCHEMA "+name+" CASCADE")
		if err != nil {
			t.Errorf("drop schema %s: %v", name, err)
		}
	})
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " search_path=" + name
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

// Template creates a database of its own on the server that dsn names,
// passes its DSN to prepare, and returns a function that gives each test
// that calls it a copy of that database (CREATE DATABASE … TEMPLATE) and its
// DSN. Copying a migrated database costs about 0.08s where migrating an
// empty schema costs 0.70s, which is most of a contract case (#2588).
// prepare must close every connection it opens before it returns, because
// PostgreSQL copies no database that has a session; Template waits up to ten
// seconds for the server to end those sessions and fails t after that. Each
// copy is dropped when the test that asked for it ends, and the template when
// t ends, so t must outlive every test that copies it. dsn is a postgres://
// or postgresql:// URL or key=value pairs.
func Template(t *testing.T, dsn string, prepare func(ctx context.Context, dsn string) error) func(*testing.T) string {
	t.Helper()
	admin := postgresDB(t, dsn)
	tmpl := scratchDatabase(t, admin, "template_")
	if err := prepare(t.Context(), withDatabase(t, dsn, tmpl)); err != nil {
		t.Fatalf("prepare template %s: %v", tmpl, err)
	}
	// A pool's Close returns before the server has ended its sessions.
	const sessions = "SELECT COUNT(*) FROM pg_stat_activity WHERE datname = $1"
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var n int
		if err := admin.QueryRowContext(t.Context(), sessions, tmpl).Scan(&n); err != nil {
			t.Fatalf("sessions on template %s: %v", tmpl, err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("template %s still has %d sessions after prepare returned", tmpl, n)
		}
	}
	return func(t *testing.T) string {
		t.Helper()
		return withDatabase(t, dsn, scratchDatabase(t, admin, "copy_", tmpl))
	}
}

// scratchDatabase creates a database named prefix and a random suffix, as a
// copy of the template when one is given, and drops it, with any session
// still open on it, when t ends.
func scratchDatabase(t *testing.T, admin *sql.DB, prefix string, template ...string) string {
	t.Helper()
	name := prefix + strings.ToLower(rand.Text())
	from := ""
	if len(template) > 0 {
		from = " TEMPLATE " + template[0]
	}
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name+from); err != nil {
		t.Fatalf("create database %s: %v", name, err)
	}
	t.Cleanup(func() {
		// Runs before admin closes: admin's cleanup is t's, or that of a test
		// that outlives t.
		_, err := admin.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return name
}

// withDatabase returns dsn with its database replaced by name.
func withDatabase(t *testing.T, dsn, name string) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		// pgx keeps the last of a repeated key.
		return dsn + " dbname=" + name
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func postgresDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := postgres.OpenDB(dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
