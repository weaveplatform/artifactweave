package golanghttp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	goformat "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// publisher answers the deploys jf go-publish sends: one PUT per file of a
// version, .zip, then .mod, then .info (research 26 section 3.1).
type publisher struct {
	k        *pkgroute.Kit
	database sumDB
}

// publish deploys PUT <module>/@v/<version>.<ext>[;key=value...]. The path
// checks come first, so a malformed path is 400 whoever sends it. A .zip or
// .mod is stored once: the same content again only merges its properties
// and needs Deploy alone, which lets a pipeline re-run jf go-publish, and
// other content is 409 even for a caller who may delete, since go.sum pins
// it. A .info is checked, then stored as the item routes store a file, so
// replacing one needs Delete.
func (p publisher) publish(w http.ResponseWriter, r *http.Request) {
	k := p.k
	if isSumDB(r) {
		p.database.refuse(w, r)
		return
	}
	path, err := pkgroute.ParsePath(pkgroute.RequestFrom(r).Rest)
	if err != nil {
		k.Error(w, r, err)
		return
	}
	f, err := file(r, path)
	if err != nil {
		k.Error(w, r, err)
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		var ok bool
		r, ok = p.deployment(w, r)
		if !ok {
			return
		}
	}
	declared := pkgroute.DeclaredChecksums(r.Header)
	var it model.Item
	if f.Ext == goformat.ExtInfo {
		// Checked before the body is read, so a refused caller's never is.
		if !k.Require(w, r, f.Path(), api.ActionWrite) {
			return
		}
		it, err = p.storeInfo(r, f, path.Props, declared)
	} else {
		middleware.ContentBody(r)
		it, err = k.StoreOnce(r, f.Path(), r.Body, path.Props, declared,
			func(model.Item) error { return goformat.Republished(f) })
	}
	if err != nil {
		k.Error(w, r, err)
		return
	}
	k.Created(w, r, it)
}

// file is the version file a PUT names, or the answer to one that names
// none, as the reads answer other methods: 404 for a path that is no Go
// operation and 405 for @v/list and @latest, which are read only; and 400
// for a version file whose path fails the checks.
func file(r *http.Request, p pkgroute.Path) (goformat.File, error) {
	req, err := goformat.ParseRequest(p.String())
	var invalid *goformat.InvalidPathError
	switch {
	case errors.As(err, &invalid):
		return goformat.File{}, apierror.New(http.StatusBadRequest, invalid.Message)
	case err != nil:
		return goformat.File{}, noOperation(r)
	case req.Kind == goformat.KindList || req.Kind == goformat.KindLatest:
		return goformat.File{}, apierror.New(http.StatusMethodNotAllowed,
			fmt.Sprintf("Method %s is not allowed on %s.", r.Method, r.URL.Path))
	}
	return req.File(), nil
}

func (p publisher) storeInfo(
	r *http.Request,
	f goformat.File,
	props model.Properties,
	declared kernel.Checksums,
) (model.Item, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, goformat.MaxInfo+1))
	if err != nil {
		return model.Item{}, apierror.New(http.StatusBadRequest,
			fmt.Sprintf("Reading the .info of version %s of module %s failed: %v.",
				f.Version, f.Module, err))
	}
	if err := goformat.CheckInfo(f, body); err != nil {
		return model.Item{}, apierror.New(http.StatusBadRequest, err.Error())
	}
	return p.k.Store( //nolint:wrapcheck // the kit's answer, given as it is
		r, f.Path(), bytes.NewReader(body), props, declared)
}

// The target request keeps the original URL and caller, so the local
// publisher's immutable-file and overwrite rules apply on the DDR path.
func (p publisher) deployment(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	v := pkgroute.RequestFrom(r).Repo
	target, err := virtual.DeployTarget(r.Context(), p.k.DB().Repos(), v)
	if errors.Is(err, virtual.ErrNoDeployTarget) {
		w.Header().Set("Allow", "GET")
		p.k.Error(
			w,
			r,
			apierror.New(http.StatusMethodNotAllowed, fmt.Sprintf("No local repository was configured as local deployment repository for the (%s) virtual repository.", v.Key)),
		)
		return nil, false
	}
	if err != nil {
		p.k.Error(w, r, err)
		return nil, false
	}
	member, err := p.k.MemberRequest(r, target)
	if err != nil {
		p.k.Error(w, r, err)
		return nil, false
	}
	return member, true
}
