package dockerhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func (g *Registry) serveRemote(w http.ResponseWriter, r *http.Request, q Request) {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		(q.Kind != KindManifest && q.Kind != KindBlob && q.Kind != KindTags && q.Kind != KindReferrers && q.Kind != KindCatalog) {
		Write(
			w,
			Errorf(
				http.StatusMethodNotAllowed,
				CodeUnsupported,
				"remote registries support content reads only",
			),
		)
		return
	}
	if q.Kind == KindCatalog {
		g.catalog(w, r, q)
		return
	}
	require := q.requireImage
	if q.Kind == KindManifest || q.Kind == KindBlob {
		require = q.requirePull
	}
	if err := require(r); err != nil {
		if q.Kind == KindTags && permissionRefused(err) {
			err = nameUnknown(q)
		}
		g.writeErr(w, r, err)
		return
	}
	holder := ""
	if _, digest := layout.SHA256Hex(q.Reference); digest && q.Kind != KindReferrers {
		d, _ := accessapi.DeciderFrom(r.Context())
		var ok bool
		var err error
		if holder, ok, err = g.remoteHolder(r.Context(), q, d); err == nil && !ok {
			err = q.absent(r)
		}
		if err != nil {
			g.writeErr(w, r, err)
			return
		}
	}
	result, err := g.readRegistry(r, q, holder, false)
	if err != nil {
		g.remoteError(w, r, q, err)
		return
	}
	g.serveRemoteResult(w, r, q, result)
}

// readRegistry reads q from its remote repository, or from its cache alone
// with cached set. holder is the manifest whose Read admits a digest the
// caller may not read at its own path (remoteHolder), empty for any other read.
func (g *Registry) readRegistry(r *http.Request, q Request, holder string, cached bool) (source.Result, error) {
	op := map[Kind]string{KindManifest: "manifests", KindBlob: "blobs", KindTags: "tags", KindReferrers: "referrers"}[q.Kind]
	ref := q.Reference
	if q.Kind == KindTags {
		ref = "list"
	}
	resource, err := layout.RegistryResource(q.Name, op, ref)
	if q.Kind == KindCatalog {
		resource, err = layout.RegistryCatalogResource(), nil
	}
	if err != nil {
		return source.Result{}, Errorf(http.StatusBadRequest, CodeNameInvalid, "invalid registry reference")
	}
	resource.HolderPath = holder
	p, _ := kernel.FromContext(r.Context())
	d, _ := accessapi.DeciderFrom(r.Context())
	result, err := g.sources.Read(
		r.Context(),
		source.Request{
			Repo:      q.Repo,
			Subject:   accessapi.SubjectOf(p),
			Access:    d,
			Resource:  resource,
			Project:   q.Repo.ProjectKey,
			CacheOnly: cached,
		},
	)
	if err != nil {
		return result, fmt.Errorf("registry source read: %w", err)
	}
	return result, nil
}

//nolint:contextcheck // the download gates return r with values added to r.Context(), so its context is inherited
func (g *Registry) serveRemoteResult(w http.ResponseWriter, r *http.Request, q Request, result source.Result) {
	stream, err := g.remoteStream(r, result)
	if err != nil {
		g.remoteError(w, r, q, err)
		return
	}
	defer stream.Body.Close()
	if result.Revalidate != nil {
		if err = result.Revalidate(r.Context()); err != nil {
			g.remoteError(w, r, q, err)
			return
		}
	}
	if q.Kind == KindTags || q.Kind == KindReferrers {
		g.remoteListing(w, r, q, result, stream)
		return
	}
	if q.Kind == KindManifest && !accepts(r.Header.Values("Accept"), stream.MediaType) {
		Write(w, manifestUnknown(q))
		return
	}
	// The upstream or the cache has answered; nothing of it is sent before
	// the download gates (HOOK-01).
	r, ok := g.gateDownload(w, r, q.Repo, remoteItemPath(q, result))
	if !ok {
		return
	}
	digest := "sha256:" + stream.Checksums.SHA256
	w.Header().Set(contentDigestHeader, digest)
	out, req := w, pullRequest(r, q.Kind == KindBlob)
	if q.Kind == KindBlob {
		stream.MediaType = "application/octet-stream"
		// A remote blob is named as a local one is, and carries no
		// X-Artifactory-Docker-Registry: 7.55.8 answered a remote blob GET
		// with the name and without that header (RTFACT-29977), as 7.71.4
		// answered a blob GET (RTFACT-30157).
		setFileHeaders(w.Header(), q.Repo, layout.BlobFile(stream.Checksums.SHA256))
		// A remote blob's ETag is its bare SHA-1, equal to X-Checksum-Sha1,
		// as 7.55.8 answered a remote blob GET (RTFACT-29977) and as a
		// local blob's GET answers through ServeFile. The stream's
		// checksums are always computed from the bytes, so the SHA-1 is
		// there on a first fetch too.
		out, req = itemkit.BareETag(w, req, stream.Checksums.SHA1)
		stream.ETag = `"` + stream.Checksums.SHA1 + `"`
	} else {
		w.Header().Set(RegistryHeader, q.Repo.Key)
		// A remote manifest carries a local one's file headers. 6.11.3 sent
		// its checksums (RTFACT-19842); no capture shows the rest of a
		// remote one's headers [I].
		setFileHeaders(w.Header(), q.Repo, manifestFileFor(stream.MediaType))
		w.Header().Set("Cache-Control", noStore)
		// A remote manifest keeps its digest as ETag. 7.x sends a local
		// manifest's SHA-1 (manifests.go), but no capture shows a remote
		// one's [I].
		w.Header().Set("ETag", `"`+digest+`"`)
		stream.ETag = `"` + digest + `"`
	}
	tracked := &remoteWriter{ResponseWriter: out}
	if err = pkgroute.ServeStream(tracked, req, stream); err != nil {
		panic(http.ErrAbortHandler)
	}
	if result.Used != nil && r.Method == http.MethodGet &&
		(tracked.status == 200 || tracked.status == 206) {
		_ = result.Used(r.Context())
	}
}

