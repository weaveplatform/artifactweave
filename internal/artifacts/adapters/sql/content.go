package sql

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/storekit"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// purposeRepoPassword is the sealing purpose of a remote repository's
// password; the row id is the repository key.
const purposeRepoPassword = "repositories.password" // #nosec G101 -- a column name, not a credential

// Repos returns the repository store: repository configurations, with
// remote passwords and sensitive header values sealed in rows of their own
// (decisions 0003 and 0017), and each remote repository's source record,
// which Create, Update and Delete change in the same transaction (decision
// 0007).
func (s *Store) Repos() port.RepoStore { return repos{s} }

type repos struct{ s *Store }

func (r repos) Create(ctx context.Context, c repo.Config) error {
	if c.Key == "" {
		return fmt.Errorf("create repository: key is required: %w", kernel.ErrInvalid)
	}
	return r.s.Tx(ctx, func(ctx context.Context) error {
		change, err := storekit.PrepareStorageOwnership(ctx, r.s.storage, artapi.StorageOwnership{Repository: c.Key, Project: c.ProjectKey})
		if err != nil {
			return err //nolint:wrapcheck // storekit names the accounting boundary
		}
		doc, err := repoDoc(c)
		if err != nil {
			return err
		}
		now := time.Now().UnixMicro()
		if _, err := r.s.Exec(
			ctx,
			"create repository "+c.Key,
			dialect.Insert(
				"repositories",
				[]string{
					"key",
					"rclass",
					"package_type",
					"project_key",
					"created_at",
					"updated_at",
					"doc",
					"header_secrets_version",
				},
			),
			c.Key,
			string(c.Class),
			string(c.PackageType),
			c.ProjectKey,
			now,
			now,
			doc,
			1,
		); err != nil {
			return err
		}
		if err := r.writeChildren(ctx, c); err != nil {
			return err
		}
		if err := remoteRecords(
			r,
		).PutSource(ctx, c.Key, model.RemoteSourceState{Source: port.NewRemoteSource(c.Key)}); err != nil {
			return err
		}
		return storekit.RecordRepositoryStorage(ctx, change, r, c.Key)
	})
}

// repoDoc keeps secret values out of the document without changing the caller's configuration.
func repoDoc(c repo.Config) (string, error) {
	c.Password = ""
	c.CustomHTTPHeaders = maskedRepositoryHeaders(c.CustomHTTPHeaders)
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode repository %q: %w", c.Key, err)
	}
	return string(b), nil
}

// writeChildren replaces sealed credentials and the mirrored member and key
// pair rows of c.
func (r repos) writeChildren(ctx context.Context, c repo.Config) error {
	for _, table := range []string{"repository_secrets", "repository_members", "repository_keypairs"} {
		col := "repo_key"
		if table == "repository_members" {
			col = "virtual_key"
		}
		if _, err := r.s.Exec(
			ctx,
			"clear "+table,
			"DELETE FROM "+table+" WHERE "+col+" = ?",
			c.Key,
		); err != nil {
			return err
		}
	}
	if c.Password != "" {
		sealed, err := r.s.Seal(purposeRepoPassword, c.Key, c.Password)
		if err != nil {
			return err
		}
		if _, err := r.s.Exec(
			ctx,
			"store repository password",
			dialect.Insert(
				"repository_secrets",
				[]string{"repo_key", "password"},
			),
			c.Key,
			sealed,
		); err != nil {
			return err
		}
	}
	if err := r.writeHeaderSecrets(ctx, c); err != nil {
		return err
	}
	if c.Class == repo.Virtual {
		for i, m := range c.Repositories {
			if _, err := r.s.Exec(
				ctx,
				"store repository member",
				dialect.Insert(
					"repository_members",
					[]string{"virtual_key", "member_key", "position"},
				),
				c.Key,
				m,
				i,
			); err != nil {
				return err
			}
		}
	}
	for role, name := range map[model.KeypairRole]string{
		model.KeypairPrimary: c.PrimaryKeyPairRef, model.KeypairSecondary: c.SecondaryKeyPairRef,
	} {
		if name == "" {
			continue
		}
		if _, err := r.s.Exec(ctx, "store repository key pair",
			dialect.Insert("repository_keypairs", []string{"repo_key", "role", "keypair_name"}),
			c.Key, string(role), name); err != nil {
			return err
		}
	}
	return nil
}

func (r repos) Get(ctx context.Context, key string) (repo.Config, error) {
	configs, err := r.readConfigs(ctx, "r.key = ?", []any{key})
	if err != nil {
		return repo.Config{}, err
	}
	if len(configs) == 0 {
		return repo.Config{}, fmt.Errorf("get repository %s: %w", key, kernel.ErrNotFound)
	}
	return configs[0], nil
}

func (r repos) EventContext(ctx context.Context, key string) (port.RepoEventContext, error) {
	var out port.RepoEventContext
	err := r.s.Q(ctx).QueryRowContext(ctx, r.s.Dialect().Rebind("SELECT key, project_key, package_type FROM repositories WHERE key = ?"), key).
		Scan(&out.Key, &out.ProjectKey, &out.PackageType)
	return out, r.s.Wrap("read repository event context", err)
}

func decodeRepo(doc string) (repo.Config, error) {
	var c repo.Config
	if err := json.Unmarshal([]byte(doc), &c); err != nil {
		return c, fmt.Errorf("decode repository: %w", err)
	}
	return c, nil
}

