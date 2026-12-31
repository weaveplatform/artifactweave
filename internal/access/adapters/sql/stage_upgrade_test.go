package sql_test

import (
	"testing"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestAccStageCategoryUpgrade checks that 0016_stage_categories makes every
// environment stored before it a promote stage whose times are unknown: a
// lifecycle would not promote through a stage of any other category, and a
// made-up time would read as a fact.
func TestAccStageCategoryUpgrade(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{accessThrough(t, 15)}, func(db *dialect.Store) *dialect.Store { return db },
		func(t *testing.T, newDB func(*testing.T) *dialect.Store) {
			db, ctx := newDB(t), t.Context()
			// Written through the old columns: CreateEnvironment names the
			// ones this version does not have yet.
			sqltest.Exec(t, db.DB(), "INSERT INTO environments (name) VALUES ('BEFORE')")
			if _, err := db.DB().ExecContext(ctx, "SELECT category FROM environments"); err == nil {
				t.Fatal("the column exists before its migration: the test starts too late")
			}
			_, err := dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			before := model.Environment{Name: "BEFORE", Category: accessapi.StagePromote}
			ps := accsql.New(db).Projects()
			storekit.Same(t, "after the upgrade", []model.Environment{before},
				storekit.Get[[]model.Environment](t)(ps.Environments(ctx, "")))

			// Down removes exactly the columns, and up starts them afresh.
			storekit.Must(t, ps.UpdateEnvironment(ctx, model.Environment{
				Name: "BEFORE", Category: accessapi.StageNone, Modified: storekit.At(1),
			}))
			_, err = dialect.Rollback(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access", 15)
			storekit.Must(t, err)
			for _, column := range []string{"category", "created_ms", "modified_ms"} {
				if _, err := db.DB().ExecContext(ctx, "SELECT "+column+" FROM environments"); err == nil {
					t.Errorf("the down migration kept %s", column)
				}
			}
			_, err = dialect.Migrate(ctx, db.DB(), db.Dialect(), []dialect.Module{accsql.Module}, "access")
			storekit.Must(t, err)
			storekit.Same(t, "after down and up", []model.Environment{before},
				storekit.Get[[]model.Environment](t)(ps.Environments(ctx, "")))
		}, sqltest.WithPostgres())
}
