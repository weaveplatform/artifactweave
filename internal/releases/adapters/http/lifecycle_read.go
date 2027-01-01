package releaseshttp

import (
	"context"
	"math"
	"net/http"
	"strconv"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

const (
	// filePage is how many files of a version one store read returns while
	// a whole list is written.
	filePage = 1000
	// latestFiles is the documented default window of files of the read of
	// a name's latest version.
	latestFiles = 1000
)

// fileEntry is one file of a version as the record read lists it. The
// package's name and version are given for a file of a package source and
// left out otherwise.
func fileEntry(f model.VersionFile) lifecyclegen.BundleItemDescriptorModel {
	properties := make([]lifecyclegen.BundleItemProperty, 0, len(f.Properties))
	for _, p := range f.Properties {
		values := append([]string{}, p.Values...)
		properties = append(properties, lifecyclegen.BundleItemProperty{Key: &p.Key, Values: &values})
	}
	out := lifecyclegen.BundleItemDescriptorModel{
		Path: &f.Path, Checksum: &f.SHA256, SourceRepositoryKey: &f.SourceRepository,
		PackageType: &f.PackageType, Size: &f.Size, Properties: &properties,
	}
	if f.PackageName != "" {
		out.PackageName = &f.PackageName
	}
	if f.PackageVersion != "" {
		out.PackageVersion = &f.PackageVersion
	}
	return out
}

// descriptor is the record read's answer for v without its files.
func descriptor(v model.Version, total int) lifecyclegen.BundleDescriptorModel {
	created := v.Created.UTC().Format(createdLayout)
	millis := v.Created.UnixMilli()
	return lifecyclegen.BundleDescriptorModel{
		ServiceId: &v.ServiceID, CreatedBy: &v.CreatedBy, Created: &created, CreatedMillis: &millis,
		TotalArtifactsCount: &total, Artifacts: &[]lifecyclegen.BundleItemDescriptorModel{},
	}
}

// streamedDescriptor answers a record read with every file of the version,
// written from the store's windows as they are read.
type streamedDescriptor struct{ list *httpkit.ListStream }

func (s streamedDescriptor) VisitGetBundleVersionResponse(w http.ResponseWriter) error {
	return s.list.Write(w) //nolint:wrapcheck // Write returns nil: the status is out
}

// describe is the body of the record read for the version v. With a limit
// it holds one window of the files; without one, every file from offset on,
// written a store window at a time, since a version may hold more files
// than an answer should build in memory. total_artifacts_count is the whole
// version's either way.
func (a LifecycleAPI) describe(
	ctx context.Context, v model.Version, offset, limit int,
) (lifecyclegen.GetBundleVersionResponseObject, error) {
	if limit > 0 {
		files, total, err := a.Bundles.Files(ctx, v.Key, port.Window{Offset: offset, Limit: limit})
		if err != nil {
			return nil, apiError(ctx, err)
		}
		doc := descriptor(v, total)
		for _, f := range files {
			*doc.Artifacts = append(*doc.Artifacts, fileEntry(f))
		}
		return lifecyclegen.GetBundleVersion200JSONResponse(doc), nil
	}
	// The count is read first: the envelope states it before any file.
	_, total, err := a.Bundles.Files(ctx, v.Key, port.Window{Limit: 1})
	if err != nil {
		return nil, apiError(ctx, err)
	}
	// EnvelopeOf fails only for a document without the member as an empty
	// array, which descriptor always gives.
	envelope, _ := httpkit.EnvelopeOf(descriptor(v, total), "artifacts")
	// A page's cursor is the position of the file after its last.
	pages := kernel.NewPages(func(ctx context.Context, p kernel.Page) ([]model.VersionFile, string, error) {
		at := offset
		if p.After != "" {
			at, _ = strconv.Atoi(p.After)
		}
		files, n, err := a.Bundles.Files(ctx, v.Key, port.Window{Offset: at, Limit: filePage})
		if err != nil {
			return nil, "", err //nolint:wrapcheck // mapped by apiError below
		}
		if next := at + len(files); len(files) > 0 && next < n {
			return files, strconv.Itoa(next), nil
		}
		return files, "", nil
	}, filePage)
	list, err := httpkit.StreamList(ctx, pages,
		func(f model.VersionFile) (lifecyclegen.BundleItemDescriptorModel, bool, error) {
			return fileEntry(f), true, nil
		}, httpkit.ListOptions{Envelope: envelope})
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return streamedDescriptor{list}, nil
}

// GetBundleVersion returns a version with its files in the order of its
// statement's subjects. Read on the bundle is asked first, so a caller
// without it gets the same refusal for a version that exists and one that
// does not.
func (a LifecycleAPI) GetBundleVersion(
	ctx context.Context, req lifecyclegen.GetBundleVersionRequestObject,
) (lifecyclegen.GetBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	// Without a limit the window's is 0, which describe reads as every file.
	// A limit above 1000 is taken here, where every other list refuses it.
	w, err := windowUpTo(req.Params.Offset, req.Params.Limit, 0, 0)
	if err != nil {
		return nil, err
	}
	// No version holds as many files, and a store adds the limit to the
	// offset, which must not overflow.
	w.Limit = min(w.Limit, math.MaxInt32)
	if err := a.allow(ctx, key, authority.Read); err != nil {
		return nil, apiError(ctx, err)
	}
	v, err := a.Bundles.Described(ctx, key)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return a.describe(ctx, v, w.Offset, w.Limit)
}

// latestDescriptor carries the record read's answer as the answer of the
// read of a name's latest version, which has the same body.
type latestDescriptor struct {
	lifecyclegen.GetBundleVersionResponseObject
}

func (l latestDescriptor) VisitGetBundleVersionLatestResponse(w http.ResponseWriter) error {
	return l.VisitGetBundleVersionResponse(w) //nolint:wrapcheck // the generated writer's own error
}

// GetBundleVersionLatest returns the first completed version of a name that
// the filters keep, in the order asked for: by default the one created
// last. Read on the name is asked first, and a version the caller may not
// read is passed over. The filters are the documented ones; the captured
// server passed over tag and release_status here (research 47, "Reads").
func (a LifecycleAPI) GetBundleVersionLatest(
	ctx context.Context, req lifecyclegen.GetBundleVersionLatestRequestObject,
) (lifecyclegen.GetBundleVersionLatestResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	repository, _ := a.scope(p.Project, p.RepositoryKey)
	q, err := versionFilter(repository, req.Name, p.Tag, (*string)(p.ReleaseStatus), p.FilterBy, (*string)(p.OrderBy), p.OrderAsc)
	if err != nil {
		return nil, err
	}
	files, err := window(p.Offset, p.Limit, latestFiles)
	if err != nil {
		return nil, err
	}
	if err := a.allowName(ctx, repository, req.Name); err != nil {
		return nil, apiError(ctx, err)
	}
	v, err := a.Bundles.Latest(ctx, q)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	body, err := a.describe(ctx, v, files.Offset, files.Limit)
	if err != nil {
		return nil, err
	}
	return latestDescriptor{body}, nil
}

// GetBundleVersionExistence says whether a version is recorded and not
// FAILED. Read on the bundle is asked first, so the answer tells nothing to
// a caller without it.
func (a LifecycleAPI) GetBundleVersionExistence(
	ctx context.Context, req lifecyclegen.GetBundleVersionExistenceRequestObject,
) (lifecyclegen.GetBundleVersionExistenceResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.allow(ctx, key, authority.Read); err != nil {
		return nil, apiError(ctx, err)
	}
	exists, err := a.Bundles.Exists(ctx, key)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return lifecyclegen.GetBundleVersionExistence200JSONResponse{Exists: exists}, nil
}
