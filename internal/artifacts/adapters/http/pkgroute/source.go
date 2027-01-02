package pkgroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Remote opts one protocol into the common source boundary. It is never
// installed by default; each adapter must first support remote metadata and
// transient results. Docker keeps its separate routing seam.
type Remote struct {
	Service interface {
		Read(context.Context, source.Request) (source.Result, error)
	}
}

// Item cannot represent transient content. A protocol using Remote must consume
// Read instead of assuming that every successful download has a stored item.
func (Remote) Item(context.Context, Store, repo.Config, string) (Found, error) {
	return Found{}, source.ErrUnsupported
}

// Read resolves artifact, metadata or version content through the common policy.
// A native adapter supplies its normalized resource and escaped upstream path;
// caller credentials are never copied into that resource.
func (s Remote) Read(
	r *http.Request,
	c repo.Config,
	resource source.Resource,
) (source.Result, error) {
	if s.Service == nil {
		return source.Result{}, apierror.ErrNotImplemented
	}
	if resource.ClientMIME == nil && !resource.ChecksumOnly &&
		resource.ExpectedContentType == "" && len(resource.ExpectedContentTypes) == 0 {
		// 7.x refuses an upstream's label through
		// HttpRepo.blockMismatchingMimeTypes on every remote read, whichever
		// API asked for it, and answers 409, which its missed-retrieval
		// cache remembers (7.161.26), as the item route answers it. A
		// format route sends no Accept here, so the label is checked
		// against the type of the URL asked for, as 7.x checks it without
		// one: the native clients' Accept values, such as pip's text/html
		// for its index, are not what they download [I]. A resource with a
		// format hint keeps the adapter's own, stricter check of raw
		// metadata and its 502, which is not 7.x's block list
		// (https://github.com/weaveplatform/artifactweave/issues/1392).
		resource.ClientMIME = &source.ClientMIME{}
	}
	p, _ := kernel.FromContext(r.Context())
	d, _ := accessapi.DeciderFrom(r.Context())
	result, err := s.Service.Read(r.Context(), source.Request{
		Repo:      c,
		CacheOnly: RequestFrom(r).CacheOnly,
		Subject:   accessapi.SubjectOf(p),
		Access:    d,
		Resource:  resource,
		Project:   c.ProjectKey,
	})
	return result, SourceError(err, p.Anonymous || p.Name == "")
}

// ReadSource is the optional stream-aware extension of a protocol Source.
// Format packages consume internal/artifacts/core/remote/source directly
// and never import this HTTP adapter interface.
type ReadSource interface {
	Read(*http.Request, repo.Config, source.Resource) (source.Result, error)
}

// Read is the stream-aware extension of DownloadItem. A future virtual
// source can implement the same optional method while retaining each
// member's permission and fetch intent. Existing local sources continue
// using their stored items. An artifact read is a download: the download
// policy applies to it as DownloadItem applies it, at the resource's
// PolicyPath when it names one and only as blackout when it is
// BlackoutOnly, as the source boundary applies them to a remote read. A
// member request's refusal, a remote member's from the source boundary
// included, is the member passed over (CheckDownload).
func (k *Kit) Read(r *http.Request, resource source.Resource) (source.Result, error) {
	return k.read(r, resource, true)
}

// ReadMetadata is Read for an artifact read whose result builds a listing
// or a metadata answer rather than serving the artifact, such as the
// manifest a Conan revision's file list is read from, or for a metadata
// document ServeMetadata serves. The download policy Read applies to an
// artifact read is not applied, as StoredItem does not apply it; the source
// boundary still applies a remote repository's own policy.
func (k *Kit) ReadMetadata(r *http.Request, resource source.Resource) (source.Result, error) {
	return k.read(r, resource, false)
}

