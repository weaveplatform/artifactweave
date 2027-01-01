package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The forms of a release bundle's name, version and tag. \w is a letter of
// the Latin alphabet, a digit or "_", as in the pattern JFrog documents.
var (
	bundleName    = regexp.MustCompile(`^\w[\w\-.]*$`)
	bundleVersion = regexp.MustCompile(`^\w[\w\-.+]*$`)
	bundleTag     = regexp.MustCompile(`^[\w\-.]*$`)
)

const (
	// maxBundleName bounds a name and a version, and maxBundleTag a tag.
	maxBundleName = 255
	maxBundleTag  = 128
	// createdLayout is the wire form of a time: UTC, milliseconds, "Z".
	createdLayout = "2006-01-02T15:04:05.000Z"
)

// badRequest is the captured form of a refused request member.
func badRequest(reason string) error {
	return apierror.New(http.StatusBadRequest, "Bad request: [`"+reason+"`]")
}

// The refusals of a create's form (research 47, "Create"). The texts of a
// missing version, a bad version, a bad conflict_resolution, a bad boolean
// and a bad tag follow the captured ones for the name and the source type.
var (
	errNoName        = badRequest("The 'release_bundle_name' must be non-null")
	errNoVersion     = badRequest("The 'release_bundle_version' must be non-null")
	errBadName       = badRequest("Release Bundle name must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | digits}")
	errBadVersion    = badRequest("Release Bundle version must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | + | digits}")
	errBadSourceType = badRequest("Supported values for 'source_type': {aql, builds, artifacts, release_bundles, packages}")
	errBadResolution = badRequest("Supported values for the 'conflict_resolution' parameter include {automatic, manual}")
	// The two refusals of a tag, as captured, of a create and of a tag set.
	errBadTag  = badRequest("Release Bundle tag must not contain spaces or special characters")
	errLongTag = badRequest("Release Bundle tag must be less than or equal to 128 characters")
	// A tag that breaks both rules is told both in one list, as captured.
	errBadLongTag = badRequest("Release Bundle tag must not contain spaces or special characters`, " +
		"`Release Bundle tag must be less than or equal to 128 characters")
	errMalformedJSON = apierror.New(http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")

	errBothSourceForms = badRequest("Only one of 'sources' and 'source_type' may be given")
	errNoSources       = badRequest("The 'sources' must not be empty")
	errNoAQL           = badRequest("The 'aql' must be non-blank")
)

// errMissing refuses an entry of a source without a member it requires.
func errMissing(member string) error {
	return badRequest("The '" + member + "' must be non-null")
}

// checkTag is the rule of a version's tag, on create and on the tag
// operation alike.
func checkTag(tag string) error {
	bad, long := !bundleTag.MatchString(tag), len(tag) > maxBundleTag
	switch {
	case bad && long:
		return errBadLongTag
	case bad:
		return errBadTag
	case long:
		return errLongTag
	}
	return nil
}

// createRequest checks the form of a create, in the order a client sees the
// refusals in, and returns the request the service takes. Nothing has been
// read or written when it refuses.
func (a LifecycleAPI) createRequest(req lifecyclegen.CreateBundleVersionRequestObject) (bundlev2.CreateRequest, error) {
	body, params := req.Body, req.Params
	switch {
	case body == nil:
		return bundlev2.CreateRequest{}, errMalformedJSON
	case body.ReleaseBundleName == "":
		return bundlev2.CreateRequest{}, errNoName
	case body.ReleaseBundleVersion == "":
		return bundlev2.CreateRequest{}, errNoVersion
	case len(body.ReleaseBundleName) > maxBundleName || !bundleName.MatchString(body.ReleaseBundleName):
		return bundlev2.CreateRequest{}, errBadName
	case len(body.ReleaseBundleVersion) > maxBundleName || !bundleVersion.MatchString(body.ReleaseBundleVersion):
		return bundlev2.CreateRequest{}, errBadVersion
	}
	items, err := a.sourceItems(body)
	if err != nil {
		return bundlev2.CreateRequest{}, err
	}
	filters, err := sourceFilters(body.Filters)
	if err != nil {
		return bundlev2.CreateRequest{}, err
	}
	manual := false
	if params.ConflictResolution != nil {
		switch *params.ConflictResolution {
		case lifecyclegen.CreateBundleVersionParamsConflictResolutionAutomatic:
		case lifecyclegen.CreateBundleVersionParamsConflictResolutionManual:
			manual = true
		default:
			return bundlev2.CreateRequest{}, errBadResolution
		}
	}
	tag := ""
	if body.Tag != nil {
		tag = *body.Tag
	}
	if err := checkTag(tag); err != nil {
		return bundlev2.CreateRequest{}, err
	}
	repository, project := a.scope(params.Project, params.RepositoryKey)
	in := bundlev2.CreateRequest{
		Key:     model.VersionKey{Repository: repository, Name: body.ReleaseBundleName, Version: body.ReleaseBundleVersion},
		Project: project, Tag: tag, Items: items, Manual: manual, Filters: filters,
		// A draft query parameter is ignored, as captured; the body's
		// member asks for one.
		Draft: body.Draft != nil && *body.Draft,
		// async and fail_fast default to true, dry_run to false.
		FailFast: params.FailFast == nil || *params.FailFast,
		DryRun:   params.DryRun != nil && *params.DryRun,
		Wait:     params.Async != nil && !*params.Async,
	}
	if params.XJFrogSigningKeyName != nil {
		in.KeyName = *params.XJFrogSigningKeyName
	}
	return in, nil
}

// sourceItems reads the sources of a create's body: the one source that
// source_type and source name, or the sources list, never both. The flag
// skip_docker_manifest_resolution is read beside the source it is for: from
// the body with the first form, from each entry with the list, where the
// body's own is ignored. skip_oci_manifest_resolution is accepted and does
// nothing. All of it is as captured.
func (a LifecycleAPI) sourceItems(body *lifecyclegen.CreateBundleVersionJSONRequestBody) ([]bundlev2.SourceItem, error) {
	var items []bundlev2.SourceItem
	switch {
	case body.Sources != nil && (body.SourceType != nil || body.Source != nil):
		return nil, errBothSourceForms
	case body.Sources != nil && len(*body.Sources) == 0:
		return nil, errNoSources
	case body.Sources != nil:
		return a.listedSources(*body.Sources)
	case body.SourceType == nil:
		return nil, errBadSourceType
	default:
		source := lifecyclegen.BundleSourceConfig{}
		if body.Source != nil {
			source = *body.Source
		}
		item, err := a.sourceItem(string(*body.SourceType), source)
		if err != nil {
			return nil, err
		}
		item.SkipManifestResolution = body.SkipDockerManifestResolution != nil && *body.SkipDockerManifestResolution
		items = []bundlev2.SourceItem{item}
	}
	return items, nil
}

// listedSources reads the entries of a sources list: a create's, and the
// add_sources of an update.
func (a LifecycleAPI) listedSources(entries []lifecyclegen.BundleSourceItem) ([]bundlev2.SourceItem, error) {
	items := make([]bundlev2.SourceItem, 0, len(entries))
	for _, s := range entries {
		item, err := a.sourceItem(string(s.SourceType), lifecyclegen.BundleSourceConfig{
			Aql: s.Aql, Artifacts: s.Artifacts, Builds: s.Builds, Packages: s.Packages, ReleaseBundles: s.ReleaseBundles,
		})
		if err != nil {
			return nil, err
		}
		item.SkipManifestResolution = s.SkipDockerManifestResolution != nil && *s.SkipDockerManifestResolution
		items = append(items, item)
	}
	return items, nil
}

// maxFilters is the most conditions one list of a request's filters takes,
// as captured.
const maxFilters = 50

// sourceFilters reads a request's filters. Each condition keeps the members
// it was sent with, an empty one included, since the statement records them
// as sent. A list of more than maxFilters is refused in the captured words.
func sourceFilters(sent *lifecyclegen.BundleSourceFilters) (bundlev2.Filters, error) {
	if sent == nil {
		return bundlev2.Filters{}, nil
	}
	read := func(member string, list *[]lifecyclegen.BundleSourceFilter) ([]bundlev2.Filter, error) {
		if list == nil {
			return nil, nil
		}
		if len(*list) > maxFilters {
			return nil, badRequest("The '" + member + "' must not contain more than 50 items")
		}
		out := make([]bundlev2.Filter, 0, len(*list))
		for _, f := range *list {
			out = append(out, bundlev2.Filter{
				PackageType: f.PackageType, PackageName: f.PackageName, PackageVersion: f.PackageVersion,
				Path: f.Path, SHA256: f.Sha256,
			})
		}
		return out, nil
	}
	included, err := read("included", sent.Included)
	if err != nil {
		return bundlev2.Filters{}, err
	}
	excluded, err := read("excluded", sent.Excluded)
	if err != nil {
		return bundlev2.Filters{}, err
	}
	return bundlev2.Filters{Included: included, Excluded: excluded}, nil
}

// buildStartedLayout is how a build-info document writes its started time.
const buildStartedLayout = "2006-01-02T15:04:05.000-0700"

// buildStarted reads a build_started: the document's own form, or digits,
// the milliseconds since the epoch.
func buildStarted(value string) (time.Time, error) {
	if t, err := time.Parse(buildStartedLayout, value); err == nil {
		return t, nil
	}
	if value != "" && strings.Trim(value, "0123456789") == "" {
		if ms, err := strconv.ParseInt(value, 10, 64); err == nil {
			return time.UnixMilli(ms).UTC(), nil
		}
	}
	return time.Time{}, badRequest("Invalid 'build_started': " + value)
}

// sourceItem reads one source of sourceType out of the members c holds. A
// member that the type requires and an entry lacks is refused in the
// captured form of a missing name.
func (a LifecycleAPI) sourceItem(sourceType string, c lifecyclegen.BundleSourceConfig) (bundlev2.SourceItem, error) {
	item := bundlev2.SourceItem{Type: sourceType}
	switch sourceType {
	case bundlev2.TypeArtifacts:
		if c.Artifacts != nil {
			for _, f := range *c.Artifacts {
				named := bundlev2.SourceArtifact{Path: f.Path}
				if f.Sha256 != nil {
					named.SHA256 = *f.Sha256
				}
				item.Artifacts = append(item.Artifacts, named)
			}
		}
	case bundlev2.TypeAQL:
		if item.AQL = httpkit.Deref(c.Aql); strings.TrimSpace(item.AQL) == "" {
			return item, errNoAQL
		}
	case bundlev2.TypeBuilds:
		if c.Builds == nil {
			break
		}
		for _, b := range *c.Builds {
			ref := bundlev2.SourceBuildRef{
				Name: b.BuildName, Number: b.BuildNumber,
				Dependencies: b.IncludeDependencies != nil && *b.IncludeDependencies,
			}
			switch {
			case b.BuildName == "":
				return item, errMissing("build_name")
			case b.BuildNumber == "":
				return item, errMissing("build_number")
			}
			if b.BuildRepository != nil {
				ref.Repository = *b.BuildRepository
			}
			if b.BuildStarted != nil && *b.BuildStarted != "" {
				started, err := buildStarted(*b.BuildStarted)
				if err != nil {
					return item, err
				}
				ref.Started = started
			}
			item.Builds = append(item.Builds, ref)
		}
	case bundlev2.TypeReleaseBundles:
		if c.ReleaseBundles == nil {
			break
		}
		for _, b := range *c.ReleaseBundles {
			switch {
			case b.ReleaseBundleName == "":
				return item, errNoName
			case b.ReleaseBundleVersion == "":
				return item, errNoVersion
			}
			// jf names the member project; the documented name wins.
			project := b.ProjectKey
			if project == nil {
				project = b.Project
			}
			repository, _ := a.scope(project, b.RepositoryKey)
			item.ReleaseBundles = append(item.ReleaseBundles, bundlev2.SourceBundleRef{
				Repository: repository, Name: b.ReleaseBundleName, Version: b.ReleaseBundleVersion,
			})
		}
	case bundlev2.TypePackages:
		if c.Packages == nil {
			break
		}
		for _, p := range *c.Packages {
			switch {
			case p.PackageName == "":
				return item, errMissing("package_name")
			case p.PackageVersion == "":
				return item, errMissing("package_version")
			case p.PackageType == "":
				return item, errMissing("package_type")
			case p.RepositoryKey == "":
				return item, errMissing("repository_key")
			}
			item.Packages = append(item.Packages, bundlev2.SourcePackageRef{
				Repository: p.RepositoryKey, Type: p.PackageType, Name: p.PackageName, Version: p.PackageVersion,
			})
		}
	default:
		return item, errBadSourceType
	}
	return item, nil
}

// CreateBundleVersion creates a version from artifacts or an AQL query.
// The form is checked first and the caller's permission to create the
// bundle next, before anything is read, created or told about a project.
func (a LifecycleAPI) CreateBundleVersion(
	ctx context.Context, req lifecyclegen.CreateBundleVersionRequestObject,
) (lifecyclegen.CreateBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	in, err := a.createRequest(req)
	if err != nil {
		return nil, err
	}
	if err := a.allow(ctx, in.Key, authority.Create); err != nil {
		return nil, apiError(ctx, err)
	}
	if in.DryRun {
		return a.previewBundleVersion(ctx, in)
	}
	v, err := a.Bundles.Create(ctx, in)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	created := v.Created.UTC().Format(createdLayout)
	draft := v.Draft()
	body := lifecyclegen.CreateBundleResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Draft: &draft, Created: &created,
	}
	if v.Tag != "" {
		body.Tag = &v.Tag
	}
	// 201 only when the request waited.
	if in.Wait {
		return lifecyclegen.CreateBundleVersion201JSONResponse(body), nil
	}
	return lifecyclegen.CreateBundleVersion200JSONResponse(body), nil
}

