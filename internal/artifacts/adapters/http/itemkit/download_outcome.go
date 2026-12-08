package itemkit

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// downloadRecord is what one tracked request learned about its download,
// for the after-download actions (HOOK-09). The download sites fill it in
// (noteDownload, noteReadable, noteChecksum); downloadWriter and
// TrackDownloads read the answer and decide what to stage.
type downloadRecord struct {
	mu sync.Mutex
	// has: a site named the file, after the caller's read was authorised.
	// Nothing is staged without it, so a refused caller's request, and a
	// miss nobody authorised, run no worker (baseline rule 12).
	has bool
	// served: the download gate ran for the file, or a checksum of it is
	// being answered, so a success is a download; without it only an
	// error is.
	served bool
	// refused: a before-action stopped the download; nothing is staged.
	refused bool
	// started: AFTER_DOWNLOAD has been staged.
	started  bool
	checksum bool
	target   DownloadTarget
	// req is the request as the site saw it, which the payload describes.
	req       *http.Request
	principal kernel.Principal
}

type downloadRecordKey struct{}

// recordOf is the request's record; nil when TrackDownloads is not
// tracking it, which costs a context lookup and nothing else.
func recordOf(ctx context.Context) *downloadRecord {
	rec, _ := ctx.Value(downloadRecordKey{}).(*downloadRecord)
	return rec
}

// downloadTracked reports whether r's download outcome is tracked.
func downloadTracked(r *http.Request) bool { return recordOf(r.Context()) != nil }

// TrackDownloads hands each download's outcome to the after-action hook
// (HOOK-09): AFTER_DOWNLOAD once the download is initiated, and
// AFTER_DOWNLOAD_ERROR once an authorised download has failed. It watches
// a GET or HEAD only while some enabled worker of either action exists,
// and otherwise passes the request on untouched: no wrapper, no context
// value, no allocation. The hook stages its runs after the request has
// moved on, so no worker delays or changes the answer.
//
//nolint:contextcheck // the outcome is staged on the request's context, which r carries
func (s *Kit) TrackDownloads(next http.Handler) http.Handler {
	if s.After == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead || !s.wantsDownloads() {
			next.ServeHTTP(w, r)
			return
		}
		rec := &downloadRecord{}
		r = r.WithContext(context.WithValue(r.Context(), downloadRecordKey{}, rec))
		dw := &downloadWriter{ResponseWriter: w, kit: s, rec: rec, ctx: r.Context()}
		finished := false
		// Deferred, so a handler that aborts its stream with a panic
		// (http.ErrAbortHandler) is still recorded as a failed download.
		defer func() { s.downloadOutcome(r.Context(), rec, dw, r.Method, finished) }()
		next.ServeHTTP(dw, r)
		finished = true
	})
}

// wantsDownloads reports whether any enabled worker of either action
// exists: two map lookups.
func (s *Kit) wantsDownloads() bool {
	return s.After.Wants(artapi.ActionAfterDownload, "", "") ||
		s.After.Wants(artapi.ActionAfterDownloadError, "", "")
}

// noteDownload records t as the file r serves: the download gate is
// about to run for it (GateDownload), so the caller may read it. The
// first file served wins, so an inner read of the same request (an
// overlay reading through the item route) does not replace it.
func (s *Kit) noteDownload(r *http.Request, t DownloadTarget, checksum bool) {
	rec := recordOf(r.Context())
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.served {
		return
	}
	p, _ := kernel.FromContext(r.Context())
	rec.has, rec.served, rec.checksum = true, true, checksum
	rec.target, rec.req, rec.principal = t, r, p
}

// noteRefused records that a before-action stopped r's download.
func noteRefused(r *http.Request) {
	if rec := recordOf(r.Context()); rec != nil {
		rec.mu.Lock()
		rec.refused = true
		rec.mu.Unlock()
	}
}

// noteReadable records req, a file request in c, as a download whose
// failure AFTER_DOWNLOAD_ERROR reports, once the caller holds read on the
// file: a miss or a fault answered for it then discloses nothing the
// caller could not read (baseline rule 12). A virtual repository's miss
// is not recorded, since it cannot be told from a hidden refusal by a
// member [I].
func (s *Kit) noteReadable(r *http.Request, acc Access, t DownloadTarget, req ItemRequest) {
	rec := recordOf(r.Context())
	if rec == nil || !fileRequest(t.Repo, req) || !acc.File(t.Repo, resourcePath(req.Path), accessapi.ActionRead) {
		return
	}
	p, _ := kernel.FromContext(r.Context())
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !rec.has {
		rec.has, rec.target, rec.req, rec.principal = true, t, r, p
	}
}

