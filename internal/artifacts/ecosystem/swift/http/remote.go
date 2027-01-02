package swifthttp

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

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const remoteMetadataLimit = 2 << 20

func remoteInvalid() error {
	return bad(http.StatusBadGateway, "invalid upstream Swift registry response")
}

func parseReleases(body io.Reader) (releases, error) {
	var out releases
	data, err := io.ReadAll(io.LimitReader(body, remoteMetadataLimit+1))
	if err != nil || len(data) == 0 || len(data) > remoteMetadataLimit ||
		json.Unmarshal(data, &out) != nil ||
		out.Releases == nil {
		return releases{}, remoteInvalid()
	}
	for version := range out.Releases {
		if !swiftfmt.ValidVersion(version) {
			return releases{}, remoteInvalid()
		}
	}
	return out, nil
}

func parseReleaseInfo(body io.Reader, p swiftfmt.Package) (releaseInfo, error) {
	var out releaseInfo
	data, err := io.ReadAll(io.LimitReader(body, remoteMetadataLimit+1))
	if err != nil || len(data) == 0 || len(data) > remoteMetadataLimit ||
		json.Unmarshal(data, &out) != nil ||
		out.ID != p.ID() ||
		out.Version != p.Version {
		return releaseInfo{}, remoteInvalid()
	}
	found := false
	for _, resource := range out.Resources {
		if resource.Name != "source-archive" {
			continue
		}
		if found || resource.Type != "application/zip" || len(resource.Checksum) != 64 {
			return releaseInfo{}, remoteInvalid()
		}
		if _, err := hex.DecodeString(resource.Checksum); err != nil {
			return releaseInfo{}, remoteInvalid()
		}
		found = true
	}
	if !found {
		return releaseInfo{}, remoteInvalid()
	}
	return out, nil
}

func validateJSON(
	limit int64,
	parse func(io.Reader) error,
) func(context.Context, io.ReadSeeker, int64, source.MetadataResponse) error {
	return func(ctx context.Context, body io.ReadSeeker, size int64, _ source.MetadataResponse) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("swift: metadata validation: %w", err)
		}
		if size <= 0 || size > limit || parse(body) != nil {
			return remoteInvalid()
		}
		return nil
	}
}

func (h handler) remoteMetadata(
	r *http.Request,
	p swiftfmt.Package,
	kind string,
) (source.Result, error) {
	upstream := p.Scope + "/" + p.Name
	path := upstream + "/.swift-releases.json"
	parse := func(reader io.Reader) error { _, err := parseReleases(reader); return err }
	variant := "swift-releases-v1"
	if kind == "release" {
		upstream += "/" + p.Version
		path = p.Scope + "/" + p.Name + "/.swift-release-" + p.Version + ".json"
		parse = func(reader io.Reader) error { _, err := parseReleaseInfo(reader, p); return err }
		variant = "swift-release-v1"
	}
	resource := source.Resource{
		Kind:         source.ResourceKindMetadata,
		Path:         path,
		UpstreamPath: upstream,
		Method:       http.MethodGet,
		Accept:       "application/vnd.swift.registry.v1+json, application/json",
		ExpectedContentTypes: []string{
			"application/vnd.swift.registry.v1+json",
			"application/json",
		},
		PermissionFolder: true,
		PermissionPath:   p.Scope + "/" + p.Name,
		Variant:          variant,
		ValidateMetadata: validateJSON(remoteMetadataLimit, parse),
	}
	result, err := h.k.Read(r, resource)
	if err != nil {
		return source.Result{}, fmt.Errorf("swift: remote metadata: %w", err)
	}
	if result.CheckRead == nil || result.CheckPermission == nil {
		if result.Stream != nil && result.Stream.Body != nil {
			_ = result.Stream.Body.Close()
		}
		return source.Result{}, remoteInvalid()
	}
	return h.metadataStream(r, result, remoteMetadataLimit)
}

