package archive

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// WorkKind dispatches one durable archive run by execution ID.
const WorkKind = "archive:run"

// RunAuthority is the current policy and content authority of the credential
// originally admitted. Implementations must not reuse an earlier decider.
type RunAuthority interface {
	Authority
	Name() string
	Credential() kernel.CredentialReference
	TokenExpiration() time.Time
	CanRead(api.ProjectRepository, string) bool
	CanDelete(api.ProjectRepository, string) bool
}

// Runs owns archive admission, run controls and lease-fenced execution.
type Runs struct {
	Store              port.ArchiveRunPersistence
	Queue              work.WorkQueue
	Selection          Selector
	Move               func(context.Context, api.ArchiveRequest, bool, api.ArchiveChecks) (api.ArchiveResult, error)
	Repositories       api.ProjectRepositoryLookup
	Guard              func(context.Context) error
	Authorize          func(context.Context, *kernel.CredentialReference) (RunAuthority, error)
	ProjectIncarnation func(context.Context, string) (string, error)
	// Restores reads Smart restore plans for their run summaries; nil when
	// the store keeps no restore plans.
	Restores      port.ArchiveRestoreStore
	ColdAvailable bool
	Now           func() time.Time
}

// RunDetails is the public execution data plus its safe lifecycle explanation.
// It does not expose the frozen policy or credential reference.
type RunDetails struct {
	model.ArchiveExecution
	Reason        model.ArchiveRunReason
	StopRequested bool
}

func (s Runs) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

func workKey(id int64) string { return strconv.FormatInt(id, 10) }

func validFamily(family model.ArchiveFamily) bool {
	return family == model.ArchiveRetentionV1 || family == model.ArchiveSmartV2
}

func (s Runs) guarded(ctx context.Context, fn func(context.Context) error) error {
	if s.Store == nil || s.Guard == nil {
		return fmt.Errorf("archive run administration unavailable: %w", kernel.ErrStore)
	}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Guard(ctx); err != nil {
			return fmt.Errorf("guard archive runs: %w", err)
		}
		return fn(ctx)
	})
	if err != nil {
		return fmt.Errorf("archive run transaction: %w", err)
	}
	return nil
}

func (s Runs) authority(ctx context.Context, ref *kernel.CredentialReference) (RunAuthority, error) {
	if s.Authorize == nil {
		return nil, fmt.Errorf("archive run authorization unavailable: %w", kernel.ErrStore)
	}
	a, err := s.Authorize(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("check current archive caller: %w", err)
	}
	if a == nil || !a.Any() {
		return nil, kernel.ErrForbidden
	}
	return a, nil
}

func currentProject(ctx context.Context, project string, lookup func(context.Context, string) (string, error)) (string, error) {
	if project == "" {
		return "", nil
	}
	if lookup == nil {
		return "", fmt.Errorf("archive project authority unavailable: %w", kernel.ErrStore)
	}
	id, err := lookup(ctx, project)
	if err != nil {
		return "", fmt.Errorf("read archive project incarnation: %w", err)
	}
	if id == "" {
		return "", fmt.Errorf("archive project has no current incarnation: %w", kernel.ErrStore)
	}
	return id, nil
}

func allowsRunScope(a Authority, family model.ArchiveFamily, project string) bool {
	if family == model.ArchiveRetentionV1 {
		return a.Allows("")
	}
	return family == model.ArchiveSmartV2 && a.Allows(project)
}

func (s Runs) readRun(
	ctx context.Context, a RunAuthority, family model.ArchiveFamily, id int64,
) (RunDetails, error) {
	if family == model.ArchiveRetentionV1 && !a.Allows("") {
		return RunDetails{}, kernel.ErrForbidden
	}
	run, err := s.readRunRecord(ctx, family, id)
	if err != nil {
		return RunDetails{}, err
	}
	return s.projectRun(ctx, a, run)
}

func (s Runs) readRunRecord(ctx context.Context, family model.ArchiveFamily, id int64) (model.ArchiveExecution, error) {
	if !validFamily(family) {
		return model.ArchiveExecution{}, kernel.ErrInvalid
	}
	run, err := s.Store.Archive().Execution(ctx, id)
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("read archive execution: %w", err)
	}
	if run.Kind != model.ExecutionArchive || run.PolicyFamily != family {
		return model.ArchiveExecution{}, kernel.ErrNotFound
	}
	return run, nil
}

func (s Runs) projectRun(ctx context.Context, a RunAuthority, run model.ArchiveExecution) (RunDetails, error) {
	state, err := s.authorizedRunState(ctx, a, run)
	if err != nil {
		return RunDetails{}, err
	}
	return RunDetails{ArchiveExecution: run, Reason: state.Reason, StopRequested: state.Stop}, nil
}

func (s Runs) authorizedRunState(ctx context.Context, a RunAuthority, run model.ArchiveExecution) (model.ArchiveRunState, error) {
	if !allowsRunScope(a, run.PolicyFamily, run.ProjectKey) {
		return model.ArchiveRunState{}, kernel.ErrForbidden
	}
	state, err := s.Store.ArchiveRuns().Run(ctx, run.ID)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && a.Allows(""):
		// Attributed historic runs may predate durable private snapshots.
		return model.ArchiveRunState{}, nil
	case errors.Is(err, kernel.ErrNotFound):
		return model.ArchiveRunState{}, kernel.ErrNotFound
	case err != nil:
		return model.ArchiveRunState{}, fmt.Errorf("read archive run metadata: %w", err)
	}
	if !a.Allows("") {
		incarnation, err := currentProject(ctx, run.ProjectKey, s.ProjectIncarnation)
		if err != nil {
			return model.ArchiveRunState{}, err
		}
		if state.Snapshot.ProjectIncarnation != incarnation {
			return model.ArchiveRunState{}, kernel.ErrForbidden
		}
	}
	return state, nil
}

// Get reads one archive-family execution under current administration.
func (s Runs) Get(ctx context.Context, family model.ArchiveFamily, id int64) (RunDetails, error) {
	var out RunDetails
	err := s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		out, err = s.readRun(ctx, a, family, id)
		return err
	})
	return out, err
}

// Units returns a bounded outcome page for the exact family, run ID, and
// policy key. The key alone is not a globally unique archive identity.
func (s Runs) Units(
	ctx context.Context, family model.ArchiveFamily, key string, id int64, page kernel.Page,
) ([]model.ArchiveRunUnit, string, error) {
	var units []model.ArchiveRunUnit
	var next string
	err := s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		run, err := s.readRun(ctx, a, family, id)
		if err != nil {
			return err
		}
		if key != run.PolicyKey {
			return kernel.ErrNotFound
		}
		units, next, err = s.Store.ArchiveRuns().Units(ctx, id, page)
		if err != nil {
			return fmt.Errorf("read archive run outcomes: %w", err)
		}
		return nil
	})
	return units, next, err
}
