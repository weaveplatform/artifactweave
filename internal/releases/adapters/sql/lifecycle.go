package sql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Versions returns the release bundle v2 version store (decision 0046).
func (s *Store) Versions() port.VersionStore { return versionStore{s} }

// VersionFiles returns the store of the versions' files.
func (s *Store) VersionFiles() port.VersionFileStore { return versionFileStore{s} }

// Promotions returns the store of the versions' promotions and the files
// each has at its targets.
func (s *Store) Promotions() port.PromotionStore { return promotionStore{s} }

// DeletedVersions returns the store of deleted versions.
func (s *Store) DeletedVersions() port.DeletedVersionStore { return deletedVersionStore{s} }

// millis is a time column value: Unix milliseconds, 0 for the zero time.
// The columns are NOT NULL so that an order by one sorts a version never
// promoted the same way on both dialects, which place NULL at opposite
// ends.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// fromMillis reads a time column millis wrote, in UTC.
func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// direction is the keyword of a list's order.
func direction(asc bool) string {
	if asc {
		return " ASC"
	}
	return " DESC"
}

// keyWhere selects the rows of one version in any of the stream's v2
// tables, which all name the key's columns alike.
const keyWhere = "repository = ? AND name = ? AND version = ?"

func keyArgs(k model.VersionKey) []any { return []any{k.Repository, k.Name, k.Version} }

// count returns how many rows of table match where.
func (s *Store) count(ctx context.Context, op, table, where string, args []any) (int, error) {
	var n int
	err := s.Q(ctx).QueryRowContext(ctx,
		s.Dialect().Rebind("SELECT COUNT(*) FROM "+table+" WHERE "+where), args...).Scan(&n)
	return n, s.Wrap(op, err)
}

// --- Versions ----------------------------------------------------------------

type versionStore struct{ s *Store }

var versionCols = []string{
	"repository", "name", "version", "project_key", "origin", "status", "messages", "tag",
	"key_name", "manifest_sha256", "service_id", "created_by", "created_ms", "updated_ms",
	"artifact_count", "current_stage", "current_promotion_ms", "release_status",
}

func versionRow(v model.Version) []any {
	return []any{
		v.Key.Repository, v.Key.Name, v.Key.Version, v.ProjectKey, string(v.Origin),
		string(v.Status), dialect.MustJSON(v.Messages), v.Tag, v.KeyName, v.ManifestSHA256,
		v.ServiceID, v.CreatedBy, millis(v.Created), millis(v.Updated), v.ArtifactCount,
		v.CurrentStage, millis(v.CurrentPromotion), string(v.ReleaseStatus),
	}
}

func scanVersion(r dialect.EntRow) (model.Version, error) {
	var (
		v                          model.Version
		origin, status, release    string
		messages                   sql.NullString
		created, updated, promoted int64
	)
	if err := r.Scan(&v.Key.Repository, &v.Key.Name, &v.Key.Version, &v.ProjectKey, &origin,
		&status, &messages, &v.Tag, &v.KeyName, &v.ManifestSHA256, &v.ServiceID, &v.CreatedBy,
		&created, &updated, &v.ArtifactCount, &v.CurrentStage, &promoted, &release); err != nil {
		return v, err //nolint:wrapcheck // wrapped by the caller
	}
	v.Origin, v.Status = model.BundleOrigin(origin), model.VersionStatus(status)
	v.ReleaseStatus = model.ReleaseStatus(release)
	v.Created, v.Updated, v.CurrentPromotion = fromMillis(created), fromMillis(updated), fromMillis(promoted)
	return v, dialect.FromJSON(messages, &v.Messages)
}

