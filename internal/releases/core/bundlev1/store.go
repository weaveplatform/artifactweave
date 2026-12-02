package bundlev1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// The signed manifest's files beside a stored version's artifacts, under
// <storing repository>/<name>/<version>/. The layout is [I]: JFrog's
// storing repository layout is not documented. ManifestFile holds the
// canonical bytes, whose SHA-256 is the version's X-Checksum-Sha256, and
// JWSFile the compact JWS.
const (
	ManifestFile = "release-bundle.json"
	JWSFile      = ManifestFile + ".jws"
)

// DefaultStoreBatch is how many artifacts one storing transaction copies.
const DefaultStoreBatch = 100

// errGone stops a store whose version was deleted, or stored, since it
// began: there is nothing left to do.
var errGone = errors.New("the version is no longer waiting to be stored")

// Storer copies a SIGNED version into its storing repository and marks it
// STORED: each artifact by its SHA-256 to <name>/<version>/<target path>,
// in transactions of Batch artifacts, then the manifest files with the
// state in a last one (baseline rule 11: no copy runs inside the signing
// transaction). Running it again after a crash is safe: a put replaces the
// file with the same content.
type Storer struct {
	Store port.Store
	Items artifactsapi.BundleItems
	// Batch bounds a transaction; DefaultStoreBatch when zero or less.
	Batch int
	Log   *slog.Logger
}

// Run is the StoreKind handler. A version that is gone, OPEN or already
// STORED needs nothing, nor does a version received from a source
// (DIST-03): it is SIGNED but this instance never signed it, and an item
// left for a deleted source version of the same name and version must not
// copy the received one into a storing repository. An artifact whose content was collected after the
// version froze its list leaves the version SIGNED and fails the item for
// good (work.ErrPermanent), naming the artifact; the version is still
// immutable and signed.
func (s Storer) Run(ctx context.Context, item work.WorkItem) error {
	var req storeRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil || req.Name == "" || req.Version == "" {
		return fmt.Errorf("%w: store request %q is not a bundle version", work.ErrPermanent, item.Key)
	}
	b, err := s.Store.Bundles().Get(ctx, req.Name, req.Version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("read release bundle %s/%s: %w", req.Name, req.Version, err)
	case b.State != model.BundleSigned || b.Origin != model.BundleSource:
		return nil
	}
	arts, err := s.Store.Bundles().Artifacts(ctx, req.Name, req.Version)
	if err != nil {
		return fmt.Errorf("read release bundle %s/%s artifacts: %w", req.Name, req.Version, err)
	}
	base := StoreKey(b.Name, b.Version)
	batch := s.Batch
	if batch <= 0 {
		batch = DefaultStoreBatch
	}
	for start := 0; start < len(arts); start += batch {
		chunk := arts[start:min(start+batch, len(arts))]
		if err := s.Store.Tx(ctx, func(ctx context.Context) error {
			// Under the version's lock: a delete that committed since the
			// last batch removed the folder, and a copy now would outlive
			// it (RemoveStored).
			cur, err := s.Store.Bundles().GetForUpdate(ctx, b.Name, b.Version)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				return errGone
			case err != nil:
				return fmt.Errorf("read release bundle %s/%s: %w", b.Name, b.Version, err)
			case cur.State != model.BundleSigned || cur.Origin != model.BundleSource:
				return errGone
			}
			for _, a := range chunk {
				if err := s.put(ctx, b, base, a); err != nil {
					return err
				}
			}
			return nil
		}); errors.Is(err, errGone) {
			return nil
		} else if err != nil {
			return err //nolint:wrapcheck // put names the artifact
		}
	}
	canonical := signing.Canonical(b, arts)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		cur, err := s.Store.Bundles().GetForUpdate(ctx, b.Name, b.Version)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("read release bundle %s/%s: %w", b.Name, b.Version, err)
		case cur.State != model.BundleSigned || cur.Origin != model.BundleSource:
			return nil
		}
		for _, f := range []struct {
			name    string
			content []byte
		}{{ManifestFile, canonical}, {JWSFile, []byte(cur.ManifestJWS)}} {
			if err := s.Items.Put(ctx, artifactsapi.BundlePut{
				Repository: cur.StoringRepository, Path: base + "/" + f.name, Content: f.content,
			}); err != nil {
				return fmt.Errorf("store %s of release bundle %s/%s: %w", f.name, b.Name, b.Version, err)
			}
		}
		cur.State = model.BundleStored
		return s.Store.Bundles().Update(ctx, cur) //nolint:wrapcheck // a store sentinel
	})
}

// put copies one artifact. Collected content is logged with the artifact's
// paths and fails the work item for good: a retry cannot bring it back.
func (s Storer) put(ctx context.Context, b model.ReleaseBundle, base string, a model.BundleArtifact) error {
	props := make(map[string][]string, len(a.Props))
	for _, p := range a.Props {
		props[p.Key] = append([]string{}, p.Values...)
	}
	err := s.Items.Put(ctx, artifactsapi.BundlePut{
		Repository: b.StoringRepository, Path: base + "/" + a.TargetPath, SHA256: a.Checksums.SHA256,
		Properties: props,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, artifactsapi.ErrNoContent):
		s.log().WarnContext(ctx, "a signed release bundle's artifact content is gone; the version stays SIGNED",
			"bundle", b.Name, "version", b.Version, "source", a.SourcePath, "target", a.TargetPath)
		return fmt.Errorf("%w: store %s of release bundle %s/%s: %w",
			work.ErrPermanent, a.SourcePath, b.Name, b.Version, err)
	default:
		return fmt.Errorf("store %s of release bundle %s/%s: %w", a.SourcePath, b.Name, b.Version, err)
	}
}

func (s Storer) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}
