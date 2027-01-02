package swifthttp

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/downloadadmission"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

type release struct {
	URL string `json:"url,omitempty"`
}

type releases struct {
	Releases map[string]release `json:"releases"`
}

type resource struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Checksum string `json:"checksum"`
}

type releaseInfo struct {
	ID          string         `json:"id"`
	Version     string         `json:"version"`
	Resources   []resource     `json:"resources"`
	Metadata    map[string]any `json:"metadata"`
	PublishedAt string         `json:"publishedAt,omitempty"` //nolint:tagliatelle // Swift registry wire field
}

func (h handler) localRead(w http.ResponseWriter, r *http.Request, q request) {
	if q.kind == "releases" {
		h.localReleases(w, r, q.packageID)
		return
	}
	p := q.packageID
	path := p.ArchivePath()
	if !h.k.Require(w, r, path, api.ActionRead) {
		return
	}
	f, err := h.localArchive(r, q.kind, path)
	switch {
	case pkgroute.IsRefusal(err):
		// The policy's own 404 says why the archive is refused
		// (RTDEV-47144, R6), and no archive header is set first (R7).
		h.k.Error(w, r, err)
		return
	case errors.Is(err, kernel.ErrNotFound), err == nil && f.Item.Folder:
		h.k.Error(w, r, bad(http.StatusNotFound, "Swift release not found"))
		return
	case err != nil:
		h.k.Error(w, r, err)
		return
	}
	switch q.kind {
	case "release":
		h.localReleaseInfo(w, r, p, f.Item)
	case "manifest":
		h.localManifest(w, r, p, f.Item)
	case "archive":
		archiveHeaders(w, p, f.Item)
		h.k.ServeFound(w, r, f)
	default:
		h.k.Error(w, r, bad(http.StatusNotFound, "Swift resource not found"))
	}
}

// localArchive finds the release's archive at path for a request of kind.
// The archive's download is refused by the download policy. Release
// metadata and Package.swift, which 7.x answers from documents of its own
// (RTFACT-29202), are refused by the blackout alone, at the requested path,
// before anything is computed (R2a): no source shows the archive's
// patterns refusing them, so they answer as main did when the patterns
// reject only the archive (R3).
func (h handler) localArchive(r *http.Request, kind, path string) (pkgroute.Found, error) {
	var f pkgroute.Found
	var err error
	if kind == "archive" {
		f, err = h.k.DownloadItem(r, path)
	} else if err = h.k.CheckBlackedOut(r, pkgroute.RequestFrom(r).Rest); err == nil {
		f, err = h.k.StoredItem(r, path)
	}
	if err != nil {
		return pkgroute.Found{}, fmt.Errorf("swift: release archive: %w", err)
	}
	return f, nil
}

func (h handler) localReleases(w http.ResponseWriter, r *http.Request, p swiftfmt.Package) {
	folder := p.Scope + "/" + p.Name
	if !h.k.RequireFolder(w, r, folder, api.ActionRead) {
		return
	}
	// 7.x answers the list from a stored Releases.json (RTFACT-29202),
	// which a blacked-out repository does not serve, so the blackout
	// refuses it before the index is read (R2a); patterns that
	// reject one release's archive leave the release listed (R3).
	if err := h.k.CheckBlackedOut(r, folder); err != nil {
		h.k.Error(w, r, err)
		return
	}
	versions, err := h.localVersions(r, p)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		h.k.Error(w, r, err)
		return
	}
	if len(versions) == 0 {
		h.k.Error(w, r, bad(http.StatusNotFound, "Swift package not found"))
		return
	}
	writeJSON(w, r, releaseList(r, p, versions))
}

// localVersions lists the releases of p the repository of r holds whose
// archive the caller may read: kernel.ErrNotFound when it holds no
// package p.
func (h handler) localVersions(r *http.Request, p swiftfmt.Package) ([]string, error) {
	c := pkgroute.RequestFrom(r).Repo
	pkg, err := h.k.DB().Packages().Find(r.Context(), c.Key, p.ID())
	if err != nil {
		return nil, fmt.Errorf("swift: find package: %w", err)
	}
	versions, err := h.k.DB().Packages().Versions(r.Context(), pkg.ID)
	if err != nil {
		return nil, fmt.Errorf("swift: list versions: %w", err)
	}
	var out []string
	for _, v := range versions {
		p.Version = v.Version
		if !swiftfmt.ValidVersion(v.Version) || !h.k.Can(r, p.ArchivePath(), api.ActionRead) {
			continue
		}
		it, err := h.k.DB().Items().Get(r.Context(), c.Key, false, p.ArchivePath())
		if errors.Is(err, kernel.ErrNotFound) || err == nil && it.Folder {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("swift: release archive: %w", err)
		}
		out = append(out, v.Version)
	}
	return out, nil
}

