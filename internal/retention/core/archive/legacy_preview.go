package archive

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// PreviewLegacy counts the saved policy's matches within the authorized
// policy-read transaction. The evaluator is shared with model preview.
func (s Policies) PreviewLegacy(ctx context.Context, key string, selector Selector) (Estimate, error) {
	var out Estimate
	err := s.transact(ctx, model.ArchiveRetentionV1, func(ctx context.Context, authority Authority) error {
		p, err := s.lookup(ctx, authority, model.ArchiveRetentionV1, key)
		if err != nil {
			return err
		}
		out, err = selector.Preview(ctx, p, s.now())
		return err
	})
	if err != nil {
		return Estimate{}, err
	}
	return out, nil
}
