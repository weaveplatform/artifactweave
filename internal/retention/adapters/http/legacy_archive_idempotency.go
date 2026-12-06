package retentionhttp

import (
	"context"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// KeyedBindings keeps trigger admission and its receipt in the same transaction.
func (s LegacyArchiveRunsAPI) KeyedBindings() map[string]idempotency.Binding {
	binding := idempotency.Binding{
		Name: "legacy archive run admission",
		Resource: func(ctx context.Context, request any) (any, error) {
			req, ok := request.(artgen.RunArchivePolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			if s.Runs == nil {
				return nil, apierror.ErrNotImplemented
			}
			if err := s.Runs.CheckRunPolicy(ctx, model.ArchiveRetentionV1, req.PolicyKey); err != nil {
				return nil, archivePolicyError(ctx, err)
			}
			// Keep the key scope across recreations so an old receipt cannot
			// authorize a new admission for a replacement policy.
			return req.PolicyKey, nil
		},
		Reload: func(ctx context.Context, request any, receipt idempotency.ReplayReceipt) (any, error) {
			req, ok := request.(artgen.RunArchivePolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			if s.Runs == nil {
				return nil, apierror.ErrNotImplemented
			}
			if err := s.Runs.ConfirmRunAdmission(ctx, model.ArchiveRetentionV1, req.PolicyKey, receipt.ResourceID); err != nil {
				return nil, archivePolicyError(ctx, err)
			}
			return legacyArchiveAccepted, nil
		},
		Error: func(ctx context.Context, _ any, err error) error { return archivePolicyError(ctx, err) },
	}
	if s.Runs != nil {
		binding.Guard = s.Runs.Guard
	}
	return map[string]idempotency.Binding{"runArchivePolicy": binding}
}
