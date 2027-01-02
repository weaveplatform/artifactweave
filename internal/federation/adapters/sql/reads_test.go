package sql_test

import (
	"context"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	fedsql "github.com/weaveplatform/artifactweave/internal/federation/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// page is what a paged read of a run's items returns.
type page[I any] struct {
	Items []I
	Next  string
}

// TestAccReplicationReadsBesideTheWriter: the reads of a pull's, a push's and
// an execution's progress need no writer and return one state (issue 2913).
// The run they check first and the item they return come from two statements.
func TestAccReplicationReadsBesideTheWriter(t *testing.T) {
	pull := func(name string, call func(context.Context, port.PullProgressStore, model.PullItem) (any, error)) sqltest.Read[*fedsql.Store] {
		return sqltest.Read[*fedsql.Store]{
			Name: name,
			Prepare: func(t *testing.T, s *fedsql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				p := s.PullProgress()
				binding := model.PullBinding{
					TargetKey: "target", TargetRevision: "configuration",
					Source: artifactsapi.PullRepository{Repository: artifactsapi.TransferRepository{
						Key: "remote", Incarnation: "owning-remote", Generation: "generation", PackageType: repo.Generic,
					}, Revision: strings.Repeat("a", 64)},
					Credential: kernel.CredentialReference{Name: "author", TokenID: "original-token"}, Root: "selected",
				}
				run := storekit.Get[model.PullRun](t)(p.Create(t.Context(), "pull", binding, time.Unix(1, 0)))
				i := storekit.Get[model.PullItem](t)(p.CreateItem(t.Context(), model.PullItem{
					Run: run.Reference, Action: model.PullFetch, Path: "selected/a", Phase: model.PullIntent, Version: 1, Updated: run.Started,
					Source: &artifactsapi.PullItem{
						Repository: binding.Source, Selection: binding.Selection(), Path: "selected/a", UpstreamPath: "source/a",
						Size: 4, Actual: kernel.Checksums{SHA256: strings.Repeat("b", 64)}, Version: strings.Repeat("c", 64),
					},
				}))
				done := kernel.Clone(i)
				done.Version++
				done.Phase, done.Outcome = model.PullItemComplete, model.PullSucceeded
				done.Cache = &artifactsapi.PullCached{
					Item: *done.Source, Representation: strings.Repeat("d", 64), Version: strings.Repeat("e", 64),
				}
				return func(ctx context.Context) (any, error) { return call(ctx, p, i) },
					func(ctx context.Context) error { return p.AdvanceItem(ctx, i.Version, done) }
			},
		}
	}
	push := func(name string, call func(context.Context, port.PushProgressStore, model.PushItem) (any, error)) sqltest.Read[*fedsql.Store] {
		return sqltest.Read[*fedsql.Store]{
			Name: name,
			Prepare: func(t *testing.T, s *fedsql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				p := s.PushProgress()
				run := storekit.Get[model.PushRun](t)(p.Create(t.Context(), "push", pushSQLBinding(), time.Unix(1, 0)))
				i := storekit.Get[model.PushItem](t)(p.CreateItem(t.Context(), pushSQLIntent(run)))
				verified := kernel.Clone(i)
				verified.Version++
				verified.Phase = model.PushContentVerified
				verified.VerifiedTarget = &model.PushTargetSnapshot{Actual: i.Source.Actual, Size: i.Source.Size}
				return func(ctx context.Context) (any, error) { return call(ctx, p, i) },
					func(ctx context.Context) error { return p.AdvanceItem(ctx, i.Version, verified) }
			},
		}
	}
	sqltest.RunReads(t, []dialect.Module{fedsql.Module}, fedsql.New, []sqltest.Read[*fedsql.Store]{
		pull("PullItem", func(ctx context.Context, p port.PullProgressStore, i model.PullItem) (any, error) {
			return p.Item(ctx, i.Run, i.Action, i.Path)
		}),
		pull("PullNextPending", func(ctx context.Context, p port.PullProgressStore, i model.PullItem) (any, error) {
			next, found, err := p.NextPending(ctx, i.Run)
			return struct {
				Item  model.PullItem
				Found bool
			}{next, found}, err
		}),
		pull("PullItems", func(ctx context.Context, p port.PullProgressStore, i model.PullItem) (any, error) {
			items, next, err := p.Items(ctx, i.Run, false, kernel.Page{})
			return page[model.PullItem]{items, next}, err
		}),
		push("PushItem", func(ctx context.Context, p port.PushProgressStore, i model.PushItem) (any, error) {
			return p.Item(ctx, i.Run, i.Action, i.Path)
		}),
		push("PushItems", func(ctx context.Context, p port.PushProgressStore, i model.PushItem) (any, error) {
			items, next, err := p.Items(ctx, i.Run, false, kernel.Page{})
			return page[model.PushItem]{items, next}, err
		}),
		{
			Name: "ExecutionEffect",
			Prepare: func(t *testing.T, s *fedsql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				e := s.Executions()
				run := storekit.Get[model.ExecutionRun](t)(e.Create(t.Context(), "run", executionSQLBinding(), time.Unix(1, 0)))
				effect := sqlEffect(run)
				storekit.Must(t, s.Tx(t.Context(), func(ctx context.Context) error { return e.RecordEffect(ctx, effect) }))
				done := effect
				done.Version++
				done.Outcome, done.Paths, done.Updated = model.EffectSucceeded, []string{effect.Path}, time.Unix(3, 0)
				return func(ctx context.Context) (any, error) { return e.Effect(ctx, run.Reference, effect.OperationKey) },
					func(ctx context.Context) error { return e.RecordEffect(ctx, done) }
			},
		},
	})
}