// PostgreSQL cannot lock a row for a name's first version. SQLite already
// holds its writer lock for the entire transaction (BEGIN IMMEDIATE).
func (v versionStore) LockName(ctx context.Context, repository, name string) error {
	if !v.s.InTx(ctx) {
		return fmt.Errorf("lock release bundle v2 name outside transaction: %w", kernel.ErrStore)
	}
	if v.s.Dialect().Name != "postgres" {
		return nil
	}
	// The prefix keeps the lock apart from a v1 bundle of the same name.
	_, err := v.s.Exec(ctx, "lock release bundle v2 name",
		"SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "releases/bundle-v2/"+repository+"/"+name)
	return err
}

func (v versionStore) Create(ctx context.Context, rb model.Version) error {
	_, err := v.s.Exec(ctx, "create release bundle v2 version "+rb.Key.String(),
		dialect.Insert("release_bundle_v2_versions", versionCols), versionRow(rb)...)
	return err
}

func (v versionStore) get(ctx context.Context, k model.VersionKey, lock bool) (model.Version, error) {
	q := "SELECT " + strings.Join(versionCols, ", ") + " FROM release_bundle_v2_versions WHERE " + keyWhere
	if lock {
		q += v.s.LockClause(ctx)
	}
	out, err := scanVersion(v.s.Q(ctx).QueryRowContext(ctx, v.s.Dialect().Rebind(q), keyArgs(k)...))
	return out, v.s.Wrap("get release bundle v2 version "+k.String(), err)
}

func (v versionStore) Get(ctx context.Context, k model.VersionKey) (model.Version, error) {
	return v.get(ctx, k, false)
}

func (v versionStore) GetForUpdate(ctx context.Context, k model.VersionKey) (model.Version, error) {
	return v.get(ctx, k, true)
}

func (v versionStore) Update(ctx context.Context, rb model.Version) error {
	sets := make([]string, 0, len(versionCols)-3)
	for _, c := range versionCols[3:] {
		sets = append(sets, c+" = ?")
	}
	return v.s.ExecOne(ctx, "update release bundle v2 version "+rb.Key.String(),
		"UPDATE release_bundle_v2_versions SET "+strings.Join(sets, ", ")+" WHERE "+keyWhere,
		append(versionRow(rb)[3:], keyArgs(rb.Key)...)...)
}

func (v versionStore) Delete(ctx context.Context, k model.VersionKey) error {
	// The files, the promotions and their promoted files go with the row
	// (ON DELETE CASCADE); a deleted version's snapshot has no foreign key
	// and stays.
	return v.s.ExecOne(ctx, "delete release bundle v2 version "+k.String(),
		"DELETE FROM release_bundle_v2_versions WHERE "+keyWhere, keyArgs(k)...)
}

func (v versionStore) SetProject(ctx context.Context, repository, project string) error {
	_, err := v.s.Exec(ctx, "set the project of the release bundle v2 versions of "+repository,
		"UPDATE release_bundle_v2_versions SET project_key = ? WHERE repository = ?", project, repository)
	return err
}

func (v versionStore) ForgetRepository(ctx context.Context, repository string) error {
	// As Delete: the files, the promotions and their promoted files go with
	// each row.
	_, err := v.s.Exec(ctx, "forget the release bundle v2 versions of "+repository,
		"DELETE FROM release_bundle_v2_versions WHERE repository = ?", repository)
	return err
}

// versionOrder is the ORDER BY of each order of a version list; %s takes
// the direction. The in-memory store sorts the same way.
var versionOrder = map[string]string{
	port.OrderCreated:   "created_ms%s, name, version",
	port.OrderCreatedBy: "created_by%s, name, version",
	port.OrderName:      "name%s, version",
	port.OrderVersion:   "version%s, name",
	// A version never promoted has 0 here and is last whichever way the
	// list runs: the comparison is false, which sorts first, for a promoted
	// one on both engines.
	port.OrderPromotionCreated: "(current_promotion_ms = 0), current_promotion_ms%s, name, version",
}

// statusFilter narrows where to the statuses given; none narrows nothing.
func statusFilter(where []string, args []any, statuses []model.VersionStatus) ([]string, []any) {
	if len(statuses) == 0 {
		return where, args
	}
	for _, st := range statuses {
		args = append(args, string(st))
	}
	return append(where, "status IN ("+dialect.Placeholders(len(statuses))+")"), args
}

// startsWith is the condition that col starts with a text, with regard to
// case. Each engine has its own function for the position of one text in
// another; LIKE would read the text's "%" and "_" as wildcards, and
// SQLite's has no regard to the case of ASCII letters.
func (s *Store) startsWith(col string) string {
	if s.Dialect().Name == "postgres" {
		return "strpos(" + col + ", ?) = 1"
	}
	return "instr(" + col + ", ?) = 1"
}

// versionWhere is the WHERE of a version list, without q.Allowed, which no
// engine can evaluate.
func (v versionStore) versionWhere(q port.VersionQuery) (string, []any) {
	where, args := []string{"repository = ?"}, []any{q.Repository}
	for _, c := range []struct{ col, v string }{
		{"name", q.Name},
		{"origin", string(q.Origin)},
		{"tag", q.Tag},
		{"release_status", string(q.ReleaseStatus)},
		{"current_stage", q.Stage},
	} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	where, args = statusFilter(where, args, q.Statuses)
	if len(q.Tags) > 0 {
		// port.MatchTag, as SQL. substr counts characters on both engines.
		patterns := make([]string, 0, len(q.Tags))
		for _, p := range q.Tags {
			if prefix, wild := strings.CutSuffix(p, "*"); wild {
				patterns = append(patterns, "(tag <> '' AND substr(tag, 1, ?) = ?)")
				args = append(args, len([]rune(prefix)), prefix)
			} else {
				patterns = append(patterns, "tag = ?")
				args = append(args, p)
			}
		}
		where = append(where, "("+strings.Join(patterns, " OR ")+")")
	}
	if len(q.ReleaseStatuses) > 0 {
		for _, st := range q.ReleaseStatuses {
			args = append(args, string(st))
		}
		where = append(where, "release_status IN ("+dialect.Placeholders(len(q.ReleaseStatuses))+")")
	}
	if q.Prefix != "" {
		where = append(where, "("+v.s.startsWith("version")+" OR "+v.s.startsWith("created_by")+")")
		args = append(args, q.Prefix, q.Prefix)
	}
	return strings.Join(where, " AND "), args
}

func (v versionStore) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	cond, args := v.versionWhere(q)
	semver := q.OrderBy == port.OrderSemver
	order := fmt.Sprintf(versionOrder[q.OrderBy], direction(q.Asc))
	if semver {
		// The versions created last are the ones this order sorts.
		order = fmt.Sprintf(versionOrder[port.OrderCreated], direction(false))
	}
	query := "SELECT " + strings.Join(versionCols, ", ") + " FROM release_bundle_v2_versions WHERE " + cond +
		" ORDER BY " + order
	var out []model.Version
	if q.Allowed == nil && !semver {
		total, err := v.s.count(ctx, "count release bundle v2 versions", "release_bundle_v2_versions", cond, args)
		if err != nil {
			return nil, 0, err
		}
		err = v.s.Rows(ctx, "list release bundle v2 versions", query+" LIMIT ? OFFSET ?",
			append(args, q.Limit, q.Offset),
			func(r *sql.Rows) error {
				rb, err := scanVersion(r)
				out = append(out, rb)
				return err
			})
		return out, total, err
	}
	// The predicate, and the semantic order, are applied here: every row
	// the query selects is read in order, and only the rows of the answer
	// are kept.
	total := 0
	err = v.s.Rows(ctx, "list release bundle v2 versions", query, args, func(r *sql.Rows) error {
		rb, err := scanVersion(r)
		if err != nil {
			return err
		}
		if q.Allowed != nil && !q.Allowed(rb.Key) {
			return nil
		}
		switch {
		case semver && total < port.SemverScan:
			out = append(out, rb)
		case !semver && total >= q.Offset && len(out) < q.Limit:
			out = append(out, rb)
		}
		total++
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if semver {
		port.SortSemver(out, q.Asc)
		from := min(q.Offset, len(out))
		out = out[from:min(from+q.Limit, len(out))]
	}
	return out, total, nil
}

// groupEventColumn is the time column each event of a group list reads.
var groupEventColumn = map[string]string{
	port.EventCreated:   "created_ms",
	port.EventUpdated:   "updated_ms",
	port.EventFinalized: "updated_ms",
	port.EventPromoted:  "current_promotion_ms",
}

// Groups reads every name's summary with one statement: the count and the
// latest creation time of each name, joined to the version created then.
// Two versions of a name created in the same millisecond both join; the
// rows come with the greater version first and the first of a name is kept,
// the rule model.VersionGroup states.
func (v versionStore) Groups(ctx context.Context, q port.GroupQuery) ([]model.VersionGroup, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	if q.Event == port.EventDistributed {
		return nil, 0, nil
	}
	query := "SELECT v.name, v.version, v.created_ms, v.status, v.service_id, g.n" +
		" FROM release_bundle_v2_versions v JOIN (SELECT name, COUNT(*) AS n, MAX(created_ms) AS latest_ms" +
		" FROM release_bundle_v2_versions WHERE repository = ? GROUP BY name) g" +
		" ON g.name = v.name AND g.latest_ms = v.created_ms WHERE v.repository = ?"
	args := []any{q.Repository, q.Repository}
	if col := groupEventColumn[q.Event]; col != "" {
		query += " AND EXISTS (SELECT 1 FROM release_bundle_v2_versions e WHERE e.repository = v.repository" +
			" AND e.name = v.name"
		// 0 is a version never promoted, which has no such event.
		if q.Event == port.EventPromoted {
			query += " AND e." + col + " > 0"
		}
		if !q.From.IsZero() {
			query += " AND e." + col + " >= ?"
			args = append(args, millis(q.From))
		}
		if !q.To.IsZero() {
			query += " AND e." + col + " <= ?"
			args = append(args, millis(q.To))
		}
		query += ")"
	}
	var all []model.VersionGroup
	err = v.s.Rows(ctx, "list release bundle v2 groups", query+" ORDER BY v.name, v.version DESC", args,
		func(r *sql.Rows) error {
			var (
				g       model.VersionGroup
				created int64
				status  string
			)
			if err := r.Scan(&g.Name, &g.LatestVersion, &created, &status, &g.ServiceID, &g.Versions); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			if len(all) > 0 && all[len(all)-1].Name == g.Name {
				return nil
			}
			g.Created, g.Draft = fromMillis(created), model.VersionStatus(status) == model.VersionDraft
			all = append(all, g)
			return nil
		})
	if err != nil {
		return nil, 0, err
	}
	out, total := q.Select(all)
	return out, total, nil
}

func (v versionStore) Names(ctx context.Context, repository string, statuses []model.VersionStatus) ([]string, error) {
	where, args := statusFilter([]string{"repository = ?"}, []any{repository}, statuses)
	var out []string
	err := v.s.Rows(ctx, "list release bundle v2 names",
		"SELECT DISTINCT name FROM release_bundle_v2_versions WHERE "+strings.Join(where, " AND ")+" ORDER BY name",
		args,
		func(r *sql.Rows) error {
			var name string
			if err := r.Scan(&name); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, name)
			return nil
		})
	return out, err
}

// requireVersion fails with kernel.ErrNotFound when the version is absent.
func (s *Store) requireVersion(ctx context.Context, k model.VersionKey) error {
	ok, err := s.Exists(ctx, "find release bundle v2 version",
		"SELECT 1 FROM release_bundle_v2_versions WHERE "+keyWhere, keyArgs(k)...)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release bundle v2 version %s: %w", k, kernel.ErrNotFound)
	}
	return nil
}

