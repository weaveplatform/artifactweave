package terraformhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	tf "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform"
	"github.com/weaveplatform/artifactweave/internal/platform/archive"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func (h handler) moduleMetadata(
	r *http.Request,
	path, target, folder, variant string,
	location bool,
	validate func(io.Reader, string) error,
) (source.Result, error) {
	// Every module metadata read is a lookup on the way to another answer:
	// the document a client asks for is checked at its 7.x cache path
	// before any read (remoteModule), and a signed download's own archive
	// read applies the policy to the file. So only the blackout refuses a
	// lookup, and patterns on the module folder no longer do (R4).
	resource := source.Resource{
		Kind:                   source.ResourceKindMetadata,
		Path:                   path,
		ExternalURL:            target,
		Method:                 http.MethodGet,
		PermissionFolder:       true,
		PermissionPath:         folder,
		BlackoutOnly:           true,
		Variant:                variant,
		Accept:                 "application/json",
		ExpectedContentType:    "application/json",
		ModuleDownloadLocation: location,
	}
	resource.CheckURL = moduleURLGuard(pkgroute.RequestFrom(r).Repo, target)
	resource.Variant += ":url-policy-v2"
	resource.ValidateMetadata = func(_ context.Context, body io.ReadSeeker, _ int64, m source.MetadataResponse) error {
		return validate(body, m.BaseURL)
	}
	result, err := h.k.Read(r, resource)
	if err != nil {
		return result, fmt.Errorf("terraform module metadata: %w", err)
	}
	return result, nil
}

func closeModuleResult(result source.Result) {
	if result.Stream != nil {
		_ = result.Stream.Body.Close()
	}
}

func (h handler) moduleService(r *http.Request, folder string) (string, source.Result, error) {
	c := pkgroute.RequestFrom(r).Repo
	base, err := moduleURL(
		c.TerraformRegistryURL,
		strings.TrimRight(c.TerraformRegistryURL, "/")+"/",
	)
	if err != nil {
		return "", source.Result{}, err
	}
	u, _ := url.Parse(base)
	if u.RawQuery != "" {
		return "", source.Result{}, remoteModuleError()
	}
	// A configured API prefix (including Smart Remote) is already a registry
	// base. Host-root configurations use modules.v1 discovery with the standard
	// /v1/modules/ fallback only when discovery is absent.
	if u.Path != "/" {
		return base + "v1/modules/", source.Result{}, nil
	}
	target := base + ".well-known/terraform.json"
	result, err := h.moduleMetadata(
		r,
		"module-metadata/discovery",
		target,
		folder,
		"terraform-discovery-v1",
		false,
		func(body io.Reader, actual string) error {
			target, e := parseModuleDiscovery(body, actual)
			if e != nil {
				return e
			}
			return allowModuleURL(c, target)
		},
	)
	if err != nil {
		var api *apierror.Error
		if errors.As(err, &api) && api.Status == 404 {
			return base + "v1/modules/", source.Result{}, nil
		}
		return "", source.Result{}, err
	}
	defer closeModuleResult(result)
	if result.Stream == nil {
		return "", source.Result{}, remoteModuleError()
	}
	service, e := parseModuleDiscovery(result.Stream.Body, result.Metadata.BaseURL)
	if e != nil {
		return "", source.Result{}, e
	}
	if e = allowModuleURL(c, service); e != nil {
		return "", source.Result{}, e
	}
	return service, result, nil
}

func (h handler) upstreamModuleVersions(
	r *http.Request,
	m tf.Module,
) ([]string, source.Result, error) {
	service, discovery, err := h.moduleService(r, moduleCacheFolder(m))
	if err != nil {
		return nil, source.Result{}, err
	}
	result, err := h.moduleMetadata(
		r,
		"module-metadata/"+m.Package()+"/versions",
		service+escapeModulePath(m.Package())+"/versions",
		moduleCacheFolder(m),
		"terraform-module-versions-v1",
		false,
		func(body io.Reader, _ string) error { _, e := parseModuleVersions(body, m); return e },
	)
	if err != nil {
		return nil, result, err
	}
	defer closeModuleResult(result)
	result.Revalidate = combineModuleFences([]source.Result{discovery, result}, nil, nil)
	result.Used = combineModuleUsage([]source.Result{discovery, result})
	if result.Stream == nil {
		return nil, result, remoteModuleError()
	}
	versions, err := parseModuleVersions(result.Stream.Body, m)
	return versions, result, err
}

