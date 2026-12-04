package archive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// Schedule kinds identify the two policy families in the shared scheduler.
const (
	RetentionScheduleKind = "archive:retention-v1"
	SmartScheduleKind     = "archive:smart-v2"
)

func archiveSchedule(p model.ArchivePolicy) schedule.Reference {
	kind := RetentionScheduleKind
	if p.Family == model.ArchiveSmartV2 {
		kind = SmartScheduleKind
	}
	return schedule.Reference{Kind: kind, Key: p.Key}
}

func (s Policies) publishSchedule(ctx context.Context, p model.ArchivePolicy, authority Authority, unchanged bool) error {
	if s.Schedules == nil {
		return nil
	}
	if !p.Enabled || p.CronExp == "" {
		return s.removeSchedule(ctx, p)
	}
	owners, ok := s.Store.(port.ArchiveRunPersistence)
	if !ok {
		return fmt.Errorf("archive schedule owner store unavailable: %w", kernel.ErrStore)
	}
	caller, ok := authority.(interface {
		Credential() kernel.CredentialReference
	})
	if !ok {
		return fmt.Errorf("archive schedule caller unavailable: %w", kernel.ErrBadCredentials)
	}
	ref := caller.Credential()
	if err := model.ValidateArchiveCredential(ref); err != nil {
		return fmt.Errorf("verify archive schedule owner: %w", err)
	}
	incarnation, err := currentProject(ctx, p.ProjectKey, s.ProjectIncarnation)
	if err != nil {
		return err
	}
	owner := model.ArchiveScheduleOwner{
		Revision: rand.Text(), PolicyGeneration: p.Generation, ProjectIncarnation: incarnation, Caller: ref,
	}
	if unchanged {
		same, err := s.sameSchedule(ctx, owners.ArchiveRuns(), p, owner)
		if err != nil || same {
			return err
		}
	}
	expression, err := schedule.Parse(p.CronExp, s.Zone)
	if err != nil {
		return fmt.Errorf("parse archive schedule: %w", err)
	}
	next, err := expression.Next(s.now())
	if err != nil && !errors.Is(err, schedule.ErrNoFuture) {
		return fmt.Errorf("calculate archive schedule: %w", err)
	}
	if err := owners.ArchiveRuns().PutScheduleOwner(ctx, p.Family, p.Key, owner); err != nil {
		return fmt.Errorf("persist archive schedule owner: %w", err)
	}
	state := schedule.State{
		Reference: archiveSchedule(p), Cron: expression.String(),
		Zone: expression.Zone(), Enabled: true, Revision: owner.Revision, Next: next,
	}
	if err := s.Schedules.Put(ctx, state); err != nil {
		return fmt.Errorf("publish archive schedule: %w", err)
	}
	return nil
}

func (s Policies) sameSchedule(ctx context.Context, owners port.ArchiveRunsStore, p model.ArchivePolicy, want model.ArchiveScheduleOwner) (bool, error) {
	old, err := owners.ScheduleOwner(ctx, p.Family, p.Key)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read archive schedule owner: %w", err)
	}
	if old.Caller != want.Caller || old.PolicyGeneration != want.PolicyGeneration || old.ProjectIncarnation != want.ProjectIncarnation {
		return false, nil
	}
	state, err := s.Schedules.Get(ctx, archiveSchedule(p))
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read archive schedule position: %w", err)
	}
	return state.Enabled && state.Revision == old.Revision, nil
}

func (s Policies) removeSchedule(ctx context.Context, p model.ArchivePolicy) error {
	if s.Schedules == nil {
		return nil
	}
	owners, ok := s.Store.(port.ArchiveRunPersistence)
	if !ok {
		return fmt.Errorf("archive schedule owner store unavailable: %w", kernel.ErrStore)
	}
	if err := owners.ArchiveRuns().DeleteScheduleOwner(ctx, p.Family, p.Key); err != nil {
		return fmt.Errorf("remove archive schedule owner: %w", err)
	}
	if err := s.Schedules.Delete(ctx, archiveSchedule(p)); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("remove archive schedule position: %w", err)
	}
	return nil
}

func (s Policies) projectNextRun(ctx context.Context, p model.ArchivePolicy, now time.Time) (time.Time, error) {
	if s.Schedules == nil {
		return s.nextRun(p, now), nil
	}
	if !p.Enabled || p.CronExp == "" {
		return time.Time{}, nil
	}
	state, err := s.Schedules.Get(ctx, archiveSchedule(p))
	if errors.Is(err, kernel.ErrNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read archive schedule position: %w", err)
	}
	return state.Next, nil
}
