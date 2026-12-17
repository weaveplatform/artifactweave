package itemkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// DownloadTarget is the file a download gate decides on: where it is held,
// not where it was asked for.
type DownloadTarget struct {
	// Repo is the repository that holds the file: a virtual repository's
	// member, or a remote repository for its cache or upstream.
	Repo repo.Config
	// Path is the file's path in Repo.
	Path string
	// Modified is the file's last modification; zero when unknown, as for
	// a stream the upstream has not dated.
	Modified time.Time
	// Entry is the entry asked for inside the archive at Path; empty for
	// the file itself.
	Entry string
}

// FoundTarget is the target of a download of f.
func FoundTarget(f Found) DownloadTarget {
	return DownloadTarget{Repo: f.Repo, Path: f.Item.FullPath(), Modified: f.Item.Modified}
}

// gateState is which of a request's download gates have run, so each runs
// once whichever layers the request passes through. It is replaced, never
// changed, so a context derived before a gate ran does not see it run.
type gateState struct {
	// request: BEFORE_DOWNLOAD_REQUEST ran at the item route's boundary.
	request bool
	// download: BEFORE_DOWNLOAD ran for the file being served.
	download bool
}

type gateStateKey struct{}

func gateStateOf(ctx context.Context) gateState {
	st, _ := ctx.Value(gateStateKey{}).(gateState)
	return st
}

// downloadOrigin is the repository path the item route was asked for,
// which a virtual repository's download reports as originalRepoPath.
type downloadOrigin struct{ key, path string }

type downloadOriginKey struct{}

// WithDownloadOrigin returns r carrying key/p as the path it asked for,
// unless an outer request through the same context already named one.
func WithDownloadOrigin(r *http.Request, key, p string) *http.Request {
	if _, ok := r.Context().Value(downloadOriginKey{}).(downloadOrigin); ok {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), downloadOriginKey{}, downloadOrigin{key: key, path: p}))
}

// origin is the repository path a download was asked for: the item
// route's, a native route's repository with the file's path, or the
// holding repository's.
func origin(r *http.Request, t DownloadTarget) (string, string) {
	if o, ok := r.Context().Value(downloadOriginKey{}).(downloadOrigin); ok {
		return o.key, o.path
	}
	if q := pkgroute.RequestFrom(r); q.Repo.Key != "" {
		return q.Repo.Key, t.Path
	}
	return t.Repo.Key, t.Path
}

// refusedMessage is a refusal's text: the worker's message, or for a worker
// that sent none, a sentence naming the file and the worker [I].
func refusedMessage(d artapi.GateDecision, key, p string) string {
	if d.Message != "" {
		return d.Message
	}
	return fmt.Sprintf("Download of '%s/%s' was refused by worker '%s'", key, p, d.Worker)
}

// GateDownload runs the download gates for t before any of its content is
// opened, redirected or counted (HOOK-01): BEFORE_DOWNLOAD_REQUEST, unless
// the item route ran it at its boundary, and BEFORE_DOWNLOAD. It returns
// the request to serve with, which carries the warning carrier and marks
// the gates as run, and a *artapi.GateRefusal when a worker refused; a WARN
// decision's messages are already in w's X-JFrog-Worker-Warning header. A
// native route's BEFORE_DOWNLOAD_REQUEST cannot rewrite the path its own
// resolution chose: a modifiedRepoPath other than t's is ignored with a
// WARN log [I]. Without a gate, or with no worker that wants t, it reads
// nothing and returns r.
//
// It is also the after-download seam (HOOK-09): every site that asks the
// gate records t here as the file it serves, so AFTER_DOWNLOAD and
// AFTER_DOWNLOAD_ERROR cover exactly the sites BEFORE_DOWNLOAD does
// (TestUnitDownloadSitesAreGated), and a refusal records that nothing may
// be staged. Without a tracked download (TrackDownloads) that costs a
// context lookup.
func (s *Kit) GateDownload(w http.ResponseWriter, r *http.Request, t DownloadTarget) (*http.Request, error) {
	s.noteDownload(r, t, false)
	r, err := s.gateDownload(w, r, t)
	if err != nil {
		noteRefused(r)
	}
	return r, err
}