// downloadStarted stages AFTER_DOWNLOAD as the status line of a served
// download goes out: 200, a 206 from the first byte, or a redirect to
// the content, which initiates the download [I]. A 304, a 416 and a later
// range of a split download stage nothing.
func (s *Kit) downloadStarted(ctx context.Context, rec *downloadRecord, code int, h http.Header) {
	switch code {
	case http.StatusOK, http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	case http.StatusPartialContent:
		if !strings.HasPrefix(h.Get("Content-Range"), "bytes 0-") {
			return
		}
	default:
		return
	}
	rec.mu.Lock()
	ok := rec.served && !rec.refused && !rec.started
	rec.started = rec.started || ok
	rec.mu.Unlock()
	if ok {
		s.stageDownload(ctx, rec, artapi.ActionAfterDownload)
	}
}

// downloadOutcome is the download-outcome seam's last step, once the
// handler has returned: AFTER_DOWNLOAD_ERROR for an initiated download
// whose stream did not complete, and for a 404 or a 5xx answered to a
// caller who may read the file [I]. A refused caller (401, 403) and a
// before-action's STOP stage nothing.
func (s *Kit) downloadOutcome(ctx context.Context, rec *downloadRecord, dw *downloadWriter, method string, finished bool) {
	if dw.status == 0 && finished {
		// The handler wrote nothing: the server answers 200, empty.
		dw.start(http.StatusOK)
	}
	rec.mu.Lock()
	has, refused, started := rec.has, rec.refused, rec.started
	rec.mu.Unlock()
	if !has || refused {
		return
	}
	switch {
	case started:
		if !dw.complete(method, finished) {
			s.stageDownload(ctx, rec, artapi.ActionAfterDownloadError)
		}
	case dw.status == http.StatusNotFound, dw.status >= http.StatusInternalServerError:
		s.stageDownload(ctx, rec, artapi.ActionAfterDownloadError)
	}
}

// stageDownload hands action for rec's file to the hook when a worker
// wants it: the payload is BEFORE_DOWNLOAD's metadata, the request's
// headers (requestHeaders for an error, as JFrog's sample names them [D])
// and the user context.
func (s *Kit) stageDownload(ctx context.Context, rec *downloadRecord, action string) {
	rec.mu.Lock()
	t, r, p, checksum := rec.target, rec.req, rec.principal, rec.checksum
	rec.mu.Unlock()
	if !s.After.Wants(action, t.Repo.Key, t.Path) {
		return
	}
	m := downloadMetadata(r, t)
	m.Checksum = checksum
	payload := artapi.AfterDownloadPayload{Metadata: m, UserContext: artapi.NewGateUserContext(p)}
	if action == artapi.ActionAfterDownloadError {
		payload.RequestHeaders = artapi.GateHeaders(r.Header)
	} else {
		payload.Headers = artapi.GateHeaders(r.Header)
	}
	s.After.After(ctx, artapi.AfterRequest{
		Action: action, RepoKey: t.Repo.Key, Path: t.Path, Class: t.Repo.Class, Principal: p, Payload: payload,
	})
}

// downloadWriter watches a tracked download's answer: its status line,
// which initiates the download, and how much of its body went out.
type downloadWriter struct {
	http.ResponseWriter
	kit    *Kit
	rec    *downloadRecord
	ctx    context.Context //nolint:containedctx // the request's, for staging at the status line
	status int
	bytes  int64
	failed bool
}

// start records the final status once; an informational 1xx is not one.
func (w *downloadWriter) start(code int) {
	if w.status != 0 || code < http.StatusOK {
		return
	}
	w.status = code
	w.kit.downloadStarted(w.ctx, w.rec, code, w.Header())
}

// WriteHeader records code before it writes it.
func (w *downloadWriter) WriteHeader(code int) {
	w.start(code)
	w.ResponseWriter.WriteHeader(code)
}

// Write counts what it writes, and records a failure to write.
func (w *downloadWriter) Write(b []byte) (int, error) {
	w.start(http.StatusOK)
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	w.failed = w.failed || err != nil
	return n, err //nolint:wrapcheck // a pass-through writer
}

// ReadFrom keeps the underlying writer's zero-copy path (sendfile).
func (w *downloadWriter) ReadFrom(src io.Reader) (int64, error) {
	w.start(http.StatusOK)
	n, err := io.Copy(w.ResponseWriter, src)
	w.bytes += n
	w.failed = w.failed || err != nil
	return n, err //nolint:wrapcheck // a pass-through writer
}

// Flush sends the status line, when not yet sent, and what is buffered.
func (w *downloadWriter) Flush() {
	w.start(http.StatusOK)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *downloadWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// complete reports whether an initiated download's body all went out: the
// handler returned without a panic, every write succeeded, and a GET's
// body matched its Content-Length. A HEAD and a redirect send no body.
func (w *downloadWriter) complete(method string, finished bool) bool {
	if !finished || w.failed {
		return false
	}
	if method == http.MethodHead || w.status != http.StatusOK && w.status != http.StatusPartialContent {
		return true
	}
	length := w.Header().Get("Content-Length")
	if length == "" {
		return true
	}
	want, err := strconv.ParseInt(length, 10, 64)
	return err == nil && want == w.bytes
}