// previewBundleVersion answers a create's dry run: the files the version
// would hold after the filters, each at its source, and their totals. It is
// 200 whatever async says, carries no creation time, since nothing is
// created, and says draft false even for a request that asks for a draft,
// all as captured.
func (a LifecycleAPI) previewBundleVersion(
	ctx context.Context, in bundlev2.CreateRequest,
) (lifecyclegen.CreateBundleVersionResponseObject, error) {
	v, files, err := a.Bundles.Preview(ctx, in)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	var (
		draft = false
		total int64
	)
	artifacts := make([]lifecyclegen.BundleDryRunArtifact, 0, len(files))
	for _, f := range files {
		total += f.Size
		artifacts = append(artifacts, lifecyclegen.BundleDryRunArtifact{
			Path: httpkit.PtrTo(f.SourceRepository + "/" + f.Path), Sha256: &f.SHA256,
			PackageType: &f.PackageType, Size: &f.Size,
		})
	}
	body := lifecyclegen.CreateBundleResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Draft: &draft, Artifacts: &artifacts,
		Summary: &lifecyclegen.BundleDryRunSummary{ArtifactCount: httpkit.PtrTo(len(files)), TotalSize: &total},
	}
	if v.Tag != "" {
		body.Tag = &v.Tag
	}
	return lifecyclegen.CreateBundleVersion200JSONResponse(body), nil
}

