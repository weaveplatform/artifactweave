package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// purposeChainSecret is the sealing purpose of a Chain's secret values; the
// row id is "<chain>/<name>".
const purposeChainSecret = "worker_chain_secrets.value"

const chainSelect = "SELECT key, project_key, description, revision FROM worker_chains"

func scanChain(r dialect.EntRow) (model.Chain, error) {
	var c model.Chain
	err := r.Scan(&c.Key, &c.ProjectKey, &c.Description, &c.Revision)
	return c, err //nolint:wrapcheck // wrapped by the caller
}

func (w workerStore) CreateChain(ctx context.Context, c model.Chain, secrets map[string]string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if _, err := w.s.Exec(ctx, "create chain "+c.Key,
			dialect.Insert("worker_chains", []string{"key", "project_key", "description", "revision"}),
			c.Key, c.ProjectKey, c.Description, 0); err != nil {
			return err
		}
		for _, worker := range c.Members {
			if err := w.insertMember(ctx, c.Key, worker); err != nil {
				return err
			}
		}
		if err := w.insertChainProperties(ctx, c.Key, c.Properties); err != nil {
			return err
		}
		return w.putChainSecrets(ctx, c.Key, secrets)
	})
}

// insertMember adds one membership; a worker already in a chain is the
// primary key's conflict.
func (w workerStore) insertMember(ctx context.Context, chain, worker string) error {
	_, err := w.s.Exec(ctx, "add chain member "+chain+"/"+worker,
		dialect.Insert("worker_chain_members", []string{"worker_key", "chain_key"}), worker, chain)
	return err
}

func (w workerStore) insertChainProperties(ctx context.Context, chain string, props map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(props)) {
		if _, err := w.s.Exec(ctx, "put chain property",
			dialect.Insert("worker_chain_properties", []string{"chain_key", "key", "value"}),
			chain, k, props[k]); err != nil {
			return err
		}
	}
	return nil
}

func (w workerStore) putChainSecrets(ctx context.Context, chain string, secrets map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		sealed, err := w.s.Seal(purposeChainSecret, chain+"/"+name, secrets[name])
		if err != nil {
			return err
		}
		if _, err := w.s.Exec(ctx, "put chain secret",
			dialect.Upsert("worker_chain_secrets", []string{"chain_key", "name", "value"}, []string{"chain_key", "name"}),
			chain, name, sealed); err != nil {
			return err
		}
	}
	return nil
}

func (w workerStore) Chain(ctx context.Context, key string) (model.Chain, error) {
	var out model.Chain
	// A missing chain is answered after the transaction, not from it: an
	// error the callback returns fails a caller's transaction this joins,
	// and Create Chain asks first whether the key is free.
	missing := false
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = scanChain(w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(chainSelect+" WHERE key = ?"), key))
		if errors.Is(err, sql.ErrNoRows) {
			missing = true
			return nil
		}
		if err != nil {
			return w.s.Wrap("get chain "+key, err)
		}
		list := []model.Chain{out}
		if err := w.fillChains(ctx, list, "chain_key = ?", []any{key}); err != nil {
			return err
		}
		out = list[0]
		return nil
	})
	if err == nil && missing {
		return model.Chain{}, fmt.Errorf("get chain %s: %w", key, kernel.ErrNotFound)
	}
	return out, err
}

func (w workerStore) MemberChain(ctx context.Context, worker string) (model.Chain, error) {
	var key string
	err := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT chain_key FROM worker_chain_members WHERE worker_key = ?"), worker).Scan(&key)
	if err != nil {
		return model.Chain{}, w.s.Wrap("chain of worker "+worker, err)
	}
	return w.Chain(ctx, key)
}

func (w workerStore) Chains(ctx context.Context, project string) ([]model.Chain, error) {
	cond, args := "1 = 1", []any{}
	if project != "" {
		cond, args = "project_key = ?", []any{project}
	}
	out := []model.Chain{}
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
		if err := w.s.Rows(ctx, "list chains", chainSelect+" WHERE "+cond+" ORDER BY key", args,
			func(r *sql.Rows) error {
				c, err := scanChain(r)
				out = append(out, c)
				return err
			}); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		return w.fillChains(ctx, out, "chain_key IN (SELECT key FROM worker_chains WHERE "+cond+")", args)
	})
	return out, err
}