func (h handler) metadataStream(
	r *http.Request,
	result source.Result,
	limit int64,
) (source.Result, error) {
	if result.Stream == nil && result.Item != nil {
		if result.Item.Size <= 0 || result.Item.Size > limit {
			return source.Result{}, remoteInvalid()
		}
		body, _, err := h.k.Blobs().Open(r.Context(), result.Item.Actual.SHA256)
		if err != nil {
			return source.Result{}, fmt.Errorf("swift: cached metadata blob: %w", err)
		}
		result.Stream = &source.Stream{
			Status: http.StatusOK,
			Body:   body,
			Representation: source.Representation{
				Size:      result.Item.Size,
				MediaType: result.Item.MimeType,
			},
		}
	}
	if result.Stream == nil {
		return source.Result{}, remoteInvalid()
	}
	return result, nil
}

func (h handler) remoteReleases(
	r *http.Request,
	p swiftfmt.Package,
) (releases, source.Result, error) {
	result, err := h.remoteMetadata(r, p, "releases")
	if err != nil {
		return releases{}, source.Result{}, err
	}
	defer result.Stream.Body.Close()
	out, err := parseReleases(result.Stream.Body)
	return out, result, err
}

func (h handler) remoteInfo(
	r *http.Request,
	p swiftfmt.Package,
) (releaseInfo, source.Result, error) {
	result, err := h.remoteMetadata(r, p, "release")
	if err != nil {
		return releaseInfo{}, source.Result{}, err
	}
	defer result.Stream.Body.Close()
	out, err := parseReleaseInfo(result.Stream.Body, p)
	return out, result, err
}

func archiveChecksum(info releaseInfo) string {
	for _, resource := range info.Resources {
		if resource.Name == "source-archive" {
			return strings.ToLower(resource.Checksum)
		}
	}
	return ""
}

func (h handler) remoteArchive(r *http.Request, p swiftfmt.Package) (source.Result, error) {
	path := p.ArchivePath()
	if !h.k.Can(r, path, api.ActionRead) {
		return source.Result{}, source.ErrDenied
	}
	info, metadata, err := h.remoteInfo(r, p)
	if err != nil {
		//nolint:wrapcheck // the route's own answer, or the refusal restated for the file
		return source.Result{}, pkgroute.FillRefusedAt(err, path)
	}
	if metadata.CheckRead == nil {
		return source.Result{}, remoteInvalid()
	}
	if err := metadata.CheckRead(r.Context(), path); err != nil {
		if pkgroute.IsRefusal(err) {
			// The remote's patterns refuse the archive: the policy's own
			// 404 and message (RTDEV-47144), not a fault.
			err = pkgroute.SourceError(err, false)
		}
		return source.Result{}, fmt.Errorf("swift: archive permission: %w", err)
	}
	resource := pkgroute.Resource(r, path, "")
	resource.UpstreamPath = p.Scope + "/" + p.Name + "/" + p.Version + ".zip"
	resource.Query, resource.Accept = "", "application/vnd.swift.registry.v1+zip"
	resource.Checksums.SHA256 = archiveChecksum(info)
	resource.Variant = "swift-source-archive-v1"
	resource.Validate = func(ctx context.Context, reader io.ReadSeeker, size int64) error {
		_, err := swiftfmt.InspectArchive(ctx, reader, size)
		if err != nil {
			return remoteInvalid()
		}
		return nil
	}
	result, err := h.k.Read(r, resource)
	if err != nil {
		return source.Result{}, fmt.Errorf("swift: remote archive: %w", err)
	}
	fence(&result, metadata, metadata.CheckRead, []string{path})
	return result, nil
}

// fence has result recheck, when it is delivered, the release metadata's
// authority and check on each archive path it discloses: the download
// policy with Read permission for an archive it serves, Read permission
// alone for the archives a release list, release metadata or Package.swift
// names, which stay answered when the patterns reject the archive
// (R3).
func fence(
	result *source.Result,
	metadata source.Result,
	check func(context.Context, string) error,
	paths []string,
) {
	prior := result.Revalidate
	result.Revalidate = func(ctx context.Context) error {
		if prior != nil {
			if err := prior(ctx); err != nil {
				return err
			}
		}
		if metadata.Revalidate != nil {
			if err := metadata.Revalidate(ctx); err != nil {
				return fmt.Errorf("swift: revalidate release metadata: %w", err)
			}
		}
		if check == nil {
			return source.ErrDenied
		}
		for _, path := range paths {
			if err := check(ctx, path); err != nil {
				return fmt.Errorf("swift: recheck archive permission: %w", err)
			}
		}
		return nil
	}
}

