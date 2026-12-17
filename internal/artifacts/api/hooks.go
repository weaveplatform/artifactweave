package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The before-actions the artifacts module gates (HOOK-01). Their names are
// the workers catalogue's, so a gate looks them up as they are.
const (
	// ActionBeforeDownload runs before an item's content is served.
	ActionBeforeDownload = "BEFORE_DOWNLOAD"
	// ActionBeforeDownloadRequest runs when a download request arrives,
	// before its repository path is resolved.
	ActionBeforeDownloadRequest = "BEFORE_DOWNLOAD_REQUEST"
)

// Gate decides whether an operation goes ahead before it starts (decision
// 0026, Hook points): the workers module implements it, and internal/app
// registers it with the artifacts module (RegisterGate), so artifacts never
// imports workers (decision 0044, dependency rules 10-11). A gate runs
// before, and outside, the operation's metadata transaction (baseline rule
// 13). Without a registered gate every site proceeds.
type Gate interface {
	// Wants is the cheap pre-check: false means no enabled worker could
	// run for action on repoKey/path, and the caller skips Before entirely.
	// An empty path asks whether any enabled worker for action could match
	// anything in repoKey, so a caller can skip listing a folder's contents.
	// It reads no store: a download with no worker pays for a map lookup.
	Wants(action, repoKey, path string) bool
	// Before runs every matching worker for req.Action and combines their
	// answers. A worker that fails, is blocked or is already on the call
	// chain does not refuse: the operation proceeds [I]. The error is only
	// for a gate that could not decide at all; callers proceed on it too.
	Before(ctx context.Context, req GateRequest) (GateDecision, error)
}

// GateRequest is one operation a gate decides.
type GateRequest struct {
	// Action is the worker action, such as ActionBeforeDownload.
	Action string
	// RepoKey and Path locate the item the operation concerns: the
	// repository that holds it, for a filter to match.
	RepoKey, Path string
	// Principal is the caller whose operation runs the gate.
	Principal kernel.Principal
	// Payload is the worker's input, encoded as JSON for it. A payload
	// that implements GateTarget tells the gate the repository's class,
	// which a FILTER_REPO worker's any* switches match.
	Payload any
}

// GateTarget is a payload that knows the class of the repository holding
// its item, so a gate filters without reading the repository.
type GateTarget interface {
	GateClass() repo.Class
}

// GateOutcome is a gate's combined decision.
type GateOutcome int

// The outcomes: proceed unchanged, refuse with 403, or proceed with a
// warning header.
const (
	GateProceed GateOutcome = iota
	GateRefuse
	GateWarn
)

// GateDecision is what a gate decided.
type GateDecision struct {
	Outcome GateOutcome
	// Message is a refusal's text, or the warnings joined by "; ".
	Message string
	// Warned are the keys of the workers that warned, in key order, for a
	// caller with no client to tell that logs them (HOOK-12); nil for none.
	Warned []string
	// Worker is the key of the worker that refused; empty otherwise.
	Worker string
	// ModifiedRepoPath is "repo/path" from the first worker, in key order,
	// that returned one (BEFORE_DOWNLOAD_REQUEST, ALT_REMOTE_PATH); empty
	// for none.
	ModifiedRepoPath string
	// ModifiedBy is the key of the worker whose ModifiedRepoPath it is, so
	// that a caller who ignores the path can name the worker in its log.
	ModifiedBy string
	// RequestHeaders are the headers to add to an upstream request
	// (BEFORE_REMOTE_INFO and BEFORE_REMOTE_DOWNLOAD, HOOK-10), the first
	// worker in key order to name one winning [I]; nil for none.
	RequestHeaders http.Header
}

// Refusal returns the error a refused decision answers with: a
// *GateRefusal for action, nil when the decision does not refuse.
func (d GateDecision) Refusal(action string) error {
	if d.Outcome != GateRefuse {
		return nil
	}
	return &GateRefusal{Action: action, Worker: d.Worker, Message: d.Message}
}

// GateRefusal is a worker's refusal of an operation. Core services that run
// a gate return it, and each API's HTTP layer finds it with errors.As and
// answers 409 with Message in its own envelope, as 7.161.26's
// UnifiedEventServiceImpl.dispatchUnifiedEvent turns every STOP into a 409
// (#2505; this replaces baseline rule 8's 403).
type GateRefusal struct {
	Action, Worker, Message string
}

// Error returns the worker's message.
func (e *GateRefusal) Error() string { return e.Message }

// Is makes errors.Is(err, kernel.ErrConflict) hold.
func (e *GateRefusal) Is(target error) bool { return target == kernel.ErrConflict }

// GateWarningHeader carries a WARN decision's messages to the client [I]:
// JFrog documents WARN as "proceed with a warning" and names no header, so
// the name follows its X-JFrog- headers.
const GateWarningHeader = "X-JFrog-Worker-Warning"

