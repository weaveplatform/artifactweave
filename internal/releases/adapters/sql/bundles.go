package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Bundles returns the release bundle store: bundles with their
// artifacts, keeps, retention audits and exports (decision 0023).
func (s *Store) Bundles() port.BundleStore { return bundleStore{s} }

// Distribution returns the distribution store: trackers and their
// per-peer jobs (decision 0023).
func (s *Store) Distribution() port.DistributionStore { return distributionStore{s} }

// --- Release bundles -------------------------------------------------------

type bundleStore struct{ s *Store }

var bundleCols = []string{
	"name", "version", "state", "storing_repo", "project_key", "origin", "description",
	"created_at", "created_by", "signed_at", "signing_key_alias", "signature", "notes", "spec",
	"manifest_sha256", "manifest_jws", "distributed_by", "archived", "source_artifactory_id",
}

func bundleRow(b model.ReleaseBundle) []any {
	return []any{
		b.Name, b.Version, string(b.State), b.StoringRepository, b.ProjectKey, string(b.Origin),
		b.Description, dialect.Micros(b.Created), b.CreatedBy, dialect.Micros(b.SignedAt),
		b.SigningKeyAlias,
		dialect.EntBytes(b.Signature), dialect.MustJSON(b.Notes), dialect.MustJSON(b.Spec),
		b.ManifestSHA256, b.ManifestJWS, b.DistributedBy, b.Archived, b.SourceArtifactoryID,
	}
}

func scanBundle(r dialect.EntRow) (model.ReleaseBundle, error) {
	var (
		b               model.ReleaseBundle
		state, origin   string
		created, signed sql.NullInt64
		notes, spec     sql.NullString
	)
	if err := r.Scan(&b.Name, &b.Version, &state, &b.StoringRepository, &b.ProjectKey, &origin,
		&b.Description, &created, &b.CreatedBy, &signed, &b.SigningKeyAlias, &b.Signature,
		&notes, &spec, &b.ManifestSHA256, &b.ManifestJWS, &b.DistributedBy, &b.Archived,
		&b.SourceArtifactoryID); err != nil {
		return b, err //nolint:wrapcheck // wrapped by the caller
	}
	b.State, b.Origin = model.BundleState(state), model.BundleOrigin(origin)
	b.Created, b.SignedAt = dialect.FromMicros(created), dialect.FromMicros(signed)
	if err := dialect.FromJSON(notes, &b.Notes); err != nil {
		return b, err
	}
	return b, dialect.FromJSON(spec, &b.Spec)
}

// get reads one bundle version, locking it inside a transaction when lock
// is set.
func (b bundleStore) get(
	ctx context.Context,
	name, version string,
	lock bool,
) (model.ReleaseBundle, error) {
	q := "SELECT " + strings.Join(
		bundleCols,
		", ",
	) + " FROM release_bundles WHERE name = ? AND version = ?"
	if lock {
		q += b.s.LockClause(ctx)
	}
	out, err := scanBundle(b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind(q), name, version))
	return out, b.s.Wrap(fmt.Sprintf("get release bundle %s/%s", name, version), err)
}

// insertArtifacts writes a bundle's artifact list, owned by (name, version).
func (b bundleStore) insertArtifacts(
	ctx context.Context,
	name, version string,
	list []model.BundleArtifact,
) error {
	cols := []string{
		"bundle_name", "bundle_version", "target_path", "source_path",
		"sha256", "sha512", "sha1", "md5", "size", "props",
	}
	for _, a := range list {
		if _, err := b.s.Exec(
			ctx,
			"add bundle artifact "+a.TargetPath,
			dialect.Insert("bundle_artifacts", cols),
			name,
			version,
			a.TargetPath,
			a.SourcePath,
			a.Checksums.SHA256,
			a.Checksums.SHA512,
			a.Checksums.SHA1,
			a.Checksums.MD5,
			a.Size,
			dialect.MustJSON(a.Props),
		); err != nil {
			return err
		}
	}
	return nil
}

// PostgreSQL cannot lock a row for a bundle's first version. SQLite already
// holds its writer lock for the entire transaction (BEGIN IMMEDIATE).
func (b bundleStore) LockName(ctx context.Context, name string) error {
	if !b.s.InTx(ctx) {
		return fmt.Errorf("lock release bundle name outside transaction: %w", kernel.ErrStore)
	}
	if b.s.Dialect().Name != "postgres" {
		return nil
	}
	_, err := b.s.Exec(ctx, "lock release bundle name", "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "releases/bundle/"+name)
	return err
}

func (b bundleStore) HasSourceVersion(ctx context.Context, name string) (bool, error) {
	var exists bool
	err := b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind(
		"SELECT EXISTS(SELECT 1 FROM release_bundles WHERE name = ? AND origin = ?)"),
		name, string(model.BundleSource)).Scan(&exists)
	return exists, b.s.Wrap("check for a local source release bundle version", err)
}