func (r repos) Update(ctx context.Context, c repo.Config) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		if err := r.s.checkCleanupMutation(ctx, c.Key, false); err != nil {
			return err
		}
		var change artapi.StorageChange
		if r.s.storage != nil {
			previous, err := r.ProjectRepository(ctx, c.Key)
			if err != nil {
				return err
			}
			change, err = storekit.PrepareStorageOwnership(
				ctx,
				r.s.storage,
				artapi.StorageOwnership{Repository: c.Key, PreviousProject: previous.ProjectKey, Project: c.ProjectKey},
			)
			if err != nil {
				return err //nolint:wrapcheck // storekit names the accounting boundary
			}
		}
		state, err := remoteRecords(r).Source(ctx, c.Key)
		if err != nil {
			return err
		}
		old, err := r.Get(ctx, c.Key)
		if err != nil {
			return err
		}
		doc, err := repoDoc(c)
		if err != nil {
			return err
		}
		if err := r.s.ExecOne(
			ctx,
			"update repository "+c.Key,
			"UPDATE repositories SET rclass = ?, package_type = ?, project_key = ?, updated_at = ?, doc = ?, header_secrets_version = 1 WHERE key = ?",
			string(
				c.Class,
			),
			string(c.PackageType),
			c.ProjectKey,
			time.Now().UnixMicro(),
			doc,
			c.Key,
		); err != nil {
			return err
		}
		if err := r.writeChildren(ctx, c); err != nil {
			return err
		}
		if port.RemotePolicyChanged(old, c) {
			if port.RemoteConfigChanged(old, c) {
				state.Source.Generation = model.SourceGeneration(rand.Text())
				state.ConnectionFailures = 0
				state.OfflineUntil = time.Time{}
				state.RetryAfterUntil = time.Time{}
			}
			state.PolicyRevision++
			state.Revision++
			if err := remoteRecords(r).PutSource(ctx, c.Key, state); err != nil {
				return err
			}
		}
		return storekit.RecordRepositoryStorage(ctx, change, r, c.Key)
	})
}

func (r repos) Delete(ctx context.Context, key string) error {
	return r.s.Tx(ctx, func(ctx context.Context) error {
		if err := r.s.checkCleanupMutation(ctx, key, false); err != nil {
			return err
		}
		var change artapi.StorageChange
		if r.s.storage != nil {
			previous, err := r.ProjectRepository(ctx, key)
			if err != nil {
				return err
			}
			change, err = storekit.PrepareStorageOwnership(ctx, r.s.storage, artapi.StorageOwnership{Repository: key, PreviousProject: previous.ProjectKey})
			if err != nil {
				return err //nolint:wrapcheck // storekit names the accounting boundary
			}
		}
		if err := r.s.VirtualCopies().DeleteRepo(ctx, key); err != nil {
			return fmt.Errorf("remove virtual copies: %w", err)
		}
		if _, err := r.s.RemoteCache().Invalidate(ctx, key, "", false); err != nil {
			return fmt.Errorf("remove remote cache: %w", err)
		}
		if err := r.s.ExecOne(
			ctx,
			"delete repository "+key,
			"DELETE FROM repositories WHERE key = ?",
			key,
		); err != nil {
			return err
		}
		return storekit.RecordRepositoryStorage(ctx, change, r, key)
	})
}

func (r repos) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	where := "1 = 1"
	var args []any
	for col, v := range map[string]string{"r.rclass": string(f.Class), "r.package_type": string(f.PackageType), "r.project_key": f.ProjectKey} {
		if v != "" {
			where += " AND " + col + " = ?"
			args = append(args, v)
		}
	}
	return r.readConfigs(ctx, where, args)
}

func maskedRepositoryHeaders(headers []repo.CustomHTTPHeader) []repo.CustomHTTPHeader {
	out := slices.Clone(headers)
	for i := range out {
		if out[i].Sensitive {
			out[i].Value = ""
		}
	}
	return out
}

func (r repos) Including(ctx context.Context, key string) ([]string, error) {
	return r.keys(
		ctx,
		"virtual repositories including "+key,
		"SELECT DISTINCT virtual_key FROM repository_members WHERE member_key = ? ORDER BY virtual_key",
		key,
	)
}

// UsingKeypair reads a virtual repository's keyPair from its document, which
// repository_keypairs does not mirror: a mirror added now would miss the
// repositories stored before it, and only deleting a pair asks.
func (r repos) UsingKeypair(ctx context.Context, name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	keyPair := "json_extract(doc, '$.keyPair')"
	if r.s.Dialect().Name == "postgres" {
		keyPair = "doc::jsonb ->> 'keyPair'"
	}
	return r.keys(
		ctx,
		"repositories using key pair "+name,
		"SELECT repo_key FROM repository_keypairs WHERE keypair_name = ?"+
			" UNION SELECT key FROM repositories WHERE rclass = 'virtual' AND "+keyPair+" = ?"+
			" ORDER BY 1",
		name, name,
	)
}

// keys runs a query returning one key per row.
func (r repos) keys(ctx context.Context, op, q string, args ...any) ([]string, error) {
	var out []string
	err := r.s.Rows(ctx, op, q, args, func(rs *sql.Rows) error {
		var k string
		err := rs.Scan(&k)
		out = append(out, k)
		return err //nolint:wrapcheck // wrapped by Rows
	})
	return out, err
}
