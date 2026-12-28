package item

import (
	"context"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// CommittedDeploy is a deploy of content the caller already committed to the
// blob store (Upload).
type CommittedDeploy struct {
	Deploy
	Info blob.Info
}

// DeployWithCompanion is DeployCommitted for a file published together with
// one other, such as an npm tarball and its provenance bundle: both are
// stored in one transaction or neither is, so no reader sees the file
// without its companion and a refusal of either leaves nothing behind. The
// file is written first, so an IfAbsent refusal of it decides the answer
// before the companion's path is looked at. BEFORE_CREATE runs for each
// before the transaction opens, where no worker may run. It returns the
// stored file. ResolvePath and Reusable are not asked: both paths are the
// caller's and the content is its own upload.
func (s *Service) DeployWithCompanion(
	ctx context.Context, file, companion CommittedDeploy,
) (model.Item, error) {
	deploys := [2]CommittedDeploy{file, companion}
	var declared [2]kernel.Checksums
	for i, d := range deploys {
		if err := s.EdgeGate(ctx, d.Repo, d.Cached); err != nil {
			return model.Item{}, err
		}
		if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
			return model.Item{}, err
		}
		var err error
		if declared[i], err = ParseChecksums(d.Declared); err != nil {
			return model.Item{}, err
		}
		if err := s.beforeCreate(ctx, d.Deploy, d.Info.Size, false); err != nil {
			return model.Item{}, err
		}
	}
	var envs [2]format.Env
	for i, d := range deploys {
		var err error
		if envs[i], err = s.inspected(ctx, d.Deploy, digestsOf(d.Info), d.Info.Size); err != nil {
			return model.Item{}, err
		}
	}
	var stored [2]model.Item
	// writing is the deploy whose content garbage collection may be removing.
	writing := 0
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		now := s.now()
		for i, d := range deploys {
			writing = i
			var err error
			if stored[i], err = s.putFile(
				ctx, envs[i], d.Deploy, digestsOf(d.Info), d.Info.Size, declared[i], now,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, port.ErrDeleting) {
		s.finishCollection(ctx, deploys[writing].Info.Digests.SHA256)
	}
	if err != nil {
		return model.Item{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return stored[0], nil
}
