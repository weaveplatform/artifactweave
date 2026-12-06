package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ArchiveRuns returns private archive execution state and outcomes.
func (s *Store) ArchiveRuns() port.ArchiveRunsStore { return archiveRuns{s} }

type archiveRuns struct{ store *Store }

func (a archiveRuns) CreateRun(ctx context.Context, r model.ArchiveRunState) error {
	if err := r.ValidateAdmission(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	raw, err := dialect.ToJSON(kernel.Normalise(r.Snapshot))
	if err != nil {
		return err
	}
	return a.store.ExecOne(ctx, "create archive run",
		`INSERT INTO archive_run_state (run_id, occurrence, snapshot, selected, next_unit, unit_count, stop, reason)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM archive_executions WHERE id = ?)`,
		r.RunID, dialect.NullString(r.Occurrence), raw, r.Selected, r.NextUnit, r.UnitCount, r.Stop, string(r.Reason), r.RunID)
}

func (a archiveRuns) Run(ctx context.Context, id int64) (model.ArchiveRunState, error) {
	var r model.ArchiveRunState
	var occurrence, raw sql.NullString
	const query = "SELECT run_id, occurrence, snapshot, selected, next_unit, unit_count, stop, reason FROM archive_run_state WHERE run_id = ?"
	row := a.store.Q(ctx).QueryRowContext(ctx, a.store.Dialect().Rebind(query+a.store.LockClause(ctx)), id)
	if err := row.Scan(&r.RunID, &occurrence, &raw, &r.Selected, &r.NextUnit, &r.UnitCount, &r.Stop, &r.Reason); err != nil {
		return r, a.store.Wrap("read archive run", err)
	}
	r.Occurrence = occurrence.String
	if err := dialect.FromJSON(raw, &r.Snapshot); err != nil {
		return r, a.store.Wrap("read archive run snapshot", err)
	}
	return r, nil
}

func (a archiveRuns) RunForOccurrence(ctx context.Context, occurrence string) (int64, error) {
	var id int64
	const query = "SELECT run_id FROM archive_run_state WHERE occurrence = ?"
	err := a.store.Q(ctx).QueryRowContext(ctx, a.store.Dialect().Rebind(query), occurrence).Scan(&id)
	return id, a.store.Wrap("read archive occurrence", err)
}

func (a archiveRuns) UpdateRun(ctx context.Context, r model.ArchiveRunState) error {
	if r.NextUnit <= 0 {
		return kernel.ErrInvalid
	}
	return a.store.ExecOne(ctx, "update archive run cursor",
		"UPDATE archive_run_state SET selected = ?, next_unit = ?, unit_count = ?, stop = ?, reason = ? WHERE run_id = ?",
		r.Selected, r.NextUnit, r.UnitCount, r.Stop, string(r.Reason), r.RunID)
}

func (a archiveRuns) CreateUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if err := u.ValidateSelection(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	raw, err := dialect.ToJSON(kernel.Normalise(u.Candidate))
	if err != nil {
		return err
	}
	return a.store.ExecOne(ctx, "create archive unit",
		`INSERT INTO archive_run_units (run_id, ordinal, candidate, state, reason)
		 SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM archive_run_state WHERE run_id = ?)`,
		u.RunID, u.Ordinal, raw, string(u.State), u.Reason, u.RunID)
}

const archiveUnitColumns = "run_id, ordinal, candidate, state, reason"

func scanArchiveUnit(row dialect.EntRow) (model.ArchiveRunUnit, error) {
	var u model.ArchiveRunUnit
	var raw sql.NullString
	if err := row.Scan(&u.RunID, &u.Ordinal, &raw, &u.State, &u.Reason); err != nil {
		return u, err //nolint:wrapcheck // wrapped by the caller
	}
	return u, dialect.FromJSON(raw, &u.Candidate)
}

func (a archiveRuns) Unit(ctx context.Context, id, ordinal int64) (model.ArchiveRunUnit, error) {
	const query = "SELECT " + archiveUnitColumns + " FROM archive_run_units WHERE run_id = ? AND ordinal = ?"
	u, err := scanArchiveUnit(a.store.Q(ctx).QueryRowContext(ctx, a.store.Dialect().Rebind(query), id, ordinal))
	return u, a.store.Wrap("read archive unit", err)
}

func (a archiveRuns) SettleUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if err := u.ValidateSettlement(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	n, err := a.store.Exec(ctx, "settle archive unit",
		"UPDATE archive_run_units SET state = ?, reason = ? WHERE run_id = ? AND ordinal = ? AND state = ?",
		string(u.State), u.Reason, u.RunID, u.Ordinal, string(model.ArchiveUnitPending))
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("archive unit %d is no longer pending: %w", u.Ordinal, kernel.ErrConflict)
	}
	return nil
}

