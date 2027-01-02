package sql

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// EvidenceRecords returns the evidence store: records with their verdicts
// and attachments.
func (s *Store) EvidenceRecords() port.EvidenceStore { return evidenceStore{s} }

type evidenceStore struct{ s *Store }

var (
	recordCols = []string{
		"id", "subject_type", "subject_repo", "subject_path", "subject_sha256", "subject_name",
		"subject_version", "entity_type", "entity_id", "subject_project", "subject_application",
		"name", "path", "sha256", "size", "predicate_type", "predicate_slug", "predicate_category",
		"provider_id", "stage", "created_at", "created_by", "revoked_at", "revoked_by", "generated",
	}
	verdictCols = []string{
		"evidence_id", "signature", "key_alias", "key_fingerprint", "signer_rule",
		"certificate_issuer", "certificate_subject", "trust_root_digest", "reason", "decided_at",
	}
	attachmentCols = []string{"evidence_id", "ordinal", "name", "sha256", "kind", "path"}
	// insertCols adds what a record is searched by and never read back:
	// its subject's folder and file name, derived from the subject's path.
	insertCols = append(slices.Clone(recordCols), "subject_folder", "subject_file")
)

// verifiedExpr is Verdict.Verified in SQL, 1 or 0: a valid signature, no
// reason, and exactly one of a key's fingerprint and a signer rule. A
// search filters and orders by it; the storetest contract holds it to the
// Go rule for every combination of the four columns.
const verifiedExpr = "(CASE WHEN v.signature = 'valid' AND v.reason = '' AND " +
	"((v.key_fingerprint <> '' AND v.signer_rule = '') OR (v.key_fingerprint = '' AND v.signer_rule <> '')) " +
	"THEN 1 ELSE 0 END)"

// orderExpr is the expression a search in o orders and continues by.
// Text is compared byte by byte: PostgreSQL would otherwise order it by
// the database's locale, and a cursor made here would mean another
// position there than in SQLite and the in-memory store.
func (e evidenceStore) orderExpr(o evidenceapi.Order) string {
	var col string
	switch port.Field(o) {
	case evidenceapi.OrderCreatedAt:
		return "r.created_at"
	case evidenceapi.OrderVerified:
		return verifiedExpr
	case evidenceapi.OrderName:
		col = "r.name"
	case evidenceapi.OrderPredicateCategory:
		col = "r.predicate_category"
	default:
		col = "r.predicate_type"
	}
	if e.s.Dialect().Dollar {
		return col + ` COLLATE "C"`
	}
	return col
}

// selectRecords reads a record with its verdict in one row. The join is an
// inner one: Create writes both in one transaction, so a record without a
// verdict does not exist.
var selectRecords = "SELECT r." + strings.Join(recordCols, ", r.") +
	", v." + strings.Join(verdictCols[1:], ", v.") +
	" FROM evidence_records r JOIN evidence_verdicts v ON v.evidence_id = r.id"

func scanRecord(r *sql.Rows) (evidenceapi.Evidence, error) {
	var (
		e                evidenceapi.Evidence
		subject, result  string
		reason           string
		created          int64
		revoked, decided sql.NullInt64
	)
	err := r.Scan(&e.ID, &subject, &e.Subject.Repository, &e.Subject.Path, &e.Subject.SHA256,
		&e.Subject.Name, &e.Subject.Version, &e.Subject.EntityType, &e.Subject.EntityID,
		&e.Subject.Project, &e.Subject.Application, &e.Name, &e.Path, &e.SHA256, &e.Size,
		&e.PredicateType, &e.PredicateSlug, &e.PredicateCategory, &e.ProviderID, &e.Stage,
		&created, &e.CreatedBy, &revoked, &e.RevokedBy, &e.Generated,
		&result, &e.Verdict.KeyAlias, &e.Verdict.KeyFingerprint, &e.Verdict.SignerRule,
		&e.Verdict.CertificateIssuer, &e.Verdict.CertificateSubject, &e.Verdict.TrustRootDigest,
		&reason, &decided)
	e.Subject.Type = evidenceapi.SubjectType(subject)
	e.Verdict.Signature, e.Verdict.Reason = evidenceapi.SignatureResult(result), evidenceapi.Reason(reason)
	e.CreatedAt, e.RevokedAt = fromMicros(created), dialect.FromMicros(revoked)
	e.Verdict.DecidedAt = dialect.FromMicros(decided)
	return e, err //nolint:wrapcheck // wrapped by Rows
}