func (h handler) upstreamModuleLocation(
	r *http.Request,
	m tf.Module,
) (moduleSource, source.Result, error) {
	service, discovery, err := h.moduleService(r, moduleCacheFolder(m))
	if err != nil {
		return moduleSource{}, source.Result{}, err
	}
	c := pkgroute.RequestFrom(r).Repo
	endpoint := service + escapeModulePath(
		m.Package(),
	) + "/" + url.PathEscape(
		m.Version,
	) + "/download"
	result, err := h.moduleMetadata(
		r,
		"module-metadata/"+m.Package()+"/"+m.Version+"/download",
		endpoint,
		moduleCacheFolder(m),
		"terraform-module-location-v4",
		true,
		func(body io.Reader, actual string) error { _, e := parseModuleLocation(body, actual, c); return e },
	)
	if err != nil {
		return moduleSource{}, result, err
	}
	defer closeModuleResult(result)
	result.Revalidate = combineModuleFences([]source.Result{discovery, result}, nil, nil)
	result.Used = combineModuleUsage([]source.Result{discovery, result})
	if result.Stream == nil {
		return moduleSource{}, result, remoteModuleError()
	}
	location, err := parseModuleLocation(result.Stream.Body, result.Metadata.BaseURL, c)
	if err != nil {
		return moduleSource{}, result, err
	}
	location, result, err = h.resolveModuleVanity(r, m, location, result)
	if err != nil {
		return moduleSource{}, result, err
	}
	return h.resolveModuleChecksum(r, m, location, result)
}

func (h handler) remoteModule(w http.ResponseWriter, r *http.Request, q operation) {
	// Include patterns that leave out .terraform/** refuse the document
	// (RTFACT-30802), and the blackout's refusal names the same path.
	document := moduleDocument(q.module, q.isList)
	if !h.k.Require(w, r, document, accessapi.ActionRead) {
		return
	}
	if err := h.k.CheckDocument(r, document); err != nil {
		h.k.Error(w, r, err)
		return
	}
	versions, result, err := h.upstreamModuleVersions(r, q.module)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	if q.isList {
		h.remoteModuleVersions(w, r, q.module, versions, result)
		return
	}
	exists := false
	for _, v := range versions {
		if v == q.module.Version {
			exists = true
			break
		}
	}
	if !exists {
		h.k.Error(w, r, missing())
		return
	}
	location, metadata, err := h.upstreamModuleLocation(r, q.module)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	path := location.Path
	if !h.k.Require(w, r, path, accessapi.ActionRead) {
		return
	}
	resource := moduleArtifactResource(r, location)
	completeModuleResource(&resource) // signing/rewrite needs complete original bytes, including HEAD
	artifact, err := h.k.Read(r, resource)
	if err != nil {
		h.k.Error(w, r, rejectModuleChecksumOnArchiveFailure(r.Context(), metadata, err))
		return
	}
	defer closeModuleResult(artifact)
	digest := moduleDigest(artifact)
	if digest == "" {
		h.k.Error(w, r, remoteModuleError())
		return
	}
	selected, err := h.moduleDirectory(r, artifact, location)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	representation, err := h.rewriteModule(r, artifact, location, moduleRewriteTarget(r))
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	defer closeModuleResult(representation.result)
	public, err := h.remoteDownloadURL(
		r,
		q.module,
		location,
		digest,
		artifact.Identity,
		selected,
		representation,
	)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	revalidate := combineModuleFences(
		[]source.Result{result, metadata, artifact},
		readCheck,
		within(artifact, path),
	)
	control := source.Result{
		Stream: &source.Stream{
			Body:           http.NoBody,
			Status:         204,
			Representation: source.Representation{Size: 0},
		},
		Revalidate: revalidate,
	}
	response := &moduleLocationWriter{ResponseWriter: w, location: public}
	h.k.ServeResult(response, r, control)
	if response.status == 204 && r.Method == http.MethodGet {
		for _, entry := range []source.Result{result, metadata, artifact} {
			if entry.Used != nil {
				_ = entry.Used(r.Context())
			}
		}
	}
}

