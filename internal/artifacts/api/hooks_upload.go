package api

import (
	"context"
	"net"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// The create-path before-actions (HOOK-03). BEFORE_UPLOAD_REQUEST is an
// alias the workers catalogue resolves to BEFORE_UPLOAD, so a gate is only
// ever asked for these two names.
const (
	// ActionBeforeUpload runs once per client deploy request, before its
	// body is streamed to the blob store; it may refuse, warn or return
	// modifiedRepoPath.
	ActionBeforeUpload = "BEFORE_UPLOAD"
	// ActionBeforeCreate runs once per item about to be created, file or
	// folder, before the metadata transaction that records it.
	ActionBeforeCreate = "BEFORE_CREATE"
)

// UploadMetadata is BEFORE_UPLOAD's and BEFORE_CREATE's metadata (the
// catalogue's UploadMetadata, which JFrog's captured samples of both
// actions share): the item being written.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type UploadMetadata struct {
	RepoPath GateRepoPath `json:"repoPath"`
	// ContentLength is the request's Content-Length for an upload, -1 when
	// the client sent none; the stored size for a create; 0 for a folder.
	ContentLength int64 `json:"contentLength"`
	// LastModified is when the write was asked for, in epoch milliseconds.
	LastModified         int64  `json:"lastModified"`
	TrustServerChecksums bool   `json:"trustServerChecksums"`
	ServletContextURL    string `json:"servletContextUrl"`
	// SkipJarIndexing and DisableRedirect are always false: artifactweave
	// has no jar indexing to skip and redirects no upload.
	SkipJarIndexing bool `json:"skipJarIndexing"`
	DisableRedirect bool `json:"disableRedirect"`
	RepoType        int  `json:"repoType"`
}

// GatePropertyValue is a worker payload's property: its values.
type GatePropertyValue struct {
	Value []string `json:"value"`
}

// UploadPayload is BEFORE_UPLOAD's input (the catalogue's
// BeforeUploadRequest).
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type UploadPayload struct {
	Metadata    UploadMetadata        `json:"metadata"`
	Headers     map[string]GateHeader `json:"headers"`
	UserContext GateUserContext       `json:"userContext"`
	// ArtifactProperties are the properties sent with the upload: its
	// matrix parameters.
	ArtifactProperties map[string]GatePropertyValue `json:"artifactProperties"`
	// Class is the class of the repository written to, for the gate's
	// filter; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the class of the repository written to.
func (p UploadPayload) GateClass() repo.Class { return p.Class }

// GateItemInfo is a worker payload's ItemInfo: the item as it will be
// stored.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type GateItemInfo struct {
	RepoPath     GateRepoPath `json:"repoPath"`
	Name         string       `json:"name"`
	Created      int64        `json:"created"`
	LastModified int64        `json:"lastModified"`
}

// CreatePayload is BEFORE_CREATE's input (the catalogue's
// BeforeCreateRequest, as JFrog's captured sample has it: metadata,
// itemInfo and userContext).
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type CreatePayload struct {
	Metadata    UploadMetadata  `json:"metadata"`
	ItemInfo    GateItemInfo    `json:"itemInfo"`
	UserContext GateUserContext `json:"userContext"`
	Class       repo.Class      `json:"-"`
}

// GateClass returns the class of the repository written to.
func (p CreatePayload) GateClass() repo.Class { return p.Class }

// gateClientKey is the context key of the client request a write serves.
type gateClientKey struct{}

// GateClient is what a write's gates, and a remote read's hooks (HOOK-10),
// read of the client request they serve: its headers, declared length,
// method, path and peer, and the Artifactory base URL it was served under.
// The core services that gate writes and the remote policy see no request,
// so the HTTP layer hands them this through the context.
type GateClient struct {
	Header        http.Header
	ContentLength int64
	// ServletContextURL is the request's base URL with /artifactory.
	ServletContextURL string
	// Method, URI (the escaped request path) and ClientAddress (the
	// peer's host) describe the request in a download payload's metadata.
	Method, URI, ClientAddress string
}

// WithGateClient returns ctx carrying r's headers, length, method, path
// and peer, and servletContextURL, for the write gates and the remote
// hooks. The headers are filtered (GateHeaders) only when a worker is run.
func WithGateClient(ctx context.Context, r *http.Request, servletContextURL string) context.Context {
	return context.WithValue(ctx, gateClientKey{}, GateClient{
		Header: r.Header, ContentLength: r.ContentLength, ServletContextURL: servletContextURL,
		Method: r.Method, URI: r.URL.EscapedPath(), ClientAddress: clientHost(r.RemoteAddr),
	})
}

// clientHost is the host of a request's peer address.
func clientHost(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// GateClientFrom returns the client request ctx carries; the zero value,
// with ContentLength -1, without one.
func GateClientFrom(ctx context.Context) GateClient {
	if c, ok := ctx.Value(gateClientKey{}).(GateClient); ok {
		return c
	}
	return GateClient{ContentLength: -1}
}