func remoteJSONResult(result source.Result, body any) (source.Result, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return source.Result{}, fmt.Errorf("swift: encode metadata: %w", err)
	}
	digest := sha256.Sum256(data)
	result.Stream = &source.Stream{
		Status: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)),
		Representation: source.Representation{
			MediaType: "application/json",
			Size:      int64(len(data)),
			ETag: fmt.Sprintf(
				`"%x"`,
				digest,
			),
			Checksums: kernel.Checksums{SHA256: hex.EncodeToString(digest[:])},
		},
	}
	return result, nil
}

func (h handler) remoteRead(w http.ResponseWriter, r *http.Request, q request) {
	p := q.packageID
	if q.kind != "releases" && !h.k.Require(w, r, p.ArchivePath(), api.ActionRead) {
		return
	}
	switch q.kind {
	case "releases":
		if !h.k.RequireFolder(w, r, p.Scope+"/"+p.Name, api.ActionRead) {
			return
		}
		versions, result, err := h.remoteVersions(r, p)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		if len(versions) == 0 {
			h.k.Error(w, r, bad(http.StatusNotFound, "Swift package not found"))
			return
		}
		result, err = remoteJSONResult(result, releaseList(r, p, versions))
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		w.Header().Set("Content-Version", "1")
		h.k.ServeResult(w, r, result)
	case "release":
		info, result, err := h.remoteInfo(r, p)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		h.serveRemoteInfo(w, r, p, info, result)
	case "archive":
		result, err := h.remoteArchive(r, p)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		w.Header().Set("Content-Version", "1")
		w.Header().Set("Content-Type", "application/zip")
		h.k.ServeResult(w, r, result)
	case "manifest":
		result, err := h.remoteManifest(r, p)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		w.Header().Set("Content-Version", "1")
		h.k.ServeResult(w, r, result)
	default:
		h.k.Error(w, r, kernel.ErrNotFound)
	}
}

// remoteVersions lists the releases of p the remote of r lists whose
// archive the caller may read, with the read's result fenced to recheck
// them when it is served. A release whose archive the remote's patterns
// reject stays listed (R3), so the rows take Read permission alone.
func (h handler) remoteVersions(r *http.Request, p swiftfmt.Package) ([]string, source.Result, error) {
	out, result, err := h.remoteReleases(r, p)
	if err != nil {
		return nil, source.Result{}, err
	}
	var versions, paths []string
	for version := range out.Releases {
		p.Version = version
		path := p.ArchivePath()
		if !h.k.Can(r, path, api.ActionRead) {
			continue
		}
		if err := result.CheckPermission(r.Context(), path); errors.Is(err, source.ErrDenied) {
			continue
		} else if err != nil {
			return nil, source.Result{}, fmt.Errorf("swift: release permission: %w", err)
		}
		versions = append(versions, version)
		paths = append(paths, path)
	}
	fence(&result, result, result.CheckPermission, paths)
	return versions, result, nil
}

// serveRemoteInfo serves a remote release's metadata, info, read through
// result.
func (h handler) serveRemoteInfo(
	w http.ResponseWriter,
	r *http.Request,
	p swiftfmt.Package,
	info releaseInfo,
	result source.Result,
) {
	fence(&result, result, result.CheckPermission, []string{p.ArchivePath()})
	result, err := remoteJSONResult(result, info)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	w.Header().Set("Content-Version", "1")
	h.k.ServeResult(w, r, result)
}

