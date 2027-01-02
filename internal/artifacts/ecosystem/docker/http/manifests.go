package dockerhttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/downloadadmission"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// tagHeader names, once per tag, the tags a push by digest stored with
// ?tag= (end-7b); subjectHeader the subject of a manifest pushed with one.
const (
	tagHeader     = "OCI-Tag"
	subjectHeader = "OCI-Subject"
)

// registerManifests registers manifest pushes, pulls and deletes (decision
// 0031) when the registry has a blob store, which holds the manifests'
// bytes.
func (g *Registry) registerManifests() {
	if g.uploads == nil {
		return
	}
	g.handle(KindManifest, http.MethodHead, g.getManifest)
	g.handle(KindManifest, http.MethodGet, g.getManifest)
	g.handle(KindManifest, http.MethodPut, g.putManifest)
	g.handle(KindManifest, http.MethodDelete, g.deleteManifest)
}

// getManifest serves HEAD and GET of a manifest by tag or by digest, with
// the media type it was pushed with. A GET goes through the download
// redirect policy as a blob GET does (decision 0029); a HEAD is always
// answered here, since containerd and oras resolve a tag with it and a URL
// signed for GET refuses a HEAD. A GET answers the part Range asks for, and
// both ignore If-Match and If-Unmodified-Since, as a blob does
// (pullRequest). If-None-Match and If-Modified-Since are
// decided as 7.x's download decides them, before the redirect
// (notModified).
func (g *Registry) getManifest(w http.ResponseWriter, r *http.Request, q Request) {
	if err := q.requirePull(r); err != nil {
		g.writeErr(w, r, err)
		return
	}
	if blackedOut(w, q, "manifests") {
		return
	}
	it, err := g.findManifest(r, q)
	if errors.Is(err, kernel.ErrNotFound) {
		g.writeErr(w, r, q.absent(r))
		return
	}
	if refuse(w, err) {
		return
	}
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	if excluded(w, q, it) {
		return
	}
	g.serveManifest(w, r, q, it)
}

func (g *Registry) serveManifest(w http.ResponseWriter, r *http.Request, q Request, it model.Item) {
	// Before the manifest is opened, decided as unchanged or redirected
	// (HOOK-01).
	r, ok := g.gateDownload(w, r, q.Repo, it.FullPath())
	if !ok {
		return
	}
	ctx := r.Context()
	content, _, err := g.blobs.Open(r.Context(), it.Actual.SHA256)
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	defer func() { _ = content.Close() }()
	mediaType, err := g.manifestType(r, it, content)
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	if !accepts(r.Header.Values("Accept"), mediaType) {
		// 7.x answers an OCI manifest the Accept header leaves out with the
		// same body as a missing one (RTFACT-25069).
		Write(w, manifestUnknown(q))
		return
	}
	h := w.Header()
	h.Set("Content-Type", mediaType)
	h.Set(contentDigestHeader, "sha256:"+it.Actual.SHA256)
	h.Set(RegistryHeader, q.Repo.Key)
	// A manifest file carries the headers of any downloaded file, as 7.5.7
	// (RTFACT-23106) and 7.33.12 (RTFACT-27199) answered a local manifest:
	// its checksums, its name, and no-store. A redirect keeps the checksums
	// and the name, as a blob's does, and sends its own Cache-Control.
	pkgroute.SetChecksums(h, it.Actual)
	setFileHeaders(h, q.Repo, it.Name)
	h.Set("Cache-Control", noStore)
	// The ETag is the manifest file's bare SHA-1, as any stored file's is:
	// 7.5.7 answered a local manifest GET with it, equal to X-Checksum-Sha1
	// (RTFACT-23106), and 7.33.12 a HEAD the same way (RTFACT-27199). The
	// conditional request is decided on the request as it was sent, before
	// the redirect, and neither the redirect's own check nor ServeContent,
	// which would read it by Go's rules, sees it (withoutValidators).
	pull := pullRequest(r, true)
	w, r = itemkit.BareETag(w, withoutValidators(pull), it.Actual.SHA1)
	if notModified(w, pull, it) {
		return
	}
	if g.redirectManifest != nil && g.redirectManifest(w, r, q.Repo, it, mediaType) {
		return
	}
	if r.Method == http.MethodGet {
		done, err := downloadadmission.Begin(ctx, g.store, q.Repo, it)
		if err != nil {
			g.writeErr(w, r, err)
			return
		}
		defer done()
	}
	http.ServeContent(&pkgroute.RangeRefusalWriter{ResponseWriter: w}, r, "", it.Modified, content)
}

