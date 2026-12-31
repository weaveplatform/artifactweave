package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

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
	errBadResolution = badRequest("Supported values for 'conflict_resolution': {automatic, manual}")
	errBadTag        = badRequest("Release Bundle tag must consist of {letters | _ | . | - | digits} and be at most 128 characters")
	errMalformedJSON = apierror.New(http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")
	errNoDrafts      = apierror.New(http.StatusNotImplemented, "Draft Release Bundles are not available yet")
)

func sourceTypeNotAvailable(sourceType string) error {
	return apierror.New(http.StatusNotImplemented, "Release Bundle source type "+sourceType+" is not available yet")
}

// checkTag is the rule of a version's tag, on create and on the tag
// operation alike.
func checkTag(tag string) error {
	if len(tag) > maxBundleTag || !bundleTag.MatchString(tag) {
		return errBadTag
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
	items, err := sourceItems(body)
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
		Project: project, Tag: tag, Items: items, Manual: manual,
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

// sourceItems reads the sources of a create's body. The list form, three
// of the five source types and drafts are refused as not available until
// their tickets (RB-03, RB-05) serve them.
func sourceItems(body *lifecyclegen.CreateBundleVersionJSONRequestBody) ([]bundlev2.SourceItem, error) {
	if body.Sources != nil {
		return nil, sourceTypeNotAvailable("sources")
	}
	if body.SourceType == nil {
		return nil, errBadSourceType
	}
	source := lifecyclegen.BundleSourceConfig{}
	if body.Source != nil {
		source = *body.Source
	}
	var item bundlev2.SourceItem
	switch *body.SourceType {
	case lifecyclegen.CreateBundleSourceRequestSourceTypeArtifacts:
		item.Type = bundlev2.TypeArtifacts
		if source.Artifacts != nil {
			for _, f := range *source.Artifacts {
				named := bundlev2.SourceArtifact{Path: f.Path}
				if f.Sha256 != nil {
					named.SHA256 = *f.Sha256
				}
				item.Artifacts = append(item.Artifacts, named)
			}
		}
	case lifecyclegen.CreateBundleSourceRequestSourceTypeAql:
		item.Type = bundlev2.TypeAQL
		if source.Aql != nil {
			item.AQL = *source.Aql
		}
	case lifecyclegen.CreateBundleSourceRequestSourceTypeBuilds,
		lifecyclegen.CreateBundleSourceRequestSourceTypePackages,
		lifecyclegen.CreateBundleSourceRequestSourceTypeReleaseBundles:
		return nil, sourceTypeNotAvailable(string(*body.SourceType))
	default:
		return nil, errBadSourceType
	}
	// A draft query parameter is ignored, as captured; the body's member
	// asks for one.
	if body.Draft != nil && *body.Draft {
		return nil, errNoDrafts
	}
	return []bundlev2.SourceItem{item}, nil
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
	v, err := a.Bundles.Create(ctx, in)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	created := v.Created.UTC().Format(createdLayout)
	draft := false
	body := lifecyclegen.CreateBundleResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Draft: &draft, Created: &created,
	}
	if v.Tag != "" {
		body.Tag = &v.Tag
	}
	// 201 only when the request waited and something was made: a dry run
	// makes nothing whatever async says.
	if in.Wait && !in.DryRun {
		return lifecyclegen.CreateBundleVersion201JSONResponse(body), nil
	}
	return lifecyclegen.CreateBundleVersion200JSONResponse(body), nil
}

// createBooleans are the query parameters of a create that are booleans.
var createBooleans = []string{"async", "fail_fast", "dry_run"}

// CreateBindingError wraps the handler the generated server gives a request
// it could not bind, for the two refusals of a create that happen there,
// before any handler of this package runs: a body that is not the JSON the
// operation takes, and a boolean query parameter that is not one. Both get
// the text research 47 captured or its form; every other request, and a
// body that is too large or too slow, goes to next unchanged.
func CreateBindingError(next func(http.ResponseWriter, *http.Request, error)) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Method == http.MethodPost && strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/api/v2/release_bundle") {
			err = createBindingError(err)
		}
		next(w, r, err)
	}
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