func (h handler) remoteModuleVersions(
	w http.ResponseWriter,
	r *http.Request,
	m tf.Module,
	versions []string,
	result source.Result,
) {
	if len(versions) > moduleDiscoveryLimit {
		h.k.Error(
			w,
			r,
			apierror.New(
				502,
				"upstream module has too many versions for bounded archive-path discovery",
			),
		)
		return
	}
	out := []map[string]string{}
	paths := []string{}
	results := []source.Result{result}
	for _, v := range versions {
		m.Version = v
		path := moduleDownloadDocument(m)
		if !h.k.Can(r, path, accessapi.ActionRead) {
			continue
		}
		_, metadata, err := h.upstreamModuleLocation(r, m)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		paths = append(paths, path)
		out = append(out, map[string]string{"version": v})
		results = append(results, metadata)
	}
	if len(out) == 0 {
		h.k.Error(w, r, missing())
		return
	}
	body, _ := json.Marshal(map[string]any{"modules": []any{map[string]any{"versions": out}}})
	sum := sha256.Sum256(body)
	result.Stream = &source.Stream{
		Body:   &moduleBody{bytes.NewReader(body)},
		Status: 200,
		Representation: source.Representation{
			Size:      int64(len(body)),
			MediaType: "application/json",
			ETag:      `"` + hex.EncodeToString(sum[:]) + `"`,
		},
	}
	result.Revalidate = combineModuleFences(results, permissionCheck, within(results[0], paths...))
	h.k.ServeResult(w, r, result)
}

// readCheck checks a path a delivery serves, or signs a URL for, against
// Read permission and the download policy.
func readCheck(r source.Result) func(context.Context, string) error { return r.CheckRead }

// permissionCheck checks a path a listing discloses against Read
// permission alone: a release whose file the patterns reject stays listed
// (R3), where CheckRead's refusal of one archive refused the whole
// list. A document built from files it fetched, such as a provider's
// package metadata, loses nothing by it: each file's result fences its own
// policy, at the path its read checked, through its Revalidate.
func permissionCheck(r source.Result) func(context.Context, string) error {
	return r.CheckPermission
}

// disclosed is a path an answer discloses, with the read whose descendant
// check covers it: a source result checks only its own path or, for a
// folder's metadata, the paths below the folder. A file is covered by its
// own read, as its cache path need not lie below the package's folder, and
// a listing's path by the metadata read of the folder it is in.
type disclosed struct {
	path  string
	scope source.Result
}

// within is paths, each covered by scope.
func within(scope source.Result, paths ...string) []disclosed {
	out := make([]disclosed, 0, len(paths))
	for _, path := range paths {
		out = append(out, disclosed{path: path, scope: scope})
	}
	return out
}

func combineModuleFences(
	results []source.Result,
	check func(source.Result) func(context.Context, string) error,
	paths []disclosed,
) func(context.Context) error {
	return func(ctx context.Context) error {
		for _, result := range results {
			if result.Revalidate != nil {
				if err := result.Revalidate(ctx); err != nil {
					return fmt.Errorf("terraform module delivery: %w", err)
				}
			}
		}
		if check == nil {
			return nil
		}
		for _, d := range paths {
			if fence := check(d.scope); fence != nil {
				if err := fence(ctx, d.path); err != nil {
					return fmt.Errorf("terraform module delivery: %w", err)
				}
			}
		}
		return nil
	}
}

type moduleBody struct{ *bytes.Reader }

func (*moduleBody) Close() error { return nil }

type moduleLocationWriter struct {
	http.ResponseWriter
	location string
	status   int
}

func (w *moduleLocationWriter) WriteHeader(status int) {
	w.status = status
	if status == 204 {
		w.Header().Set("X-Terraform-Get", w.location)
	}
	w.ResponseWriter.WriteHeader(status)
}