// findManifest finds the manifest a read names: by tag, the manifest in
// the tag folder; by digest, the manifest with that SHA-256 in any of the
// image's own folders that the caller may read (readableCopy). A reference that is no valid tag or digest, a
// reserved name and a digest under another algorithm are not found.
func (g *Registry) findManifest(r *http.Request, q Request) (model.Item, error) {
	ctx := r.Context()
	if strings.Contains(q.Reference, ":") {
		hex, ok := layout.SHA256Hex(q.Reference)
		if !ok {
			return model.Item{}, kernel.ErrNotFound
		}
		it, err := layout.FindManifest(ctx, g.store.Items(), q.Repo.Key, q.Name, hex)
		if err != nil {
			return model.Item{}, err //nolint:wrapcheck // the layout names itself
		}
		return q.readableCopy(ctx, it, func() ([]model.Item, error) {
			return layout.FindManifests(ctx, g.store.Items(), q.Repo.Key, q.Name, hex)
		})
	}
	if !layout.ValidTag(q.Reference) || layout.ReservedTag(q.Reference) {
		return model.Item{}, kernel.ErrNotFound
	}
	for _, file := range []string{layout.ManifestFile, layout.ListManifestFile} {
		it, err := g.store.Items().Get(ctx, q.Repo.Key, false,
			q.Name+"/"+q.Reference+"/"+file)
		if !errors.Is(err, kernel.ErrNotFound) {
			return it, err //nolint:wrapcheck // store errors name themselves
		}
	}
	return model.Item{}, kernel.ErrNotFound
}

// manifestType is the media type a manifest is served with: the one it was
// pushed with, kept as a property. A manifest.json deployed through the
// REST API has none, so its own mediaType names it, or failing that the
// file name does.
func (g *Registry) manifestType(
	r *http.Request,
	it model.Item,
	content io.ReadSeeker,
) (string, error) {
	props, err := g.store.Items().Properties(r.Context(), it.ID)
	if err != nil {
		return "", err //nolint:wrapcheck // store errors name themselves
	}
	if v := props[layout.ManifestTypeProperty]; len(v) > 0 {
		return v[0], nil
	}
	var body struct {
		MediaType string `json:"mediaType"` //nolint:tagliatelle // the OCI specification's name
	}
	_ = json.NewDecoder(io.LimitReader(content, layout.MaxManifestSize)).Decode(&body)
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		return "", err //nolint:wrapcheck // the blob store's own error
	}
	switch {
	case body.MediaType != "":
		return body.MediaType, nil
	case it.Name == layout.ListManifestFile:
		return layout.MediaTypeOCIIndex, nil
	default:
		return layout.MediaTypeOCIManifest, nil
	}
}

// accepts reports whether a client sending accept may be answered with a
// manifest of mediaType. Clients list every manifest type they read, so
// one that lists manifest types but not this one cannot read it, and is
// told the manifest is unknown, as the reference registry does. A client
// that lists none, or a wildcard, takes what is stored.
func accepts(accept []string, mediaType string) bool {
	listed := false
	for _, header := range accept {
		for v := range strings.SplitSeq(header, ",") {
			t, _, err := mime.ParseMediaType(strings.TrimSpace(v))
			if err != nil {
				continue
			}
			switch {
			case t == mediaType || t == "*/*" || t == "application/*":
				return true
			case slices.Contains(manifestTypes, t):
				listed = true
			}
		}
	}
	return !listed
}

// manifestTypes are the media types the registry stores manifests as.
var manifestTypes = []string{
	layout.MediaTypeOCIManifest, layout.MediaTypeOCIIndex,
	layout.MediaTypeDockerManifest, layout.MediaTypeDockerList,
}

