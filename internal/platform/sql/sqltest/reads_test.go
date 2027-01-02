package sqltest_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// twice reads the number of things in two statements that run run together.
func twice(run func(*dialect.Store, context.Context, func(context.Context) error) error) []sqltest.Read[*dialect.Store] {
	return []sqltest.Read[*dialect.Store]{{
		Name: "twice",
		Prepare: func(_ *testing.T, s *dialect.Store) (func(context.Context) (any, error), func(context.Context) error) {
			read := func(ctx context.Context) (any, error) {
				var n [2]int
				err := run(s, ctx, func(ctx context.Context) error {
					for i := range n {
						if err := s.Q(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM things").Scan(&n[i]); err != nil {
							return s.Wrap("count", err)
						}
					}
					return nil
				})
				return n, err
			}
			return read, func(ctx context.Context) error {
				_, err := s.Exec(ctx, "insert", "INSERT INTO things (name) VALUES (?)", "a")
				return err
			}
		},
	}}
}

// TestAccRunReads holds a read in ReadTx to pass RunReads. The cases "RunReads
// ..." of TestAccHarnessFailsTheTest hold that one in Tx, one with no
// transaction and one of a single statement do not.
func TestAccRunReads(t *testing.T) {
	sqltest.RunReads(t, []dialect.Module{things}, asIs, twice((*dialect.Store).ReadTx))
}
