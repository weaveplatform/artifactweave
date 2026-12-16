package pkgroute

import (
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// StoreResolved commits an upload whose inspection determines its destination.
// The resolved path needs Deploy before the transaction, while the item service
// checks Delete inside that transaction against any file already there, the
// same bytes included: 7.161.26's RepositoryServiceImpl.assertNonRootPathDelete
// refuses an overwrite by a caller without Delete without comparing content,
// and a repeated twine upload of one file answers so (pypa/twine#1251). The
// caller has already verified declared against info, including any digest
// algorithms the item service does not support. That refusal is returned as
// the item service's *item.OverwriteDeniedError, unmapped, for the caller to
// answer in the form its route gives it.
func (k *Kit) StoreResolved(
	r *http.Request,
	filename string,
	info blob.Info,
	declared kernel.Checksums,
	resolve func(any) (string, error),
) (model.Item, error) {
	d := k.fileDeploy(r, filename, nil, declared)
	d.OverwriteIdentical = false
	d.ResolvePath = func(inspection any) (string, error) {
		path, err := resolve(inspection)
		if err != nil {
			return "", err
		}
		if !can(r, d.Repo, path, api.ActionWrite) {
			return "", refusal(r)
		}
		return path, nil
	}
	it, err := k.o.Items().DeployCommitted(r.Context(), d, info)
	var overwrite *item.OverwriteDeniedError
	switch {
	case errors.As(err, &overwrite):
		return model.Item{}, overwrite
	case err != nil:
		return model.Item{}, k.o.ItemError(r.Context(), "deploy", err)
	}
	return it, nil
}

// DeployItem delegates an item-path PUT to the server's complete deploy route,
// retaining checksum reuse, archive expansion, sidecars and folder semantics.
func (k *Kit) DeployItem(w http.ResponseWriter, r *http.Request) {
	if k.o.DeployItem == nil {
		k.Error(w, r, apierror.ErrNotImplemented)
		return
	}
	request := RequestFrom(r)
	k.o.DeployItem(w, r, request.Repo, request.Rest)
}

func (k *Kit) fileDeploy(
	r *http.Request,
	path string,
	props model.Properties,
	declared kernel.Checksums,
) item.Deploy {
	c := RequestFrom(r).Repo
	by, _ := kernel.FromContext(r.Context())
	return item.Deploy{
		Target:             k.writeTarget(c, path),
		Properties:         props,
		Declared:           declared,
		By:                 by.Name,
		OverwriteIdentical: true,
		CanOverwritePath:   func(path string) bool { return can(r, c, path, api.ActionDelete) },
	}
}