func (k *Kit) read(
	r *http.Request,
	resource source.Resource,
	download bool,
) (source.Result, error) {
	q := RequestFrom(r)
	allowed := can(r, q.Repo, resource.Path, accessapi.ActionRead)
	if resource.PermissionFolder {
		allowed = k.CanFolder(r, resource.PermissionPath, accessapi.ActionRead)
	}
	if !allowed {
		return source.Result{}, refusal(r)
	}
	// The policy checks the path 7.x keeps the artifact at, when the
	// protocol names one, so a pattern written for 7.x's layout matches.
	policyPath := resource.Path
	if resource.PolicyPath != "" {
		policyPath = resource.PolicyPath
	}
	if src, ok := q.Source.(ReadSource); ok {
		// The source boundary checks the remote member's own policy, never
		// that of the virtual repository the request came through, so a
		// member request checks the virtual repository's patterns here.
		if download && q.virtual != nil && resource.Kind == source.ResourceKindArtifact &&
			!resource.BlackoutOnly {
			if err := q.download(policyPath); err != nil {
				return source.Result{}, err
			}
			if err := refused(resource.CheckExcludes(*q.virtual)); err != nil {
				return source.Result{}, err
			}
		}
		result, err := src.Read(r, q.Repo, resource)
		if err != nil && q.virtual != nil && IsRefusal(err) {
			// A remote member that refuses is passed over as a local one is.
			return source.Result{}, passOver(q.Repo.Key, policyPath)
		}
		if err != nil {
			return source.Result{}, fmt.Errorf("read source: %w", err)
		}
		if result.Stream != nil && resource.Kind == source.ResourceKindArtifact {
			// An artifact's stream is the remote file itself, which
			// ServeStream answers as the copy kept of it would be.
			result.Stream.Path = resource.Path
		}
		return result, nil
	}
	if resource.Kind != source.ResourceKindArtifact {
		return source.Result{}, source.ErrUnsupported
	}
	if download {
		if err := q.refuse(policyPath, resource.BlackoutOnly, false); err != nil {
			return source.Result{}, k.wrap(err)
		}
	}
	f, err := k.StoredItem(r, resource.Path)
	if err != nil {
		return source.Result{}, err
	}
	return source.Result{Item: &f.Item}, nil
}

// Resource builds an artifact request with an explicit escaped upstream path.
// Conditions belong to the downstream representation: a policy backend must
// not use these as upstream validators without a matching stored representation.
// The client's Accept is left out: 7.161.26's HttpRepo.whiteListHeaders
// sends upstream only the headers an internal request delegates, never a
// client's, and the cache keeps one file per path whatever the next
// client accepts (https://github.com/weaveplatform/artifactweave/issues/1390).
// An adapter whose upstream negotiates by Accept sets its own value.
func Resource(r *http.Request, path, escaped string) source.Resource {
	return source.Resource{
		Kind:        source.ResourceKindArtifact,
		Path:        path,
		EscapedPath: escaped,
		Method:      r.Method,
		Query:       r.URL.RawQuery,
		Range:       r.Header.Get("Range"),
		IfRange:     r.Header.Get("If-Range"),
		IfNoneMatch: r.Header.Get(
			"If-None-Match",
		),
		IfModifiedSince: r.Header.Get("If-Modified-Since"),
	}
}