// gateWarningsKey is the context key of a request's warning carrier.
type gateWarningsKey struct{}

// gateWarnings is a request's WARN messages, which gates running in
// different layers of one request add to.
type gateWarnings struct {
	mu   sync.Mutex
	msgs []string
}

// WithGateWarnings returns ctx carrying a warning carrier; ctx itself when
// it already carries one, so the layers of one request share it. Handlers
// that run gates install it at the start of the request.
func WithGateWarnings(ctx context.Context) context.Context {
	if _, ok := ctx.Value(gateWarningsKey{}).(*gateWarnings); ok {
		return ctx
	}
	return context.WithValue(ctx, gateWarningsKey{}, &gateWarnings{})
}

// AddGateWarning adds msg to ctx's carrier. Without a carrier, or with an
// empty msg, it does nothing.
func AddGateWarning(ctx context.Context, msg string) {
	c, ok := ctx.Value(gateWarningsKey{}).(*gateWarnings)
	if !ok || msg == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msg)
}

// GateWarnings returns the messages ctx's carrier holds, in the order they
// were added; nil without any.
func GateWarnings(ctx context.Context) []string {
	c, ok := ctx.Value(gateWarningsKey{}).(*gateWarnings)
	if !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.msgs)
}

// SetGateWarningHeader writes ctx's warnings to h as one GateWarningHeader,
// joined by "; ". It must run before the response's status line; without
// warnings it leaves h as it was.
func SetGateWarningHeader(ctx context.Context, h http.Header) {
	if msgs := GateWarnings(ctx); len(msgs) > 0 {
		h.Set(GateWarningHeader, strings.Join(msgs, "; "))
	}
}

// GateRepoPath is a worker payload's RepoPath: where an item is.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type GateRepoPath struct {
	Key      string `json:"key"`
	Path     string `json:"path"`
	ID       string `json:"id"`
	IsRoot   bool   `json:"isRoot"`
	IsFolder bool   `json:"isFolder"`
}

// NewGateRepoPath returns the RepoPath of path in repository key; an empty
// path is the repository's root.
func NewGateRepoPath(key, path string, folder bool) GateRepoPath {
	return GateRepoPath{Key: key, Path: path, ID: key + ":" + path, IsRoot: path == "", IsFolder: folder || path == ""}
}

// GateUserContext is a worker payload's UserContext: who made the request.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type GateUserContext struct {
	ID      string `json:"id"`
	IsToken bool   `json:"isToken"`
	Realm   string `json:"realm"`
}

// NewGateUserContext describes p. The realm is "internal" for every
// principal [I]: artifactweave keeps no per-user realm a worker could tell
// apart.
func NewGateUserContext(p kernel.Principal) GateUserContext {
	id := p.Name
	if p.Anonymous && id == "" {
		id = "anonymous"
	}
	return GateUserContext{ID: id, IsToken: p.TokenID != "", Realm: "internal"}
}

// GateHeader is a worker payload's Header: one header's values.
type GateHeader struct {
	Value []string `json:"value"`
}

// GateHeaders returns h for a worker payload, without the credentials a
// worker must never see: Authorization, Cookie, Proxy-Authorization and the
// API key headers authentication reads (X-JFrog-Art-Api, X-Api-Key and
// NuGet's X-NuGet-ApiKey), each of which carries a token as it is.
func GateHeaders(h http.Header) map[string]GateHeader {
	out := make(map[string]GateHeader, len(h))
	for name, values := range h {
		switch http.CanonicalHeaderKey(name) {
		case "Authorization", "Cookie", "Proxy-Authorization",
			"X-Jfrog-Art-Api", "X-Api-Key", "X-Nuget-Apikey":
			continue
		}
		out[name] = GateHeader{Value: slices.Clone(values)}
	}
	return out
}

// Repository classes as a worker payload's RepoType numbers them (research
// 17, the RepoType enum); a virtual repository holds no item, so it has
// none.
const (
	GateRepoTypeLocal     = 1
	GateRepoTypeRemote    = 2
	GateRepoTypeFederated = 3
)

// GateRepoType returns c's RepoType number, 0 for a class without one.
func GateRepoType(c repo.Class) int {
	switch c {
	case repo.Local:
		return GateRepoTypeLocal
	case repo.Remote:
		return GateRepoTypeRemote
	case repo.Federated:
		return GateRepoTypeFederated
	}
	return 0
}