// releaseList is the registry's release list of p's versions, each at its
// URL under the repository the client asked (releaseURL).
func releaseList(r *http.Request, p swiftfmt.Package, versions []string) releases {
	out := releases{Releases: make(map[string]release, len(versions))}
	for _, v := range versions {
		p.Version = v
		out.Releases[v] = release{URL: releaseURL(r, p)}
	}
	return out
}

func (h handler) localReleaseInfo(
	w http.ResponseWriter,
	r *http.Request,
	p swiftfmt.Package,
	it model.Item,
) {
	metadata := map[string]any{}
	props, err := h.k.DB().Items().Properties(r.Context(), it.ID)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	if value := props[swiftfmt.MetadataProperty]; len(value) == 1 {
		// Metadata stored before its length was bounded may be cut, and a
		// client can set the property. Neither keeps the version from
		// resolving: its archive and checksum are right (#2901) [I].
		if err := json.Unmarshal([]byte(value[0]), &metadata); err != nil || metadata == nil {
			metadata = map[string]any{}
		}
	}
	writeJSON(w, r, releaseInfo{
		ID:      p.ID(),
		Version: p.Version,
		Resources: []resource{
			{Name: "source-archive", Type: "application/zip", Checksum: it.Actual.SHA256},
		},
		Metadata:    metadata,
		PublishedAt: it.Created.UTC().Format(time.RFC3339),
	})
}

func (h handler) localManifest(
	w http.ResponseWriter,
	r *http.Request,
	p swiftfmt.Package,
	it model.Item,
) {
	wanted := "Package.swift"
	if values, ok := r.URL.Query()["swift-version"]; ok && len(values) == 1 {
		if !validToolsVersion(values[0]) {
			h.k.Error(w, r, bad(http.StatusBadRequest, "invalid swift-version"))
			return
		}
		wanted = "Package@swift-" + values[0] + ".swift"
	} else if r.URL.RawQuery != "" {
		h.k.Error(w, r, bad(http.StatusBadRequest, "invalid Swift manifest query"))
		return
	}
	rc, _, err := h.k.Blobs().Open(r.Context(), it.Actual.SHA256)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	a, inspectErr := swiftfmt.InspectArchive(r.Context(), rc, it.Size)
	_ = rc.Close()
	if inspectErr != nil {
		h.k.Error(w, r, fmt.Errorf("swift: stored archive: %w", inspectErr))
		return
	}
	data := a.Manifests[wanted]
	if data == nil && wanted != "Package.swift" {
		w.Header().Set("Content-Version", "1")
		w.Header().Set("Location", releaseURL(r, p)+"/Package.swift")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	base := releaseURL(r, p) + "/Package.swift"
	var links []string
	for name, version := range a.Tools {
		if name == "Package.swift" {
			continue
		}
		requested := strings.TrimSuffix(strings.TrimPrefix(name, "Package@swift-"), ".swift")
		links = append(
			links,
			fmt.Sprintf(
				`<%s?swift-version=%s>; rel="alternate"; filename="%s"; swift-tools-version="%s"`,
				base,
				requested,
				name,
				version,
			),
		)
	}
	sort.Strings(links)
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	w.Header().Set("Content-Version", "1")
	w.Header().Set("Content-Type", "text/x-swift")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, wanted))
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodGet {
		configuration, err := h.k.DB().Repos().Get(r.Context(), it.RepoKey)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		done, err := downloadadmission.Begin(r.Context(), h.k.DB(), configuration, it)
		if err != nil {
			h.k.Error(w, r, err)
			return
		}
		defer done()
	}
	itemkit.ServeContent(w, r, wanted, it.Created, bytes.NewReader(data))
}

func validToolsVersion(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func archiveHeaders(w http.ResponseWriter, p swiftfmt.Package, it model.Item) {
	w.Header().Set("Content-Version", "1")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().
		Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.zip"`, p.Name, p.Version))
	w.Header().Set("Cache-Control", "private, no-store")
	if sha, err := hex.DecodeString(it.Actual.SHA256); err == nil {
		w.Header().Set("Digest", "sha-256="+base64.StdEncoding.EncodeToString(sha))
	}
}

func releaseURL(r *http.Request, p swiftfmt.Package) string {
	path := "/artifactory/api/swift/" + responseKey(
		r,
	) + "/" + p.Scope + "/" + p.Name + "/" + p.Version
	return baseurl.From(r.Context()) + path
}

func responseKey(r *http.Request) string {
	rel := strings.TrimPrefix(r.URL.EscapedPath(), "/artifactory/api/swift/")
	key, _, _ := strings.Cut(rel, "/")
	return key
}

func writeJSON(w http.ResponseWriter, r *http.Request, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Version", "1")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
