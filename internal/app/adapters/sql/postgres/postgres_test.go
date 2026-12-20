package postgres_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/postgres"
	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	platsqltest "github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

func TestAccContract(t *testing.T) {
	dsn := platsqltest.PostgresDSN(t)
	k, err := crypt.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	opts := postgres.Options{Options: appsql.Options{Keyring: k}, MaxOpenConns: 8}
	// Production Open migrates the template once; each case gets a copy, which
	// Open then finds migrated, as a restarted server does. Migrating an empty
	// schema per case took the package to its timeout (#2588).
	// TestAccSchemaGolden and TestAccStreamsMigrateAlone migrate from empty and
	// exercise the down migrations.
	copyOf := platsqltest.Template(t, dsn, func(ctx context.Context, dsn string) error {
		s, err := postgres.Open(ctx, dsn, opts)
		if err != nil {
			return err
		}
		return s.Close()
	})
	appstoretest.Run(t, func(t *testing.T) appstoretest.Store {
		s, err := postgres.Open(t.Context(), copyOf(t), opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestAccOpenErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := postgres.Open(
		ctx,
		"",
		postgres.Options{},
	); !errors.Is(
		err,
		pgdrv.ErrDSNRequired,
	) {
		t.Fatalf("empty DSN: %v", err)
	}
	if _, err := postgres.Open(ctx, "postgres://%zz", postgres.Options{}); err == nil {
		t.Fatal("a malformed DSN parsed")
	}
	// Nothing listens on port 1, so the ping fails fast.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := postgres.Open(ctx, "postgres://aw@127.0.0.1:1/aw?connect_timeout=2",
		postgres.Options{ConnMaxLifetime: time.Minute}); err == nil {
		t.Fatal("connected to a closed port")
	}
}

func TestAccKeyRotation(t *testing.T) {
	dsn := platsqltest.PostgresDSN(t)
	first := true
	appstoretest.Rotation(t, func(t *testing.T, k *crypt.Keyring) *appsql.Store {
		s, err := postgres.Open(
			context.Background(),
			dsn,
			postgres.Options{Options: appsql.Options{Keyring: k}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if first {
			appstoretest.Reset(t, s.DB(), pgdrv.Dialect)
			first = false
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// TestAccLegacyHistoryRefused opens a database whose history predates the
// per-module migration streams: the store and the migrator refuse it and
// write nothing. It runs in a scratch schema, so the refused history never
// meets the server's shared schema.
func TestAccLegacyHistoryRefused(t *testing.T) {
	ctx := t.Context()
	dsn := scratchSchema(t)
	appstoretest.LegacyHistoryRefused(t, openUnmigrated(t, dsn).DB(), pgdrv.Dialect, func() error {
		refused, err := postgres.Open(ctx, dsn, postgres.Options{})
		if err == nil {
			_ = refused.Close()
		}
		return err
	})
}

// TestAccStreamsMigrateAlone migrates each module's stream up and down on its
// own in an empty scratch schema. A baseline that references a table of
// another stream, such as a foreign key across modules, fails here, because
// that table does not exist (decision 0044, "No cross-module foreign keys").
func TestAccStreamsMigrateAlone(t *testing.T) {
	mods := appsql.Modules()
	for _, m := range mods {
		t.Run(m.Name, func(t *testing.T) {
			ctx := t.Context()
			db := openUnmigrated(t, scratchSchema(t)).DB()
			up, err := dialect.Migrate(ctx, db, pgdrv.Dialect, mods, m.Name)
			if err != nil || len(up) == 0 {
				t.Fatalf("Migrate %s = %v, %v", m.Name, up, err)
			}
			got, err := platsqltest.Schema(ctx, db, pgdrv.Dialect.Name)
			if err != nil || got == "\n" {
				t.Fatalf("Migrate %s created no table (%v)", m.Name, err)
			}
			down, err := dialect.Rollback(ctx, db, pgdrv.Dialect, mods, m.Name, 0)
			if err != nil || len(down) != len(up) {
				t.Fatalf("Rollback %s = %v, %v; want %v reverted", m.Name, down, err, up)
			}
			got, err = platsqltest.Schema(ctx, db, pgdrv.Dialect.Name)
			if err != nil || got != "\n" {
				t.Fatalf("Rollback %s left (%v):\n%s", m.Name, err, got)
			}
		})
	}
}

// scratchSchema creates an empty schema of its own on the test server and
// returns a DSN that selects it. pgx passes an unknown DSN parameter such as
// search_path to the server as a run-time parameter, so every connection of a
// pool opened with the DSN starts in the schema, and current_schema(), which
// the migrator's probe and platsqltest.Schema read, names it. The schema is
// dropped when the test ends, because one server serves every test of the
// binary.
func scratchSchema(t *testing.T) string {
	t.Helper()
	dsn := platsqltest.PostgresDSN(t)
	name := "scratch_" + strings.ToLower(rand.Text())
	admin := openUnmigrated(t, dsn)
	if _, err := admin.DB().ExecContext(t.Context(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Registered after admin's own cleanup, so it runs before admin closes.
		drop := "DROP SCHEMA " + name + " CASCADE"
		if _, err := admin.DB().ExecContext(context.Background(), drop); err != nil {
			t.Errorf("drop schema %s: %v", name, err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", name)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " search_path=" + name
}

// openUnmigrated opens a store over dsn without migrating, closed when the
// test ends.
func openUnmigrated(t *testing.T, dsn string) *appsql.Store {
	t.Helper()
	s, err := postgres.Open(t.Context(), dsn,
		postgres.Options{Options: appsql.Options{SkipMigrate: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestAccRemoteCachePersistence(t *testing.T) {
	dsn := platsqltest.PostgresDSN(t)
	open := func() *appsql.Store {
		s, err := postgres.Open(context.Background(), dsn, postgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	appstoretest.RemoteLayoutPersistence(t, open(), open)
}

func TestAccRepositoryHeaderSecrets(t *testing.T) {
	dsn := platsqltest.PostgresDSN(t)
	first := true
	appstoretest.RepositoryHeaderEnvironmentRename(
		t,
		func(t *testing.T, k *crypt.Keyring) *appsql.Store {
			s, err := postgres.Open(
				t.Context(),
				dsn,
				postgres.Options{Options: appsql.Options{Keyring: k}},
			)
			if err != nil {
				t.Fatal(err)
			}
			if first {
				appstoretest.Reset(t, s.DB(), pgdrv.Dialect)
				first = false
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
	)
}

func TestAccRepositoryHeaderMigration(t *testing.T) {
	dsn := platsqltest.PostgresDSN(t)
	first := true
	appstoretest.RepositoryHeadersOpen(t, func(t *testing.T, k *crypt.Keyring) *appsql.Store {
		s, err := postgres.Open(
			t.Context(),
			dsn,
			postgres.Options{Options: appsql.Options{Keyring: k}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if first {
			appstoretest.Reset(t, s.DB(), pgdrv.Dialect)
			first = false
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}