func (g *Registry) remoteStream(r *http.Request, result source.Result) (*source.Stream, error) {
	if result.Stream != nil {
		return result.Stream, nil
	}
	it := result.Item
	body, _, err := g.blobs.Open(r.Context(), it.Actual.SHA256)
	if err != nil {
		return nil, fmt.Errorf("open registry cache: %w", err)
	}
	typeName := "application/octet-stream"
	if it.Name == layout.ManifestFile || it.Name == layout.ListManifestFile {
		typeName, err = g.manifestType(r, *it, body)
		if err != nil {
			_ = body.Close()
			return nil, err
		}
	}
	return &source.Stream{
		Body:   body,
		Status: http.StatusOK,
		Representation: source.Representation{
			Checksums: it.Actual,
			Size:      it.Size,
			MediaType: typeName,
			Modified:  it.Modified,
		},
	}, nil
}

func (g *Registry) remoteListing(
	w http.ResponseWriter,
	r *http.Request,
	q Request,
	result source.Result,
	stream *source.Stream,
) {
	var body []byte
	var paths []string
	header := make(http.Header)
	if q.Kind == KindTags {
		tags, ok := g.remoteTagList(stream)
		if !ok {
			g.remoteError(w, r, q, source.ErrInvalidResult)
			return
		}
		d, _ := accessapi.DeciderFrom(r.Context())
		if !readsRemoteTag(d, q.Repo, q.Name, tags) {
			Write(w, nameUnknown(q))
			return
		}
		page, link := remoteTagsPage(r, tags, func(ctx context.Context, tag string) bool {
			return result.CheckRead == nil ||
				result.CheckRead(ctx, q.Name+"/"+tag+"/"+layout.ManifestFile) == nil
		})
		if link != "" {
			header.Set("Link", link)
		}
		for _, tag := range page {
			paths = append(paths, q.Name+"/"+tag+"/"+layout.ManifestFile)
		}
		body, _ = json.Marshal(map[string]any{"name": q.addressed(), "tags": page})
		header.Set("Content-Type", "application/json")
	} else {
		var listing referrersIndex
		if err := json.NewDecoder(io.LimitReader(stream.Body, layout.MaxManifestSize)).
			Decode(&listing); err != nil {
			g.remoteError(w, r, q, source.ErrInvalidResult)
			return
		}
		kept := make([]layout.Descriptor, 0, len(listing.Manifests))
		filter := r.URL.Query().Get("artifactType")
		for _, d := range listing.Manifests {
			h, _ := layout.SHA256Hex(d.Digest)
			if (filter == "" || d.ArtifactType == filter) &&
				(result.CheckRead == nil || result.CheckRead(r.Context(), q.Name+"/"+layout.DigestFolder(h)+"/"+layout.ManifestFile) == nil) {
				kept = append(kept, d)
				paths = append(paths, q.Name+"/"+layout.DigestFolder(h)+"/"+layout.ManifestFile)
			}
		}
		listing.Manifests = kept
		body, _ = json.Marshal(listing)
		header.Set("Content-Type", layout.MediaTypeOCIIndex)
		if filter != "" {
			header.Set(filtersHeader, "artifactType")
		}
	}
	if result.Revalidate != nil {
		if err := result.Revalidate(r.Context()); err != nil {
			g.remoteError(w, r, q, err)
			return
		}
	}
	for _, path := range paths {
		if result.CheckRead != nil {
			if err := result.CheckRead(r.Context(), path); err != nil {
				g.remoteError(w, r, q, err)
				return
			}
		}
	}
	for key, values := range header {
		w.Header()[key] = values
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if _, err := w.Write(body); err == nil && result.Used != nil {
		_ = result.Used(r.Context())
	}
}

func (g *Registry) remoteError(w http.ResponseWriter, r *http.Request, q Request, err error) {
	// The remote repository's own blackout or patterns, which the source
	// boundary checks before any upstream request, answer as a local
	// repository's refusal does (refuse), for its tags and referrers too.
	if refuse(w, err) {
		return
	}
	var denied *source.CacheFillDenied
	if errors.As(err, &denied) && (q.Kind == KindManifest || q.Kind == KindBlob) {
		// JFrog 7.184.0 tells a caller who may read the remote but not fill
		// its cache which right is missing. The path is where 7.x keeps the
		// file, as refuse names it. A tag or referrers listing is no
		// stored file and keeps its miss [I]. An anonymous caller gets the
		// 403 too, as it does for want of Read (refuse) [I].
		at := source.CacheFillDenied{User: denied.User, Repo: denied.Repo, Path: q.storagePath()}
		g.writeErr(w, r, Errorf(http.StatusForbidden, CodeDenied,
			"%s", "Rejected artifact download request: "+at.Message()))
		return
	}
	if errors.Is(err, kernel.ErrNotFound) {
		switch q.Kind {
		case KindBlob:
			Write(w, blobUnknown(q.Reference))
		case KindManifest:
			Write(w, manifestUnknown(q))
		default:
			Write(w, nameUnknown(q))
		}
		return
	}
	p, _ := kernel.FromContext(r.Context())
	answer := pkgroute.SourceError(err, p.Anonymous || p.Name == "")
	if retrievalFailed(err) {
		// The remote's failure to fetch, unlike the caller's refusal, answers
		// in Artifactory's envelope under no registry code, keeping its
		// status, message and Retry-After. docker pull printed "unknown:
		// Invalid username/password configured for Remote Docker repository:
		// ..." when 7.x's upstream refused its credentials (a KB article of
		// 2022, and RTFACT-30467, filed in 2024), and the client prints
		// unknown only for a code it does not know or for none, as with the
		// download policy's refusal (refuse). The 403, 429 and 5xx follow
		// the 401 [I].
		//
		// A relayed 401 carries 7.x's message for an upstream that refuses
		// the remote's credentials, which names the remote. 7.x appends ":
		// Error in getting information for '<path>'" and its Java exception
		// (RTFACT-30467), which are left out [I]. JFrog's AI Catalog
		// troubleshooting gives the same message when the remote's key is
		// missing, so it does not depend on credentials being configured. The
		// error is copied: SourceError's errors may be shared.
		var upstream *source.HTTPError
		var e *apierror.Error
		if errors.As(err, &upstream) && upstream.Status == http.StatusUnauthorized &&
			errors.As(answer, &e) {
			refused := *e
			refused.Message = "Invalid username/password configured for Remote Docker repository: " +
				q.Repo.Key
			answer = &refused
			w.Header().Set("WWW-Authenticate", g.upstreamChallenge(r))
		}
		apierror.Write(w, apierror.ProfileArtifactory, answer)
		return
	}
	if errors.Is(err, source.ErrDenied) {
		// The source boundary found the caller's permission gone during the
		// fetch, which Require would have refused before it.
		g.writeErr(w, r, q.refuse(r.Method, p))
		return
	}
	g.writeErr(w, r, answer)
}

// retrievalFailed reports whether err, which SourceError maps, is the remote
// failing to fetch what was asked: its upstream's answer, which the source
// boundary relays only for a 401, 403, 429 or 5xx, no usable answer, none in
// time, a configuration change during the fetch, or a fetch cut short. The
// caller's own refusal (source.ErrDenied), an invalid source request and an
// unsupported operation keep their registry codes. The checks run in
// SourceError's order, so an error that matches two of them is classed by
// the answer it gets.
func retrievalFailed(err error) bool {
	if errors.As(err, new(*source.HTTPError)) {
		return true
	}
	if errors.Is(err, source.ErrDenied) || errors.Is(err, source.ErrInvalidRequest) ||
		errors.Is(err, source.ErrUnsupported) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, source.ErrSuperseded) ||
		errors.Is(err, source.ErrUnavailable) || errors.Is(err, source.ErrInvalidResult) ||
		errors.Is(err, context.Canceled)
}

type remoteWriter struct {
	http.ResponseWriter
	status int
}

func (w *remoteWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *remoteWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, fmt.Errorf("write registry response: %w", err)
	}
	return n, nil
}
func (w *remoteWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
