package inmem

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// chains holds each Chain with its description, properties and revision;
// its members and secrets have tables of their own, as they have in SQL.
func (w workerStore) chains() *memtx.Table[string, model.Chain] {
	return memtx.TableOf[string, model.Chain](w.s.Store, "worker_chains")
}

// members maps a worker to its chain, so a worker is in at most one.
func (w workerStore) members() *memtx.Table[string, string] {
	return memtx.TableOf[string, string](w.s.Store, "worker_chain_members")
}

func (w workerStore) chainSecrets() *memtx.Table[workerEntry, string] {
	return memtx.TableOf[workerEntry, string](w.s.Store, "worker_chain_secrets")
}

// readChain is the stored chain with its members and secret names.
func (w workerStore) readChain(c model.Chain) model.Chain {
	c.Members, c.SecretKeys = nil, nil
	for worker, chain := range w.members().Rows {
		if chain == c.Key {
			c.Members = append(c.Members, worker)
		}
	}
	for k := range w.chainSecrets().Rows {
		if k.Worker == c.Key {
			c.SecretKeys = append(c.SecretKeys, k.Name)
		}
	}
	slices.Sort(c.Members)
	slices.Sort(c.SecretKeys)
	if len(c.Properties) == 0 {
		c.Properties = nil
	}
	return c
}

func (w workerStore) CreateChain(ctx context.Context, c model.Chain, secrets map[string]string) error {
	return w.s.Do(ctx, func() error {
		if w.chains().Has(c.Key) {
			return memtx.Conflict("chain", c.Key)
		}
		for _, worker := range c.Members {
			if w.members().Has(worker) {
				return memtx.Conflict("chain member", worker)
			}
			w.members().Put(worker, c.Key)
		}
		c.Members, c.SecretKeys, c.Revision = nil, nil, 0
		w.chains().Put(c.Key, c)
		for name, v := range secrets {
			w.chainSecrets().Put(workerEntry{c.Key, name}, v)
		}
		return nil
	})
}

func (w workerStore) Chain(ctx context.Context, key string) (model.Chain, error) {
	var out model.Chain
	err := w.s.Do(ctx, func() error {
		c, ok := w.chains().Get(key)
		if !ok {
			return memtx.NotFound("chain", key)
		}
		out = w.readChain(c)
		return nil
	})
	return out, err
}

func (w workerStore) MemberChain(ctx context.Context, worker string) (model.Chain, error) {
	var out model.Chain
	err := w.s.Do(ctx, func() error {
		key, ok := w.members().Get(worker)
		if !ok {
			return memtx.NotFound("chain of worker", worker)
		}
		c, ok := w.chains().Get(key)
		if !ok {
			return memtx.NotFound("chain", key)
		}
		out = w.readChain(c)
		return nil
	})
	return out, err
}

func (w workerStore) Chains(ctx context.Context, project string) ([]model.Chain, error) {
	out := []model.Chain{}
	err := w.s.Do(ctx, func() error {
		for _, c := range w.chains().All(func(_ string, c model.Chain) bool {
			return project == "" || c.ProjectKey == project
		}, func(a, b model.Chain) int { return strings.Compare(a.Key, b.Key) }) {
			out = append(out, w.readChain(c))
		}
		return nil
	})
	return out, err
}

func (w workerStore) UpdateChain(ctx context.Context, c model.Chain, put map[string]string, remove []string) error {
	return w.s.Do(ctx, func() error {
		stored, ok := w.chains().Get(c.Key)
		if !ok {
			return memtx.NotFound("chain", c.Key)
		}
		if stored.Revision != c.Revision {
			return fmt.Errorf("chain %s changed concurrently: %w", c.Key, kernel.ErrConflict)
		}
		stored.Description, stored.Properties, stored.Revision = c.Description, maps.Clone(c.Properties), c.Revision+1
		w.chains().Put(c.Key, stored)
		for _, name := range remove {
			w.chainSecrets().Del(workerEntry{c.Key, name})
		}
		for name, v := range put {
			w.chainSecrets().Put(workerEntry{c.Key, name}, v)
		}
		return nil
	})
}

func (w workerStore) DeleteChain(ctx context.Context, key string) error {
	return w.s.Do(ctx, func() error {
		if !w.chains().Del(key) {
			return memtx.NotFound("chain", key)
		}
		w.members().DeleteWhere(func(_, chain string) bool { return chain == key })
		w.chainSecrets().DeleteWhere(func(k workerEntry, _ string) bool { return k.Worker == key })
		return nil
	})
}

func (w workerStore) AddChainMember(ctx context.Context, chain, worker string) error {
	return w.s.Do(ctx, func() error {
		if !w.chains().Has(chain) {
			return memtx.NotFound("chain", chain)
		}
		if w.members().Has(worker) {
			return memtx.Conflict("chain member", worker)
		}
		w.members().Put(worker, chain)
		return nil
	})
}

func (w workerStore) RemoveChainMember(ctx context.Context, chain, worker string) error {
	return w.s.Do(ctx, func() error {
		if got, ok := w.members().Get(worker); !ok || got != chain {
			return memtx.NotFound("chain member", chain+"/"+worker)
		}
		w.members().Del(worker)
		return nil
	})
}

func (w workerStore) ChainSecrets(ctx context.Context, key string) (map[string]string, error) {
	var out map[string]string
	err := w.s.Do(ctx, func() error {
		if !w.chains().Has(key) {
			return memtx.NotFound("chain", key)
		}
		out = w.entries(w.chainSecrets(), key)
		return nil
	})
	return out, err
}