func (a archiveRuns) Units(
	ctx context.Context, id int64, p kernel.Page,
) ([]model.ArchiveRunUnit, string, error) {
	p, err := p.Normalize()
	if err != nil {
		return nil, "", fmt.Errorf("archive unit page: %w", err)
	}
	cond, args, err := dialect.Keyset(p, []string{"ordinal"}, map[string]bool{"ordinal": true}, false)
	if err != nil {
		return nil, "", err
	}
	args = append(append([]any{id}, args...), p.Limit+1)
	var units []model.ArchiveRunUnit
	err = a.store.Rows(ctx, "list archive units",
		"SELECT "+archiveUnitColumns+" FROM archive_run_units WHERE run_id = ? AND "+cond+" ORDER BY ordinal LIMIT ?",
		args, func(row *sql.Rows) error {
			u, err := scanArchiveUnit(row)
			if err != nil {
				return err
			}
			units = append(units, u)
			return nil
		})
	if err != nil {
		return nil, "", err
	}
	out, next := kernel.Trim(units, p.Limit, func(u model.ArchiveRunUnit) []string { return []string{dialect.Itoa(u.Ordinal)} })
	return out, next, nil
}

func (a archiveRuns) CountUnitOutcomes(ctx context.Context, id int64) (processed, failed int64, err error) {
	const query = `SELECT COUNT(CASE WHEN state IN (?, ?) THEN 1 END),
	                      COUNT(CASE WHEN state = ? THEN 1 END)
	               FROM archive_run_units WHERE run_id = ?`
	row := a.store.Q(ctx).QueryRowContext(ctx, a.store.Dialect().Rebind(query),
		model.ArchiveUnitMoved, model.ArchiveUnitDryRun, model.ArchiveUnitFailed, id)
	err = row.Scan(&processed, &failed)
	return processed, failed, a.store.Wrap("count archive unit outcomes", err)
}

func (a archiveRuns) PutScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string, owner model.ArchiveScheduleOwner) error {
	data, err := dialect.ToJSON(owner)
	if err != nil {
		return err
	}
	return a.store.ExecOne(ctx, "save archive schedule owner",
		`INSERT INTO archive_schedule_owners (family, policy_key, owner)
		SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM archive_policies WHERE family = ? AND key = ?)
		ON CONFLICT (family, policy_key) DO UPDATE SET owner = excluded.owner`, family, key, data, family, key)
}

func (a archiveRuns) ScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) (model.ArchiveScheduleOwner, error) {
	var owner model.ArchiveScheduleOwner
	var data sql.NullString
	const query = "SELECT owner FROM archive_schedule_owners WHERE family = ? AND policy_key = ?"
	err := a.store.Q(ctx).QueryRowContext(ctx, a.store.Dialect().Rebind(query), family, key).Scan(&data)
	if err != nil {
		return owner, a.store.Wrap("read archive schedule owner", err)
	}
	if err := dialect.FromJSON(data, &owner); err != nil {
		return owner, a.store.Wrap("decode archive schedule owner", err)
	}
	return owner, nil
}

func (a archiveRuns) DeleteScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) error {
	_, err := a.store.Exec(ctx, "delete archive schedule owner", "DELETE FROM archive_schedule_owners WHERE family = ? AND policy_key = ?", family, key)
	return err
}