// createBooleans are the query parameters of a create that are booleans.
var createBooleans = []string{"async", "fail_fast", "dry_run"}

// CreateBindingError wraps the handler the generated server gives a request
// it could not bind, for the two refusals of a create that happen there,
// before any handler of this package runs: a body that is not the JSON the
// operation takes, and a boolean query parameter that is not one. Both get
// the text research 47 captured or its form. A tag set whose body is not
// that JSON gets the same text as the create's, and so does a delete of a
// version, which has an async and may carry a body. Every other request,
// and a body that is too large or too slow, goes to next unchanged.
func CreateBindingError(next func(http.ResponseWriter, *http.Request, error)) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		path := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case (r.Method == http.MethodPost || r.Method == http.MethodPatch) && strings.HasSuffix(path, "/api/v2/release_bundle"):
			err = createBindingError(err)
		case r.Method == http.MethodPost && strings.Contains(path, "/api/v2/release_bundle/") && strings.HasSuffix(path, "/finalize"):
			// Only its async can fail to bind: a finalize reads no body.
			err = createBindingError(err)
		case r.Method == http.MethodPut && strings.Contains(path, "/api/v2/release_bundle/records/") && strings.HasSuffix(path, "/tag"):
			err = bodyBindingError(err)
		case r.Method == http.MethodDelete && versionRecord(path):
			err = createBindingError(err)
		}
		next(w, r, err)
	}
}