// fillChains reads the members, properties and secret names of the chains
// in list, which cond and args select from each child table, three reads
// whatever the number of chains.
func (w workerStore) fillChains(ctx context.Context, list []model.Chain, cond string, args []any) error {
	at := make(map[string]int, len(list))
	for i, c := range list {
		at[c.Key] = i
	}
	each := func(op, q string, add func(c *model.Chain, k, v string)) error {
		return w.s.Rows(ctx, op, q+" WHERE "+cond+" ORDER BY 1, 2", args, func(r *sql.Rows) error {
			var chain, k, v string
			if err := r.Scan(&chain, &k, &v); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			if i, ok := at[chain]; ok {
				add(&list[i], k, v)
			}
			return nil
		})
	}
	if err := each("list chain members", "SELECT chain_key, worker_key, '' FROM worker_chain_members",
		func(c *model.Chain, k, _ string) { c.Members = append(c.Members, k) }); err != nil {
		return err
	}
	if err := each("list chain properties", "SELECT chain_key, key, value FROM worker_chain_properties",
		func(c *model.Chain, k, v string) {
			if c.Properties == nil {
				c.Properties = map[string]string{}
			}
			c.Properties[k] = v
		}); err != nil {
		return err
	}
	return each("list chain secret names", "SELECT chain_key, name, '' FROM worker_chain_secrets",
		func(c *model.Chain, k, _ string) { c.SecretKeys = append(c.SecretKeys, k) })
}

// lockChain takes the chain's row lock until the transaction ends (FOR
// UPDATE on PostgreSQL; SQLite's IMMEDIATE transaction already holds the
// write lock): kernel.ErrNotFound when the chain does not exist.
func (w workerStore) lockChain(ctx context.Context, key string) error {
	ok, err := w.s.Exists(ctx, "lock chain "+key,
		"SELECT 1 FROM worker_chains WHERE key = ?"+w.s.LockClause(ctx), key)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("chain %s: %w", key, kernel.ErrNotFound)
	}
	return nil
}

func (w workerStore) UpdateChain(ctx context.Context, c model.Chain, put map[string]string, remove []string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		n, err := w.s.Exec(ctx, "update chain "+c.Key,
			"UPDATE worker_chains SET description = ?, revision = revision + 1 WHERE key = ? AND revision = ?",
			c.Description, c.Key, c.Revision)
		if err != nil {
			return err
		}
		if n == 0 {
			// Told apart only now: the row is gone, or another update moved
			// its revision since the caller read it. On PostgreSQL the
			// UPDATE waited for that update to commit and then found the
			// revision changed.
			ok, err := w.s.Exists(ctx, "find chain "+c.Key, "SELECT 1 FROM worker_chains WHERE key = ?", c.Key)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("chain %s: %w", c.Key, kernel.ErrNotFound)
			}
			return fmt.Errorf("chain %s changed concurrently: %w", c.Key, kernel.ErrConflict)
		}
		if _, err := w.s.Exec(ctx, "replace chain properties",
			"DELETE FROM worker_chain_properties WHERE chain_key = ?", c.Key); err != nil {
			return err
		}
		if err := w.insertChainProperties(ctx, c.Key, c.Properties); err != nil {
			return err
		}
		for _, name := range remove {
			if _, err := w.s.Exec(ctx, "delete chain secret",
				"DELETE FROM worker_chain_secrets WHERE chain_key = ? AND name = ?", c.Key, name); err != nil {
				return err
			}
		}
		return w.putChainSecrets(ctx, c.Key, put)
	})
}

func (w workerStore) DeleteChain(ctx context.Context, key string) error {
	// Memberships, properties and secrets go with the row (ON DELETE
	// CASCADE).
	return w.s.ExecOne(ctx, "delete chain "+key, "DELETE FROM worker_chains WHERE key = ?", key)
}

func (w workerStore) AddChainMember(ctx context.Context, chain, worker string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.lockChain(ctx, chain); err != nil {
			return err
		}
		return w.insertMember(ctx, chain, worker)
	})
}

func (w workerStore) RemoveChainMember(ctx context.Context, chain, worker string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.lockChain(ctx, chain); err != nil {
			return err
		}
		return w.s.ExecOne(ctx, "remove chain member "+chain+"/"+worker,
			"DELETE FROM worker_chain_members WHERE chain_key = ? AND worker_key = ?", chain, worker)
	})
}

func (w workerStore) ChainSecrets(ctx context.Context, key string) (map[string]string, error) {
	out := map[string]string{}
	err := w.s.ReadTx(ctx, func(ctx context.Context) error {
		ok, err := w.s.Exists(ctx, "find chain "+key, "SELECT 1 FROM worker_chains WHERE key = ?", key)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("chain %s: %w", key, kernel.ErrNotFound)
		}
		return w.s.Rows(ctx, "list chain secrets",
			"SELECT name, value FROM worker_chain_secrets WHERE chain_key = ?", []any{key},
			func(r *sql.Rows) error {
				var (
					name   string
					sealed []byte
				)
				if err := r.Scan(&name, &sealed); err != nil {
					return err //nolint:wrapcheck // wrapped by Rows
				}
				v, err := w.s.Unseal(purposeChainSecret, key+"/"+name, sealed)
				out[name] = v
				return err
			})
	})
	return out, err
}
