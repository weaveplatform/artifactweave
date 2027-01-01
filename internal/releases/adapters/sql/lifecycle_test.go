package sql_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	relsql "github.com/weaveplatform/artifactweave/internal/releases/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// The release bundle v2 stores' driver-failure paths, as bundles_test.go
// drives the bundle store's: a closed pool, corrupt rows, and statements a
// trigger or a dropped table makes fail inside the stores' own
// transactions.

var (
	v2Version  = model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0"}
	v2Promoted = time.Date(2026, 10, 13, 14, 45, 12, 0, time.UTC)
	v2All      = port.Window{Limit: 10}
	v2File     = model.VersionFile{
		PackageType: "generic", Path: "a.bin", SourceRepository: "generic-dev", SHA256: "aa",
		SourceIDs: []int{0}, Properties: []model.Property{{Key: "k", Values: []string{"v"}}},
	}
	v2Target = model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", Placed: true}
)

// lifecycleStore opens a SQLite store holding v2Version with one file, one
// completed promotion at v2Promoted with one file at its target, and the
// version's deleted snapshot.
func lifecycleStore(t *testing.T) *relsql.Store {
	t.Helper()
	ctx := context.Background()
	s := relsql.New(sqltest.OpenSQLite(t, relsql.Module))
	v := model.Version{Key: v2Version, Status: model.VersionCompleted, Messages: []string{"m"}, Created: v2Promoted}
	for _, err := range []error{
		s.Versions().Create(ctx, v),
		s.VersionFiles().Add(ctx, v2Version, []model.VersionFile{v2File}),
		s.Promotions().Create(ctx, model.Promotion{
			Key: v2Version, Created: v2Promoted, Stage: "QA", Status: model.PromotionCompleted,
			Messages: []string{"m"}, IncludedRepositories: []string{"generic-qa"},
		}),
		s.Promotions().AddFiles(ctx, v2Version, v2Promoted, []model.PromotedFile{v2Target}),
		s.DeletedVersions().Put(ctx, model.DeletedVersion{Version: v, Files: []model.VersionFile{v2File}, DeletedAt: v2Promoted}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// v2Reads is every read of the four stores that scans a row of
// lifecycleStore's.
func v2Reads(ctx context.Context, s *relsql.Store) map[string]error {
	return map[string]error{
		"Versions.Get":          sqltest.Err(s.Versions().Get(ctx, v2Version)),
		"Versions.GetForUpdate": sqltest.Err(s.Versions().GetForUpdate(ctx, v2Version)),
		"Versions.List": pageErr(s.Versions().List(ctx, port.VersionQuery{
			Repository: v2Version.Repository, Window: v2All,
		})),
		// The lists that read every row the query selects.
		"Versions.List with a predicate": pageErr(s.Versions().List(ctx, port.VersionQuery{
			Repository: v2Version.Repository, Window: v2All, Allowed: func(model.VersionKey) bool { return true },
		})),
		"Versions.List by semantic version": pageErr(s.Versions().List(ctx, port.VersionQuery{
			Repository: v2Version.Repository, Window: v2All, OrderBy: port.OrderSemver,
		})),
		"VersionFiles.List": pageErr(s.VersionFiles().List(ctx, v2Version, v2All)),
		"Promotions.Get":    sqltest.Err(s.Promotions().Get(ctx, v2Version, v2Promoted)),
		"Promotions.List": pageErr(s.Promotions().List(ctx, port.PromotionQuery{
			Repository: v2Version.Repository, Name: v2Version.Name, Window: v2All,
		})),
		"Promotions.Latest":     sqltest.Err(s.Promotions().Latest(ctx, v2Version)),
		"Promotions.Files":      pageErr(s.Promotions().Files(ctx, v2Version, v2Promoted, v2All)),
		"Promotions.Protecting": sqltest.Err(s.Promotions().Protecting(ctx, v2Target.Repository, v2Target.Path)),
		"Promotions.ByStage":    pageErr(s.Promotions().ByStage(ctx, v2Version.Repository, "QA", v2All)),
		"DeletedVersions.Get":   sqltest.Err(s.DeletedVersions().Get(ctx, v2Version)),
		"DeletedVersions.List":  pageErr(s.DeletedVersions().List(ctx, v2Version.Repository, "", false, v2All)),
	}
}

func TestAccLifecycleClosedDatabase(t *testing.T) {
	s := relsql.New(sqltest.OpenSQLite(t, relsql.Module))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	calls := v2Reads(ctx, s)
	for name, err := range map[string]error{
		"Versions.Create": s.Versions().Create(ctx, model.Version{Key: v2Version}),
		"Versions.Update": s.Versions().Update(ctx, model.Version{Key: v2Version}),
		"Versions.Delete": s.Versions().Delete(ctx, v2Version),
		"Versions.Names":  sqltest.Err(s.Versions().Names(ctx, v2Version.Repository, nil)),
		"Versions.Groups": pageErr(s.Versions().Groups(ctx, port.GroupQuery{
			Repository: v2Version.Repository, Window: v2All,
		})),
		"VersionFiles.Add":        s.VersionFiles().Add(ctx, v2Version, []model.VersionFile{v2File}),
		"VersionFiles.Replace":    s.VersionFiles().Replace(ctx, v2Version, nil),
		"VersionFiles.Containing": sqltest.Err(s.VersionFiles().Containing(ctx, "", "aa", "", "")),
		"Promotions.Create":       s.Promotions().Create(ctx, model.Promotion{Key: v2Version, Created: v2Promoted}),
		"Promotions.Update":       s.Promotions().Update(ctx, model.Promotion{Key: v2Version, Created: v2Promoted}),
		"Promotions.Delete":       s.Promotions().Delete(ctx, v2Version, v2Promoted),
		"Promotions.AddFiles":     s.Promotions().AddFiles(ctx, v2Version, v2Promoted, []model.PromotedFile{v2Target}),
		"DeletedVersions.Put":     s.DeletedVersions().Put(ctx, model.DeletedVersion{Version: model.Version{Key: v2Version}}),
		"DeletedVersions.Remove":  s.DeletedVersions().Remove(ctx, v2Version),
	} {
		calls[name] = err
	}
	sqltest.Fails(t, calls)
	// A failure of the database is the store's, not a missing record.
	for name, err := range calls {
		if errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s on a closed database = %v", name, err)
		}
	}
}

func TestAccLifecycleCorruptRows(t *testing.T) {
	s := lifecycleStore(t)
	ctx := context.Background()
	// Each round corrupts one thing a scan reads in every table: a JSON
	// list or a boolean, then a number or a list read after the first. A
	// promotion has no column but its key's that a scan can refuse.
	for _, stmts := range [][]string{
		{
			"UPDATE release_bundle_v2_versions SET messages = '{'",
			"UPDATE release_bundle_v2_files SET source_ids = '{'",
			"UPDATE release_bundle_v2_promotions SET messages = '{'",
			"UPDATE release_bundle_v2_promoted_files SET placed = 'x'",
			"UPDATE release_bundle_v2_deleted SET snapshot = '{'",
		},
		{
			"UPDATE release_bundle_v2_versions SET messages = NULL, artifact_count = 'x'",
			"UPDATE release_bundle_v2_files SET source_ids = NULL, size = 'x'",
			"UPDATE release_bundle_v2_promotions SET messages = NULL, included_repositories = '{'",
			"UPDATE release_bundle_v2_deleted SET snapshot = '{}', deleted_ms = 'x'",
		},
	} {
		sqltest.Exec(t, s.DB(), stmts...)
		sqltest.Fails(t, v2Reads(ctx, s))
	}
	sqltest.Exec(t, s.DB(),
		"UPDATE release_bundle_v2_files SET size = 0, properties = '{'",
		// A group reads no list of a version, only its creation time.
		"UPDATE release_bundle_v2_versions SET created_ms = 'x'",
	)
	sqltest.Fails(t, map[string]error{
		"VersionFiles.List": pageErr(s.VersionFiles().List(ctx, v2Version, v2All)),
		"Versions.Groups": pageErr(s.Versions().Groups(ctx, port.GroupQuery{
			Repository: v2Version.Repository, Window: v2All,
		})),
	})
}

// A failing statement inside a store's own transaction leaves the rows as
// they were, and a failure that is not a duplicate is not reported as one.
func TestAccLifecycleFailingStatements(t *testing.T) {
	s := lifecycleStore(t)
	ctx := context.Background()
	other := model.VersionFile{PackageType: "generic", Path: "b.bin"}
	sqltest.Exec(t, s.DB(),
		sqltest.FailTrigger("INSERT", "release_bundle_v2_files"),
		sqltest.FailTrigger("INSERT", "release_bundle_v2_promotions"),
		sqltest.FailTrigger("INSERT", "release_bundle_v2_promoted_files"),
	)
	calls := map[string]error{
		"VersionFiles.Add": s.VersionFiles().Add(ctx, v2Version, []model.VersionFile{other}),
		// The clear succeeds and the insert after it fails.
		"VersionFiles.Replace": s.VersionFiles().Replace(ctx, v2Version, []model.VersionFile{other}),
		"Promotions.Create": s.Promotions().Create(ctx, model.Promotion{
			Key: v2Version, Created: v2Promoted.Add(time.Second), Stage: "PROD",
		}),
		"Promotions.AddFiles": s.Promotions().AddFiles(ctx, v2Version, v2Promoted,
			[]model.PromotedFile{{Repository: "generic-qa", Path: "b.bin"}}),
	}
	sqltest.Fails(t, calls)
	for name, err := range calls {
		if errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s with a failing insert = %v", name, err)
		}
	}
	files, total, err := s.VersionFiles().List(ctx, v2Version, v2All)
	if err != nil || total != 1 || len(files) != 1 || files[0].Path != v2File.Path {
		t.Fatalf("the files after a failed replace = %v, total %d, %v", files, total, err)
	}
	promoted, total, err := s.Promotions().Files(ctx, v2Version, v2Promoted, v2All)
	if err != nil || total != 1 || len(promoted) != 1 || promoted[0] != v2Target {
		t.Fatalf("the promoted files after a failed add = %v, total %d, %v", promoted, total, err)
	}

	// The clear of a replace fails before anything is written.
	sqltest.Exec(t, s.DB(), sqltest.FailTrigger("DELETE", "release_bundle_v2_files"))
	sqltest.Fails(t, map[string]error{
		"VersionFiles.Replace": s.VersionFiles().Replace(ctx, v2Version, nil),
	})

	// The version and the promotion are found, and their files' tables are
	// gone: the count fails.
	sqltest.Exec(t, s.DB(),
		sqltest.DropTable("release_bundle_v2_files"),
		sqltest.DropTable("release_bundle_v2_promoted_files"),
	)
	sqltest.Fails(t, map[string]error{
		"VersionFiles.List": pageErr(s.VersionFiles().List(ctx, v2Version, v2All)),
		"Promotions.Files":  pageErr(s.Promotions().Files(ctx, v2Version, v2Promoted, v2All)),
	})
}
