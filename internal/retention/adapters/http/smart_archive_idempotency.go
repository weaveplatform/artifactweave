package retentionhttp

import (
	"context"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// KeyedBindings commits durable Smart V2 admission and the accepted run ID together.
func (s SmartArchiveRunsAPI) KeyedBindings() map[string]idempotency.Binding {
	binding := idempotency.Binding{
		Name: "smart archive run admission",
		Resource: func(ctx context.Context, request any) (any, error) {
			req, ok := request.(artgen.RunSmartArchivingPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			if s.Runs == nil {
				return nil, apierror.ErrNotImplemented
			}
			if err := s.Runs.CheckRunPolicy(ctx, model.ArchiveSmartV2, req.PolicyKey); err != nil {
				return nil, archivePolicyError(ctx, err)
			}
			return req.PolicyKey, nil
		},
		Fingerprint: func(ctx context.Context, request any) (any, error) {
			req, ok := request.(artgen.RunSmartArchivingPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			return smartArchiveDryRun(ctx, req)
		},
		Reload: func(ctx context.Context, request any, receipt idempotency.ReplayReceipt) (any, error) {
			req, ok := request.(artgen.RunSmartArchivingPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			if s.Runs == nil {
				return nil, apierror.ErrNotImplemented
			}
			if err := s.Runs.ConfirmRunAdmission(ctx, model.ArchiveSmartV2, req.PolicyKey, receipt.ResourceID); err != nil {
				return nil, archivePolicyError(ctx, err)
			}
			return smartArchiveAccepted(receipt.ResourceID), nil
		},
		Error: func(ctx context.Context, _ any, err error) error { return archivePolicyError(ctx, err) },
	}
	if s.Runs != nil {
		binding.Guard = s.Runs.Guard
	}
	return map[string]idempotency.Binding{"runSmartArchivingPolicy": binding}
}