func (b bundleStore) Create(
	ctx context.Context,
	rb model.ReleaseBundle,
	list []model.BundleArtifact,
) error {
	row := bundleRow(kernel.Normalise(rb))
	return b.s.Tx(ctx, func(ctx context.Context) error {
		if _, err := b.s.Exec(ctx, "create release bundle "+rb.Name+"/"+rb.Version,
			dialect.Insert("release_bundles", bundleCols), row...); err != nil {
			return err
		}
		return b.insertArtifacts(ctx, rb.Name, rb.Version, list)
	})
}

func (b bundleStore) Get(ctx context.Context, name, version string) (model.ReleaseBundle, error) {
	return b.get(ctx, name, version, false)
}

func (b bundleStore) GetForUpdate(ctx context.Context, name, version string) (model.ReleaseBundle, error) {
	return b.get(ctx, name, version, true)
}

func (b bundleStore) Update(ctx context.Context, rb model.ReleaseBundle) error {
	row := bundleRow(kernel.Normalise(rb))
	sets := make([]string, 0, len(bundleCols)-2)
	for _, c := range bundleCols[2:] {
		sets = append(sets, c+" = ?")
	}
	return b.s.ExecOne(ctx, "update release bundle "+rb.Name+"/"+rb.Version,
		"UPDATE release_bundles SET "+strings.Join(sets, ", ")+" WHERE name = ? AND version = ?",
		append(row[2:], rb.Name, rb.Version)...)
}

func (b bundleStore) ReplaceArtifacts(
	ctx context.Context,
	name, version string,
	list []model.BundleArtifact,
) error {
	return b.s.Tx(ctx, func(ctx context.Context) error {
		cur, err := b.get(ctx, name, version, true)
		if err != nil {
			return err
		}
		if !cur.State.Editable() {
			return fmt.Errorf(
				"release bundle %s/%s is %s: %w",
				name,
				version,
				cur.State,
				kernel.ErrConflict,
			)
		}
		if _, err := b.s.Exec(
			ctx,
			"clear bundle artifacts",
			"DELETE FROM bundle_artifacts WHERE bundle_name = ? AND bundle_version = ?",
			name,
			version,
		); err != nil {
			return err
		}
		return b.insertArtifacts(ctx, name, version, list)
	})
}

func (b bundleStore) Delete(ctx context.Context, name, version string) error {
	// Artifacts, the keep mark and the export go with the row (ON DELETE
	// CASCADE); the audit trail has no foreign key and stays.
	return b.s.ExecOne(ctx, fmt.Sprintf("delete release bundle %s/%s", name, version),
		"DELETE FROM release_bundles WHERE name = ? AND version = ?", name, version)
}

// bundleOrder is the newest-first order List and Latest share. A version
// without a creation time sorts as the oldest on both dialects, which place
// NULL at opposite ends of a descending order.
const bundleOrder = " ORDER BY COALESCE(created_at, 0) DESC, name, version"

func (b bundleStore) List(
	ctx context.Context, f port.BundleFilter, p port.BundlePage,
) ([]model.ReleaseBundle, bool, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, false, err //nolint:wrapcheck // already a store sentinel
	}
	where := []string{"1 = 1"}
	var args []any
	for _, c := range []struct{ col, v string }{
		{"name", f.Name}, {"origin", string(f.Origin)}, {"project_key", f.ProjectKey},
	} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	var out []model.ReleaseBundle
	err = b.s.Rows(ctx, "list release bundles",
		"SELECT "+strings.Join(bundleCols, ", ")+" FROM release_bundles WHERE "+
			strings.Join(where, " AND ")+bundleOrder+" LIMIT ? OFFSET ?",
		append(args, p.Limit+1, p.Offset),
		func(r *sql.Rows) error {
			v, err := scanBundle(r)
			out = append(out, v)
			return err
		})
	if err != nil {
		return nil, false, err
	}
	if len(out) > p.Limit {
		return out[:p.Limit], true, nil
	}
	return out, false, nil
}

func (b bundleStore) Latest(ctx context.Context, name string) (model.ReleaseBundle, error) {
	out, err := scanBundle(b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind(
		"SELECT "+strings.Join(bundleCols, ", ")+" FROM release_bundles WHERE name = ?"+bundleOrder+" LIMIT 1",
	), name))
	return out, b.s.Wrap("get the latest version of release bundle "+name, err)
}

// requireBundle fails with ErrNotFound when the bundle version is absent.
func (b bundleStore) requireBundle(ctx context.Context, name, version string) error {
	ok, err := b.s.Exists(ctx, "find release bundle",
		"SELECT 1 FROM release_bundles WHERE name = ? AND version = ?", name, version)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release bundle %s/%s: %w", name, version, kernel.ErrNotFound)
	}
	return nil
}