// versionRecord reports whether path is the record of one version,
// …/api/v2/release_bundle/records/<name>/<version>, and nothing below it:
// the removal of a tag is a DELETE two segments further down and binds
// nothing.
func versionRecord(path string) bool {
	_, rest, ok := strings.Cut(path, "/api/v2/release_bundle/records/")
	return ok && strings.Count(rest, "/") == 1
}

// bodyBindingError is the answer for a body the generated server could not
// decode; an error that is not of the decoding is returned as it is.
func bodyBindingError(err error) error {
	var (
		tooLarge *http.MaxBytesError
		timeout  *httpkit.BodyTimeoutError
		typed    *apierror.Error
	)
	if errors.As(err, &tooLarge) || errors.As(err, &timeout) || errors.As(err, &typed) ||
		!strings.HasPrefix(err.Error(), "can't decode JSON body") {
		return err
	}
	return errMalformedJSON
}

func createBindingError(err error) error {
	var (
		format   *lifecyclegen.InvalidParamFormatError
		tooLarge *http.MaxBytesError
		timeout  *httpkit.BodyTimeoutError
		typed    *apierror.Error
	)
	switch {
	case errors.As(err, &tooLarge), errors.As(err, &timeout), errors.As(err, &typed):
		return err
	case errors.As(err, &format):
		for _, name := range createBooleans {
			if format.ParamName == name {
				return badRequest("The '" + name + "' must be true or false")
			}
		}
		return err
	case strings.HasPrefix(err.Error(), "can't decode JSON body"):
		return errMalformedJSON
	default:
		return err
	}
}
