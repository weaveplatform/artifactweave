package sqltest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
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
	reads := twice((*dialect.Store).ReadTx)
	prepare := reads[0].Prepare
	sqltest.RunReads(t, []dialect.Module{things}, asIs, append(reads, sqltest.Read[*dialect.Store]{
		Name: "once", Single: true,
		Prepare: func(t *testing.T, s *dialect.Store) (func(context.Context) (any, error), func(context.Context) error) {
			_, change := prepare(t, s)
			return func(ctx context.Context) (any, error) {
				return s.Exists(ctx, "find", "SELECT 1 FROM things")
			}, change
		},
	}))
}

// TestAccOpenImpatient: beside a transaction that holds the writer, ReadTx
// answers and Tx fails for the busy store.
func TestAccOpenImpatient(t *testing.T) {
	s := sqltest.OpenImpatient(t, []dialect.Module{things}, asIs)
	none := func(context.Context) error { return nil }
	if err := s.Tx(t.Context(), func(context.Context) error {
		if err := s.ReadTx(t.Context(), none); err != nil {
			t.Errorf("ReadTx beside the writer: %v", err)
		}
		if err := s.Tx(t.Context(), none); !errors.Is(err, kernel.ErrStoreBusy) {
			t.Errorf("Tx beside the writer: %v, want a busy store", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