// --- Version files -----------------------------------------------------------

type versionFileStore struct{ s *Store }

var versionFileCols = []string{
	"repository", "name", "version", "package_type", "path", "source_repository", "sha256", "size",
	"package_name", "package_version", "role", "source_ids", "properties", "position", "source_created_ms",
}

func (f versionFileStore) insert(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	for _, file := range files {
		if _, err := f.s.Exec(ctx, "add release bundle v2 file "+file.SubjectURI(),
			dialect.Insert("release_bundle_v2_files", versionFileCols),
			k.Repository, k.Name, k.Version, file.PackageType, file.Path, file.SourceRepository,
			file.SHA256, file.Size, file.PackageName, file.PackageVersion, file.Role,
			dialect.MustJSON(file.SourceIDs), dialect.MustJSON(file.Properties), file.Position,
			millis(file.SourceCreated),
		); err != nil {
			return err
		}
	}
	return nil
}

func (f versionFileStore) Add(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	// One transaction, so that a conflict part of the way through adds
	// nothing.
	return f.s.Tx(ctx, func(ctx context.Context) error {
		if err := f.s.requireVersion(ctx, k); err != nil {
			return err
		}
		return f.insert(ctx, k, files)
	})
}

func (f versionFileStore) Replace(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	return f.s.Tx(ctx, func(ctx context.Context) error {
		if err := f.s.requireVersion(ctx, k); err != nil {
			return err
		}
		if _, err := f.s.Exec(ctx, "clear release bundle v2 files",
			"DELETE FROM release_bundle_v2_files WHERE "+keyWhere, keyArgs(k)...); err != nil {
			return err
		}
		return f.insert(ctx, k, files)
	})
}

func (f versionFileStore) List(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	return f.list(ctx, k, w, "position, package_type, path")
}

// ListByPath sorts the version's own rows: a create bounds how many there
// are, so the order has no index.
func (f versionFileStore) ListByPath(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	source := "source_repository"
	if f.s.Dialect().Dollar {
		// The one column of the order PostgreSQL keeps in the database's
		// locale.
		source += ` COLLATE "C"`
	}
	return f.list(ctx, k, w, "path, "+source+", package_type")
}

