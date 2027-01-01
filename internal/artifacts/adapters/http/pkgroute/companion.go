package pkgroute

import (
	"errors"
	"fmt"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Uploaded is content Upload committed, for the path it goes to.
type Uploaded struct {
	Path string
	Info blob.Info
}

// StoreNewWith is StoreNew for a file published together with one other,
// such as an npm tarball and its provenance bundle: both are stored in one
// transaction or neither is. The caller needs Write on both paths. Only the
// file answers exists() when its path is taken. The companion replaces
// whatever a REST deploy left at its own path, which needs Delete there as
// any overwrite does. It carries no properties, and its computed checksums
// are recorded as the client's, since the server cut it out of a larger body
// and no client could send any.
func (k *Kit) StoreNewWith(
	r *http.Request,
	file Uploaded,
	props model.Properties,
	declared kernel.Checksums,
	companion Uploaded,
	exists func() error,
) (model.Item, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class == repo.Remote {
		return model.Item{}, apierror.New(
			http.StatusMethodNotAllowed,
			fmt.Sprintf("Cannot deploy to the remote repository '%s'", c.Key),
		)
	}
	if !can(r, c, file.Path, accessapi.ActionWrite) ||
		!can(r, c, companion.Path, accessapi.ActionWrite) {
		return model.Item{}, refusal(r)
	}
	first := k.fileDeploy(r, file.Path, props, declared)
	first.IfAbsent = true
	second := k.fileDeploy(r, companion.Path, nil, kernel.Checksums{})
	second.Trusted = true
	it, err := k.o.Items().DeployWithCompanion(ctx,
		item.CommittedDeploy{Deploy: first, Info: file.Info},
		item.CommittedDeploy{Deploy: second, Info: companion.Info})
	switch {
	case protectedFile(err):
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	case errors.Is(err, item.ErrExists):
		return model.Item{}, exists()
	case err != nil:
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	}
	return it, nil
}