func (s *Kit) gateDownload(w http.ResponseWriter, r *http.Request, t DownloadTarget) (*http.Request, error) {
	if s.Gate == nil {
		return r, nil
	}
	ctx := r.Context()
	st := gateStateOf(ctx)
	if st.download {
		return r, nil
	}
	request := !st.request && s.Gate.Wants(artapi.ActionBeforeDownloadRequest, t.Repo.Key, t.Path)
	download := s.Gate.Wants(artapi.ActionBeforeDownload, t.Repo.Key, t.Path)
	if !request && !download {
		return r, nil
	}
	st.request, st.download = true, true
	ctx = artapi.WithGateWarnings(context.WithValue(ctx, gateStateKey{}, st))
	r = r.WithContext(ctx)
	p, _ := kernel.FromContext(ctx)
	payload := artapi.DownloadPayload{
		Headers: artapi.GateHeaders(r.Header), UserContext: artapi.NewGateUserContext(p),
		RepoPath: artapi.NewGateRepoPath(t.Repo.Key, t.Path, false), Class: t.Repo.Class,
	}
	if request {
		d := s.gateBefore(ctx, artapi.GateRequest{
			Action: artapi.ActionBeforeDownloadRequest, RepoKey: t.Repo.Key, Path: t.Path, Principal: p,
			Payload: payload,
		})
		if d.Outcome == artapi.GateRefuse {
			d.Message = refusedMessage(d, t.Repo.Key, t.Path)
			return r, fmt.Errorf("download gate: %w", d.Refusal(artapi.ActionBeforeDownloadRequest))
		}
		if d.ModifiedRepoPath != "" && d.ModifiedRepoPath != t.Repo.Key+"/"+t.Path {
			s.Log().WarnContext(ctx, "modifiedRepoPath ignored: a native download's path is resolved by its protocol",
				"repo", t.Repo.Key, "path", t.Path, "modified_repo_path", d.ModifiedRepoPath)
		}
		s.addWarning(ctx, d)
	}
	if download {
		payload.Metadata = downloadMetadata(r, t)
		d := s.gateBefore(ctx, artapi.GateRequest{
			Action: artapi.ActionBeforeDownload, RepoKey: t.Repo.Key, Path: t.Path, Principal: p,
			Payload: payload,
		})
		if d.Outcome == artapi.GateRefuse {
			d.Message = refusedMessage(d, t.Repo.Key, t.Path)
			return r, fmt.Errorf("download gate: %w", d.Refusal(artapi.ActionBeforeDownload))
		}
		s.addWarning(ctx, d)
	}
	artapi.SetGateWarningHeader(ctx, w.Header())
	return r, nil
}

// gateBefore runs the gate for req. A gate that cannot decide lets the
// operation proceed, as a failing worker does [I].
func (s *Kit) gateBefore(ctx context.Context, req artapi.GateRequest) artapi.GateDecision {
	d, err := s.Gate.Before(ctx, req)
	if err != nil {
		s.Log().WarnContext(ctx, "download gate did not decide; the download proceeds",
			"action", req.Action, "repo", req.RepoKey, "path", req.Path, "error", err)
		return artapi.GateDecision{}
	}
	return d
}

func (s *Kit) addWarning(ctx context.Context, d artapi.GateDecision) {
	if d.Outcome == artapi.GateWarn {
		artapi.AddGateWarning(ctx, d.Message)
	}
}

// downloadMetadata is BEFORE_DOWNLOAD's metadata for t: repoPath is the
// holding repository's, originalRepoPath the one asked for, which differs
// through a virtual repository [I], and headOnly is set for a HEAD [I].
func downloadMetadata(r *http.Request, t DownloadTarget) *artapi.DownloadMetadata {
	ctx := r.Context()
	okey, opath := origin(r, t)
	m := &artapi.DownloadMetadata{
		RepoPath:          artapi.NewGateRepoPath(t.Repo.Key, t.Path, false),
		OriginalRepoPath:  artapi.NewGateRepoPath(okey, opath, false),
		Name:              path.Base(t.Path),
		HeadOnly:          r.Method == http.MethodHead,
		ServletContextURL: baseurl.From(ctx) + "/artifactory",
		URI:               r.URL.EscapedPath(),
		ClientAddress:     clientAddress(r),
		RepoType:          artapi.GateRepoType(t.Repo.Class),
	}
	if !t.Modified.IsZero() {
		m.ModificationTime, m.LastModified = t.Modified.UnixMilli(), t.Modified.UnixMilli()
	}
	if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil {
		m.IfModifiedSince = since.UnixMilli()
	}
	if t.Entry != "" {
		m.ZipResourcePath, m.ZipResourceRequest = t.Entry, true
		m.Name = path.Base(t.Entry)
	}
	return m
}

