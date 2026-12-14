package bundlev1

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// DefaultStoringRepository is where a version is stored when neither the
// sign request nor the version names a repository: the system repository
// the seed creates.
const DefaultStoringRepository = accessapi.ReleaseBundlesRepository

// jwsType is the JWS claims' type for a version this instance created; a
// received version's would be its target form.
const jwsType = "SOURCE"

// ErrNoSigningKey is the refusal to sign without a default bundle signing
// key (decision 0023, "Sign").
var ErrNoSigningKey = invalidf("no signing key is configured")

// ErrChanged is a sign that found the version changed between the read
// its signature covers and the write that records it. Nothing is signed,
// and a retry signs the version as it now is.
var ErrChanged = fmt.Errorf("the version changed while it was signed: %w", kernel.ErrConflict)

// errCannotSign is a sign asked of a service built without what signing
// needs; the handlers answer 501 before they get here (CanSign).
var errCannotSign = errors.New("bundlev1: signing needs Keys, Repositories and Work")

// BundleSigner selects the named or default key and signs the canonical manifest.
type BundleSigner interface {
	Sign(ctx context.Context, alias, passphrase string, canonical []byte) ([]byte, accessapi.BundleSigningKey, error)
}

// RepositoryReader is the part of artifacts/api.Repositories signing reads
// to check the storing repository.
type RepositoryReader interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Enqueuer asks for work inside the caller's transaction, as
// platform/work.Queue.Enqueue does.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// storeRequest is a StoreKind item's payload. It names the version and
// nothing else: the passphrase never leaves the request that sent it.
type storeRequest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// CanSign reports whether the service holds what signing needs: the keys,
// the repositories and the work queue. Without them a sign request answers
// 501, as it did before signing was served.
func (s Service) CanSign() bool {
	return s.Keys != nil && s.Repositories != nil && s.Work != nil
}

// Sign signs the OPEN version name/version with the default bundle signing
// key and records it SIGNED, with a work item that stores it (StoreKind),
// in one transaction. storing chooses the storing repository: its value,
// else the version's, else DefaultStoringRepository. passphrase is the
// request's X-GPG-PASSPHRASE, which wins over the stored one when not
// empty. An unknown version is kernel.ErrNotFound; one no longer OPEN is
// ErrSigned; no default key is ErrNoSigningKey; a passphrase that does not
// unlock it, and a storing repository that is not a local or federated
// releasebundles one, are kernel.ErrInvalid; in each case nothing is
// written.
func (s Service) Sign(ctx context.Context, name, version string, storing *string, passphrase string) (Version, error) {
	v, err := s.Get(ctx, name, version)
	if err != nil {
		return Version{}, err
	}
	if !v.Bundle.State.Editable() {
		return Version{}, ErrSigned
	}
	read := v.Bundle
	b := read
	if storing != nil && *storing != "" {
		b.StoringRepository = *storing
	}
	if err := s.seal(ctx, &b, v.Artifacts, "", passphrase); err != nil {
		return Version{}, err
	}
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := s.Store.Bundles().GetForUpdate(ctx, name, version)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if !cur.State.Editable() {
			return ErrSigned
		}
		// An update that committed after the read changes what the
		// signature must cover: the description and notes the JWS claims
		// carry, and the artifacts the manifest lists.
		if cur.Description != read.Description || cur.Notes != read.Notes {
			return ErrChanged
		}
		arts, err := s.Store.Bundles().Artifacts(ctx, name, version)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if signing.Digest(signing.Canonical(cur, arts)) != b.ManifestSHA256 {
			return ErrChanged
		}
		sealed(&cur, b)
		if err := s.Store.Bundles().Update(ctx, cur); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		b = cur
		if err := events.EmitBundle(ctx, s.Store, releasesapi.ReleaseBundleSigned, b, b.SignedAt); err != nil {
			return err //nolint:wrapcheck // Emit names the topic
		}
		s.countSigned(ctx, arts)
		return s.enqueueStore(ctx, name, version)
	})
	if err != nil {
		return Version{}, err //nolint:wrapcheck // a store sentinel or a refusal of this package
	}
	return Version{Bundle: b, Artifacts: v.Artifacts}, nil
}

