package retentionhttp

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
)

var errReplayRequest = errors.New("retention: replay received another operation's request")

// KeyedBindings supplies admission replay through the shared transactional
// receipt store. Replays refresh original credential and policy/project scope.
func (s PackagePoliciesAPI) KeyedBindings() map[string]idempotency.Binding {
	binding := idempotency.Binding{
		Name: "cleanup run admission",
		Resource: func(ctx context.Context, request any) (any, error) {
			req, ok := request.(artgen.RunPackageCleanupPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			service, err := s.service()
			if err != nil {
				return nil, err
			}
			p, err := service.Get(ctx, req.PolicyKey, false)
			if err != nil {
				return nil, policyError(ctx, err)
			}
			return struct {
				Policy, Project string
			}{p.Key, p.ProjectKey}, nil
		},
		Fingerprint: func(_ context.Context, request any) (any, error) {
			req, ok := request.(artgen.RunPackageCleanupPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			return httpkit.Deref(req.Params.DryRun), nil
		},
		Reload: func(ctx context.Context, request any, receipt idempotency.ReplayReceipt) (any, error) {
			req, ok := request.(artgen.RunPackageCleanupPolicyRequestObject)
			if !ok {
				return nil, errReplayRequest
			}
			service, err := s.service()
			if err != nil {
				return nil, err
			}
			trigger, err := service.RunTrigger(ctx, req.PolicyKey, receipt.ResourceID)
			if err != nil {
				return nil, policyError(ctx, err)
			}
			id, err := cleanup.PublicRunID(trigger)
			if err != nil {
				return nil, policyError(ctx, err)
			}
			return artgen.RunPackageCleanupPolicy202JSONResponse{TriggerId: &id}, nil
		},
		Error: func(ctx context.Context, _ any, err error) error { return policyError(ctx, err) },
	}
	if s.Policies != nil {
		binding.Guard = s.Policies.Guard
	}
	return map[string]idempotency.Binding{"runPackageCleanupPolicy": binding}
}

// KeyedBindings binds a restore admission receipt to its durable execution ID.
func (s ArchiveRestoreAPI) KeyedBindings() map[string]idempotency.Binding {
	binding := idempotency.Binding{
		Name:  "archive restore admission",
		Guard: s.GuardReplay,
		Resource: func(ctx context.Context, _ any) (any, error) {
			if _, err := kernel.RequireAdmin(ctx); err != nil {
				return nil, fmt.Errorf("authorize legacy archive restore: %w", err)
			}
			return struct{}{}, nil
		},
		Reload: func(ctx context.Context, _ any, receipt idempotency.ReplayReceipt) (any, error) {
			if s.ConfirmReplay == nil {
				return nil, fmt.Errorf("archive restore replay unavailable: %w", kernel.ErrStore)
			}
			if err := s.ConfirmReplay(ctx, receipt.ResourceID); err != nil {
				return nil, err
			}
			return restoreAccepted(receipt.ResourceID), nil
		},
		Error: func(ctx context.Context, _ any, err error) error {
			var typed *apierror.Error
			if errors.As(err, &typed) {
				return typed
			}
			return restoreError(ctx, err)
		},
	}
	return map[string]idempotency.Binding{"restoreFromArchive": binding, "restoreArchivedPackages": s.smartRestoreBinding()}
}

// smartRestoreBinding binds a Smart restore admission receipt to its run
// summary, scoped by the request's projectKey.
func (s ArchiveRestoreAPI) smartRestoreBinding() idempotency.Binding {
	project := func(request any) (string, error) {
		req, ok := request.(artgen.RestoreArchivedPackagesRequestObject)
		if !ok {
			return "", errReplayRequest
		}
		return httpkit.Deref(req.Params.ProjectKey), nil
	}
	return idempotency.Binding{
		Name: "archive restore admission",
		Guard: func(ctx context.Context) error {
			if s.SmartGuard == nil {
				return fmt.Errorf("smart archive restore replay unavailable: %w", kernel.ErrStore)
			}
			return s.SmartGuard(ctx)
		},
		Resource: func(ctx context.Context, request any) (any, error) {
			key, err := project(request)
			if err != nil {
				return nil, err
			}
			if s.SmartAuthorize == nil {
				return nil, fmt.Errorf("smart archive restore replay unavailable: %w", kernel.ErrStore)
			}
			if err := s.SmartAuthorize(ctx, key); err != nil {
				return nil, fmt.Errorf("authorize smart archive restore: %w", err)
			}
			return struct{ ProjectKey string }{key}, nil
		},
		Reload: func(ctx context.Context, request any, receipt idempotency.ReplayReceipt) (any, error) {
			key, err := project(request)
			if err != nil {
				return nil, err
			}
			if s.SmartConfirm == nil {
				return nil, fmt.Errorf("smart archive restore replay unavailable: %w", kernel.ErrStore)
			}
			if err := s.SmartConfirm(ctx, key, receipt.ResourceID); err != nil {
				return nil, err
			}
			return smartRestoreAccepted(receipt.ResourceID), nil
		},
		Error: func(ctx context.Context, _ any, err error) error {
			var typed *apierror.Error
			if errors.As(err, &typed) {
				return typed
			}
			return restoreError(ctx, err)
		},
	}
}
