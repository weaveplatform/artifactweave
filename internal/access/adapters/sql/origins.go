package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// Origins returns the store of the peers that applied identity entities
// came from (decision 0025).
func (s *Store) Origins() port.OriginStore { return origins{s} }

type origins struct{ s *Store }

func (o origins) Put(ctx context.Context, ref port.IdentityRef, origin string) error {
	_, err := o.s.Exec(ctx, "mark identity origin",
		dialect.Upsert("identity_origins", []string{"entity", "entity_key", "origin"}, []string{"entity", "entity_key"}),
		string(ref.Entity), ref.Key, origin)
	return err
}

func (o origins) Get(ctx context.Context, ref port.IdentityRef) (string, error) {
	var origin string
	err := o.s.Q(ctx).QueryRowContext(ctx, o.s.Dialect().Rebind(
		"SELECT origin FROM identity_origins WHERE entity = ? AND entity_key = ?"),
		string(ref.Entity), ref.Key).Scan(&origin)
	return origin, o.s.Wrap(fmt.Sprintf("get identity origin %s %q", ref.Entity, ref.Key), err)
}

func (o origins) Delete(ctx context.Context, ref port.IdentityRef) error {
	return o.s.forgetOrigin(ctx, ref.Entity, ref.Key)
}

func (o origins) Keys(ctx context.Context, entity api.IdentityEntity, origin string) ([]string, error) {
	out := []string{}
	err := o.s.Rows(ctx, "list identity origins",
		"SELECT entity_key FROM identity_origins WHERE entity = ? AND origin = ? ORDER BY entity_key",
		[]any{string(entity), origin},
		func(r *sql.Rows) error {
			var k string
			err := r.Scan(&k)
			out = append(out, k)
			return err //nolint:wrapcheck // wrapped by Rows
		})
	return out, err
}

func (s *Store) forgetOrigin(ctx context.Context, entity api.IdentityEntity, key string) error {
	_, err := s.Exec(ctx, "forget identity origin",
		"DELETE FROM identity_origins WHERE entity = ? AND entity_key = ?", string(entity), key)
	return err
}

// changed reports a federable write (port.IdentityChanged). A deleted
// entity also loses its origin, or a later entity of the same key, created
// here, would be taken for the origin's and removed by a reconcile.
func (s *Store) changed(ctx context.Context, entity api.IdentityEntity, key string, deleted bool) error {
	if deleted {
		if err := s.forgetOrigin(ctx, entity, key); err != nil {
			return err
		}
	}
	port.IdentityChanged(ctx, entity, key)
	return nil
}
