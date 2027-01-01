package nugethttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type deploymentKey struct{}

// The request keeps its caller and client-facing route, while the existing
// push handler authorizes the concrete folder and canonical package path.
func (h handler) virtualDeployment(w http.ResponseWriter, r *http.Request) *http.Request {
	return h.virtualTarget(w, r, itemkit.NoDeployTarget(pkgroute.RequestFrom(r).Repo.Key))
}

// virtualDeletion is the request a delete through a virtual repository is
// made with, in its default deployment repository alone. Without one
// 7.184.0 answers 400, not the 405 of a push.
func (h handler) virtualDeletion(w http.ResponseWriter, r *http.Request) *http.Request {
	return h.virtualTarget(w, r, apierror.New(http.StatusBadRequest,
		"This operation can only be performed on local repositories."))
}

// virtualTarget answers noTarget where the virtual repository has no
// default deployment repository among its members.
func (h handler) virtualTarget(w http.ResponseWriter, r *http.Request, noTarget error) *http.Request {
	v := pkgroute.RequestFrom(r).Repo
	target, err := virtual.DeployTarget(r.Context(), h.k.DB().Repos(), v)
	if errors.Is(err, virtual.ErrNoDeployTarget) {
		h.k.Error(w, r, noTarget)
		return nil
	}
	if err != nil {
		h.k.Error(w, r, fmt.Errorf("nuget deployment target: %w", err))
		return nil
	}
	members, err := virtual.Members(r.Context(), h.k.DB().Repos(), v, virtual.Options{Order: virtual.Stored})
	if err != nil {
		h.k.Error(w, r, fmt.Errorf("nuget deployment members: %w", err))
		return nil
	}
	if target.PackageType != repo.NuGet || !slices.ContainsFunc(members, func(m virtual.Member) bool { return m.Repo.Key == target.Key }) {
		h.k.Error(w, r, noTarget)
		return nil
	}
	mr, err := h.k.MemberRequest(r.WithContext(context.WithValue(r.Context(), deploymentKey{}, v)), target)
	if err != nil {
		h.k.Error(w, r, err)
		return nil
	}
	return mr
}

func addressedRepo(r *http.Request) repo.Config {
	if v, ok := r.Context().Value(deploymentKey{}).(repo.Config); ok {
		return v
	}
	return pkgroute.RequestFrom(r).Repo
}

func (h handler) requireDeploy(w http.ResponseWriter, r *http.Request, path string, folder bool) bool {
	return h.requireAt(w, r, path, folder, api.ActionWrite)
}

// requireAt refuses a request mapped from a virtual repository in the
// virtual repository's name, so the refusal does not name the target.
func (h handler) requireAt(w http.ResponseWriter, r *http.Request, path string, folder bool, action api.Actions) bool {
	v, mapped := r.Context().Value(deploymentKey{}).(repo.Config)
	if !mapped {
		if folder {
			return h.k.RequireFolder(w, r, path, action)
		}
		return h.k.Require(w, r, path, action)
	}
	allowed := h.k.Can(r, path, action)
	if folder {
		allowed = h.k.CanFolder(r, path, action)
	}
	if !allowed {
		caller, ok := kernel.FromContext(r.Context())
		if !ok {
			caller = kernel.Anonymous
		}
		h.k.Error(w, r, itemkit.VirtualRefused(v, path, caller))
	}
	return allowed
}
