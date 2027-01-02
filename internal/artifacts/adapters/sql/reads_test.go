package sql_test

import (
	"context"
	"errors"
	"testing"

	artsql "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestAccItemReadsBesideTheWriter: the properties and statistics of an item,
// and an item search with both, need no writer and return one state (issue
// 2913).
func TestAccItemReadsBesideTheWriter(t *testing.T) {
	query, err := aql.Parse(`items.find({"repo":"libs"}).include("name","property","stat")`)
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string, call func(context.Context, port.ItemStore, int64) (any, error)) sqltest.Read[*artsql.Store] {
		return sqltest.Read[*artsql.Store]{
			Name: name,
			Prepare: func(t *testing.T, s *artsql.Store) (func(context.Context) (any, error), func(context.Context) error) {
				t.Helper()
				items := s.Items()
				it := storekit.Get[model.Item](t)(items.Put(t.Context(), model.Item{
					RepoKey: "libs", Name: "a.txt", Size: 1,
					Created: storekit.At(1), Modified: storekit.At(1), Updated: storekit.At(1),
				}))
				set := func(ctx context.Context, by string, at int) error {
					return errors.Join(
						items.SetProperties(ctx, it.ID, model.Properties{"state": {by}}, storekit.At(at)),
						items.RecordDownload(ctx, it.ID, port.Download{By: by, At: storekit.At(at)}),
					)
				}
				storekit.Must(t, set(t.Context(), "before", 2))
				return func(ctx context.Context) (any, error) { return call(ctx, items, it.ID) },
					func(ctx context.Context) error { return set(ctx, "after", 3) }
			},
		}
	}
	sqltest.RunReads(t, mods, artsql.New, []sqltest.Read[*artsql.Store]{
		read("Properties", func(ctx context.Context, i port.ItemStore, id int64) (any, error) { return i.Properties(ctx, id) }),
		read("Stats", func(ctx context.Context, i port.ItemStore, id int64) (any, error) { return i.Stats(ctx, id) }),
		read("Search", func(ctx context.Context, i port.ItemStore, _ int64) (any, error) {
			hits, err := i.Search(ctx, query, aql.Options{})
			// Values, because a hit holds its statistics behind a pointer, which
			// a failed comparison would print as an address.
			var out []any
			for _, h := range hits {
				if h.Stats == nil {
					return nil, errors.New("a hit without statistics")
				}
				out = append(out, h.Item, h.Properties, *h.Stats)
			}
			return out, err
		}),
	})
}
