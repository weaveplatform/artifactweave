package artifactshttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type leadFilesFunc func(ctx context.Context, repository string) (artifactsapi.LeadFile, error)

func (f leadFilesFunc) LeadFile(ctx context.Context, repository, _, _ string) (artifactsapi.LeadFile, error) {
	return f(ctx, repository)
}

// TestUnitFindPackageLeadFileFaults: a fault of the store is a 500, never
// the 404 of a missing package, which would tell jf that a package it has
// just published is not there; and a server assembled without the port or
// the store answers the stub's 501.
func TestUnitFindPackageLeadFileFaults(t *testing.T) {
	db := inmem.New()
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "npm-local", Class: repo.Local, PackageType: repo.NPM,
	})); err != nil {
		t.Fatal(err)
	}
	access := accesstest.Over(t, db)
	ctx, err := access.Authorize(t.Context(), kernel.Principal{Name: "reader"}, false)
	if err != nil {
		t.Fatal(err)
	}
	found := leadFilesFunc(func(ctx context.Context, repository string) (artifactsapi.LeadFile, error) {
		if _, ok := accessapi.DeciderFrom(ctx); !ok {
			t.Error("the port was asked without the caller's permissions")
		}
		return artifactsapi.LeadFile{Repository: repository, PackageType: repo.NPM, Path: "a.tgz"}, nil
	})
	failing := func(err error) leadFilesFunc {
		return func(context.Context, string) (artifactsapi.LeadFile, error) { return artifactsapi.LeadFile{}, err }
	}
	broken := faultyStore{Store: db, fail: map[string]bool{"get:npm-local": true}}
	body := artgen.FindPackageLeadFileJSONRequestBody{
		PackageType: "npm", PackageRepoName: "npm-local", PackageName: "app", PackageVersion: "1.0.0",
	}
	for name, tc := range map[string]struct {
		ctx    context.Context
		store  Store
		leads  artifactsapi.LeadFiles
		body   *artgen.FindPackageLeadFileJSONRequestBody
		status int
	}{
		"found":            {ctx, db, found, &body, http.StatusOK},
		"no lead":          {ctx, db, failing(artifactsapi.ErrNoLeadFile), &body, http.StatusNotFound},
		"no package":       {ctx, db, failing(kernel.ErrNotFound), &body, http.StatusNotFound},
		"port fault":       {ctx, db, failing(errBoom), &body, http.StatusInternalServerError},
		"repository fault": {ctx, broken, found, &body, http.StatusInternalServerError},
		"no body":          {ctx, db, found, nil, http.StatusBadRequest},
		"no port":          {ctx, db, nil, &body, http.StatusNotImplemented},
		"no store":         {ctx, nil, found, &body, http.StatusNotImplemented},
		"no caller":        {t.Context(), db, found, &body, http.StatusUnauthorized},
	} {
		s := New(Deps{Store: tc.store, LeadFiles: tc.leads, Deps: itemkit.Deps{Access: access.API(), Private: PrivateItem}})
		got, err := s.FindPackageLeadFile(tc.ctx, artgen.FindPackageLeadFileRequestObject{Body: tc.body})
		status := http.StatusOK
		var api *apierror.Error
		switch {
		case errors.As(err, &api):
			status = api.Status
		case errors.Is(err, kernel.ErrUnauthenticated):
			status = http.StatusUnauthorized
		case err != nil:
			t.Errorf("%s: %v", name, err)
			continue
		}
		if status != tc.status {
			t.Errorf("%s: status %d (%v), want %d", name, status, err, tc.status)
		}
		if want := artgen.FindPackageLeadFile200TextResponse("npm-local:a.tgz"); err == nil && got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