func (s Service) countSigned(ctx context.Context, arts []model.BundleArtifact) {
	if s.Metrics != nil {
		s.Store.AfterCommit(ctx, func() { s.Metrics.Signed(ctx, arts) })
	}
}

// seal signs b over arts and sets its signed fields and SIGNED state,
// writing nothing. b.StoringRepository, or DefaultStoringRepository when
// empty, must be a local or federated releasebundles repository.
func (s Service) seal(ctx context.Context, b *model.ReleaseBundle, arts []model.BundleArtifact, alias, passphrase string) error {
	if !s.CanSign() {
		return errCannotSign
	}
	storing := cmp.Or(b.StoringRepository, DefaultStoringRepository)
	if err := s.storingRepository(ctx, storing); err != nil {
		return err
	}
	canonical := signing.Canonical(*b, arts)
	signature, key, err := s.Keys.Sign(ctx, alias, passphrase, canonical)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && alias != "":
		return invalidf("no bundle signing key has alias %q", alias)
	case errors.Is(err, kernel.ErrNotFound):
		return ErrNoSigningKey
	case err != nil:
		return err //nolint:wrapcheck // signing returns the client's refusal
	}
	jws, err := signing.SignJWS(canonical, claims(*b, arts, signature), key, passphrase)
	if err != nil {
		return err //nolint:wrapcheck // a refusal whose text is the client's, or the library's failure
	}
	b.StoringRepository, b.State = storing, model.BundleSigned
	b.SignedAt = s.now().UTC().Truncate(time.Microsecond)
	b.SigningKeyAlias, b.Signature = key.Alias, signature
	b.ManifestSHA256, b.ManifestJWS = signing.Digest(canonical), jws
	return nil
}

// sealed copies the fields seal sets from src onto dst.
func sealed(dst *model.ReleaseBundle, src model.ReleaseBundle) {
	dst.StoringRepository, dst.State = src.StoringRepository, src.State
	dst.SignedAt, dst.SigningKeyAlias, dst.Signature = src.SignedAt, src.SigningKeyAlias, src.Signature
	dst.ManifestSHA256, dst.ManifestJWS = src.ManifestSHA256, src.ManifestJWS
}

// claims is the JWS payload of b over arts (research 17, section 5). id is
// the version's name/version [I]: JFrog's numeric id names a row this
// instance does not have.
func claims(b model.ReleaseBundle, arts []model.BundleArtifact, signature []byte) signing.JWSClaims {
	c := signing.JWSClaims{
		ID: b.Name + "/" + b.Version, Name: b.Name, Version: b.Version, Created: b.Created.UTC(),
		Description: b.Description, ReleaseNotes: b.Notes, Type: jwsType, Signature: string(signature),
		Artifacts: make([]signing.JWSArtifact, 0, len(arts)),
	}
	for _, a := range arts {
		c.Artifacts = append(c.Artifacts, signing.JWSArtifact{RepoPath: a.TargetPath, Checksum: a.Checksums.SHA256})
	}
	return c
}

// storingRepository refuses a key that names no local or federated
// releasebundles repository. The refusal and its text are [I]: Distribution
// documents only the instance default.
func (s Service) storingRepository(ctx context.Context, key string) error {
	c, err := s.Repositories.Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("read storing repository %s: %w", key, err)
	case c.PackageType == repo.ReleaseBundles && (c.Class == repo.Local || c.Class == repo.Federated):
		return nil
	}
	return invalidf("storing repository %q is not a release bundles repository", key)
}

// enqueueStore asks, in ctx's transaction, for name/version to be stored.
func (s Service) enqueueStore(ctx context.Context, name, version string) error {
	payload, err := json.Marshal(storeRequest{Name: name, Version: version})
	if err != nil {
		return fmt.Errorf("encode the store request: %w", err)
	}
	return s.Work.Enqueue(ctx, StoreKind, StoreKey(name, version), payload) //nolint:wrapcheck // the queue names the kind and key
}
