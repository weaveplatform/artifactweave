package dockerhttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// tagPath is the file a tag's Read is asked at, the manifest in the tag's
// folder: the path 7.184.0 names when it refuses the tag. The bare folder
// would not do, since an exclude pattern such as app/2.0/* covers the files
// of a folder and not the folder itself.
func tagPath(name, tag string) string { return name + "/" + tag + "/" + layout.ManifestFile }

// readsImage reports whether d gives Read on the image name itself, not
// only on folders in it. Such a caller is told that a tag, digest or blob is
// unknown; any other gets the refusal, which says nothing of what exists.
func readsImage(d accessapi.Decider, c repo.Config, name string) bool {
	return d == nil || d.Allows(accessapi.ResourceArtifact, port.Target(c), name+"/", accessapi.ActionRead)
}

// readsInImage reports whether d gives Read on anything in the image name.
func readsInImage(d accessapi.Decider, c repo.Config, name string) bool {
	return d == nil || d.AllowsFolder(accessapi.ResourceArtifact, port.Target(c), name, accessapi.ActionRead)
}

// readsPath reports whether d gives Read on the file at path in c.
func readsPath(d accessapi.Decider, c repo.Config, path string) bool {
	return d == nil || d.Allows(accessapi.ResourceArtifact, port.Target(c), path, accessapi.ActionRead)
}

// mayPull reports whether d lets a pull of q from c go on: for a tag, Read
// in the tag's own folder, as 7.184.0 asks it. A digest names no folder, so
// Read on anything in the image lets the lookup run, and the lookup then
// takes only a copy the caller may read (readableCopy).
func (q Request) mayPull(d accessapi.Decider, c repo.Config) bool {
	if q.Kind == KindManifest && !strings.Contains(q.Reference, ":") {
		return readsPath(d, c, tagPath(q.Name, q.Reference))
	}
	return readsInImage(d, c, q.Name)
}

// requirePull is Require for a pull of a manifest or blob, decided by
// mayPull.
func (q Request) requirePull(r *http.Request) error {
	return q.require(r, accessapi.ActionRead, func(d accessapi.Decider) bool { return q.mayPull(d, q.Repo) })
}

// requireImage is Require for a read of the image's listings: Read on
// anything in the image, whose entries are then judged one by one.
func (q Request) requireImage(r *http.Request) error {
	return q.require(r, accessapi.ActionRead, func(d accessapi.Decider) bool { return readsInImage(d, q.Repo, q.Name) })
}

// permissionRefused reports whether err is the permissions' refusal rather
// than a registry token without the scope, or a fault.
func permissionRefused(err error) bool {
	var refused *apierror.Error
	return errors.As(err, &refused) && refused.Status == http.StatusForbidden
}

// pullsDigest reports whether q names a manifest or blob by digest.
func (q Request) pullsDigest() bool {
	return q.Kind == KindBlob || q.Kind == KindManifest && strings.Contains(q.Reference, ":")
}

// unknown is the answer for a manifest or blob the registry does not hold.
func (q Request) unknown() *apierror.Error {
	if q.Kind == KindBlob {
		return blobUnknown(q.Reference)
	}
	return manifestUnknown(q)
}

// absent is the answer for a manifest or blob that no folder the caller may
// read holds. It is the same whether or not another folder holds it: unknown,
// and the refusal for an anonymous caller who does not read the whole image.
func (q Request) absent(r *http.Request) error {
	d, _ := accessapi.DeciderFrom(r.Context())
	if readsImage(d, q.Repo, q.Name) || !q.pullsDigest() {
		return q.unknown()
	}
	p, _ := kernel.FromContext(r.Context())
	return q.refuse(r.Method, p)
}

// readableCopy is the copy a pull by digest serves: the first that lies in a
// folder the caller may read and that the patterns accept. A layer that two
// tags share is a copy in each tag folder, and 7.x serves it to a pull the
// patterns accept although a copy sits in a folder they exclude
// (RTFACT-30134, fixed). When the patterns refuse every readable copy the
// error is their refusal of the first, and kernel.ErrNotFound when none is
// readable. The first copy alone answers nearly every pull, so copies, which
// reads them all, runs only when it does not.
func (q Request) readableCopy(
	ctx context.Context, first model.Item, copies func() ([]model.Item, error),
) (model.Item, error) {
	d, _ := accessapi.DeciderFrom(ctx)
	usable := func(it model.Item) (bool, error) {
		// A mount and an import were admitted by Read on the whole image.
		if !q.wholeImage && !readsPath(d, q.Repo, it.FullPath()) {
			return false, nil
		}
		err := generic.CheckDownload(q.Repo, it.FullPath(), false)
		if err == nil && q.admits != nil {
			err = q.admits(q.Repo.Key, it.FullPath())
		}
		return err == nil, err //nolint:wrapcheck // the RejectionError is the answer
	}
	if ok, _ := usable(first); ok {
		return first, nil
	}
	all, err := copies()
	if err != nil {
		return model.Item{}, err
	}
	var refused error
	for _, it := range all {
		ok, err := usable(it)
		if ok {
			return it, nil
		}
		switch {
		case err == nil || errors.Is(err, kernel.ErrNotFound):
		case !errors.As(err, new(*format.RejectionError)):
			return model.Item{}, err
		case refused == nil:
			refused = err
		}
	}
	if refused != nil {
		return model.Item{}, refused
	}
	return model.Item{}, fmt.Errorf("registry: %s in %s: %w", q.Reference, q.Name, kernel.ErrNotFound)
}

// remoteHolder decides whether d may pull q from the remote repository q.Repo,
// and through which file. The cache keeps a manifest pulled by tag in the
// tag's folder and every layer in one _uploads folder, so a caller who may not
// read the digest's own path is served it when a cached manifest they may
// read is that manifest, or lists that blob [I]. holder is then that
// manifest's path, and is empty when the caller may read the digest's own.
// An index does not hold the manifests it lists, as in a local repository.
func (g *Registry) remoteHolder(ctx context.Context, q Request, d accessapi.Decider) (holder string, ok bool, err error) {
	own, digest := tagPath(q.Name, q.Reference), ""
	if hex, sum := layout.SHA256Hex(q.Reference); sum {
		digest = hex
		own = tagPath(q.Name, layout.DigestFolder(hex))
		if q.Kind == KindBlob {
			own = layout.UploadPath(q.Name, hex)
		}
	}
	if readsPath(d, q.Repo, own) {
		return "", true, nil
	}
	if digest == "" || !readsInImage(d, q.Repo, q.Name) {
		return "", false, nil
	}
	hits, err := layout.ImageManifestsIn(ctx, g.store.Items(), q.Repo.Key, q.Name, true)
	if err != nil {
		return "", false, fmt.Errorf("registry remote manifests: %w", err)
	}
	for _, h := range hits {
		at := h.Item.FullPath()
		if !readsPath(d, q.Repo, at) {
			continue
		}
		if q.Kind == KindManifest {
			if h.Item.Actual.SHA256 == digest {
				return at, true, nil
			}
			continue
		}
		lists, err := g.uploads.ListsBlob(ctx, h, digest)
		if err != nil {
			return "", false, fmt.Errorf("registry remote manifest: %w", err)
		}
		if lists {
			return at, true, nil
		}
	}
	return "", false, nil
}