// putManifest serves PUT of an image manifest, image index or manifest
// list by tag or by digest, with ?tag= for more tags on a push by digest
// (end-7b). It answers 201 with the manifest's digest and location, and
// its subject when it has one.
func (g *Registry) putManifest(w http.ResponseWriter, r *http.Request, q Request) {
	if err := q.Require(r, q.Name+"/", api.ActionWrite); err != nil {
		Write(w, err)
		return
	}
	byDigest, err := pushReference(q.Reference)
	if err != nil {
		Write(w, err)
		return
	}
	body, err := readManifest(r)
	if err != nil {
		Write(w, err)
		return
	}
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])
	if byDigest && q.Reference != "sha256:"+hexSum {
		Write(w, Errorf(http.StatusBadRequest, CodeDigestInvalid,
			"the manifest's digest is sha256:%s, not %s", hexSum, q.Reference))
		return
	}
	m, err := layout.ParseManifest(r.Header.Get("Content-Type"), body, hexSum)
	if err != nil {
		Write(w, manifestInvalidf("%s", manifestMessage(err)))
		return
	}
	folders := []string{q.Reference}
	var tags []string
	if byDigest {
		if tags, err = extraTags(r); err != nil {
			Write(w, err)
			return
		}
		folders = append([]string{layout.DigestFolder(hexSum)}, tags...)
	}
	d, _ := api.DeciderFrom(r.Context())
	if err := q.pushReads(d, m, folders[0]); err != nil {
		Write(w, err)
		return
	}
	o := g.owner(r, q)
	for _, f := range overwritten(m, folders, hexSum) {
		needed, err := g.needsDelete(r.Context(), o, folders, f)
		if err == nil && needed {
			// Strict Tag Overwrite (DV-035), asked where a delete of the tag
			// is (requireDelete).
			for _, path := range registry.FolderPaths(q.Name, f.Tag) {
				if err = q.Require(r, path, api.ActionDelete); err != nil {
					break
				}
			}
		}
		if err != nil {
			g.writeErr(w, r, err)
			return
		}
	}
	if q.virtualRepo != nil {
		if err = g.syncVirtual(r, q, m, map[string]bool{}, 0); err != nil {
			g.manifestErr(w, r, q, err)
			return
		}
	}
	err = g.uploads.PutManifest(r.Context(), registry.Push{
		Owner: o, Manifest: m, Body: body, Folders: folders,
		CheckCurrent: func(ctx context.Context) error {
			if g.currentAccess != nil {
				_, d, err := g.currentAccess(ctx)
				if err != nil {
					return err
				}
				if err := q.pushReads(d, m, folders[0]); err != nil {
					return err
				}
			}
			for _, f := range overwritten(m, folders, hexSum) {
				needed, err := g.needsDelete(ctx, o, folders, f)
				if err != nil {
					return fmt.Errorf("read current tag replacement: %w", err)
				}
				if !needed || o.CheckCurrent == nil {
					continue
				}
				for _, path := range registry.FolderPaths(q.Name, f.Tag) {
					if err := o.CheckCurrent(ctx, path, api.ActionDelete); err != nil {
						return fmt.Errorf("current tag overwrite authority: %w", err)
					}
				}
			}
			return nil
		},
	})
	if err != nil {
		g.manifestErr(w, r, q, err)
		return
	}
	h := w.Header()
	h.Set("Location", location(r, q, "manifests", "sha256:"+hexSum))
	h.Set(contentDigestHeader, "sha256:"+hexSum)
	if m.Subject != nil {
		// Tells the client the registry tracks referrers itself, so it
		// keeps no referrers tag of its own (end-7; Artifactory 7.90.5,
		// SaaS 7.90.1).
		h.Set(subjectHeader, m.Subject.Digest)
	}
	for _, t := range tags {
		h.Add(tagHeader, t)
	}
	h.Set("Content-Length", "0")
	w.WriteHeader(http.StatusCreated)
}

// pushReads refuses a manifest push by a caller d gives no Read on the
// image. JFrog 7.184.0 accepts such a caller's blob uploads and fails at the
// manifest, whose blobs it copies to the tag's folder as the caller, so the
// answer names the first of them. An index, which has no blobs, is refused
// by the first manifest it lists [I]. The permission alone is asked, not a
// registry token's grant: a client may ask for a token with push only.
func (q Request) pushReads(d api.Decider, m layout.Manifest, folder string) error {
	if d == nil || d.Allows(api.ResourceArtifact, port.Target(q.Repo), q.Name+"/", api.ActionRead) {
		return nil
	}
	digest := m.Digest
	for _, listed := range append(m.BlobDescriptors(), m.Manifests...) {
		if hex, ok := layout.SHA256Hex(listed.Digest); ok {
			digest = hex
			break
		}
	}
	return manifestInvalidf("Failed to copy blob %s to %s/%s/sha256__%s", digest, q.Name, folder, digest)
}

// overwritten lists every folder a push of m, whose SHA-256 is hex, writes
// with the manifest it writes there: each of folders, and for a list each
// descriptive platform tag it adds below a tag (registry.PlatformTags), so
// that replacing any of them needs Delete (Registry.needsDelete).
func overwritten(m layout.Manifest, folders []string, hex string) []registry.PlatformTag {
	out := make([]registry.PlatformTag, 0, len(folders))
	for _, f := range folders {
		out = append(out, registry.PlatformTag{Tag: f, Hex: hex})
	}
	for _, f := range folders {
		for _, pt := range registry.PlatformTags(m, f) {
			if !slices.Contains(folders, pt.Tag) {
				out = append(out, pt)
			}
		}
	}
	return out
}

