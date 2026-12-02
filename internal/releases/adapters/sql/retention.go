package sql

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

var retentionCols = []string{
	"id", "automatic", "num_of_versions_to_keep", "max_days_to_keep", "cron_pattern",
	"max_deletions_per_background_run", "enabled",
}

func (b bundleStore) RetentionConfig(ctx context.Context) (model.BundleRetentionConfig, error) {
	var c model.BundleRetentionConfig
	err := b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind(
		"SELECT "+strings.Join(retentionCols[1:], ", ")+" FROM bundle_retention_config WHERE id = 1",
	)).Scan(&c.Automatic, &c.VersionsToKeepPerReleaseBundle, &c.MaxDaysToKeep, &c.CronPattern,
		&c.MaxDeletionsPerBackgroundRun, &c.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		// Migration 0005 seeds the row; a store that lost it still answers
		// the documented defaults rather than failing every retention read.
		return model.BundleRetentionConfig{}, nil
	}
	return c, b.s.Wrap("get bundle retention configuration", err)
}

func (b bundleStore) PutRetentionConfig(ctx context.Context, c model.BundleRetentionConfig) error {
	_, err := b.s.Exec(ctx, "put bundle retention configuration",
		dialect.Upsert("bundle_retention_config", retentionCols, []string{"id"}),
		1, c.Automatic, c.VersionsToKeepPerReleaseBundle, c.MaxDaysToKeep, c.CronPattern,
		c.MaxDeletionsPerBackgroundRun, c.Enabled)
	return err
}

// auditOrders are the columns each audit order sorts by, the tie-breaks
// included; migration 0005 indexes each list.
var auditOrders = map[port.AuditOrder][]string{
	port.AuditByBundleName:    {"bundle_name", "created_at", "id"},
	port.AuditByBundleVersion: {"bundle_version", "created_at", "id"},
	port.AuditByOperation:     {"operation", "created_at", "id"},
	port.AuditByCreated:       {"created_at", "id"},
	port.AuditByCreatedBy:     {"created_by", "created_at", "id"},
}

func (b bundleStore) AuditPage(
	ctx context.Context, q port.AuditQuery,
) ([]model.BundleRetentionAudit, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var total int
	if err := b.s.Q(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM bundle_audits").Scan(&total); err != nil {
		return nil, 0, b.s.Wrap("count bundle audits", err)
	}
	var out []model.BundleRetentionAudit
	err = b.s.Rows(ctx, "list bundle audits",
		"SELECT bundle_name, bundle_version, operation, created_at, created_by FROM bundle_audits"+
			dialect.OrderBy(auditOrders[q.OrderBy], q.Direction == port.Descending)+" LIMIT ? OFFSET ?",
		[]any{q.Limit, q.Offset},
		func(r *sql.Rows) error {
			var (
				a       model.BundleRetentionAudit
				op      string
				created sql.NullInt64
			)
			if err := r.Scan(&a.BundleName, &a.BundleVersion, &op, &created, &a.CreatedBy); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			a.Operation, a.Created = model.BundleOperation(op), dialect.FromMicros(created)
			out = append(out, a)
			return nil
		})
	return out, total, err
}

// rankedVersions is every version with its keep mark and its rank within
// its bundle name, newest first by time and then by version: the order
// port.SelectCandidates ranks in. A version without a time ranks as the
// oldest, as List orders it.
const rankedVersions = "SELECT b.name, b.version, b.created_at," +
	" CASE WHEN k.bundle_name IS NULL THEN 0 ELSE 1 END AS kept," +
	" ROW_NUMBER() OVER (PARTITION BY b.name ORDER BY COALESCE(b.created_at, 0) DESC, b.version) AS rnk" +
	" FROM release_bundles b LEFT JOIN bundle_keeps k" +
	" ON k.bundle_name = b.name AND k.bundle_version = b.version"

// candidateOrders are the columns each candidate order sorts by, the
// tie-breaks included, as port.SelectCandidates orders them.
var candidateOrders = map[port.CandidateOrder][]string{
	port.CandidatesByBundleName:    {"name", "version"},
	port.CandidatesByBundleVersion: {"version", "name"},
	port.CandidatesByTime:          {"COALESCE(created_at, 0)", "name", "version"},
	port.CandidatesByKeep:          {"kept", "COALESCE(created_at, 0)", "name", "version"},
}

// likePattern turns a retention pattern into a LIKE pattern over folded
// text: '*' becomes '%', and LIKE's own wildcards and the escape character
// match only themselves.
func likePattern(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`, `*`, `%`)
	return r.Replace(port.FoldASCII(p))
}

func (b bundleStore) Candidates(
	ctx context.Context, q port.CandidateQuery,
) ([]model.RetentionCandidate, int, error) {
	q, err := q.Normalize()
	if err != nil || q.Off() {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var rules []string
	var args []any
	if q.KeepNewest > 0 {
		rules, args = append(rules, "rnk > ?"), append(args, q.KeepNewest)
	}
	if !q.Before.IsZero() {
		rules, args = append(rules, "COALESCE(created_at, 0) < ?"), append(args, q.Before.UnixMicro())
	}
	like := likePattern(q.Pattern)
	// LOWER folds ASCII alone under the "C" collation the name and version
	// columns carry on PostgreSQL and on SQLite by default, as
	// port.FoldASCII does.
	where := " WHERE (" + strings.Join(rules, " OR ") + ")" +
		` AND (LOWER(name) LIKE ? ESCAPE '\' OR LOWER(version) LIKE ? ESCAPE '\')`
	args = append(args, like, like)
	if !q.IncludeKeep {
		where += " AND kept = 0"
	}
	from := " FROM (" + rankedVersions + ") c" + where
	var total int
	if err := b.s.Q(ctx).QueryRowContext(ctx, b.s.Dialect().Rebind("SELECT COUNT(*)"+from), args...).
		Scan(&total); err != nil {
		return nil, 0, b.s.Wrap("count bundle retention candidates", err)
	}
	var out []model.RetentionCandidate
	err = b.s.Rows(ctx, "list bundle retention candidates",
		"SELECT name, version, created_at, kept"+from+
			dialect.OrderBy(candidateOrders[q.OrderBy], q.Direction == port.Descending)+" LIMIT ? OFFSET ?",
		append(args, q.Limit, q.Offset),
		func(r *sql.Rows) error {
			var (
				c       model.RetentionCandidate
				created sql.NullInt64
				kept    int
			)
			if err := r.Scan(&c.BundleName, &c.BundleVersion, &created, &kept); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			c.Created, c.Keep = dialect.FromMicros(created), kept == 1
			out = append(out, c)
			return nil
		})
	return out, total, err
}
