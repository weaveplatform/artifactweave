package artifacts

import (
	"context"
	"errors"
	"fmt"
	"io"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// evidenceFiles is EvidenceFiles over the module's item service, which
// makes the server's own writes: it has no worker gate and no edge role.
type evidenceFiles struct {
	store Store
	items *item.Service
}

// EvidenceFilesOver returns the EvidenceFiles binding over st and blobs,
// for the router, which may be assembled from a store without a module. It
// is the binding API().EvidenceFiles holds, over an item service that, like
// the module's, asks no worker gate and no edge role: the writes are the
// server's own.
func EvidenceFilesOver(st Store, blobs blob.Store, formats format.Registry, keys accessapi.Keys) artifactsapi.EvidenceFiles {
	return evidenceFiles{store: st, items: &item.Service{Store: st, Blobs: blobs, Formats: formats, Keys: keys}}
}

// repository returns the repository a caller names by key. A remote one
// may be named by its cache's key too (repo.ResolveKey): the two are one
// repository, and everything the port returns names it by its own key.
func (e evidenceFiles) repository(ctx context.Context, key string) (repo.Config, error) {
	c, err := e.store.Repos().Get(ctx, key)
	if stored, cached := repo.ResolveKey(key); cached && errors.Is(err, kernel.ErrNotFound) {
		if c, err = e.store.Repos().Get(ctx, stored); err == nil && c.Class != repo.Remote {
			// Only a remote repository has a cache to name.
			err = kernel.ErrNotFound
		}
	}
	if err != nil {
		return repo.Config{}, fmt.Errorf("evidence repository %s: %w", key, err)
	}
	return c, nil
}

func (e evidenceFiles) Subject(ctx context.Context, repository, path string) (artifactsapi.EvidenceSubject, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	return e.items.EvidenceSubject(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) Locate(ctx context.Context, repository, path string) (artifactsapi.EvidenceSubject, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	return e.items.LocateEvidenceSubject(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) LockSubject(ctx context.Context, repository, path string) (artifactsapi.EvidenceSubject, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	return e.items.LockEvidenceSubject(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) CurrentDigests(ctx context.Context, repository string, paths []string) (map[string]string, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return nil, err
	}
	if c.Withheld {
		// The reader shows a record only while its path holds the content it is
		// about, and asks by key and class, which cannot say that.
		return map[string]string{}, nil
	}
	return e.items.CurrentEvidenceDigests(ctx, c, paths) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) Put(ctx context.Context, f artifactsapi.EvidenceFile) error {
	c, err := e.repository(ctx, f.Repository)
	if err != nil {
		return err
	}
	return e.items.PutEvidence(ctx, c, f) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) PutEntity(ctx context.Context, repository, entityType, id string) (artifactsapi.EvidenceSubject, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	return e.items.PutEntity(ctx, c, entityType, id) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) Open(ctx context.Context, repository, path string) (io.ReadCloser, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return nil, err
	}
	return e.items.OpenEvidence(ctx, c, path) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) SetProperties(ctx context.Context, repository, path string, set map[string][]string) error {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return err
	}
	return e.items.SetEvidenceProperties(ctx, c, path, set) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) Delete(ctx context.Context, repository, path string) error {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return err
	}
	return e.items.DeleteEvidence(ctx, c, path, false) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) DeleteFolder(ctx context.Context, repository, path string) error {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return err
	}
	return e.items.DeleteEvidence(ctx, c, path, true) //nolint:wrapcheck // the item service names the item
}

func (e evidenceFiles) File(ctx context.Context, repository, path string) (artifactsapi.EvidenceFile, error) {
	c, err := e.repository(ctx, repository)
	if err != nil {
		return artifactsapi.EvidenceFile{}, err
	}
	return e.items.EvidenceFileInfo(ctx, c, path) //nolint:wrapcheck // the item service names the item
}
