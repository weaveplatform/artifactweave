package sql_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	wrksql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// TestAccReadsBesideTheWriter: a worker's and a chain's reads, in the store
// and in the definitions service over it, need no writer and return one state
// (issue 2913).
func TestAccReadsBesideTheWriter(t *testing.T) {
	worker := func(text string) model.Worker {
		return model.Worker{
			Key: "w", Action: "AFTER_CREATE", Description: text, Properties: map[string]string{"team": text},
			Created: storekit.At(1), Updated: storekit.At(1),
		}
	}
	chain := func(text string) model.Chain {
		return model.Chain{Key: "c", ProjectKey: "p1", Description: text, Properties: map[string]string{"team": text}}
	}
	ofWorker := func(name string, call func(context.Context, *wrksql.Store) (any, error)) sqltest.Read[*wrksql.Store] {
		return sqltest.Read[*wrksql.Store]{
			Name: name,
			Prepare: func(t *testing.T, s *wrksql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				w := s.Workers()
				storekit.Must(t, w.Create(t.Context(), worker("before")))
				return func(ctx context.Context) (any, error) { return call(ctx, s) },
					func(ctx context.Context) error { return w.Update(ctx, worker("after")) }
			},
		}
	}
	ofChain := func(name string, call func(context.Context, *wrksql.Store) (any, error)) sqltest.Read[*wrksql.Store] {
		return sqltest.Read[*wrksql.Store]{
			Name: name,
			Prepare: func(t *testing.T, s *wrksql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				w := s.Workers()
				storekit.Must(t, w.CreateChain(t.Context(), chain("before"), map[string]string{"token": "before"}))
				changed := chain("after")
				changed.Revision = storekit.Get[model.Chain](t)(w.Chain(t.Context(), "c")).Revision
				return func(ctx context.Context) (any, error) { return call(ctx, s) },
					func(ctx context.Context) error {
						return w.UpdateChain(ctx, changed, map[string]string{"token": "after"}, nil)
					}
			},
		}
	}
	service := func(call func(context.Context, *definitions.Service) (any, error)) func(context.Context, *wrksql.Store) (any, error) {
		return func(ctx context.Context, s *wrksql.Store) (any, error) {
			ctx = kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true})
			return call(ctx, definitions.New(definitions.Deps{Store: s}))
		}
	}
	sqltest.RunReads(t, []dialect.Module{wrksql.Module}, wrksql.New, []sqltest.Read[*wrksql.Store]{
		ofWorker("Get", func(ctx context.Context, s *wrksql.Store) (any, error) { return s.Workers().Get(ctx, "w") }),
		ofWorker("List", func(ctx context.Context, s *wrksql.Store) (any, error) {
			return s.Workers().List(ctx, port.WorkerFilter{})
		}),
		ofWorker("Properties", func(ctx context.Context, s *wrksql.Store) (any, error) { return s.Workers().Properties(ctx, "w") }),
		ofChain("Chain", func(ctx context.Context, s *wrksql.Store) (any, error) { return s.Workers().Chain(ctx, "c") }),
		ofChain("Chains", func(ctx context.Context, s *wrksql.Store) (any, error) { return s.Workers().Chains(ctx, "p1") }),
		ofChain("ChainSecrets", func(ctx context.Context, s *wrksql.Store) (any, error) { return s.Workers().ChainSecrets(ctx, "c") }),
		ofWorker("definitions Get", service(func(ctx context.Context, d *definitions.Service) (any, error) { return d.Get(ctx, "w", "") })),
		ofWorker("definitions List", service(func(ctx context.Context, d *definitions.Service) (any, error) { return d.List(ctx, "", "") })),
		ofChain("definitions GetChain", service(func(ctx context.Context, d *definitions.Service) (any, error) { return d.GetChain(ctx, "c") })),
	})
}
