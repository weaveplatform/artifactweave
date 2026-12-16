package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// view returns the bundle view for an administrator: decision 0023 names no
// other permission, and the release_bundle permission section grants
// nothing in artifactweave, so the spec's "delete action on release
// bundles" has nothing behind it (baseline rule 10).
func (s ReleaseBundlesAPI) view(ctx context.Context) (*bundlev1.View, error) {
	if s.View == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return s.View, nil
}

// viewEntry is one listed version: its version, its creation time (for a
// source version on this instance, for a received one its receipt here,
// as decision 0023's retention text has it), and its view status.
type viewEntry = struct {
	Created *time.Time `json:"created,omitempty"`
	Status  *string    `json:"status,omitempty"`
	Version *string    `json:"version,omitempty"`
}

func viewEntries(es []bundlev1.ViewEntry) []viewEntry {
	out := make([]viewEntry, len(es))
	for i, e := range es {
		out[i] = viewEntry{Status: httpkit.PtrTo(string(e.Status)), Version: httpkit.PtrTo(e.Bundle.Version)}
		if !e.Bundle.Created.IsZero() {
			out[i].Created = httpkit.PtrTo(e.Bundle.Created.UTC())
		}
	}
	return out
}

// GetAllBundles lists the view's versions of one side, grouped by name and
// newest first: type=source the signed and stored ones created here,
// type=target, the default, the received ones.
func (s ReleaseBundlesAPI) GetAllBundles(
	ctx context.Context, req artgen.GetAllBundlesRequestObject,
) (artgen.GetAllBundlesResponseObject, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	origin := model.BundleReceived
	if t := req.Params.Type; t != nil {
		if !t.Valid() {
			return nil, httpkit.BadRequestf("type %q is not target or source", *t)
		}
		if *t == artgen.Source {
			origin = model.BundleSource
		}
	}
	es, err := v.List(ctx, origin)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	grouped := map[string][]bundlev1.ViewEntry{}
	for _, e := range es {
		grouped[e.Bundle.Name] = append(grouped[e.Bundle.Name], e)
	}
	bundles := make(map[string][]viewEntry, len(grouped))
	for name, versions := range grouped {
		bundles[name] = viewEntries(versions)
	}
	return artgen.GetAllBundles200JSONResponse{Bundles: &bundles}, nil
}

// GetAllBundleVersions lists one bundle's versions in the view from either
// side, newest first; 404 when it has none.
func (s ReleaseBundlesAPI) GetAllBundleVersions(
	ctx context.Context, req artgen.GetAllBundleVersionsRequestObject,
) (artgen.GetAllBundleVersionsResponseObject, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	es, err := v.Versions(ctx, req.BundleName)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	versions := viewEntries(es)
	return artgen.GetAllBundleVersions200JSONResponse{Versions: &versions}, nil
}

// GetReleaseBundleVersion answers one version as its decoded manifest, or
// with format=jws as the compact JWS its signing stored; 404 for a version
// the view does not hold, or for jws on one with no stored JWS.
func (s ReleaseBundlesAPI) GetReleaseBundleVersion(
	ctx context.Context, req artgen.GetReleaseBundleVersionRequestObject,
) (artgen.GetReleaseBundleVersionResponseObject, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	format := artgen.GetReleaseBundleVersionParamsFormatJson
	if f := req.Params.Format; f != nil {
		if !f.Valid() {
			return nil, httpkit.BadRequestf("format %q is not json or jws", *f)
		}
		format = *f
	}
	got, err := v.Get(ctx, req.BundleName, req.BundleVersion)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	if format == artgen.GetReleaseBundleVersionParamsFormatJws {
		jws := got.Bundle.ManifestJWS
		if jws == "" {
			return nil, apiError(ctx, kernel.ErrNotFound)
		}
		return artgen.GetReleaseBundleVersion200ApplicationjoseResponse{
			Body: strings.NewReader(jws), ContentLength: int64(len(jws)),
		}, nil
	}
	return manifestBody(got), nil
}

// manifestBody is the decoded manifest: each artifact by its target path,
// where an edge places it, with its SHA-256 and properties.
func manifestBody(v bundlev1.Version) artgen.GetReleaseBundleVersion200JSONResponse {
	b := v.Bundle
	out := artgen.GetReleaseBundleVersion200JSONResponse{
		Name: httpkit.PtrTo(b.Name), Version: httpkit.PtrTo(b.Version),
	}
	if !b.Created.IsZero() {
		out.Created = httpkit.PtrTo(b.Created.UTC())
	}
	if b.Description != "" {
		out.Description = httpkit.PtrTo(b.Description)
	}
	if b.Notes.Content != "" {
		out.ReleaseNotes = &struct {
			Content *string `json:"content,omitempty"`
			Syntax  *string `json:"syntax,omitempty"`
		}{Content: httpkit.PtrTo(b.Notes.Content), Syntax: httpkit.PtrTo(b.Notes.Syntax)}
	}
	artifacts := sized(out.Artifacts, len(v.Artifacts))
	for i, a := range v.Artifacts {
		e := &artifacts[i]
		e.RepoPath, e.Checksum = httpkit.PtrTo(a.TargetPath), httpkit.PtrTo(a.Checksums.SHA256)
		props := sized(e.Props, len(a.Props))
		for j, p := range a.Props {
			props[j].Key, props[j].Values = httpkit.PtrTo(p.Key), httpkit.PtrTo(append([]string{}, p.Values...))
		}
		e.Props = &props
	}
	out.Artifacts = &artifacts
	return out
}

// DeleteReleaseBundleVersion deletes a signed source version: its folder in
// the storing repository, then its record, and answers 200 with an empty
// object. A version marked keep while retention is enabled is 400 here, as
// 7.161.26's ReleaseBundleServiceImpl.deleteReleaseBundle refuses it
// (ReleaseBundleDeletionException, a BadRequestException); the Distribution
// routes keep apiError's 403, since Distribution's answer is closed.
func (s ReleaseBundlesAPI) DeleteReleaseBundleVersion(
	ctx context.Context, req artgen.DeleteReleaseBundleVersionRequestObject,
) (artgen.DeleteReleaseBundleVersionResponseObject, error) {
	v, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	err = v.Delete(ctx, req.BundleName, req.BundleVersion)
	if errors.Is(err, bundlev1.ErrKept) {
		return nil, apierror.New(http.StatusBadRequest, "Release Bundle "+req.BundleName+"/"+req.BundleVersion+
			" cannot be deleted because it was marked as 'Keep'. To delete the Release Bundle, clear the 'Keep' selection.")
	}
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.DeleteReleaseBundleVersion200JSONResponse{}, nil
}
