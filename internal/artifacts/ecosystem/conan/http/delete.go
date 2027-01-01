package conanhttp

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	conanfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/conan"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func (h handler) deleteRecipe(w http.ResponseWriter, r *http.Request, ref conanfmt.Reference) {
	h.deleteRevision(w, r, ref.Root())
}

func (h handler) deletePackages(w http.ResponseWriter, r *http.Request, ref conanfmt.Reference) {
	h.deleteRevision(w, r, ref.Root()+"/package")
}

func (h handler) deletePackage(w http.ResponseWriter, r *http.Request, f conanfmt.FilePath) {
	h.deleteRevision(w, r, f.Root())
}

// deleteRevision deletes one tree. Through a virtual repository it deletes
// from the default deployment repository alone, never from another member,
// and says 400 when there is none, both captured on JFrog 7.184.0. The
// success is 200, not 204: the Conan client raises an error on any other
// status, after the files are gone.
func (h handler) deleteRevision(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodDelete {
		h.method(w, r)
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		target, err := virtual.DeployTarget(r.Context(), h.k.DB().Repos(), pkgroute.RequestFrom(r).Repo)
		switch {
		case errors.Is(err, virtual.ErrNoDeployTarget):
			h.error(w, r, apierror.New(http.StatusBadRequest,
				"Unable to upload into a virtual Conan repository without default local deployment repository configured."))
			return
		case err != nil:
			h.error(w, r, fmt.Errorf("conan delete target: %w", err))
			return
		}
		mr, err := h.k.MemberRequest(r, target)
		if err != nil {
			h.error(w, r, err)
			return
		}
		r = mr
	}
	if err := h.k.DeleteTree(r, path); err != nil {
		h.error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}