func (f versionFileStore) list(
	ctx context.Context, k model.VersionKey, w port.Window, order string,
) ([]model.VersionFile, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	if err := f.s.requireVersion(ctx, k); err != nil {
		return nil, 0, err
	}
	total, err := f.s.count(ctx, "count release bundle v2 files", "release_bundle_v2_files", keyWhere, keyArgs(k))
	if err != nil {
		return nil, 0, err
	}
	var out []model.VersionFile
	err = f.s.Rows(ctx, "list release bundle v2 files",
		"SELECT "+strings.Join(versionFileCols[3:], ", ")+" FROM release_bundle_v2_files WHERE "+keyWhere+
			" ORDER BY "+order+" LIMIT ? OFFSET ?",
		append(keyArgs(k), w.Limit, w.Offset),
		func(r *sql.Rows) error {
			var (
				file       model.VersionFile
				ids, props sql.NullString
				created    int64
			)
			if err := r.Scan(&file.PackageType, &file.Path, &file.SourceRepository, &file.SHA256,
				&file.Size, &file.PackageName, &file.PackageVersion, &file.Role, &ids, &props,
				&file.Position, &created); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			file.SourceCreated = fromMillis(created)
			if err := dialect.FromJSON(ids, &file.SourceIDs); err != nil {
				return err
			}
			if err := dialect.FromJSON(props, &file.Properties); err != nil {
				return err
			}
			out = append(out, file)
			return nil
		})
	return out, total, err
}

func (f versionFileStore) Containing(
	ctx context.Context, repository, sha256, sourceRepository, path string,
) ([]model.VersionKey, error) {
	if sha256 == "" && path == "" {
		return nil, fmt.Errorf("versions containing a file need its sha256 or its path: %w", kernel.ErrInvalid)
	}
	var (
		where []string
		args  []any
	)
	for _, c := range []struct{ col, v string }{
		{"repository", repository}, {"sha256", sha256}, {"source_repository", sourceRepository}, {"path", path},
	} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	var out []model.VersionKey
	err := f.s.Rows(ctx, "find release bundle v2 versions containing a file",
		"SELECT DISTINCT repository, name, version FROM release_bundle_v2_files WHERE "+
			strings.Join(where, " AND ")+" ORDER BY repository, name, version",
		args,
		func(r *sql.Rows) error {
			var k model.VersionKey
			if err := r.Scan(&k.Repository, &k.Name, &k.Version); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out = append(out, k)
			return nil
		})
	return out, err
}

// --- Promotions --------------------------------------------------------------

type promotionStore struct{ s *Store }

var promotionCols = []string{
	"repository", "name", "version", "created_ms", "stage", "source_stage", "status", "messages",
	"operation", "included_repositories", "excluded_repositories", "properties", "key_name",
	"service_id", "created_by", "overwrite_strategy", "included_paths", "excluded_paths", "finalized_draft",
}

// promotionWhere selects one promotion: its version's key and its creation
// time.
const promotionWhere = keyWhere + " AND created_ms = ?"

func promotionArgs(k model.VersionKey, created time.Time) []any {
	return append(keyArgs(k), millis(created))
}

func promotionRow(p model.Promotion) []any {
	return []any{
		p.Key.Repository, p.Key.Name, p.Key.Version, millis(p.Created), p.Stage, p.SourceStage,
		string(p.Status), dialect.MustJSON(p.Messages), p.Operation,
		dialect.MustJSON(p.IncludedRepositories), dialect.MustJSON(p.ExcludedRepositories),
		dialect.MustJSON(p.Properties), p.KeyName, p.ServiceID, p.CreatedBy,
		p.OverwriteStrategy, dialect.MustJSON(p.IncludedPaths), dialect.MustJSON(p.ExcludedPaths),
		p.FinalizedDraft,
	}
}

func scanPromotion(r dialect.EntRow) (model.Promotion, error) {
	var (
		p                                  model.Promotion
		created                            int64
		status                             string
		messages, included, excluded, prop sql.NullString
		includedPaths, excludedPaths       sql.NullString
	)
	if err := r.Scan(&p.Key.Repository, &p.Key.Name, &p.Key.Version, &created, &p.Stage,
		&p.SourceStage, &status, &messages, &p.Operation, &included, &excluded, &prop,
		&p.KeyName, &p.ServiceID, &p.CreatedBy, &p.OverwriteStrategy, &includedPaths, &excludedPaths,
		&p.FinalizedDraft); err != nil {
		return p, err //nolint:wrapcheck // wrapped by the caller
	}
	p.Created, p.Status = fromMillis(created), model.PromotionStatus(status)
	for _, doc := range []struct {
		from sql.NullString
		into any
	}{
		{messages, &p.Messages},
		{included, &p.IncludedRepositories},
		{excluded, &p.ExcludedRepositories},
		{prop, &p.Properties},
		{includedPaths, &p.IncludedPaths},
		{excludedPaths, &p.ExcludedPaths},
	} {
		if err := dialect.FromJSON(doc.from, doc.into); err != nil {
			return p, err
		}
	}
	return p, nil
}

// promotions runs a query for promotion rows.
func (p promotionStore) promotions(ctx context.Context, op, q string, args []any) ([]model.Promotion, error) {
	var out []model.Promotion
	err := p.s.Rows(ctx, op, q, args, func(r *sql.Rows) error {
		row, err := scanPromotion(r)
		out = append(out, row)
		return err
	})
	return out, err
}

func (p promotionStore) Create(ctx context.Context, pr model.Promotion) error {
	return p.s.Tx(ctx, func(ctx context.Context) error {
		// Without the check a missing version would surface as the foreign
		// key's failure, a store error and not a missing record.
		if err := p.s.requireVersion(ctx, pr.Key); err != nil {
			return err
		}
		_, err := p.s.Exec(ctx, "create release bundle v2 promotion of "+pr.Key.String(),
			dialect.Insert("release_bundle_v2_promotions", promotionCols), promotionRow(pr)...)
		return err
	})
}

func (p promotionStore) Get(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	out, err := scanPromotion(p.s.Q(ctx).QueryRowContext(ctx, p.s.Dialect().Rebind(
		"SELECT "+strings.Join(promotionCols, ", ")+" FROM release_bundle_v2_promotions WHERE "+promotionWhere),
		promotionArgs(k, created)...))
	return out, p.s.Wrap("get release bundle v2 promotion of "+k.String(), err)
}

