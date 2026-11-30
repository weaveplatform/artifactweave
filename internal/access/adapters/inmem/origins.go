package inmem

import (
	"context"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// Origins returns the store of the peers that applied identity entities
// came from (decision 0025).
func (s *Store) Origins() port.OriginStore { return origins{s} }

type origins struct{ s *Store }

func (s *Store) originsT() *memtx.Table[port.IdentityRef, string] {
	return memtx.TableOf[port.IdentityRef, string](s.Store, "identity_origins")
}

func (o origins) Put(ctx context.Context, ref port.IdentityRef, origin string) error {
	return o.s.Do(ctx, func() error {
		o.s.originsT().Put(ref, origin)
		return nil
	})
}

func (o origins) Get(ctx context.Context, ref port.IdentityRef) (string, error) {
	var out string
	err := o.s.Do(ctx, func() error {
		var ok bool
		if out, ok = o.s.originsT().Get(ref); !ok {
			return memtx.NotFound("identity origin", string(ref.Entity)+" "+ref.Key)
		}
		return nil
	})
	return out, err
}

func (o origins) Delete(ctx context.Context, ref port.IdentityRef) error {
	return o.s.Do(ctx, func() error {
		o.s.originsT().Del(ref)
		return nil
	})
}

func (o origins) Keys(ctx context.Context, entity api.IdentityEntity, origin string) ([]string, error) {
	out := []string{}
	err := o.s.Do(ctx, func() error {
		for ref, from := range o.s.originsT().Rows {
			if ref.Entity == entity && from == origin {
				out = append(out, ref.Key)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// changed reports a federable write (port.IdentityChanged); call it under
// the store's lock. A deleted entity also loses its origin, or a later
// entity of the same key, created here, would be taken for the origin's and
// removed by a reconcile.
func (s *Store) changed(ctx context.Context, entity api.IdentityEntity, key string, deleted bool) {
	if deleted {
		s.originsT().Del(port.IdentityRef{Entity: entity, Key: key})
	}
	port.IdentityChanged(ctx, entity, key)
}