func (b bundleStore) Artifacts(
	ctx context.Context,
	name, version string,
) ([]model.BundleArtifact, error) {
	if err := b.requireBundle(ctx, name, version); err != nil {
		return nil, err
	}
	var out []model.BundleArtifact
	err := b.s.Rows(
		ctx,
		"list bundle artifacts",
		"SELECT bundle_name, bundle_version, target_path, source_path,"+
			" sha256, sha512, sha1, md5, size, props"+
			" FROM bundle_artifacts WHERE bundle_name = ? AND bundle_version = ? ORDER BY target_path",
		[]any{name, version},
		func(r *sql.Rows) error {
			var (
				a     model.BundleArtifact
				props sql.NullString
			)
			if err := r.Scan(
				&a.BundleName,
				&a.BundleVersion,
				&a.TargetPath,
				&a.SourcePath,
				&a.Checksums.SHA256,
				&a.Checksums.SHA512,
				&a.Checksums.SHA1,
				&a.Checksums.MD5,
				&a.Size,
				&props,
			); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			if err := dialect.FromJSON(props, &a.Props); err != nil {
				return err
			}
			out = append(out, a)
			return nil
		},
	)
	return out, err
}

func (b bundleStore) SharedPaths(
	ctx context.Context, name, version string, origin model.BundleOrigin,
) ([]string, error) {
	var out []string
	err := b.s.Rows(ctx, "list shared bundle artifact paths",
		"SELECT a.target_path FROM bundle_artifacts a WHERE a.bundle_name = ? AND a.bundle_version = ?"+
			" AND EXISTS (SELECT 1 FROM bundle_artifacts o JOIN release_bundles r"+
			" ON r.name = o.bundle_name AND r.version = o.bundle_version"+
			" WHERE o.target_path = a.target_path AND r.origin = ?"+
			" AND (o.bundle_name <> a.bundle_name OR o.bundle_version <> a.bundle_version))"+
			" ORDER BY a.target_path",
		[]any{name, version, string(origin)},
		func(r *sql.Rows) error {
			var p string
			if err := r.Scan(&p); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, p)
			return nil
		})
	return out, err
}

func (b bundleStore) SetKeep(ctx context.Context, name, version string, keep bool) error {
	return b.s.Tx(ctx, func(ctx context.Context) error {
		if err := b.requireBundle(ctx, name, version); err != nil {
			return err
		}
		q := "DELETE FROM bundle_keeps WHERE bundle_name = ? AND bundle_version = ?"
		if keep {
			q = dialect.InsertIgnore("bundle_keeps", []string{"bundle_name", "bundle_version"},
				[]string{"bundle_name", "bundle_version"})
		}
		_, err := b.s.Exec(ctx, "set bundle keep", q, name, version)
		return err
	})
}

func (b bundleStore) Kept(ctx context.Context, name, version string) (bool, error) {
	if err := b.requireBundle(ctx, name, version); err != nil {
		return false, err
	}
	return b.s.Exists(ctx, "find bundle keep",
		"SELECT 1 FROM bundle_keeps WHERE bundle_name = ? AND bundle_version = ?", name, version)
}

func (b bundleStore) AddAudit(ctx context.Context, a model.BundleRetentionAudit) error {
	_, err := b.s.Exec(
		ctx,
		"add bundle audit",
		dialect.Insert(
			"bundle_audits",
			[]string{"bundle_name", "bundle_version", "operation", "created_at", "created_by"},
		),
		a.BundleName,
		a.BundleVersion,
		string(a.Operation),
		dialect.Micros(a.Created),
		a.CreatedBy,
	)
	return err
}

func (b bundleStore) PutExport(ctx context.Context, e model.BundleExport) error {
	if !e.Status.Valid() {
		return fmt.Errorf("release bundle export status %q: %w", e.Status, kernel.ErrInvalid)
	}
	return b.s.Tx(ctx, func(ctx context.Context) error {
		if err := b.requireBundle(ctx, e.BundleName, e.BundleVersion); err != nil {
			return err
		}
		_, err := b.s.Exec(ctx, "put bundle export",
			dialect.Upsert("bundle_exports",
				[]string{"bundle_name", "bundle_version", "status", "archive_sha256", "created_at"},
				[]string{"bundle_name", "bundle_version"}),
			e.BundleName, e.BundleVersion, string(e.Status), e.ArchiveSHA256,
			dialect.Micros(e.Created))
		return err
	})
}

func (b bundleStore) Export(ctx context.Context, name, version string) (model.BundleExport, error) {
	var (
		e       model.BundleExport
		status  string
		created sql.NullInt64
	)
	err := b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind(
		"SELECT bundle_name, bundle_version, status, archive_sha256, created_at FROM bundle_exports"+
			" WHERE bundle_name = ? AND bundle_version = ?",
	),
		name, version).
		Scan(&e.BundleName, &e.BundleVersion, &status, &e.ArchiveSHA256, &created)
	if err != nil {
		return e, b.s.Wrap(fmt.Sprintf("get bundle export %s/%s", name, version), err)
	}
	e.Status, e.Created = model.ExportStatus(status), dialect.FromMicros(created)
	return e, nil
}

func (b bundleStore) DeleteExport(ctx context.Context, name, version string) error {
	return b.s.ExecOne(ctx, fmt.Sprintf("delete bundle export %s/%s", name, version),
		"DELETE FROM bundle_exports WHERE bundle_name = ? AND bundle_version = ?", name, version)
}
