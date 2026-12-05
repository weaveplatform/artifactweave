package archive

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// CheckLegacyPolicy authorizes access to the current policy before a replay
// receipt or fingerprint mismatch can be disclosed.
func (s Runs) CheckLegacyPolicy(ctx context.Context, key string) error {
	return s.checkLegacyAdmission(ctx, key, nil)
}

// ConfirmLegacyRun verifies that the receipt still names the exact authorized
// policy lifetime. Completion and disablement do not invalidate admission.
func (s Runs) ConfirmLegacyRun(ctx context.Context, key string, id int64) error {
	return s.checkLegacyAdmission(ctx, key, func(ctx context.Context, a RunAuthority, p model.ArchivePolicy) error {
		run, err := s.readRun(ctx, a, model.ArchiveRetentionV1, id)
		if err != nil {
			return err
		}
		if run.PolicyKey != p.Key || run.PolicyGeneration == "" || run.PolicyGeneration != p.Generation || run.ProjectKey != p.ProjectKey {
			return kernel.ErrNotFound
		}
		return nil
	})
}

func (s Runs) checkLegacyAdmission(
	ctx context.Context, key string, verify func(context.Context, RunAuthority, model.ArchivePolicy) error,
) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		p, err := s.policyForCaller(ctx, a, model.ArchiveRetentionV1, key)
		if err != nil || verify == nil {
			return err
		}
		return verify(ctx, a, p)
	})
}