// micros and fromMicros are created_at's value. The column is NOT NULL so
// the list's order meets no NULL, which dialect.Micros would store for the
// zero time; the zero time's own microseconds read back as the zero time.
func micros(t time.Time) int64 { return t.UnixMicro() }

func fromMicros(v int64) time.Time { return time.UnixMicro(v).UTC() }

func (e evidenceStore) Create(ctx context.Context, ev evidenceapi.Evidence) error {
	//nolint:wrapcheck // the statements' errors come through Wrap
	return e.s.Tx(ctx, func(ctx context.Context) error {
		s, v := ev.Subject, ev.Verdict
		if _, err := e.s.Exec(ctx, "create evidence "+ev.ID, dialect.Insert("evidence_records", insertCols),
			ev.ID, string(s.Type), s.Repository, s.Path, s.SHA256, s.Name, s.Version, s.EntityType,
			s.EntityID, s.Project, s.Application, ev.Name, ev.Path, ev.SHA256, ev.Size,
			ev.PredicateType, ev.PredicateSlug, ev.PredicateCategory, ev.ProviderID, ev.Stage,
			micros(ev.CreatedAt), ev.CreatedBy, dialect.Micros(ev.RevokedAt), ev.RevokedBy, ev.Generated,
			port.SubjectFolder(s.Path), port.SubjectFile(s.Path),
		); err != nil {
			return err
		}
		if _, err := e.s.Exec(ctx, "create evidence verdict "+ev.ID, dialect.Insert("evidence_verdicts", verdictCols),
			ev.ID, string(v.Signature), v.KeyAlias, v.KeyFingerprint, v.SignerRule, v.CertificateIssuer,
			v.CertificateSubject, v.TrustRootDigest, string(v.Reason), dialect.Micros(v.DecidedAt),
		); err != nil {
			return err
		}
		for i, a := range ev.Attachments {
			if _, err := e.s.Exec(ctx, "create evidence attachment "+a.Name,
				dialect.Insert("evidence_attachments", attachmentCols),
				ev.ID, i, a.Name, a.SHA256, a.Type, a.Path,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e evidenceStore) ByID(ctx context.Context, id string) (evidenceapi.Evidence, error) {
	op := "get evidence " + id
	rows, err := e.read(ctx, op, selectRecords+" WHERE r.id = ?", []any{id})
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	if len(rows) == 0 {
		return evidenceapi.Evidence{}, fmt.Errorf("%s: %w", op, kernel.ErrNotFound)
	}
	return rows[0], nil
}

func (e evidenceStore) Search(
	ctx context.Context, q evidenceapi.Query, p kernel.Page,
) ([]evidenceapi.Evidence, string, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, "", fmt.Errorf("evidence page: %w", err)
	}
	pos, continued, err := port.After(p, q.Order)
	if err != nil {
		return nil, "", fmt.Errorf("evidence cursor: %w", err)
	}
	where, args := filter(q)
	key, direction := e.orderExpr(q.Order), "DESC"
	if q.Order.Ascending {
		direction = "ASC"
	}
	if continued {
		// The field in the order's direction, then the id ascending: the
		// two can differ, so this is written out instead of
		// dialect.Keyset's one direction.
		beyond := "<"
		if q.Order.Ascending {
			beyond = ">"
		}
		var value any = pos.Text
		if port.Numeric(q.Order) {
			value = pos.Number
		}
		where = append(where, "("+key+" "+beyond+" ? OR ("+key+" = ? AND r.id > ?))")
		args = append(args, value, value, pos.ID)
	}
	args = append(args, p.Limit+1)
	rows, err := e.read(ctx, "search evidence", selectRecords+" WHERE "+strings.Join(where, " AND ")+
		" ORDER BY "+key+" "+direction+", r.id LIMIT ?", args)
	if err != nil {
		return nil, "", err
	}
	if len(rows) <= p.Limit {
		return rows, "", nil
	}
	rows = rows[:p.Limit]
	return rows, port.Cursor(q.Order, rows[len(rows)-1]), nil
}

// filter is q's conditions, each an equality the planner can meet with an
// index of the subject, and their arguments.
func filter(q evidenceapi.Query) (where []string, args []any) {
	where, args = []string{"1 = 1"}, []any{}
	for _, f := range []struct{ col, val string }{
		{"r.subject_repo", q.Repository},
		{"r.subject_path", q.Path},
		{"r.subject_sha256", q.SHA256},
		{"r.subject_file", q.Name},
		{"r.entity_type", q.EntityType},
		{"r.entity_id", q.EntityID},
		{"r.subject_project", q.Project},
		{"r.subject_application", q.Application},
		{"r.sha256", q.DocumentSHA256},
		{"r.name", q.DocumentName},
		{"r.predicate_type", q.PredicateType},
		{"r.predicate_slug", q.PredicateSlug},
		{"r.created_by", q.CreatedBy},
		{"r.provider_id", q.ProviderID},
		{"r.stage", q.Stage},
	} {
		if f.val != "" {
			where, args = append(where, f.col+" = ?"), append(args, f.val)
		}
	}
	if q.Folder != nil {
		where, args = append(where, "r.subject_folder = ?"), append(args, *q.Folder)
	}
	if len(q.Subjects) > 0 {
		// Each alternative is an equality on the subject, which the
		// subject's index meets on both engines.
		about := make([]string, 0, len(q.Subjects))
		for _, s := range q.Subjects {
			about = append(about, "(r.subject_repo = ? AND r.subject_path = ? AND r.subject_sha256 = ?)")
			args = append(args, s.Repository, s.Path, s.SHA256)
		}
		where = append(where, "("+strings.Join(about, " OR ")+")")
	}
	if len(q.PredicateCategories) > 0 {
		where = append(where, "r.predicate_category IN ("+dialect.Placeholders(len(q.PredicateCategories))+")")
		for _, c := range q.PredicateCategories {
			args = append(args, c)
		}
	}
	if len(q.Types) > 0 {
		where = append(where, "r.subject_type IN ("+dialect.Placeholders(len(q.Types))+")")
		for _, t := range q.Types {
			args = append(args, string(t))
		}
	}
	if q.Verified != nil {
		want := 0
		if *q.Verified {
			want = 1
		}
		where, args = append(where, verifiedExpr+" = ?"), append(args, want)
	}
	if !q.CreatedAfter.IsZero() {
		where, args = append(where, "r.created_at >= ?"), append(args, micros(q.CreatedAfter))
	}
	if !q.CreatedBefore.IsZero() {
		where, args = append(where, "r.created_at <= ?"), append(args, micros(q.CreatedBefore))
	}
	if !q.IncludeRevoked {
		where = append(where, "r.revoked_at IS NULL")
	}
	return where, args
}

// read runs a record query and attaches each record's attachments, in the
// order they were stored.
func (e evidenceStore) read(ctx context.Context, op, q string, args []any) ([]evidenceapi.Evidence, error) {
	var out []evidenceapi.Evidence
	at := map[string]int{}
	err := e.s.Rows(ctx, op, q, args, func(r *sql.Rows) error {
		ev, err := scanRecord(r)
		if err == nil {
			at[ev.ID] = len(out)
			out = append(out, ev)
		}
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err //nolint:wrapcheck // wrapped by Rows
	}
	ids := make([]any, len(out))
	for i, ev := range out {
		ids[i] = ev.ID
	}
	err = e.s.Rows(ctx, op+" attachments",
		"SELECT evidence_id, name, sha256, kind, path FROM evidence_attachments WHERE evidence_id IN ("+
			dialect.Placeholders(len(ids))+") ORDER BY evidence_id, ordinal", ids,
		func(r *sql.Rows) error {
			var (
				id string
				a  evidenceapi.Attachment
			)
			if err := r.Scan(&id, &a.Name, &a.SHA256, &a.Type, &a.Path); err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			out[at[id]].Attachments = append(out[at[id]].Attachments, a)
			return nil
		})
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by Rows
	}
	return out, nil
}

func (e evidenceStore) Revoke(ctx context.Context, id, by string, at time.Time) error {
	if at.IsZero() {
		// A NULL revoked_at is what "not revoked" is stored as.
		return fmt.Errorf("revoke evidence %s at the zero time: %w", id, kernel.ErrInvalid)
	}
	op := "revoke evidence " + id
	//nolint:wrapcheck // the statements' errors come through Wrap
	return e.s.Tx(ctx, func(ctx context.Context) error {
		// The condition keeps the first revocation: a second changes no row.
		n, err := e.s.Exec(ctx, op,
			"UPDATE evidence_records SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL",
			dialect.Micros(at), by, id)
		if err != nil || n > 0 {
			return err
		}
		known, err := e.s.Exists(ctx, op, "SELECT 1 FROM evidence_records WHERE id = ?", id)
		if err == nil && !known {
			err = fmt.Errorf("%s: %w", op, kernel.ErrNotFound)
		}
		return err
	})
}

func (e evidenceStore) Reactivate(ctx context.Context, id string, v evidenceapi.Verdict) error {
	op := "reactivate evidence " + id
	//nolint:wrapcheck // the statements' errors come through Wrap
	return e.s.Tx(ctx, func(ctx context.Context) error {
		// The condition decides it in one statement, which also locks the
		// row: of two reactivations one changes it and the other finds it
		// active. No statement here fails for a record in either state, so
		// the caller's transaction goes on in PostgreSQL too.
		n, err := e.s.Exec(ctx, op,
			"UPDATE evidence_records SET revoked_at = NULL, revoked_by = '' WHERE id = ? AND revoked_at IS NOT NULL", id)
		if err != nil {
			return err
		}
		if n == 0 {
			known, err := e.s.Exists(ctx, op, "SELECT 1 FROM evidence_records WHERE id = ?", id)
			if err == nil {
				err = fmt.Errorf("%s: it is not revoked: %w", op, kernel.ErrConflict)
				if !known {
					err = fmt.Errorf("%s: %w", op, kernel.ErrNotFound)
				}
			}
			return err
		}
		_, err = e.s.Exec(ctx, op,
			"UPDATE evidence_verdicts SET signature = ?, key_alias = ?, key_fingerprint = ?, signer_rule = ?, "+
				"certificate_issuer = ?, certificate_subject = ?, trust_root_digest = ?, reason = ?, decided_at = ? "+
				"WHERE evidence_id = ?",
			string(v.Signature), v.KeyAlias, v.KeyFingerprint, v.SignerRule, v.CertificateIssuer,
			v.CertificateSubject, v.TrustRootDigest, string(v.Reason), dialect.Micros(v.DecidedAt), id)
		return err
	})
}

func (e evidenceStore) Delete(ctx context.Context, id string) error {
	// The verdict and the attachments go with the record: ON DELETE CASCADE.
	return e.s.ExecOne(ctx, "delete evidence "+id, "DELETE FROM evidence_records WHERE id = ?", id)
}