// SourceError maps only known source errors. Other errors retain the router's
// existing internal-fault treatment; no upstream body or challenge is relayed.
// The download policy's refusal answers its own status and message, and
// IsRefusal still recognises it, so a virtual repository passes over a
// remote member that refuses. The storage quota's refusal of a cache fill
// (kernel.ErrDiskQuota, kernel.ErrStorageQuota) is passed on as the quota's
// own answer, 413 under Artifactory's envelope; 7.x's package handlers are
// closed code, so that they answer the item route's 413 too is inferred [I].
// A refused cache fill (source.CacheFillDenied) reads as a miss, 404, and
// keeps the refusal for the answer to a direct request (FillAnswer).
func SourceError(err error, anonymous bool) error {
	var hard *source.HardFailure
	var failure *source.HTTPError
	var rejected *format.RejectionError
	var denied *source.CacheFillDenied
	var status int
	switch {
	case err == nil:
		return nil
	case errors.Is(err, format.ErrStorageFault):
		// The server's storage failed to read or keep its own copy: the
		// router's internal fault, 500, even when the store's error wraps a
		// timeout or a short read that would otherwise read as the
		// upstream's. A busy store's read answers 503 (httpkit.BusyRead).
		return httpkit.MarkBusy(err, err) //nolint:wrapcheck // err itself, marked
	case errors.As(err, &hard):
		// RepoFilter.doDownload's answer to the exception a hardFail remote
		// throws (7.161.26), ahead of the upstream failure it wraps.
		return apierror.New(http.StatusInternalServerError, "Could not process download request: "+hard.Error())
	case errors.As(err, &rejected):
		return &sourceRefusal{
			answer:    apierror.New(rejected.Status, rejected.Message),
			rejection: rejected,
		}
	case errors.As(err, &failure):
		status = failure.Status
		e := apierror.New(status, http.StatusText(status))
		e.NoChallenge = true
		if failure.RetryAfter > 0 && failure.RetryAfter <= 5*time.Minute {
			e.RetryAfterSeconds = int((failure.RetryAfter + time.Second - 1) / time.Second)
		}
		return e
	case errors.Is(err, source.ErrDenied):
		if anonymous {
			return kernel.ErrUnauthenticated
		}
		return kernel.ErrForbidden
	case errors.Is(err, source.ErrInvalidRequest):
		status = http.StatusBadRequest
	case errors.Is(err, source.ErrUnsupported):
		status = http.StatusNotImplemented
	case errors.As(err, &denied):
		return refusedFill(denied)
	case errors.Is(err, kernel.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	case errors.Is(err, source.ErrSuperseded):
		// A repeat reads under the configuration that superseded this read,
		// so the 503 reports a transient condition and hints a retry, as
		// decision 0043's "Rate headers and Retry-After" asks (#1415). No
		// 7.x source documents this answer [I].
		e := apierror.New(
			http.StatusServiceUnavailable,
			http.StatusText(http.StatusServiceUnavailable),
		)
		e.RetryAfterSeconds = 1
		return e
	case errors.Is(err, source.ErrUnavailable),
		errors.Is(err, source.ErrInvalidResult),
		errors.Is(err, context.Canceled):
		status = http.StatusBadGateway
	default:
		return httpkit.MarkBusy(err, err) //nolint:wrapcheck // err itself, marked
	}
	return apierror.New(status, http.StatusText(status))
}

// sourceRefusal is the source boundary's policy refusal as SourceError
// answers it: Error finds the answer as an *apierror.Error and IsRefusal the
// *format.RejectionError behind it. Unlike the kit's own refusal it is not
// kernel.ErrNotFound, so a protocol's handling of a missing item leaves it
// as it was.
type sourceRefusal struct {
	answer    *apierror.Error
	rejection *format.RejectionError
}

func (e *sourceRefusal) Error() string { return e.rejection.Message }

func (e *sourceRefusal) Unwrap() []error { return []error{e.answer, e.rejection} }

// FileNames sets the headers that name the remote file a stream is, on the
// answer ServeNamedStream gives it: notModified is set for a 304, and r is
// the request as the answer reads it. ServeNamedStream calls it once,
// after it has typed the file and before the answer is written, so that it
// can replace the type as a browser's view does. The item kit's
// StreamNames builds it.
type FileNames func(h http.Header, r *http.Request, notModified bool)

// ServeStream owns and closes the body, including HEAD/304. It writes only
// representation headers, never cookies or upstream authentication challenges.
// An error after headers requires the caller to abort the HTTP stream: a partial
// unknown-length body must not look like a successfully completed artifact.
// It names no file: a route that names its own, as the registry does,
// serves its stream here.
func ServeStream(w http.ResponseWriter, r *http.Request, s *source.Stream) error {
	return ServeNamedStream(w, r, s, nil)
}

// ServeNamedStream is ServeStream naming the file a stream with a Path is
// by names, as its kept copy is named, on a GET, a HEAD, a range and a
// 304. 7.161.26 answers a resource a remote does not save ("resource will
// be stream directly to the user", RemoteRepoBase) through the same
// RequestResponseHelper.sendBodyResponse and sendHeadResponse as a cached
// file, whose setBasicHeaders sends X-Artifactory-Filename and the
// Content-Disposition. A 416 sends neither, as RangeRefusalWriter drops
// them. names may be nil, and a stream without a Path, a document a route
// builds per request, is never named.
func ServeNamedStream(
	w http.ResponseWriter,
	r *http.Request,
	s *source.Stream,
	names FileNames,
) error {
	defer func() { _ = s.Body.Close() }()
	if s.Path == "" {
		names = nil
	}
	// A stream answers If-Match and If-Unmodified-Since as the cached copy
	// it becomes does: never with 412, since 7.x's download reads neither
	// (UnevaluatedPreconditions). Without this a remote file served from
	// the upstream's stream answered 412 where its cached copy answers 200.
	r = WithoutUnevaluatedPreconditions(r)
	if r.Method == http.MethodHead {
		// A HEAD answers 200 with the whole length, never 206 or 416, as the
		// item kit's ServeFile answers one. 6.20's download answers a HEAD
		// through RequestResponseHelper.sendHeadResponse, which never reads
		// Range, and RFC 9110 section 14.2 has a server ignore Range on a
		// method range handling is not defined for, which is every method
		// but GET; http.ServeContent applies it whatever the method. No 7.x
		// capture shows a HEAD with Range [I].
		r = WithoutRange(r)
	}
	h := w.Header()
	switch {
	case s.Path != "":
		// A remote file is typed by its path, the upstream's label
		// whatever it says, as a kept copy is (ServeFile): 7.161.26's
		// RemoteRepoResource.getMimeType is NamingUtils.getMimeType of the
		// path, and RequestResponseHelper sends it on a GET and a HEAD. The
		// label serves only the MIME check
		// (https://github.com/weaveplatform/artifactweave/issues/1477).
		h.Set("Content-Type", item.MimeType(s.Path))
	case s.MediaType != "":
		h.Set("Content-Type", s.MediaType)
	}
	if s.ETag != "" {
		h.Set("ETag", s.ETag)
	}
	if !s.Modified.IsZero() {
		h.Set("Last-Modified", s.Modified.UTC().Format(http.TimeFormat))
	}
	if s.ContentRange != "" {
		h.Set("Content-Range", s.ContentRange)
	}
	if s.Size >= 0 && s.Status != http.StatusNotModified {
		h.Set("Content-Length", strconv.FormatInt(s.Size, 10))
	}
	SetChecksums(h, s.Checksums)
	if s.Status == http.StatusOK && (s.Path != "" || s.Checksums.SHA1 != "") {
		// A stream that names its path or has a SHA-1 is a file: the
		// upstream's file, or a cached copy of it, which 7.x answers
		// through its download as it answers a local file, so its
		// conditional answer and its 416 are that download's
		// (FileNotModified, RangeRefusalWriter). A document a protocol
		// builds per request has neither and keeps http.ServeContent's
		// answers, which no 7.x source shows for those routes [I].
		var tags []string
		switch {
		case s.ETag != "":
			// A route that chose its own validator, as the registry
			// chooses a manifest's digest, keeps it, and a client that
			// sends it back is matched.
			tags = []string{s.Checksums.SHA1, ETagValue(s.ETag)}
		case s.Checksums.SHA1 != "":
			// The file's ETag is its bare SHA-1, never the upstream's,
			// which the policy keeps for its own conditional request:
			// 7.161.26's RequestResponseHelper.setBasicHeaders sets every
			// downloaded resource's ETag to its SHA-1, a remote one's
			// included, so the first download and the cached copy send
			// the same validator, matched alone
			// (https://github.com/weaveplatform/artifactweave/issues/1484).
			w, r = bareETag(w, r, s.Checksums.SHA1)
			tags = []string{s.Checksums.SHA1}
		default:
			// A file without a SHA-1, such as a HEAD answered from an
			// upstream's HEAD that declares none, sends no ETag, as
			// setEtag sets none for a null SHA-1, and only
			// If-Modified-Since can find it unchanged, whatever its length
			// (https://github.com/weaveplatform/artifactweave/issues/1487).
		}
		notModified := FileNotModified(r, tags, s.Checksums.MD5, s.Modified)
		if names != nil {
			names(h, r, notModified)
		}
		if notModified {
			WriteNotModified(w)
			return nil
		}
		r = WithoutHeaders(r, "If-None-Match", "If-Modified-Since")
		w = &RangeRefusalWriter{ResponseWriter: w}
	}
	// Validated temporary files and raw cached metadata are seekable. ServeContent
	// evaluates downstream conditions and ranges against that complete response.
	if seeker, ok := s.Body.(io.ReadSeeker); ok && s.Status == http.StatusOK {
		checked := &checkedContent{ReadSeeker: seeker}
		tracked := &streamWriter{ResponseWriter: w}
		http.ServeContent(tracked, r, "", s.Modified, checked)
		return errors.Join(checked.err, tracked.err)
	}
	if r.Method == http.MethodHead && s.Status == http.StatusOK && s.Size >= 0 {
		http.ServeContent(w, r, "", s.Modified, headContent{size: s.Size})
		return nil
	}
	w.WriteHeader(s.Status)
	if r.Method == http.MethodHead || s.Status == http.StatusNotModified {
		return nil
	}
	n, err := io.Copy(w, s.Body)
	if err != nil || (s.Size >= 0 && n != s.Size) {
		return source.ErrUnavailable
	}
	return nil
}

// WithoutRange is r without Range and If-Range, so http.ServeContent serves
// the whole representation. If-Range only ever narrows what Range asks for,
// so it goes with it. The copy leaves the caller's request as it was sent.
func WithoutRange(r *http.Request) *http.Request {
	if len(r.Header.Values("Range")) == 0 && len(r.Header.Values("If-Range")) == 0 {
		return r
	}
	out := r.WithContext(r.Context())
	out.Header = r.Header.Clone()
	out.Header.Del("Range")
	out.Header.Del("If-Range")
	return out
}

// checkedContent exposes a read failure which ServeContent cannot return.
type checkedContent struct {
	io.ReadSeeker
	err error
}

func (c *checkedContent) Read(p []byte) (int, error) {
	n, err := c.ReadSeeker.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = source.ErrUnavailable
	}
	return n, err //nolint:wrapcheck // the original stream error
}