// needsDelete reports whether a push that names folders needs Delete for f,
// one of the folders it writes. A descriptive tag the push does not name is
// left as it is when it holds its platform already, so it needs Delete only
// when it is replaced; 7.184.0's rule for a repeated push is captured for
// the tag a push names alone [I].
func (g *Registry) needsDelete(
	ctx context.Context, o registry.Owner, folders []string, f registry.PlatformTag,
) (bool, error) {
	ask := g.uploads.Replaces
	if slices.Contains(folders, f.Tag) {
		ask = g.uploads.PushNeedsDelete
	}
	needed, err := ask(ctx, o, f.Tag, f.Hex)
	if err != nil {
		return false, fmt.Errorf("tag overwrite: %w", err)
	}
	return needed, nil
}

// pushReference checks the reference a push names and reports whether it
// is a digest. A reference that is neither a valid tag nor a valid digest
// answers MANIFEST_INVALID; a tag that would collide with the layout's own
// folders TAG_INVALID; a digest under another algorithm than sha256, which
// the registry cannot verify, DIGEST_INVALID.
func pushReference(ref string) (bool, error) {
	if strings.Contains(ref, ":") {
		if !layout.ValidDigest(ref) {
			return false, manifestInvalidf("invalid manifest reference %q", ref)
		}
		if _, ok := layout.SHA256Hex(ref); !ok {
			return false, Errorf(http.StatusBadRequest, CodeDigestInvalid,
				"unsupported digest %q: only sha256 is supported", ref)
		}
		return true, nil
	}
	return false, checkTag(ref)
}

// checkTag refuses a tag outside the grammar with MANIFEST_INVALID and a
// reserved one with TAG_INVALID.
func checkTag(tag string) error {
	switch {
	case !layout.ValidTag(tag):
		return manifestInvalidf("invalid tag %q", tag)
	case layout.ReservedTag(tag):
		return Errorf(http.StatusBadRequest, CodeTagInvalid,
			"%q names a folder the registry keeps for itself and cannot be a tag", tag)
	default:
		return nil
	}
}

// extraTags are the distinct tags ?tag= names on a push by digest.
func extraTags(r *http.Request) ([]string, error) {
	var tags []string
	for _, t := range r.URL.Query()["tag"] {
		if err := checkTag(t); err != nil {
			return nil, err
		}
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	return tags, nil
}

// readManifest reads a pushed manifest, refusing one over the size limit
// with 413 SIZE_INVALID before or while reading it.
func readManifest(r *http.Request) ([]byte, error) {
	tooLarge := Errorf(http.StatusRequestEntityTooLarge, CodeSizeInvalid,
		"a manifest may hold at most %d bytes", layout.MaxManifestSize)
	if r.ContentLength > layout.MaxManifestSize {
		return nil, tooLarge
	}
	middleware.ContentBody(r)
	body, err := io.ReadAll(io.LimitReader(r.Body, layout.MaxManifestSize+1))
	if err != nil {
		return nil, manifestInvalidf("the manifest could not be read")
	}
	if len(body) > layout.MaxManifestSize {
		return nil, tooLarge
	}
	return body, nil
}

// manifestMessage is the part of a refusal from the layout a client reads.
func manifestMessage(err error) string {
	msg := err.Error()
	if _, after, ok := strings.Cut(msg, layout.ErrManifestInvalid.Error()+": "); ok {
		return after
	}
	return msg
}

// manifestErr answers what storing a manifest refused: one
// MANIFEST_BLOB_UNKNOWN for each blob, or each manifest an index lists, that
// the image does not hold, and one MANIFEST_INVALID for each descriptor
// whose size is not the stored content's.
func (g *Registry) manifestErr(w http.ResponseWriter, r *http.Request, q Request, err error) {
	var unknown *registry.BlobsUnknownError
	var sizes *registry.SizeMismatchError
	switch {
	case errors.As(err, &sizes):
		errs := make([]*apierror.Error, 0, len(sizes.Mismatches))
		for _, m := range sizes.Mismatches {
			errs = append(errs, manifestInvalidf(
				"descriptor %s declares %d bytes, but the stored content has %d",
				m.Digest, m.Declared, m.Stored))
		}
		WriteAll(w, http.StatusBadRequest, errs...)
	case errors.As(err, &unknown):
		errs := make([]*apierror.Error, 0, len(unknown.Digests))
		for _, d := range unknown.Digests {
			errs = append(errs, &apierror.Error{
				Code: CodeManifestBlobUnknown, Message: "blob unknown to registry", Detail: d,
			})
		}
		WriteAll(w, http.StatusBadRequest, errs...)
	case errors.Is(err, layout.ErrManifestInvalid):
		Write(w, manifestInvalidf("%s", manifestMessage(err)))
	case errors.Is(err, item.ErrConflict):
		Write(w, Errorf(http.StatusBadRequest, CodeNameInvalid,
			"%s cannot hold an image: a file is in the way", q.Name))
	default:
		g.writeErr(w, r, err)
	}
}
