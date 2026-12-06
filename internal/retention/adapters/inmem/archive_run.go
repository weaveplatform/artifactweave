package inmem

import (
	"cmp"
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// ArchiveRuns returns private archive execution state and outcomes.
func (s *Store) ArchiveRuns() port.ArchiveRunsStore { return archiveRuns{s} }

type archiveRuns struct{ store *Store }

type archiveUnitKey struct{ run, ordinal int64 }

func (a archiveRuns) runs() *memtx.Table[int64, model.ArchiveRunState] {
	return memtx.TableOf[int64, model.ArchiveRunState](a.store.Store, "archive_run_state")
}

func (a archiveRuns) occurrences() *memtx.Table[string, int64] {
	return memtx.TableOf[string, int64](a.store.Store, "archive_run_occurrences")
}

func (a archiveRuns) units() *memtx.Table[archiveUnitKey, model.ArchiveRunUnit] {
	return memtx.TableOf[archiveUnitKey, model.ArchiveRunUnit](a.store.Store, "archive_run_units")
}

func (a archiveRuns) CreateRun(ctx context.Context, p model.ArchiveRunState) error {
	if err := p.ValidateAdmission(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	return a.store.Do(ctx, func() error {
		if !(archiveStore{a.store}).executions().Has(p.RunID) {
			return memtx.NotFound("archive execution", p.RunID)
		}
		if a.runs().Has(p.RunID) || p.Occurrence != "" && a.occurrences().Has(p.Occurrence) {
			return memtx.Conflict("archive run", p.RunID)
		}
		a.runs().Put(p.RunID, p)
		if p.Occurrence != "" {
			a.occurrences().Put(p.Occurrence, p.RunID)
		}
		return nil
	})
}

func (a archiveRuns) Run(ctx context.Context, id int64) (model.ArchiveRunState, error) {
	var out model.ArchiveRunState
	err := a.store.Do(ctx, func() error {
		var ok bool
		if out, ok = a.runs().Get(id); !ok {
			return memtx.NotFound("archive run", id)
		}
		return nil
	})
	return out, err
}

func (a archiveRuns) RunForOccurrence(ctx context.Context, occurrence string) (int64, error) {
	var id int64
	err := a.store.Do(ctx, func() error {
		var ok bool
		if id, ok = a.occurrences().Get(occurrence); !ok {
			return memtx.NotFound("archive occurrence", occurrence)
		}
		return nil
	})
	return id, err
}

func (a archiveRuns) UpdateRun(ctx context.Context, p model.ArchiveRunState) error {
	return a.store.Do(ctx, func() error {
		previous, ok := a.runs().Get(p.RunID)
		if !ok {
			return memtx.NotFound("archive run", p.RunID)
		}
		if p.NextUnit <= 0 {
			return kernel.ErrInvalid
		}
		previous.Selected, previous.NextUnit, previous.Stop, previous.Reason = p.Selected, p.NextUnit, p.Stop, p.Reason
		previous.UnitCount = p.UnitCount
		a.runs().Put(p.RunID, previous)
		return nil
	})
}

func (a archiveRuns) CreateUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if err := u.ValidateSelection(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	return a.store.Do(ctx, func() error {
		key := archiveUnitKey{u.RunID, u.Ordinal}
		if !a.runs().Has(u.RunID) {
			return memtx.NotFound("archive run", u.RunID)
		}
		if a.units().Has(key) {
			return memtx.Conflict("archive unit", u.Ordinal)
		}
		a.units().Put(key, u)
		return nil
	})
}

func (a archiveRuns) Unit(ctx context.Context, id, ordinal int64) (model.ArchiveRunUnit, error) {
	var out model.ArchiveRunUnit
	err := a.store.Do(ctx, func() error {
		var ok bool
		if out, ok = a.units().Get(archiveUnitKey{id, ordinal}); !ok {
			return memtx.NotFound("archive unit", ordinal)
		}
		return nil
	})
	return out, err
}

func (a archiveRuns) SettleUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if err := u.ValidateSettlement(); err != nil {
		return err //nolint:wrapcheck // the model names invalid state
	}
	return a.store.Do(ctx, func() error {
		key := archiveUnitKey{u.RunID, u.Ordinal}
		previous, ok := a.units().Get(key)
		if !ok || previous.State != model.ArchiveUnitPending {
			return memtx.Conflict("archive unit", u.Ordinal)
		}
		previous.State, previous.Reason = u.State, u.Reason
		a.units().Put(key, previous)
		return nil
	})
}

func (a archiveRuns) Units(
	ctx context.Context, id int64, p kernel.Page,
) ([]model.ArchiveRunUnit, string, error) {
	var out []model.ArchiveRunUnit
	var next string
	err := a.store.Do(ctx, func() error {
		var err error
		out, next, err = a.units().Page(
			func(k archiveUnitKey, _ model.ArchiveRunUnit) bool { return k.run == id },
			func(x, y model.ArchiveRunUnit) int { return cmp.Compare(x.Ordinal, y.Ordinal) },
			p, false, func(u model.ArchiveRunUnit) []any { return []any{u.Ordinal} },
		)
		return err //nolint:wrapcheck // Page supplies the invalid cursor sentinel
	})
	return out, next, err
}

func (a archiveRuns) CountUnitOutcomes(ctx context.Context, id int64) (processed, failed int64, err error) {
	err = a.store.Do(ctx, func() error {
		for key, unit := range a.units().Rows {
			if key.run != id {
				continue
			}
			switch unit.State {
			case model.ArchiveUnitMoved, model.ArchiveUnitDryRun:
				processed++
			case model.ArchiveUnitFailed:
				failed++
			}
		}
		return nil
	})
	return processed, failed, err
}

func (a archiveRuns) scheduleOwners() *memtx.Table[archivePolicyKey, model.ArchiveScheduleOwner] {
	return memtx.TableOf[archivePolicyKey, model.ArchiveScheduleOwner](a.store.Store, "archive_schedule_owners")
}

func (a archiveRuns) PutScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string, owner model.ArchiveScheduleOwner) error {
	return a.store.Do(ctx, func() error {
		p := archivePolicyKey{family, key}
		if !(archiveStore{a.store}).policies().Has(p) {
			return memtx.NotFound("archive policy", key)
		}
		a.scheduleOwners().Put(p, owner)
		return nil
	})
}

func (a archiveRuns) ScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) (model.ArchiveScheduleOwner, error) {
	var owner model.ArchiveScheduleOwner
	err := a.store.Do(ctx, func() error {
		var ok bool
		if owner, ok = a.scheduleOwners().Get(archivePolicyKey{family, key}); !ok {
			return memtx.NotFound("archive schedule owner", key)
		}
		return nil
	})
	return owner, err
}

func (a archiveRuns) DeleteScheduleOwner(ctx context.Context, family model.ArchiveFamily, key string) error {
	return a.store.Do(ctx, func() error {
		a.scheduleOwners().Del(archivePolicyKey{family, key})
		return nil
	})
}
