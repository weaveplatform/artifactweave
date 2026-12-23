package restore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// RefreshCaller rechecks the admitted credential before each unit. A
// legacy restore needs a platform administrator; a project-scoped Smart
// restore accepts the project's administrator while the project keeps the
// lifetime it was admitted under.
func (s Service) RefreshCaller(
	ctx context.Context, credential kernel.CredentialReference, execution model.ArchiveExecution,
) (context.Context, error) {
	if err := model.ValidateCleanupCredential(credential); err != nil {
		return ctx, fmt.Errorf("archive restore credential: %w", err)
	}
	current, err := s.Callers.Current(ctx, credential.Principal())
	if err != nil {
		return ctx, fmt.Errorf("read current archive restore authority: %w", err)
	}
	if current.IsAdmin() {
		return current.WithCaller(ctx), nil
	}
	if execution.PolicyFamily != model.ArchiveSmartV2 || execution.ProjectKey == "" || !current.Allows(execution.ProjectKey) {
		return ctx, fmt.Errorf("archive restore requires platform or project administration: %w", kernel.ErrForbidden)
	}
	if len(execution.Destination) != 0 {
		var recorded Destination
		if err := json.Unmarshal(execution.Destination, &recorded); err != nil {
			return ctx, fmt.Errorf("read archive restore scope: %w", kernel.ErrStore)
		}
		incarnation, err := s.projectIncarnation(ctx, execution.ProjectKey)
		if err != nil {
			return ctx, err
		}
		if recorded.ScopeIncarnation != incarnation {
			return ctx, fmt.Errorf("archive restore project was recreated: %w", kernel.ErrForbidden)
		}
	}
	return current.WithCaller(ctx), nil
}