func (p promotionStore) Update(ctx context.Context, pr model.Promotion) error {
	sets := make([]string, 0, len(promotionCols)-4)
	for _, c := range promotionCols[4:] {
		sets = append(sets, c+" = ?")
	}
	return p.s.ExecOne(ctx, "update release bundle v2 promotion of "+pr.Key.String(),
		"UPDATE release_bundle_v2_promotions SET "+strings.Join(sets, ", ")+" WHERE "+promotionWhere,
		append(promotionRow(pr)[4:], promotionArgs(pr.Key, pr.Created)...)...)
}

func (p promotionStore) Delete(ctx context.Context, k model.VersionKey, created time.Time) error {
	// Its promoted files go with the row (ON DELETE CASCADE).
	return p.s.ExecOne(ctx, "delete release bundle v2 promotion of "+k.String(),
		"DELETE FROM release_bundle_v2_promotions WHERE "+promotionWhere, promotionArgs(k, created)...)
}

// promotionOrder is the ORDER BY of each order of a promotion list; each
// %s takes the direction. The in-memory store sorts the same way.
var promotionOrder = map[string]string{
	port.OrderCreated:     "created_ms%[1]s, version",
	port.OrderCreatedBy:   "created_by%[1]s, created_ms%[1]s, version",
	port.OrderEnvironment: "stage%[1]s, created_ms%[1]s, version",
	port.OrderVersion:     "version%[1]s, created_ms%[1]s",
}

func (p promotionStore) List(ctx context.Context, q port.PromotionQuery) ([]model.Promotion, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	where, args := []string{"repository = ?", "name = ?"}, []any{q.Repository, q.Name}
	for _, c := range []struct{ col, v string }{{"version", q.Version}, {"stage", q.Stage}} {
		if c.v != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	if q.Prefix != "" {
		where = append(where, "("+p.s.startsWith("version")+" OR "+p.s.startsWith("stage")+
			" OR "+p.s.startsWith("created_by")+")")
		args = append(args, q.Prefix, q.Prefix, q.Prefix)
	}
	cond := strings.Join(where, " AND ")
	total, err := p.s.count(ctx, "count release bundle v2 promotions", "release_bundle_v2_promotions", cond, args)
	if err != nil {
		return nil, 0, err
	}
	out, err := p.promotions(ctx, "list release bundle v2 promotions",
		"SELECT "+strings.Join(promotionCols, ", ")+" FROM release_bundle_v2_promotions WHERE "+cond+
			" ORDER BY "+fmt.Sprintf(promotionOrder[q.OrderBy], direction(q.Asc))+" LIMIT ? OFFSET ?",
		append(args, q.Limit, q.Offset))
	return out, total, err
}

func (p promotionStore) Latest(ctx context.Context, k model.VersionKey) (model.Promotion, error) {
	out, err := scanPromotion(p.s.Q(ctx).QueryRowContext(ctx, p.s.Dialect().Rebind(
		"SELECT "+strings.Join(promotionCols, ", ")+" FROM release_bundle_v2_promotions WHERE "+keyWhere+
			" AND status = ? ORDER BY created_ms DESC LIMIT 1"),
		append(keyArgs(k), string(model.PromotionCompleted))...))
	return out, p.s.Wrap("get the latest promotion of release bundle v2 version "+k.String(), err)
}

// requirePromotion fails with kernel.ErrNotFound when the promotion is
// absent.
func (p promotionStore) requirePromotion(ctx context.Context, k model.VersionKey, created time.Time) error {
	ok, err := p.s.Exists(ctx, "find release bundle v2 promotion",
		"SELECT 1 FROM release_bundle_v2_promotions WHERE "+promotionWhere, promotionArgs(k, created)...)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("promotion of release bundle v2 version %s at %d: %w",
			k, millis(created), kernel.ErrNotFound)
	}
	return nil
}