// remoteManifest reads p's Package.swift through the remote of r, fenced
// to recheck the caller's Read on the release's archive when it is served.
func (h handler) remoteManifest(r *http.Request, p swiftfmt.Package) (source.Result, error) {
	// Registry manifests are a separate upstream representation and may differ
	// from the default manifest in a release's archive.
	upstream := p.Scope + "/" + p.Name + "/" + p.Version + "/Package.swift"
	cachePath := p.Scope + "/" + p.Name + "/.swift-manifest-" + p.Version
	variant := "swift-manifest-v1"
	external := ""
	if version := r.URL.Query().Get("swift-version"); version != "" {
		cachePath += "-" + version
		// v1 could hold the default manifest under a version's name: it was
		// asked for without the version unless propagateQueryParams was on.
		variant = "swift-manifest-v2:" + version
		var err error
		external, err = upstreamURL(pkgroute.RequestFrom(r).Repo, upstream, "swift-version", version)
		if err != nil {
			return source.Result{}, err
		}
		upstream = ""
	}
	resource := source.Resource{
		Kind:                 source.ResourceKindMetadata,
		Path:                 cachePath,
		UpstreamPath:         upstream,
		ExternalURL:          external,
		Method:               http.MethodGet,
		Accept:               "application/vnd.swift.registry.v1+swift",
		ExpectedContentTypes: []string{"text/x-swift", "text/plain"},
		PermissionFolder:     true,
		PermissionPath:       p.Scope + "/" + p.Name,
		Variant:              variant,
		ValidateMetadata: func(ctx context.Context, reader io.ReadSeeker, size int64, _ source.MetadataResponse) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("swift: manifest validation: %w", err)
			}
			if size <= 0 || size > 1<<20 {
				return remoteInvalid()
			}
			data, err := io.ReadAll(io.LimitReader(reader, 1<<20+1))
			if err != nil || int64(len(data)) != size ||
				!bytes.Contains(data, []byte("import PackageDescription")) {
				return remoteInvalid()
			}
			return nil
		},
	}
	result, err := h.k.Read(r, resource)
	if err != nil {
		return source.Result{}, fmt.Errorf("swift: remote manifest: %w", err)
	}
	result, err = h.metadataStream(r, result, 1<<20)
	if err != nil {
		return source.Result{}, remoteInvalid()
	}
	if result.CheckPermission == nil {
		_ = result.Stream.Body.Close()
		return source.Result{}, remoteInvalid()
	}
	fence(&result, result, result.CheckPermission, []string{p.ArchivePath()})
	result.Stream.MediaType = "text/x-swift"
	return result, nil
}

// upstreamURL is the address of path, a clean relative one, under remote c's
// upstream, with key=value after the queries c configures. The transport
// sends a resource's own query only when propagateQueryParams is on, which is
// about the caller's parameters. One the registry protocol needs goes in the
// address instead, as Puppet's and Chef's do, and so in the cache's identity.
// The transport takes an absolute address as it is, so the configured queries
// and the path's normalization, which it gives a relative one, are applied here.
func upstreamURL(c repo.Config, path, key, value string) (string, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return "", fmt.Errorf("swift: upstream address: %w", source.ErrInvalidRequest)
	}
	join := func(base string) string {
		joined := strings.TrimRight(base, "/") + "/" + path
		if c.DisableURLNormalization != nil && *c.DisableURLNormalization {
			return joined
		}
		for strings.Contains(joined, "//") {
			joined = strings.ReplaceAll(joined, "//", "/")
		}
		return joined
	}
	u.Path = join(u.Path)
	if u.RawPath != "" {
		u.RawPath = join(u.RawPath)
	}
	query := key + "=" + url.QueryEscape(value)
	for _, configured := range []string{c.QueryParams, u.RawQuery} {
		if configured != "" {
			query = configured + "&" + query
		}
	}
	u.RawQuery = query
	return u.String(), nil
}

// withinRegistry refuses an address, a redirect's included, that is not
// beside or below document, an address at the root of an upstream registry.
func withinRegistry(document string) func(context.Context, *url.URL) error {
	return func(_ context.Context, target *url.URL) error {
		base, err := url.Parse(document)
		if err != nil || target.User != nil || remote.Origin(target) != remote.Origin(base) ||
			!strings.HasPrefix(target.Path, base.Path[:strings.LastIndex(base.Path, "/")+1]) {
			return source.ErrDenied
		}
		return nil
	}
}
