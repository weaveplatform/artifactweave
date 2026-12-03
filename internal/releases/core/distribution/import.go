package distribution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// ImportRefusal is an imported archive the receive checks refuse: Message
// is the reason a client is given, the general error a distribution job
// would report with its file errors. It matches kernel.ErrInvalid.
type ImportRefusal struct {
	Message string
	cause   error
}

func (e *ImportRefusal) Error() string { return e.Message }

func (e *ImportRefusal) Unwrap() []error {
	if e.cause == nil {
		return []error{kernel.ErrInvalid}
	}
	return []error{kernel.ErrInvalid, e.cause}
}

// importRefusal turns a job's refusal into an import's, and passes any
// other failure through.
func importRefusal(err error) error {
	var ref *refusal
	if !errors.As(err, &ref) {
		return err
	}
	msg := ref.general
	if len(ref.files) > 0 {
		msg += ": " + strings.Join(ref.files, "; ")
	}
	return &ImportRefusal{Message: msg, cause: ref.cause}
}

// imported is b as a job whose complete entry counted every artifact the
// archive holds: an import has no complete entry, so its own counts stand
// in for one.
func imported(b model.StagedBundle, arts []model.StagedArtifact) model.StagedBundle {
	b.Completed, b.ArtifactCount, b.ManifestSHA256 = true, len(arts), signing.Digest(b.Manifest)
	// An import never creates a repository: no distribution request asked
	// for one [I].
	b.AutoCreate = false
	return b
}

// CheckImport runs a received job's checks on an imported archive's
// version (RB-07): the signature against the trusted keys, the artifacts
// against the manifest, every target repository present and no other
// version of that name and version on this instance. It writes nothing.
// A failed check is an *ImportRefusal.
func (r *Receiver) CheckImport(ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact) error {
	b = imported(b, arts)
	if _, err := r.verify(ctx, b, arts); err != nil {
		return importRefusal(err)
	}
	seen := map[string]bool{}
	for _, a := range arts {
		if seen[a.Repository] {
			continue
		}
		seen[a.Repository] = true
		_, err := r.Repositories.Get(ctx, a.Repository)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return importRefusal(&refusal{general: fmt.Sprintf(releasesapi.GeneralMissingRepo, a.Repository)})
		case err != nil:
			return fmt.Errorf("repository %s: %w", a.Repository, err)
		}
	}
	got, err := r.Store.Bundles().Get(ctx, b.Name, b.Version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("release bundle %s/%s: %w", b.Name, b.Version, err)
	case got.Origin == model.BundleReceived && got.ManifestSHA256 == b.ManifestSHA256:
		return nil
	}
	return importRefusal(&refusal{general: fmt.Sprintf(releasesapi.GeneralExists, b.Name, b.Version)})
}

// PlaceImport completes an imported archive's version as a received job
// completes (RB-07): in one transaction it takes a reference on each
// content the caller wrote to the blob store, verifies the version again,
// places its artifacts under the distribution marker, records it as
// received, runs within, and drops the references, which the placed files
// now hold. A failed check is an *ImportRefusal, and every write rolls
// back with it.
func (r *Receiver) PlaceImport(
	ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact,
	within func(context.Context) error,
) error {
	b = imported(b, arts)
	err := r.Store.Tx(ctx, func(ctx context.Context) error {
		var held []string
		for _, a := range arts {
			if slices.Contains(held, a.Checksums.SHA256) {
				continue
			}
			if err := r.hold(ctx, a); err != nil {
				return err
			}
			held = append(held, a.Checksums.SHA256)
		}
		m, err := r.verify(ctx, b, arts)
		if err != nil {
			return err
		}
		placed, err := r.place(ctx, b, arts, m)
		if err != nil {
			return err
		}
		if err := r.record(ctx, b, placed); err != nil {
			return err
		}
		if within != nil {
			if err := within(ctx); err != nil {
				return err
			}
		}
		for _, sha := range held {
			if err := r.Items.Release(ctx, sha); err != nil {
				return fmt.Errorf("release the content %s: %w", sha, err)
			}
		}
		return nil
	})
	if errors.Is(err, artifactsapi.ErrNoContent) {
		// The content the caller wrote was collected before the
		// transaction held it: a retry writes it again.
		return fmt.Errorf("place release bundle %s/%s: %w", b.Name, b.Version, err)
	}
	return importRefusal(err)
}