func (p promotionStore) AddFiles(
	ctx context.Context, k model.VersionKey, created time.Time, files []model.PromotedFile,
) error {
	cols := []string{
		"repository", "name", "version", "created_ms", "target_repository", "target_path",
		"sha256", "package_type", "placed", "moved_by_ms", "overwritten",
	}
	// One transaction, so that a conflict part of the way through adds
	// nothing.
	return p.s.Tx(ctx, func(ctx context.Context) error {
		if err := p.requirePromotion(ctx, k, created); err != nil {
			return err
		}
		for _, file := range files {
			if _, err := p.s.Exec(ctx, "add promoted file "+file.Repository+"/"+file.Path,
				dialect.Insert("release_bundle_v2_promoted_files", cols),
				append(promotionArgs(k, created), file.Repository, file.Path, file.SHA256,
					file.PackageType, file.Placed, movedBy(file.MovedBy), file.Overwritten)...); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p promotionStore) Files(
	ctx context.Context, k model.VersionKey, created time.Time, w port.Window,
) ([]model.PromotedFile, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	if err := p.requirePromotion(ctx, k, created); err != nil {
		return nil, 0, err
	}
	total, err := p.s.count(ctx, "count promoted files", "release_bundle_v2_promoted_files",
		promotionWhere, promotionArgs(k, created))
	if err != nil {
		return nil, 0, err
	}
	var out []model.PromotedFile
	err = p.s.Rows(ctx, "list promoted files",
		"SELECT "+promotedFileCols+
			" FROM release_bundle_v2_promoted_files f WHERE "+promotionWhere+
			" ORDER BY target_repository, target_path LIMIT ? OFFSET ?",
		append(promotionArgs(k, created), w.Limit, w.Offset),
		func(r *sql.Rows) error {
			file, err := scanPromotedFile(r)
			out = append(out, file)
			return err
		})
	return out, total, err
}

// promotedFileCols are the columns of a promoted file, of the table under
// the alias f, in scanPromotedFile's order.
const promotedFileCols = "f.target_repository, f.target_path, f.sha256, f.package_type, f.placed," +
	" f.moved_by_ms, f.overwritten"

// movedBy is a file's moved_by_ms: NULL for a file no move took.
func movedBy(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return millis(t)
}

// scanPromotedFile reads promotedFileCols.
func scanPromotedFile(r dialect.EntRow) (model.PromotedFile, error) {
	var file model.PromotedFile
	holders, fill := promotedFileHolders(&file)
	if err := r.Scan(holders...); err != nil {
		return file, err //nolint:wrapcheck // wrapped by the caller
	}
	fill()
	return file, nil
}

func (p promotionStore) Protecting(ctx context.Context, repository, path string) ([]model.Promotion, error) {
	cols := make([]string, len(promotionCols))
	for i, c := range promotionCols {
		cols[i] = "p." + c
	}
	return p.promotions(ctx, "find the promotions protecting a file",
		"SELECT "+strings.Join(cols, ", ")+" FROM release_bundle_v2_promotions p"+
			" JOIN release_bundle_v2_promoted_files f ON f.repository = p.repository AND f.name = p.name"+
			" AND f.version = p.version AND f.created_ms = p.created_ms"+
			" WHERE f.target_repository = ? AND f.target_path = ? AND f.moved_by_ms IS NULL"+
			" ORDER BY p.created_ms DESC, p.repository, p.name, p.version",
		[]any{repository, path})
}

func (p promotionStore) At(ctx context.Context, repository, path string) ([]model.PromotionFile, error) {
	cols := make([]string, len(promotionCols))
	for i, c := range promotionCols {
		cols[i] = "p." + c
	}
	var out []model.PromotionFile
	err := p.s.Rows(ctx, "find the promotions listing a file",
		"SELECT "+promotedFileCols+", "+strings.Join(cols, ", ")+" FROM release_bundle_v2_promotions p"+
			" JOIN release_bundle_v2_promoted_files f ON f.repository = p.repository AND f.name = p.name"+
			" AND f.version = p.version AND f.created_ms = p.created_ms"+
			" WHERE f.target_repository = ? AND f.target_path = ?"+
			" ORDER BY p.created_ms DESC, p.repository, p.name, p.version",
		[]any{repository, path},
		func(r *sql.Rows) error {
			// The promotion's columns follow the file's, so one row is
			// scanned in two parts: the file's first, into holders that the
			// promotion's scan then passes over.
			var row model.PromotionFile
			holders, fill := promotedFileHolders(&row.File)
			pr, err := scanPromotion(prefixed{r, holders})
			if err != nil {
				return err
			}
			fill()
			row.Promotion = pr
			out = append(out, row)
			return nil
		})
	return out, err
}

// prefixed scans a row whose first columns go to first and the rest to what
// the caller names.
type prefixed struct {
	row   dialect.EntRow
	first []any
}

func (p prefixed) Scan(dest ...any) error {
	return p.row.Scan(append(slices.Clone(p.first), dest...)...) //nolint:wrapcheck // wrapped by the caller
}

// promotedFileHolders returns what scans promotedFileCols into file, and
// the function that sets the file's moved mark once the row is scanned.
func promotedFileHolders(file *model.PromotedFile) ([]any, func()) {
	moved := new(sql.NullInt64)
	return []any{
		&file.Repository, &file.Path, &file.SHA256, &file.PackageType, &file.Placed, moved, &file.Overwritten,
	}, func() {
		if moved.Valid {
			file.MovedBy = fromMillis(moved.Int64)
		}
	}
}

func (p promotionStore) ProtectingBelow(
	ctx context.Context, repository, folder, after string,
) (model.Promotion, model.PromotedFile, bool, error) {
	cols := make([]string, len(promotionCols))
	for i, c := range promotionCols {
		cols[i] = "p." + c
	}
	where := "f.target_repository = ? AND f.target_path > ? AND f.moved_by_ms IS NULL AND f.overwritten = FALSE" +
		" AND p.status IN (?, ?)"
	args := []any{repository, after, string(model.PromotionStarted), string(model.PromotionCompleted)}
	if folder != "" {
		where += " AND (f.target_path = ? OR " + p.s.startsWith("f.target_path") + ")"
		args = append(args, folder, folder+"/")
	}
	var (
		pr    model.Promotion
		file  model.PromotedFile
		found bool
	)
	err := p.s.Rows(ctx, "find the first protected file below a folder",
		"SELECT "+promotedFileCols+", "+strings.Join(cols, ", ")+" FROM release_bundle_v2_promotions p"+
			" JOIN release_bundle_v2_promoted_files f ON f.repository = p.repository AND f.name = p.name"+
			" AND f.version = p.version AND f.created_ms = p.created_ms"+
			" WHERE "+where+
			" ORDER BY f.target_path, p.created_ms DESC, p.repository, p.name, p.version LIMIT 1",
		args,
		func(r *sql.Rows) error {
			holders, fill := promotedFileHolders(&file)
			row, err := scanPromotion(prefixed{r, holders})
			if err != nil {
				return err
			}
			fill()
			pr, found = row, true
			return nil
		})
	return pr, file, found, err
}

func (p promotionStore) DropMoved(ctx context.Context, k model.VersionKey, by time.Time) error {
	_, err := p.s.Exec(ctx, "drop the promoted files of "+k.String()+" a move took",
		"DELETE FROM release_bundle_v2_promoted_files WHERE repository = ? AND name = ? AND version = ?"+
			" AND moved_by_ms = ?", k.Repository, k.Name, k.Version, millis(by))
	return err
}

func (p promotionStore) DropFiles(ctx context.Context, k model.VersionKey, created time.Time) error {
	return p.s.Tx(ctx, func(ctx context.Context) error {
		if err := p.requirePromotion(ctx, k, created); err != nil {
			return err
		}
		_, err := p.s.Exec(ctx, "drop the promoted files of "+k.String(),
			"DELETE FROM release_bundle_v2_promoted_files WHERE "+promotionWhere, promotionArgs(k, created)...)
		return err
	})
}

func (p promotionStore) MarkMoved(ctx context.Context, k model.VersionKey, created, by time.Time) error {
	return p.s.Tx(ctx, func(ctx context.Context) error {
		if err := p.requirePromotion(ctx, k, created); err != nil {
			return err
		}
		_, err := p.s.Exec(ctx, "mark the promoted files of "+k.String()+" moved",
			"UPDATE release_bundle_v2_promoted_files SET moved_by_ms = ? WHERE "+promotionWhere+
				" AND moved_by_ms IS NULL", append([]any{millis(by)}, promotionArgs(k, created)...)...)
		return err
	})
}

func (p promotionStore) MarkOverwritten(
	ctx context.Context, repository, path string, k model.VersionKey, created time.Time,
) error {
	_, err := p.s.Exec(ctx, "mark the promoted files at "+repository+"/"+path+" overwritten",
		"UPDATE release_bundle_v2_promoted_files SET overwritten = TRUE"+
			" WHERE target_repository = ? AND target_path = ? AND moved_by_ms IS NULL AND overwritten = FALSE"+
			" AND NOT ("+promotionWhere+")",
		append([]any{repository, path}, promotionArgs(k, created)...)...)
	return err
}

func (p promotionStore) ByStage(
	ctx context.Context, repository, stage string, w port.Window,
) ([]model.Promotion, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	const cond = "repository = ? AND stage = ?"
	args := []any{repository, stage}
	total, err := p.s.count(ctx, "count the promotions to a stage", "release_bundle_v2_promotions", cond, args)
	if err != nil {
		return nil, 0, err
	}
	out, err := p.promotions(ctx, "list the promotions to a stage",
		"SELECT "+strings.Join(promotionCols, ", ")+" FROM release_bundle_v2_promotions WHERE "+cond+
			" ORDER BY created_ms DESC, name, version LIMIT ? OFFSET ?",
		append(args, w.Limit, w.Offset))
	return out, total, err
}

// --- Deleted versions --------------------------------------------------------

type deletedVersionStore struct{ s *Store }

// deletedSnapshot is the snapshot column of a deleted version: the version
// and its files as they were. The key, who deleted it and when are columns.
// The document has names of its own, so that renaming a field of the model
// cannot orphan the snapshots already stored; times are Unix milliseconds,
// as in the columns.
type deletedSnapshot struct {
	ProjectKey         string         `json:"project_key,omitempty"`
	Origin             string         `json:"origin,omitempty"`
	Status             string         `json:"status,omitempty"`
	Messages           []string       `json:"messages,omitempty"`
	Tag                string         `json:"tag,omitempty"`
	KeyName            string         `json:"key_name,omitempty"`
	ManifestSHA256     string         `json:"manifest_sha256,omitempty"`
	ServiceID          string         `json:"service_id,omitempty"`
	CreatedBy          string         `json:"created_by,omitempty"`
	CreatedMS          int64          `json:"created_ms,omitempty"`
	UpdatedMS          int64          `json:"updated_ms,omitempty"`
	ArtifactCount      int            `json:"artifact_count,omitempty"`
	CurrentStage       string         `json:"current_stage,omitempty"`
	CurrentPromotionMS int64          `json:"current_promotion_ms,omitempty"`
	ReleaseStatus      string         `json:"release_status,omitempty"`
	Files              []snapshotFile `json:"files,omitempty"`
	// ManifestProperties and Held were added with the delete (RB-06): a
	// snapshot stored before has neither, and reads as none.
	ManifestProperties []snapshotProperty `json:"manifest_properties,omitempty"`
	Held               []string           `json:"held,omitempty"`
}

// snapshotFile is one file of a deleted version's snapshot.
type snapshotFile struct {
	PackageType      string             `json:"package_type"`
	Path             string             `json:"path"`
	SourceRepository string             `json:"source_repository,omitempty"`
	SHA256           string             `json:"sha256,omitempty"`
	Size             int64              `json:"size,omitempty"`
	PackageName      string             `json:"package_name,omitempty"`
	PackageVersion   string             `json:"package_version,omitempty"`
	Role             string             `json:"role,omitempty"`
	SourceIDs        []int              `json:"source_ids,omitempty"`
	Position         int                `json:"position,omitempty"`
	Properties       []snapshotProperty `json:"properties,omitempty"`
	SourceCreatedMS  int64              `json:"source_created_ms,omitempty"`
}

// snapshotProperty is one property of a snapshot's file.
type snapshotProperty struct {
	Key    string   `json:"key"`
	Values []string `json:"values,omitempty"`
}

func snapshotOf(dv model.DeletedVersion) deletedSnapshot {
	v := dv.Version
	out := deletedSnapshot{
		ProjectKey: v.ProjectKey, Origin: string(v.Origin), Status: string(v.Status),
		Messages: v.Messages, Tag: v.Tag, KeyName: v.KeyName, ManifestSHA256: v.ManifestSHA256,
		ServiceID: v.ServiceID, CreatedBy: v.CreatedBy,
		CreatedMS: millis(v.Created), UpdatedMS: millis(v.Updated), ArtifactCount: v.ArtifactCount,
		CurrentStage: v.CurrentStage, CurrentPromotionMS: millis(v.CurrentPromotion),
		ReleaseStatus: string(v.ReleaseStatus), Held: dv.Held,
	}
	for _, p := range dv.ManifestProperties {
		out.ManifestProperties = append(out.ManifestProperties, snapshotProperty{p.Key, p.Values})
	}
	for _, f := range dv.Files {
		file := snapshotFile{
			PackageType: f.PackageType, Path: f.Path, SourceRepository: f.SourceRepository,
			SHA256: f.SHA256, Size: f.Size, PackageName: f.PackageName, PackageVersion: f.PackageVersion,
			Role: f.Role, SourceIDs: f.SourceIDs, Position: f.Position, SourceCreatedMS: millis(f.SourceCreated),
		}
		for _, p := range f.Properties {
			file.Properties = append(file.Properties, snapshotProperty{p.Key, p.Values})
		}
		out.Files = append(out.Files, file)
	}
	return out
}

// restore fills d's version and files from the snapshot; the caller has set
// the version's key.
func (s deletedSnapshot) restore(d *model.DeletedVersion) {
	d.Version = model.Version{
		Key: d.Version.Key, ProjectKey: s.ProjectKey, Origin: model.BundleOrigin(s.Origin),
		Status: model.VersionStatus(s.Status), Messages: s.Messages, Tag: s.Tag, KeyName: s.KeyName,
		ManifestSHA256: s.ManifestSHA256, ServiceID: s.ServiceID, CreatedBy: s.CreatedBy,
		Created: fromMillis(s.CreatedMS), Updated: fromMillis(s.UpdatedMS), ArtifactCount: s.ArtifactCount,
		CurrentStage: s.CurrentStage, CurrentPromotion: fromMillis(s.CurrentPromotionMS),
		ReleaseStatus: model.ReleaseStatus(s.ReleaseStatus),
	}
	d.Held = s.Held
	for _, p := range s.ManifestProperties {
		d.ManifestProperties = append(d.ManifestProperties, model.Property{Key: p.Key, Values: p.Values})
	}
	for _, f := range s.Files {
		file := model.VersionFile{
			PackageType: f.PackageType, Path: f.Path, SourceRepository: f.SourceRepository,
			SHA256: f.SHA256, Size: f.Size, PackageName: f.PackageName, PackageVersion: f.PackageVersion,
			Role: f.Role, SourceIDs: f.SourceIDs, Position: f.Position, SourceCreated: fromMillis(f.SourceCreatedMS),
		}
		for _, p := range f.Properties {
			file.Properties = append(file.Properties, model.Property{Key: p.Key, Values: p.Values})
		}
		d.Files = append(d.Files, file)
	}
}

// deletedCols are the columns scanDeleted reads.
const deletedCols = "repository, name, version, deleted_by, deleted_ms, snapshot"

func scanDeleted(r dialect.EntRow) (model.DeletedVersion, error) {
	var (
		d        model.DeletedVersion
		at       int64
		snapshot string
		was      deletedSnapshot
	)
	k := &d.Version.Key
	if err := r.Scan(&k.Repository, &k.Name, &k.Version, &d.DeletedBy, &at, &snapshot); err != nil {
		return d, err //nolint:wrapcheck // wrapped by the caller
	}
	if err := json.Unmarshal([]byte(snapshot), &was); err != nil {
		return d, fmt.Errorf("decode deleted version: %w", err)
	}
	was.restore(&d)
	d.DeletedAt = fromMillis(at)
	return d, nil
}

func (d deletedVersionStore) Put(ctx context.Context, dv model.DeletedVersion) error {
	// The snapshot is strings, numbers and lists of them, which
	// encoding/json cannot fail to encode.
	snapshot := dialect.MustJSON(snapshotOf(dv))
	if snapshot == nil {
		snapshot = "{}"
	}
	_, err := d.s.Exec(ctx, "keep deleted release bundle v2 version "+dv.Version.Key.String(),
		dialect.Upsert("release_bundle_v2_deleted",
			[]string{"repository", "name", "version", "deleted_by", "deleted_ms", "snapshot"},
			[]string{"repository", "name", "version"}),
		append(keyArgs(dv.Version.Key), dv.DeletedBy, millis(dv.DeletedAt), snapshot)...)
	return err
}

func (d deletedVersionStore) Get(ctx context.Context, k model.VersionKey) (model.DeletedVersion, error) {
	out, err := scanDeleted(d.s.Q(ctx).QueryRowContext(ctx, d.s.Dialect().Rebind(
		"SELECT "+deletedCols+" FROM release_bundle_v2_deleted WHERE "+keyWhere), keyArgs(k)...))
	return out, d.s.Wrap("get deleted release bundle v2 version "+k.String(), err)
}

// deletedOrder is the ORDER BY of each order of the deleted versions'
// list; %s takes the direction. The in-memory store sorts the same way.
var deletedOrder = map[string]string{
	port.OrderDeleted: "deleted_ms%s, name, version",
	port.OrderName:    "name%s, version",
	port.OrderVersion: "version%s, name",
}

func (d deletedVersionStore) List(
	ctx context.Context, repository, orderBy string, asc bool, w port.Window,
) ([]model.DeletedVersion, int, error) {
	orderBy, err := port.DeletedOrder(orderBy)
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	const cond = "repository = ?"
	total, err := d.s.count(ctx, "count deleted release bundle v2 versions", "release_bundle_v2_deleted",
		cond, []any{repository})
	if err != nil {
		return nil, 0, err
	}
	var out []model.DeletedVersion
	err = d.s.Rows(ctx, "list deleted release bundle v2 versions",
		"SELECT "+deletedCols+" FROM release_bundle_v2_deleted WHERE "+cond+
			" ORDER BY "+fmt.Sprintf(deletedOrder[orderBy], direction(asc))+" LIMIT ? OFFSET ?",
		[]any{repository, w.Limit, w.Offset},
		func(r *sql.Rows) error {
			row, err := scanDeleted(r)
			out = append(out, row)
			return err
		})
	return out, total, err
}

func (d deletedVersionStore) Remove(ctx context.Context, k model.VersionKey) error {
	return d.s.ExecOne(ctx, "forget deleted release bundle v2 version "+k.String(),
		"DELETE FROM release_bundle_v2_deleted WHERE "+keyWhere, keyArgs(k)...)
}

func (d deletedVersionStore) Before(ctx context.Context, t time.Time, limit int) ([]model.DeletedVersion, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("deleted version limit %d: %w", limit, kernel.ErrInvalid)
	}
	var out []model.DeletedVersion
	err := d.s.Rows(ctx, "list deleted release bundle v2 versions to purge",
		"SELECT "+deletedCols+" FROM release_bundle_v2_deleted WHERE deleted_ms <= ?"+
			" ORDER BY deleted_ms, repository, name, version LIMIT ?",
		[]any{millis(t), limit},
		func(r *sql.Rows) error {
			row, err := scanDeleted(r)
			out = append(out, row)
			return err
		})
	return out, err
}

func (d deletedVersionStore) ForgetRepository(ctx context.Context, repository string) error {
	_, err := d.s.Exec(ctx, "forget the deleted release bundle v2 versions of "+repository,
		"DELETE FROM release_bundle_v2_deleted WHERE repository = ?", repository)
	return err
}