// clientAddress is the host of the request's peer.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// beforeDownload is GateDownload for the item kit's own download sites:
// a refusal is answered 409 in the Artifactory envelope, with no body for
// a HEAD, and false is returned.
func (s *Kit) beforeDownload(w http.ResponseWriter, r *http.Request, t DownloadTarget) (*http.Request, bool) {
	r, err := s.GateDownload(w, r, t)
	if err != nil {
		httpkit.WriteErr(w, r, GateRefusalError(err))
		return r, false
	}
	return r, true
}

// GateRefusalError maps a *artapi.GateRefusal in err to the Artifactory
// envelope's 409 with the worker's message, as 7.161.26's DownloadServiceImpl
// and WorkerStopExceptionMapper answer a STOP; any other error is returned
// as it is.
func GateRefusalError(err error) error {
	var refusal *artapi.GateRefusal
	if errors.As(err, &refusal) {
		return apierror.New(http.StatusConflict, refusal.Message)
	}
	return err
}

// beforeDownloadRequest runs BEFORE_DOWNLOAD_REQUEST at the item route's
// boundary, before req's repository path is resolved (HOOK-01). A STOP is
// answered 409 and false returned; a WARN adds its header. A
// modifiedRepoPath replaces the request's repository and path, which are
// then resolved, authorised and gated as if asked for, so a worker cannot
// widen what the caller may read (baseline rule 12); a malformed one is
// ignored [I]. It runs once per request, never for the rewritten path.
func (s *Kit) beforeDownloadRequest(
	w http.ResponseWriter, r *http.Request, req ItemRequest, p kernel.Principal,
) (*http.Request, ItemRequest, bool) {
	if s.Gate == nil || gateStateOf(r.Context()).request ||
		!s.Gate.Wants(artapi.ActionBeforeDownloadRequest, req.Key, req.Path) {
		return r, req, true
	}
	st := gateStateOf(r.Context())
	st.request = true
	ctx := artapi.WithGateWarnings(context.WithValue(r.Context(), gateStateKey{}, st))
	r = r.WithContext(ctx)
	d := s.gateBefore(ctx, artapi.GateRequest{
		Action: artapi.ActionBeforeDownloadRequest, RepoKey: req.Key, Path: req.Path, Principal: p,
		Payload: artapi.DownloadPayload{
			Headers: artapi.GateHeaders(r.Header), UserContext: artapi.NewGateUserContext(p),
			RepoPath: artapi.NewGateRepoPath(req.Key, req.Path, req.IsFolder),
		},
	})
	switch d.Outcome {
	case artapi.GateRefuse:
		noteRefused(r)
		httpkit.WriteErr(w, r, apierror.New(http.StatusConflict, refusedMessage(d, req.Key, req.Path)))
		return r, req, false
	case artapi.GateWarn:
		artapi.AddGateWarning(ctx, d.Message)
		artapi.SetGateWarningHeader(ctx, w.Header())
	}
	if d.ModifiedRepoPath == "" || d.ModifiedRepoPath == req.Key+"/"+req.Path {
		return r, req, true
	}
	rewritten := r.Clone(ctx)
	rewritten.URL.Path = "/artifactory/" + strings.TrimPrefix(d.ModifiedRepoPath, "/")
	rewritten.URL.RawPath = ""
	next, err := ParseItemPath(rewritten)
	if err != nil || next.Key == "" || next.Path == "" {
		s.Log().WarnContext(ctx, "modifiedRepoPath ignored: it names no item path",
			"modified_repo_path", d.ModifiedRepoPath, "error", err)
		return r, req, true
	}
	next.member = req.member
	return rewritten, next, true
}