// A HEAD has no body but still needs standard conditional response handling.
type headContent struct{ size int64 }

func (h headContent) Read([]byte) (int, error) { return 0, io.EOF }
func (h headContent) Seek(_ int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		return h.size, nil
	}
	return 0, nil
}

// EscapedResourcePath drops the route prefix without decoding package slashes.
// It cuts the matrix parameters from every segment: the escaped path is the
// cache identity, and 7.x caches a file at its bare path. The parameters
// still reach the upstream, after the URL's last segment, through
// source.Request.MatrixParams (UpstreamMatrix).
func EscapedResourcePath(r *http.Request, prefix string) string {
	path := strings.TrimPrefix(r.URL.EscapedPath(), prefix)
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		segments[i], _, _ = strings.Cut(seg, ";")
	}
	return strings.Join(segments, "/")
}

func escapeResource(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// ServeContent has no error result; retain client write failures for the caller.
type streamWriter struct {
	http.ResponseWriter
	err error
}

func (w *streamWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	if err != nil {
		w.err = source.ErrUnavailable
	}
	return n, err //nolint:wrapcheck // preserves the network writer's error
}
func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeResult delivers an already resolved representation after its final
// authority check. Callers may rewrite metadata first, preserving Revalidate
// and Used while replacing every header that describes the upstream bytes.
// A remote file's stream is named as ServeItem names the copy it would
// keep, by Options.NameStream for the request's repository.
func (k *Kit) ServeResult(w http.ResponseWriter, r *http.Request, result source.Result) {
	if result.Revalidate != nil {
		if err := result.Revalidate(r.Context()); err != nil {
			if result.Stream != nil {
				_ = result.Stream.Body.Close()
			}
			p, _ := kernel.FromContext(r.Context())
			k.Error(w, r, SourceError(err, p.Anonymous))
			return
		}
	}
	if result.Stream != nil && result.Stream.Path != "" && k.o.GateDownload != nil {
		// A stream with a path is the upstream's file; one without is a
		// document the protocol built, which is not an artifact download.
		gated, err := k.o.GateDownload(w, r, RequestFrom(r).Repo, result.Stream.Path)
		if err != nil {
			_ = result.Stream.Body.Close()
			k.Error(w, r, err)
			return
		}
		r = gated
	}
	tracked := &deliveryWriter{ResponseWriter: w}
	if result.Stream != nil {
		var names FileNames
		if k.o.NameStream != nil && result.Stream.Path != "" {
			names = k.o.NameStream(RequestFrom(r).Repo, result.Stream.Path)
		}
		if err := ServeNamedStream(tracked, r, result.Stream, names); err != nil {
			if k.o.Fault != nil {
				k.o.Fault(r, err)
			}
			panic(http.ErrAbortHandler)
		}
	} else {
		k.o.ServeItem(tracked, r, RequestFrom(r).Repo, *result.Item)
	}
	if tracked.complete(r) && result.Used != nil {
		_ = result.Used(r.Context())
	}
}

type deliveryWriter struct {
	http.ResponseWriter
	status    int
	bytes     int64
	hasFailed bool
}

func (w *deliveryWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *deliveryWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	w.hasFailed = w.hasFailed || err != nil || n != len(b)
	return n, err //nolint:wrapcheck // pass-through network writer
}
func (w *deliveryWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *deliveryWriter) complete(r *http.Request) bool {
	if r.Method != http.MethodGet || w.hasFailed || (w.status != 200 && w.status != 206) {
		return false
	}
	if length := w.Header().Get("Content-Length"); length != "" {
		n, err := strconv.ParseInt(length, 10, 64)
		return err == nil && n == w.bytes
	}
	return true
}
