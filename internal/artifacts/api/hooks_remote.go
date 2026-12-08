package api

import (
	"context"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The actions of a remote repository's upstream exchanges (HOOK-10), in
// the order 7.x's download workflow runs them around ALT_REMOTE_PATH,
// ALT_ALL_RESPONSES and ALT_REMOTE_CONTENT, which HOOK-11 adds
// (workers download workflow [D]).
const (
	// ActionBeforeRemoteInfo runs before the upstream is asked whether a
	// file exists or has changed: the HEAD preflight of a download, a
	// HEAD of its own, a revalidation, or the info request of a caller
	// who may not fill the cache. Its alias BEFORE_REMOTE_INFO_REQUEST is
	// indexed under it.
	ActionBeforeRemoteInfo = "BEFORE_REMOTE_INFO"
	// ActionBeforeRemoteDownload runs before the upstream is asked for the
	// content: the GET that follows the info request, or the only request
	// where none is made.
	ActionBeforeRemoteDownload = "BEFORE_REMOTE_DOWNLOAD"
	// ActionAfterRemoteDownload runs once a fill has committed the
	// downloaded content to the cache.
	ActionAfterRemoteDownload = "AFTER_REMOTE_DOWNLOAD"
)

// RemoteHooks runs a remote repository's Workers around its upstream
// exchanges (decision 0026, Hook points; decision 0007): the workers
// module implements it, and internal/app registers it with the artifacts
// module (RegisterRemoteHooks), so the remote policy sees only this
// interface, as it sees its Interceptor (decision 0044). Nothing runs
// inside a metadata transaction (baseline rule 13). Without registered
// hooks every exchange goes out as before.
type RemoteHooks interface {
	// Wants is the cheap pre-check: false means no enabled worker of
	// action could select path in repoKey. An empty repoKey asks whether
	// any enabled worker of action exists. It reads no store and
	// allocates nothing, so a remote read no worker wants costs map
	// lookups.
	Wants(action, repoKey, path string) bool
	// BeforeRemoteInfo runs the BEFORE_REMOTE_INFO workers that select
	// req and combines their answers as Gate.Before does. A worker that
	// fails does not refuse [I]; the error is only for hooks that could
	// not decide at all, and the exchange proceeds on it too.
	BeforeRemoteInfo(ctx context.Context, req RemoteRequest) (RemoteDecision, error)
	// BeforeRemoteDownload runs the BEFORE_REMOTE_DOWNLOAD workers, as
	// BeforeRemoteInfo does.
	BeforeRemoteDownload(ctx context.Context, req RemoteRequest) (RemoteDecision, error)
	// AfterRemoteDownload stages one durable AFTER_REMOTE_DOWNLOAD run per
	// matching worker and returns at once, as AfterHook.After does;
	// responseHeaders are the upstream response's headers.
	AfterRemoteDownload(ctx context.Context, req RemoteRequest, responseHeaders http.Header)
}

// RemoteRequest is one upstream exchange the remote hooks run for.
type RemoteRequest struct {
	// RepoKey and Path locate the file in the remote repository, for a
	// filter to match.
	RepoKey, Path string
	// Principal is the caller whose read makes the exchange: for a fill,
	// the reader that leads it.
	Principal kernel.Principal
	// Metadata is the payload's metadata: BEFORE_DOWNLOAD's, describing
	// the remote file and the downstream request.
	Metadata DownloadMetadata
	// Header is the downstream request's headers, nil for a read no
	// client request started (a Smart Remote or Maven companion job).
	// The payload carries them without credentials (GateHeaders).
	Header http.Header
}

// RemoteDecision is what the before-remote hooks decided.
type RemoteDecision struct {
	Outcome GateOutcome
	// Message is a refusal's text, or the warnings joined by "; ".
	Message string
	// Worker is the key of the worker that refused; empty otherwise.
	Worker string
	// Headers are the headers the workers add to the upstream request,
	// the first worker in key order to name one winning [I]; nil for
	// none. The remote policy drops those a worker may not set.
	Headers http.Header
}

// RemoteHeaderAllowed reports whether a worker may add the header name to
// an upstream request [I]. It may not set the credentials the repository
// sends (Authorization, Proxy-Authorization, Cookie), what the transport
// owns (Host, Content-Length and the hop-by-hop headers), nor the
// validators and ranges the remote policy sets to revalidate its copy,
// since a worker's value would make the cache keep an answer to a
// request it did not make. JFrog documents no such list.
func RemoteHeaderAllowed(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Authorization", "Proxy-Authorization", "Cookie", "Host", "Content-Length",
		"Connection", "Keep-Alive", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
		"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range", "Range":
		return false
	}
	return name != ""
}

// RemoteBeforePayload is the input of BEFORE_REMOTE_INFO and
// BEFORE_REMOTE_DOWNLOAD (JFrog's BeforeRemoteInfoRequest and
// BeforeRemoteDownloadRequest, workers code samples [D]): the remote
// file's metadata, the user context and the downstream request's
// headers.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type RemoteBeforePayload struct {
	Metadata    DownloadMetadata      `json:"metadata"`
	UserContext GateUserContext       `json:"userContext"`
	Headers     map[string]GateHeader `json:"headers"`
}

// GateClass returns the remote class: every remote exchange is a remote
// repository's.
func (RemoteBeforePayload) GateClass() repo.Class { return repo.Remote }

// AfterRemoteDownloadPayload is the input of AFTER_REMOTE_DOWNLOAD
// (JFrog's AfterRemoteDownloadRequest, workers code samples [D]): the
// metadata, the user context and the upstream response's headers.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type AfterRemoteDownloadPayload struct {
	Metadata        DownloadMetadata      `json:"metadata"`
	UserContext     GateUserContext       `json:"userContext"`
	ResponseHeaders map[string]GateHeader `json:"responseHeaders"`
}

// NewRemoteBeforePayload is req's before-remote payload.
func NewRemoteBeforePayload(req RemoteRequest) RemoteBeforePayload {
	return RemoteBeforePayload{
		Metadata: req.Metadata, UserContext: NewGateUserContext(req.Principal), Headers: GateHeaders(req.Header),
	}
}

// NewAfterRemoteDownloadPayload is req's AFTER_REMOTE_DOWNLOAD payload,
// with responseHeaders, the upstream's, without credentials a response
// may carry (Set-Cookie) [I].
func NewAfterRemoteDownloadPayload(req RemoteRequest, responseHeaders http.Header) AfterRemoteDownloadPayload {
	h := GateHeaders(responseHeaders)
	delete(h, "Set-Cookie")
	return AfterRemoteDownloadPayload{
		Metadata: req.Metadata, UserContext: NewGateUserContext(req.Principal), ResponseHeaders: h,
	}
}