// DownloadMetadata is BEFORE_DOWNLOAD's metadata (the catalogue's
// DownloadMetadata): the item being read and how it was asked for.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type DownloadMetadata struct {
	RepoPath           GateRepoPath `json:"repoPath"`
	OriginalRepoPath   GateRepoPath `json:"originalRepoPath"`
	Name               string       `json:"name"`
	HeadOnly           bool         `json:"headOnly"`
	Checksum           bool         `json:"checksum"`
	Recursive          bool         `json:"recursive"`
	ModificationTime   int64        `json:"modificationTime"`
	DirectoryRequest   bool         `json:"directoryRequest"`
	Metadata           bool         `json:"metadata"`
	LastModified       int64        `json:"lastModified"`
	IfModifiedSince    int64        `json:"ifModifiedSince"`
	ServletContextURL  string       `json:"servletContextUrl"`
	URI                string       `json:"uri"`
	ClientAddress      string       `json:"clientAddress"`
	ZipResourcePath    string       `json:"zipResourcePath"`
	ZipResourceRequest bool         `json:"zipResourceRequest"`
	// ReplaceHeadRequestWithGet is always false: a HEAD is answered as a
	// HEAD.
	ReplaceHeadRequestWithGet bool `json:"replaceHeadRequestWithGet"`
	RepoType                  int  `json:"repoType"`
}

// DownloadPayload is the input of BEFORE_DOWNLOAD and of
// BEFORE_DOWNLOAD_REQUEST (the catalogue's BeforeDownloadRequest and
// BeforeDownloadRequestRequest). A request gate, which runs before the
// path is resolved, sends no metadata [I].
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type DownloadPayload struct {
	Metadata    *DownloadMetadata     `json:"metadata,omitempty"`
	Headers     map[string]GateHeader `json:"headers"`
	UserContext GateUserContext       `json:"userContext"`
	RepoPath    GateRepoPath          `json:"repoPath"`
	// Class is the class of the repository that holds the item, for the
	// gate's filter; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the class of the repository that holds the item.
func (p DownloadPayload) GateClass() repo.Class { return p.Class }

// The after-actions the artifacts module hands to an AfterHook (HOOK-09).
// A download commits nothing, so no event carries them: the download
// routes stage them directly (decision 0026, Hook points).
const (
	// ActionAfterDownload runs once a download has been initiated: its
	// status line went out as 200, a 206 from the first byte, or a
	// redirect to the content. 7.x "triggers when an artifact download
	// process is initiated without waiting for it to complete" [D].
	ActionAfterDownload = "AFTER_DOWNLOAD"
	// ActionAfterDownloadError runs once an authorised download has failed:
	// a 404 or a 5xx, or a stream that did not complete [I].
	ActionAfterDownloadError = "AFTER_DOWNLOAD_ERROR"
)

// AfterHook stages the after-actions that have no event (decision 0026,
// Hook points): the workers module implements it, and internal/app
// registers it with the artifacts module (RegisterAfterHook), so artifacts
// never imports workers (decision 0044). Without a registered hook nothing
// is staged.
type AfterHook interface {
	// Wants is the cheap pre-check: false means no enabled worker could
	// run for action on repoKey/path. An empty repoKey asks whether any
	// enabled worker of action exists at all, which a download asks before
	// it tracks its answer. It reads no store and allocates nothing.
	Wants(action, repoKey, path string) bool
	// After stages one durable run per matching worker of req.Action and
	// returns at once: the staging, and every run, happen after the
	// caller has moved on, so nothing a worker does reaches the operation.
	// It is best effort, as a download's statistics are: a failure to
	// stage is logged and never reaches the caller.
	After(ctx context.Context, req AfterRequest)
}

// AfterRequest is one after-action an AfterHook stages.
type AfterRequest struct {
	// Action is the worker action, such as ActionAfterDownload.
	Action string
	// RepoKey and Path locate the item, for a filter to match, in the
	// repository that holds it; Class is that repository's class.
	RepoKey, Path string
	Class         repo.Class
	// Principal is the caller whose operation ran the action.
	Principal kernel.Principal
	// Payload is the worker's input, encoded as JSON for it, such as an
	// AfterDownloadPayload.
	Payload any
}

// AfterDownloadPayload is the input of AFTER_DOWNLOAD and of
// AFTER_DOWNLOAD_ERROR (JFrog's AfterDownloadRequest and
// AfterDownloadErrorRequest, workers code samples [D]): BEFORE_DOWNLOAD's
// metadata, the request's headers and the user context. The two actions
// name the headers differently, so exactly one of Headers (AFTER_DOWNLOAD)
// and RequestHeaders (AFTER_DOWNLOAD_ERROR) is set; omitzero keeps an
// empty set, which the samples' types require.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type AfterDownloadPayload struct {
	Metadata       *DownloadMetadata     `json:"metadata"`
	Headers        map[string]GateHeader `json:"headers,omitzero"`
	RequestHeaders map[string]GateHeader `json:"requestHeaders,omitzero"`
	UserContext    GateUserContext       `json:"userContext"`
}
