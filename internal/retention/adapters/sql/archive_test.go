package sql_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	retsql "github.com/weaveplatform/artifactweave/internal/retention/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// The contract suite covers the archive store's behaviour; these drive its
// driver-failure paths, which a healthy database never takes: a closed
// pool and rows corrupted behind the store's back. They use SQLite because
// its dynamic typing lets a test store a value the column type forbids.

func TestAccArchiveClosedDatabase(t *testing.T) {
	s := retsql.New(sqltest.OpenSQLite(t, retsql.Module))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a := s.Archive()
	ex := model.ArchiveExecution{ID: 1}
	sqltest.Fails(t, map[string]error{
		"Archive.CreatePolicy":    a.CreatePolicy(ctx, model.ArchivePolicy{Key: "p"}),
		"Archive.Policy":          sqltest.Err(a.Policy(ctx, model.ArchiveSmartV2, "p")),
		"Archive.UpdatePolicy":    a.UpdatePolicy(ctx, model.ArchivePolicy{Key: "p"}),
		"Archive.DeletePolicy":    a.DeletePolicy(ctx, model.ArchiveSmartV2, "p"),
		"Archive.Policies":        sqltest.Err(a.Policies(ctx, model.ArchiveSmartV2)),
		"Archive.CreateExecution": sqltest.Err(a.CreateExecution(ctx, ex)),
		"Archive.Execution":       sqltest.Err(a.Execution(ctx, 1)),
		"Archive.UpdateExecution": a.UpdateExecution(ctx, ex),
		"Archive.Executions": sqltest.Err3(
			a.Executions(ctx, port.ExecutionFilter{}, kernel.Page{}),
		),
	})
}

func TestAccArchiveCorruptRows(t *testing.T) {
	s := retsql.New(sqltest.OpenSQLite(t, retsql.Module))
	ctx := context.Background()
	a := s.Archive()
	if err := a.CreatePolicy(
		ctx,
		model.ArchivePolicy{Key: "p", Family: model.ArchiveSmartV2},
	); err != nil {
		t.Fatal(err)
	}
	ex, err := a.CreateExecution(ctx, model.ArchiveExecution{Kind: model.ExecutionArchive})
	if err != nil {
		t.Fatal(err)
	}
	// Text where a number or boolean belongs.
	sqltest.Exec(t, s.DB(),
		"UPDATE archive_policies SET enabled = 'x'",
		"UPDATE archive_executions SET total = 'x'",
	)
	sqltest.Fails(t, map[string]error{
		"Archive.Policy":    sqltest.Err(a.Policy(ctx, model.ArchiveSmartV2, "p")),
		"Archive.Policies":  sqltest.Err(a.Policies(ctx, "")),
		"Archive.Execution": sqltest.Err(a.Execution(ctx, ex.ID)),
		"Archive.Executions": sqltest.Err3(
			a.Executions(ctx, port.ExecutionFilter{}, kernel.Page{}),
		),
	})
}

func TestAccArchivePolicyFamilyMigration(t *testing.T) {
	mods := []dialect.Module{retsql.Module}
	sqltest.RunModule(t, mods, retsql.New, func(t *testing.T, open func(*testing.T) *retsql.Store) {
		s := open(t)
		ctx := t.Context()
		if _, err := dialect.Rollback(ctx, s.DB(), s.Dialect(), mods, retsql.Module.Name, 5); err != nil {
			t.Fatal(err)
		}
		sqltest.Exec(t, s.DB(),
			`INSERT INTO archive_policies (key, family, project_key, created_at, criteria) VALUES
			 ('owned', 'smart_v2', 'alpha', 200, '{"repos":["release"]}'),
			 ('legacy', 'retention_v1', '', 150, '{"aqlQuery":"items.find({})"}'),
			 ('no-created', 'retention_v1', '', NULL, NULL)`,
			`INSERT INTO archive_executions (policy_key, kind, state, started_at) VALUES
			 ('owned', 'archive', 'COMPLETE', 250),
			 ('orphan', 'archive', 'COMPLETE', 210),
			 ('owned', 'archive', 'COMPLETE', 100),
			 ('owned', 'archive', 'COMPLETE', NULL),
			 ('no-created', 'archive', 'COMPLETE', 260),
			 ('owned', 'restore', 'COMPLETE', 260),
			 ('legacy', 'archive', 'COMPLETE', 175)`,
		)
		if _, err := dialect.Migrate(ctx, s.DB(), s.Dialect(), mods, ""); err != nil {
			t.Fatal(err)
		}
		a := s.Archive()
		p, err := a.Policy(ctx, model.ArchiveSmartV2, "owned")
		if err != nil || p.Generation == "" || string(p.Criteria) != `{"repos":["release"]}` {
			t.Fatalf("existing smart row: %+v, %v", p, err)
		}
		legacy, err := a.Policy(ctx, model.ArchiveRetentionV1, "legacy")
		if err != nil || string(legacy.Criteria) != `{"aqlQuery":"items.find({})"}` {
			t.Fatalf("existing legacy row: %+v, %v", legacy, err)
		}
		for _, tc := range []struct {
			name                string
			id                  int64
			family              model.ArchiveFamily
			project, generation string
		}{
			{"attributable smart", 1, p.Family, p.ProjectKey, p.Generation},
			{"orphan", 2, "", "", ""},
			{"before replacement", 3, "", "", ""},
			{"missing run time", 4, "", "", ""},
			{"missing policy time", 5, "", "", ""},
			{"restore", 6, "", "", ""},
			{"attributable legacy", 7, legacy.Family, legacy.ProjectKey, legacy.Generation},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, err := a.Execution(ctx, tc.id)
				if err != nil || e.PolicyFamily != tc.family || e.ProjectKey != tc.project || e.PolicyGeneration != tc.generation {
					t.Fatalf("execution attribution: %+v, %v", e, err)
				}
			})
		}
		if err := a.CreatePolicy(ctx, model.ArchivePolicy{Key: "owned", Family: model.ArchiveRetentionV1}); err != nil {
			t.Fatalf("same key in another family: %v", err)
		}
	}, sqltest.WithPostgres())
}

func TestAccArchivePolicyDocumentsSurviveReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "archive.db")
	open := func() *retsql.Store {
		t.Helper()
		db, err := sqlite.OpenDB(path, sqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := dialect.Migrate(ctx, db, sqlite.Dialect, []dialect.Module{retsql.Module}, ""); err != nil {
			t.Fatal(err)
		}
		return retsql.New(dialect.New(db, sqlite.Dialect, nil))
	}
	store := open()
	policies := []model.ArchivePolicy{
		{
			Key: "same-key", Family: model.ArchiveRetentionV1, Generation: "legacy",
			Criteria:   []byte(`{"packageRetention":true,"packageSearchCriteriaForm":{"packageType":"npm","extension":42}}`),
			Extensions: []byte(`{"legacyExtension":"yes"}`),
		},
		{
			Key: "same-key", Family: model.ArchiveSmartV2, Generation: "smart", ProjectKey: "alpha",
			Criteria:   []byte(`{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"],"extension":9007199254740993}`),
			Extensions: []byte(`{"smartExtension":{"a":null}}`),
		},
	}
	for _, p := range policies {
		if err := store.Archive().CreatePolicy(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	for _, want := range policies {
		got, err := reopened.Archive().Policy(ctx, want.Family, want.Key)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s document after reopening: %+v, %v", want.Family, got, err)
		}
	}
}