func escapeModulePath(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func moduleDigest(result source.Result) string {
	if result.Item != nil {
		return result.Item.Actual.SHA256
	}
	if result.Stream != nil {
		return result.Stream.Checksums.SHA256
	}
	return ""
}

func moduleArtifactResource(r *http.Request, s moduleSource) source.Resource {
	resource := pkgroute.Resource(r, s.Path, "")
	resource.Query = ""
	resource.Accept = "application/octet-stream"
	resource.ExternalURL = s.Target
	resource.Checksums = s.Checksums
	descriptor, _ := json.Marshal(s)
	resource.CheckURL = moduleURLGuard(pkgroute.RequestFrom(r).Repo, s.Target)
	resource.Variant = "terraform-module-archive-v3:" + string(descriptor)
	resource.Validate = s.validateArchive
	return resource
}

func (h handler) remoteSignedModule(w http.ResponseWriter, r *http.Request, c claims) {
	if h.o.Authenticator == nil || c.Credential == nil {
		h.k.Error(w, r, forbidden)
		return
	}
	principal, err := h.o.Authenticator.RestoreDownload(r.Context(), c.Subject, *c.Credential)
	var d accessapi.Decider
	if err == nil {
		principal, d, err = h.o.Authorizer.Authorize(r.Context(), principal, principal.Anonymous)
	}
	if err != nil {
		h.k.Error(w, r, signedAuthorityError(err))
		return
	}
	ctx := accessapi.WithCaller(r.Context(), principal, d)
	r = r.WithContext(ctx)
	if c.Member != "" {
		if !h.k.Can(r, c.Path, accessapi.ActionRead) {
			h.k.Error(w, r, forbidden)
			return
		}
	} else if !h.k.Require(w, r, c.Path, accessapi.ActionRead) {
		return
	}
	// The archive's cache path follows its location, so the URL names the
	// module it was issued for, and the location read now must name the
	// same path.
	m, ok := remoteModuleClaim(c)
	if !ok {
		h.k.Error(w, r, forbidden)
		return
	}
	if err := h.currentSignedSource(r, c); err != nil {
		h.k.Error(w, r, err)
		return
	}
	// The location lookup is scoped to the 7.x cache folder (#1291); the
	// blackout's refusal still names the module, as before. Which path 7.x
	// names for a signed URL is [I].
	if err := h.k.CheckBlackedOut(r, m.Package()); err != nil {
		h.k.Error(w, r, signedMemberError(c, err))
		return
	}
	location, metadata, err := h.upstreamModuleLocation(r, m)
	if err != nil {
		h.k.Error(w, r, signedMemberError(c, err))
		return
	}
	if location.Path != c.Path || metadata.Identity != *c.Source || c.ModuleSource != h.moduleSourceDigest(location) {
		h.k.Error(w, r, forbidden)
		return
	}
	resource := moduleArtifactResource(r, location)
	completeModuleResource(&resource)
	if resource.Checksums.SHA256 != "" && !strings.EqualFold(resource.Checksums.SHA256, c.SHA256) {
		h.k.Error(w, r, forbidden)
		return
	}
	resource.Checksums.SHA256 = c.SHA256
	result, err := h.k.Read(r, resource)
	if err != nil {
		err = rejectModuleChecksumOnArchiveFailure(r.Context(), metadata, err)
		h.k.Error(w, r, signedMemberError(c, err))
		return
	}
	if moduleDigest(result) != c.SHA256 || result.Identity != *c.Source {
		closeModuleResult(result)
		h.k.Error(w, r, forbidden)
		return
	}
	representation, err := h.rewriteModule(r, result, location, c.Rewrite)
	if err != nil {
		closeModuleResult(result)
		h.k.Error(w, r, err)
		return
	}
	if representation.digest != c.DeliveredSHA256 ||
		c.Archive != "" && (representation.archive != c.Archive || r.URL.Query().Get("archive") != "" && r.URL.Query().Get("archive") != c.Archive) {
		closeModuleResult(result)
		closeModuleResult(representation.result)
		h.k.Error(w, r, forbidden)
		return
	}
	original := result
	if representation.digest != "" {
		closeModuleResult(result)
		result = representation.result
	}
	result.Revalidate = combineModuleFences(
		[]source.Result{metadata, original},
		readCheck,
		within(original, c.Path),
	)
	if c.Member != "" {
		sourceFence := result.Revalidate
		result.Revalidate = func(ctx context.Context) error {
			if err := sourceFence(ctx); err != nil {
				if signedDeliveryRefusal(err) {
					return forbidden
				}
				return err
			}
			return h.virtualClaimFence(r.WithContext(ctx), c)
		}
	}
	h.k.ServeResult(w, r, result)
}

// Terraform's registry installer appends a literal directory after retrieving
// the complete package. Resolve upstream getter globs against validated bytes
// here, while preserving the original package and all sibling modules.
func (h handler) moduleDirectory(
	r *http.Request,
	result source.Result,
	s moduleSource,
) (string, error) {
	if s.Subdir == "" {
		return "", nil
	}
	var body io.ReadSeeker
	var size int64
	switch {
	case result.Item != nil:
		opened, info, err := h.k.Blobs().Open(r.Context(), result.Item.Actual.SHA256)
		if err != nil {
			return "", remoteModuleError()
		}
		defer opened.Close()
		body, size = opened, info.Size
	case result.Stream != nil:
		var ok bool
		body, ok = result.Stream.Body.(io.ReadSeeker)
		if !ok {
			return "", remoteModuleError()
		}
		size = result.Stream.Size
	default:
		return "", remoteModuleError()
	}
	var selected string
	err := validateSelectedArchive(
		r.Context(),
		archive.ReaderAt(body),
		size,
		"module."+s.Archive,
		remoteArchiveEntries,
		remoteArchiveInflated,
		s.Subdir,
		&selected,
	)
	return selected, err
}

func combineModuleUsage(results []source.Result) func(context.Context) error {
	return func(ctx context.Context) error {
		for _, r := range results {
			if r.Used != nil {
				if err := r.Used(ctx); err != nil {
					return fmt.Errorf("terraform module delivery: %w", err)
				}
			}
		}
		return nil
	}
}
