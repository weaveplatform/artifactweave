package source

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
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ResourceKind distinguishes protocol metadata and version queries from bytes.
// Version lists remain authoritative upstream representations, not a listing of
// the subset of artifacts present in the local cache.
type ResourceKind int

// The kinds of resource an adapter reads. An artifact is the bytes cached
// and authorised at their exact path; metadata and versions are protocol
// documents, read under the repository's metadata retrieval timeout. The
// adapter chooses the kind, and the kind selects the remote policy's cache
// rules, not a status.
const (
	ResourceKindArtifact ResourceKind = iota + 1
	ResourceKindMetadata
	ResourceKindVersions
)

// Resource contains only downstream fields a source may use. There is no
// caller-supplied header bag: credentials, cookies and forwarding headers cannot
// accidentally reach an upstream. Path is decoded and repository-relative;
// Query and Variant are opaque and must never be included in logs.
type Resource struct {
	// CocoaPodsGit requests a bounded Git-object archive through the normal
	// remote cache and current-authority publication fences.
	CocoaPodsGit *CocoaPodsGitSource
	// RequireSmart requests authenticated peer discovery before this prepared
	// metadata request. Only adapters set it; it conveys no network permission.
	RequireSmart bool
	// SmartAQL is a closed read-only items.find operation. It uses transient
	// metadata and the discovered peer search endpoint, never a generic POST.
	SmartAQL string
	// PullStorage admits only the closed read-only Storage API queries used by
	// replication discovery. Their transient documents must never become an
	// artifact or a reusable authority-bearing management cache entry.
	PullStorage bool
	// Adapter targets never change Path, which remains the authorization and
	// cache identity. UpstreamPath is escaped and repository-relative;
	// ExternalURL is a metadata-selected absolute URL subject to the transport's
	// DNS, redirect and credential-origin checks. They are mutually exclusive.
	UpstreamPath string
	ExternalURL  string
	// CheckURL narrows an adapter-selected destination and every redirect hop.
	// It never replaces transport DNS/credential policy and requires a Variant.
	CheckURL func(context.Context, *url.URL) error
	// NoCrossOriginAuth prevents a format-selected URL from borrowing remote
	// repository credentials, client certificates or cookies on another origin.
	NoCrossOriginAuth bool
	// SeparateHost marks an ExternalURL whose host is no part of the
	// repository's upstream, such as the Go checksum database. The policy then
	// neither reads nor changes the repository's availability state, which one
	// host's outage would otherwise turn against the other's reads, and Smart
	// Remote neither asks the upstream about the read nor adds its headers.
	SeparateHost bool
	// GitLFSActionHeaders are bounded, validated headers supplied by an upstream
	// Git LFS download action. They apply only to that exact action URL, never
	// redirects or cached representations.
	GitLFSActionHeaders http.Header
	// Checksums pin the selected representation independently of the repository's
	// policy for optional upstream checksum headers. Variant identifies the
	// adapter validation schema; it must change if validation semantics change.
	Checksums kernel.Checksums
	// SelectedContent verifies one selected file transfer without changing
	// its ordinary representation/cache identity. Replication discovery sets
	// this from a complete peer file-info response, never from client headers.
	SelectedContent     *ContentExpectation
	ExpectedContentType string
	// ExpectedContentTypes is an exact metadata MIME allowlist for negotiated APIs.
	// It requires complete body validation and cannot accompany the singular hint.
	ExpectedContentTypes []string
	// ClientMIME, when set, holds a download to 7.x's MIME check as its
	// item route makes it: the client's Accept values are the requested
	// types, and a refused label answers 409 with 7.x's message, which
	// Service.Read then answers for the path until the repository's
	// missedRetrievalCachePeriodSecs pass. Without Accept the requested
	// type is the type of the URL asked for. A format route's read through
	// pkgroute sets it with no Accept unless the resource has a format
	// hint (#1392); nil keeps the check and answers its 502. Accept here
	// never reaches the upstream or the cache identity.
	ClientMIME *ClientMIME
	Validate   func(context.Context, io.ReadSeeker, int64) error
	// ValidateMetadata validates complete metadata against the actual response
	// base after redirects. It is exclusive with Validate and requires Variant.
	ValidateMetadata func(context.Context, io.ReadSeeker, int64, MetadataResponse) error
	// PermissionFolder authorizes metadata against the folder it describes; the
	// adapter must filter its response to the readable descendants. Artifact
	// requests always authorize their exact cache path.
	PermissionFolder bool
	PermissionPath   string
	// PermissionRoot is a trusted metadata-discovery scope when a layout cannot
	// represent the query as a canonical folder. It requires actual root Read,
	// not a grant on any descendant, and disclosed files still need CheckRead.
	PermissionRoot bool
	// HolderPath, when set, is the cached file whose Read permission admits
	// the read instead of Path's own: a manifest that holds the content the
	// checksum pins, as a Docker layer's. The adapter has found that file to
	// hold it. Path stays the cache identity and the path of the download
	// policy and of the right to fill the cache.
	HolderPath string
	// PolicyPath, when set, is the path the repository's download policy is
	// checked at instead of the permission path, as a file: the path
	// Artifactory 7.x caches the document or file at, such as npm's
	// .npm/<name>/package.json, so a pattern written for 7.x's layout
	// refuses what it names there, while Read permission is still checked
	// at the permission path (CheckPolicy).
	PolicyPath string
	// ExcludePaths are further paths the file is known by, which the
	// repository's exclude patterns alone judge, after PolicyPath: the path
	// artifactweave keeps it at, so an exclude written for that layout goes
	// on refusing, and a package's name in its other case. An include is
	// judged at PolicyPath only, as 7.x judges it. Deploy at any of them
	// fills the cache (AuthorizeFill).
	ExcludePaths []string
	// BlackoutOnly checks only the repository's blackout, not its include
	// and exclude patterns: for a lookup a download makes on its way to the
	// file it serves, such as the metadata a remote tarball's URL is read
	// from, which the patterns of the lookup's own path do not refuse.
	BlackoutOnly bool
	// permissionOnly drops the download policy from CheckPolicy. Only
	// Result.CheckPermission sets it, on the descendant it checks, so no
	// adapter's read can pass the policy by it.
	permissionOnly bool
	// GoneIsMissing is a trusted protocol opt-in: GOPROXY permits member fallback
	// for both 404 and 410. Other protocols retain their existing error semantics.
	GoneIsMissing bool
	// ModuleDownloadLocation is a closed metadata projection for Terraform's
	// 204/X-Terraform-Get response. The backend retains the exact header in a
	// private JSON control representation; the adapter must validate its source
	// against the actual response base before admission and rewrite it on delivery.
	ModuleDownloadLocation bool
	// ModuleVanityDocument projects a complete, bounded Terraform HTTP vanity
	// response into ModuleVanityResponse. It is exclusive with registry 204
	// projection and requires validated JSON metadata before cache admission.
	ModuleVanityDocument bool
	// ModuleChecksumDocument projects a complete, bounded Terraform checksum
	// file into ModuleChecksumResponse. Its caller must validate the complete
	// checksum grammar and selected archive record before metadata admission.
	ModuleChecksumDocument bool
	// NuGetEmptyFeed projects a bodyless NuGet v2 204 into a fixed empty Atom
	// feed. Only trusted feed/query metadata adapters may opt in; complete
	// metadata validation, an Atom MIME expectation and a versioned schema remain required.
	NuGetEmptyFeed bool
	// ChecksumOnly is a checksum file (a .sha256, .sha512, .sha1 or .md5
	// path, ChecksumSubject) the item route reads from the upstream itself,
	// once the upstream found the file it names: the checksum request of a
	// Maven-family remote that stores nothing (7.161.26's
	// RemoteRepoBase.getRemoteChecksum), and of a generic remote with
	// retrieveSha256FromServer whose file's info held no value
	// (getChecksumByExternalSha256). It must remain transient and
	// authorize the artifact it describes.
	ChecksumOnly bool
	// ChecksumRequest marks a read of the file a checksum request (a
	// .sha1, .md5, .sha256 or .sha512 path) names. Its HEAD is answered
	// from the upstream's info and keeps no body, where any other HEAD on
	// a remote that stores artifacts locally downloads the file, as 7.x
	// leaves checksum requests out of that download.
	ChecksumRequest bool
	// Mutable marks a refreshable artifact name, such as a non-unique Maven
	// snapshot. It does not turn a binary into metadata for zap semantics.
	Mutable     bool
	Kind        ResourceKind
	Path        string
	EscapedPath string
	Method      string
	// PostBody is a canonical, bounded format-owned metadata query. Only the
	// closed AI editor and Git LFS contracts below may use it. No caller
	// supplied headers or credentials are forwarded with it.
	PostBody []byte
	// Transient forbids persistent caching of a Git LFS batch response, whose
	// upstream transfer actions may carry expiring URLs or credentials.
	Transient bool
	// RefreshMetadata is a trusted adapter request to revalidate metadata at
	// its upstream even when its positive/negative raw cache entry is fresh.
	// Conditional requests, admission, offline and CacheOnly restrictions remain.
	RefreshMetadata bool
	// NoCacheFile marks a read whose document 7.x keeps in the remote's
	// memory rather than as a file of its cache, such as a folder listing
	// (RemoteRepoBase.remoteResourceCache), so the remote policy fills it
	// for a caller with Read alone (AuthorizeFill is not asked).
	NoCacheFile bool
	// RepositoryFile identifies metadata selected as an addressed repository
	// file by a trusted file reader. Only origin-miss retention uses it;
	// it changes no admission, cache, TTL or offline policy. Artifact kind
	// already denotes a file. Unmarked metadata keeps its API miss semantics.
	RepositoryFile bool
	Query          string
	Variant        string
	// Accept is the adapter's own Accept for the upstream request, such as
	// the registry's manifest types or npm's abbreviated packument, and part
	// of the cache identity. It is never the client's header: 7.161.26's
	// HttpRepo.whiteListHeaders sends upstream no header of a client's
	// request, and keeps one cached file per path (#1390).
	Accept          string
	Range           string
	IfRange         string
	IfNoneMatch     string
	IfModifiedSince string
}

// ClientMIME is what 7.x's MIME check reads from the client's request: its
// Accept values, none when it sent no Accept.
type ClientMIME struct {
	Accept []string
}

// MIMERefusal is a remote's refusal of an upstream file for its label on a
// resource with ClientMIME: the 409 and message its RejectionError carries,
// which a client is answered with as any rejection.
type MIMERefusal struct {
	*format.RejectionError
}

// Unwrap is the rejection, which pkgroute.SourceError answers.
func (e *MIMERefusal) Unwrap() error { return e.RejectionError }

// RetrievalIntent is computed from the authorized entry point, never from an
// HTTP header or query parameter. CacheOnly cannot traverse a source or join a
// MayFetch flight, even if another request is already filling the same path.
type RetrievalIntent int

// The retrieval intents Service.Read puts in a Permit: CacheOnly when the
// Request is CacheOnly, which serves only what the cache already holds, and
// MayFetch otherwise, which may fill from the upstream. A backend never
// widens a CacheOnly permit.
const (
	RetrievalIntentCacheOnly RetrievalIntent = iota + 1
	RetrievalIntentMayFetch
)

// Request carries the resolved repository and caller's permission snapshot:
// Subject is who the caller acts as, and Access the decider that answers its
// permission questions. A nil Access refuses every path with ErrDenied. A
// caller without a decider leaves Access a nil interface, as
// accessapi.DeciderFrom answers for an absent one, never an interface
// holding a nil pointer, which would pass that check and fail on its first
// question. Adapters resolve repository existence before constructing it.
// Project and Visited retain the original consumer context for P11 and
// future P10 sources; neither is taken from caller-supplied headers.
//
// Matrix is the request's matrix parameters as a download matches them.
// MatrixParams is the same parameters as the upstream URL carries them
// after its last segment: ";key=value" per value in request order, ";key+="
// for a mandatory key, ";key" for a blank value, escaped, with "+" as %2B.
// It is kept out of Resource on purpose: Resource's terms are the cache key
// and the escaped path is checked against Path, while 7.x caches the file
// at its bare path whatever properties a request asks for (HttpRepo
// appends them to the URL only).
type Request struct {
	Repo         repo.Config
	Subject      accessapi.Subject
	Access       accessapi.Decider
	Matrix       model.Matrix
	MatrixParams string
	Resource     Resource
	CacheOnly    bool
	Project      string
	Visited      []model.RepositoryIncarnation
	// Publication is trusted execution authority for a selected file. It is
	// never supplied by an HTTP adapter or retained in cache identity/state.
	Publication *Publication
	// SelectedProperties accompanies a verified selected file, never an HTTP
	// caller's metadata. The owner checks current Annotate authority through
	// Publication.Check. Initial properties join the ordinary cache transaction;
	// a warm-cache owner refresh preserves locally owned annotations.
	SelectedProperties        *model.Properties
	SelectedPropertiesStarted time.Time
}

// Permit is request-scoped authority. A shared repository read through a
// project-scoped remote narrows UpstreamNetworkAllowed while retaining
// MayFetch to consult its stored bytes (projectNetwork). Each hop must narrow
// this permit; it cannot borrow a more privileged flight's newly fetched
// result. It is not a persisted credential.
type Permit struct {
	cachePolicy            format.CachePolicy
	project                *ProjectRead
	Identity               model.SourceIdentity
	Intent                 RetrievalIntent
	UpstreamNetworkAllowed bool
}

// Project returns the read of a project-scoped remote the permit admits.
func (p Permit) Project() (ProjectRead, bool) {
	if p.project == nil {
		return ProjectRead{}, false
	}
	return *p.project, true
}

// CachePolicy returns the immutable path binding minted by source authorization.
// A caller-created Permit has no override.
func (p Permit) CachePolicy() format.CachePolicy { return p.cachePolicy }

// MetadataResponse is trusted adapter-only response context, never an HTTP header
// or log field. BaseURL contains only scheme, host and path after redirects.
// Adapters opting into this context must change Variant when upgrading old cache
// entries that did not retain their response base.
type MetadataResponse struct {
	BaseURL string
}

// Representation describes bytes safely, without arbitrary upstream headers or
// an upstream URL. Size is -1 when unknown. Validators describe these exact bytes;
// an adapter that rewrites metadata must replace them.
type Representation struct {
	// OriginalChecksums retain upstream declarations for Maven pass-through;
	// Checksums always describe the computed bytes.
	OriginalChecksums kernel.Checksums
	// MediaType is the upstream's label on a stream the remote policy
	// returns, which the MIME check and the registry's manifest
	// negotiation read; a route serving a remote file answers the type of
	// Path instead (pkgroute.ServeStream).
	MediaType string
	Size      int64
	// ETag is a validator the route chose for what it serves, such as the
	// registry's manifest digest or a document it builds per request. The
	// remote policy leaves it empty and keeps the upstream's ETag in its
	// entry for its own conditional request, so a remote file answers with
	// its SHA-1, as 7.161.26's RequestResponseHelper.setBasicHeaders sets
	// every downloaded resource's ETag (pkgroute.ServeStream, #1484).
	ETag         string
	Modified     time.Time
	Checksums    kernel.Checksums
	ContentRange string
	// Path, when set, is the repository path of the remote file these bytes
	// are, the upstream's or its cached copy: the item route sets it on
	// every stream it serves, and the package route kit on an artifact read
	// (pkgroute.Kit.Read). The stream is then answered with the type of its
	// path, as 7.161.26's RemoteRepoResource.getMimeType types a remote file
	// and a kept copy is typed (#1477). Empty for a document a protocol
	// builds per request and for raw metadata a protocol serves under its
	// own type.
	Path string
}

// Stream is an unpersisted representation (including storeArtifactsLocally=false).
// Status is 200, 206 or 304. Body ownership transfers to the caller on success;
// the caller closes it on every path, including HEAD and downstream disconnect.
// Service also closes it when the request context is canceled.
type Stream struct {
	Body   io.ReadCloser
	Status int
	Representation
}

// Result holds exactly one of Item and Stream. A persisted Item belongs to the
// consumer's cache; a stream must not be presented as a fake persisted item.
// Identity allows consumers and publication code to retain the source revision.
type Result struct {
	Metadata MetadataResponse `json:"-"`
	// CacheEntry identifies a persisted P9 representation. Transient/no-store
	// streams leave it nil. It is provenance, not a reusable permission grant;
	// a local consumer must refresh current authority and check its token.
	CacheEntry *model.RemoteCacheEntry `json:"-"`

	// CheckRead checks a disclosed descendant against current authority. It is
	// bounded by the originally authorized metadata folder and never fetches.
	CheckRead func(context.Context, string) error
	// CheckFolder checks whether a disclosed descendant folder can contain
	// readable items. It preserves narrow grants without granting file access.
	CheckFolder func(context.Context, string) error
	// CheckPermission is CheckRead without the download policy: it checks
	// only a disclosed descendant's Read permission, for a listing that
	// keeps a release whose file the repository's include and exclude
	// patterns reject, as Artifactory's listings and indexes do, while the
	// file's own read is refused (#1237).
	CheckPermission func(context.Context, string) error
	// Revalidate fences backend-specific credentials immediately before delivery.
	Revalidate func(context.Context) error
	// RejectMetadata forgets only the exact stored module-checksum generation
	// whose related archive failed integrity/format validation. It is fenced
	// by current authority and cannot remove a newer replacement. Nil for
	// transient, offline and cache-only results.
	RejectMetadata func(context.Context) error
	Item           *model.Item
	Stream         *Stream
	Identity       model.SourceIdentity
	// Used records successful content delivery using the backend's opaque cache
	// token. The delivery adapter calls it after a successful GET/range or signed
	// URL issuance, never on lookup, HEAD, 304 or a failed body. Nil for no-store.
	Used func(context.Context) error
	// Refused is set on a result served from an expired cached file
	// because the upstream's label was refused, as 7.x's
	// RemoteRepoBase.internalGetInfo serves it: the refusal, which Read
	// remembers for the requests after this one.
	Refused *MIMERefusal
}

// Backend resolves one already-authorized request. It owns freshness, fetching
// and optional publication, but cannot expand Permit. Network and body reads
// precede short conditional publication transactions. Any body returned with an
// error is closed by Service, so failed admission cannot leak a connection.
type Backend interface {
	Read(context.Context, Request, Permit) (Result, error)
}

// Service registers only the implemented HTTP source kind. Resolve obtains the
// durable identity matching the supplied configuration snapshot (#619), without
// network I/O. Revalidate, when supplied, rechecks current caller/repository
// authority before lookup and before returning bytes (P11 adds share revisions).
// The application must not install this service in production routes until the
// relevant adapter is ready. Nil Cache is a cache miss, never a network fallback.
type Service struct {
	Resolve    func(context.Context, repo.Config) (model.SourceIdentity, error)
	Revalidate func(context.Context, Request, Permit) error
	// Project admits a project-scoped remote's read of the repository shared
	// with its project, after the caller's own checks; nil refuses every such
	// read as unsupported.
	Project func(context.Context, Request) (ProjectRead, error)
	HTTP    Backend
	Cache   Backend
}

// Read applies path, permission and repository restrictions before any backend
// work, then fences the returned representation against a changed source. No
// store transaction is opened here or propagated by this package.
func (s *Service) Read(ctx context.Context, q Request) (Result, error) {
	q = ownEvidence(q)
	authority, err := s.authorize(ctx, q, false)
	if err != nil {
		return Result{}, err
	}
	identity, p := authority.Identity(), authority.permit
	backend := s.HTTP
	if q.CacheOnly {
		backend = s.Cache
	}
	remember := q.Resource.ClientMIME != nil && !q.CacheOnly
	if remember {
		if refused := remembered.get(q.Repo.Key, identity, q.Resource.Path); refused != nil {
			return Result{}, refused
		}
	}
	if backend == nil {
		if q.CacheOnly {
			return Result{}, kernel.ErrNotFound
		}
		return Result{}, ErrUnsupported
	}
	if read, ok := p.Project(); ok {
		ctx = WithProjectRead(ctx, read)
	}
	result, err := backend.Read(ctx, q, p)
	if remember {
		rememberRefusal(q, identity, result, err)
	}
	if err == nil {
		err = validateResult(q, result)
	}
	if err == nil && result.Revalidate != nil {
		err = result.Revalidate(ctx)
	}
	if err == nil {
		err = s.revalidate(ctx, q, p)
	}
	if err == nil {
		var current model.SourceIdentity
		current, err = s.Resolve(ctx, q.Repo)
		if err == nil && current != identity {
			err = ErrSuperseded
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		closeResult(result)
		return Result{}, safeError(err)
	}
	s.fenceDelivery(q, p, identity, &result)
	if result.Stream != nil {
		body := &ownedBody{ReadCloser: result.Stream.Body}
		body.stop = context.AfterFunc(ctx, func() { _ = body.close() })
		if seeker, ok := result.Stream.Body.(io.ReadSeeker); ok {
			result.Stream.Body = &ownedSeekBody{ownedBody: body, seeker: seeker}
		} else {
			result.Stream.Body = body
		}
	}
	return result, nil
}

// ownEvidence returns q as a read of the cache alone when it names a path
// of the evidence folder. That folder of a cache is the server's own
// (P23 LIFE-01b): a read there is answered from the stored item or is not
// found, whatever the entry point asked for. Asking the upstream would
// serve, and cache as this server's evidence, the evidence files of an
// upstream that is itself an Artifactory.
func ownEvidence(q Request) Request {
	if artapi.IsEvidencePath(q.Resource.Path) {
		q.CacheOnly = true
	}
	return q
}

// ForgetRefusals drops the remembered MIME refusals of repoKey at path and
// below it, everywhere for an empty path, as 7.x's zap clears its
// missed-retrieval cache (ZapServiceImpl, RemoteRepoBase.removeFromCaches).
func (s *Service) ForgetRefusals(repoKey, path string) {
	remembered.forget(repoKey, path)
}

// rememberRefusal keeps the MIME refusal a read met, its error or the one
// on the expired file it was served (Result.Refused), for the path's next
// reads.
func rememberRefusal(q Request, identity model.SourceIdentity, result Result, err error) {
	var refused *MIMERefusal
	if !errors.As(err, &refused) && err == nil {
		refused = result.Refused
	}
	if refused != nil {
		remembered.put(q.Repo, identity, q.Resource.Path, refused)
	}
}

// maxRefusals bounds the remembered refusals. 7.x's missed-retrieval cache
// has no bound; a full memory first drops what has expired, then an
// arbitrary refusal, which is fetched again on its next request.
const maxRefusals = 4096

// remembered is 7.x's missed-retrieval cache for MIME refusals
// (RemoteRepoBase.addRejectedResourceToMissedCache): a refused path is
// answered from memory, before any cached file, until the repository's
// missedRetrievalCachePeriodSecs pass. 7.x holds it in each node's memory,
// so this is held in the process's rather than the store's [I]. It is
// shared by every Service, and by the copies Discovery makes of one, as
// one remote's cache is shared by every route to it.
var remembered = &refusals{}

type refusals struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[refusalKey]refusal
}

type refusalKey struct {
	repo     string
	identity model.SourceIdentity
	path     string
}

type refusal struct {
	err   *MIMERefusal
	until time.Time
}

func (r *refusals) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *refusals) get(repoKey string, identity model.SourceIdentity, path string) *MIMERefusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := refusalKey{repo: repoKey, identity: identity, path: path}
	entry, ok := r.entries[key]
	if !ok {
		return nil
	}
	if !r.clock().Before(entry.until) {
		delete(r.entries, key)
		return nil
	}
	return entry.err
}

func (r *refusals) put(
	c repo.Config,
	identity model.SourceIdentity,
	path string,
	err *MIMERefusal,
) {
	seconds := repo.DefaultMissedRetrievalCachePeriodSecs
	if c.MissedRetrievalCachePeriodSecs != nil {
		seconds = *c.MissedRetrievalCachePeriodSecs
	}
	if seconds <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	if r.entries == nil {
		r.entries = map[refusalKey]refusal{}
	}
	if len(r.entries) >= maxRefusals {
		for key, entry := range r.entries {
			if !now.Before(entry.until) {
				delete(r.entries, key)
			}
		}
	}
	if len(r.entries) >= maxRefusals {
		for key := range r.entries {
			delete(r.entries, key)
			break
		}
	}
	r.entries[refusalKey{repo: c.Key, identity: identity, path: path}] = refusal{
		err: err, until: now.Add(time.Duration(seconds) * time.Second),
	}
}

func (r *refusals) forget(repoKey, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.entries {
		if key.repo == repoKey &&
			(path == "" || key.path == path || strings.HasPrefix(key.path, path+"/")) {
			delete(r.entries, key)
		}
	}
}

func (s *Service) fenceDelivery(
	q Request,
	p Permit,
	identity model.SourceIdentity,
	result *Result,
) {
	result.Identity = identity
	backendCheck := result.Revalidate
	result.Revalidate = func(current context.Context) error {
		if backendCheck != nil {
			if err := backendCheck(current); err != nil {
				return safeError(err)
			}
		}
		if err := s.revalidate(current, q, p); err != nil {
			return err
		}
		latest, err := s.Resolve(current, q.Repo)
		if err != nil {
			return safeError(err)
		}
		if latest != identity {
			return ErrSuperseded
		}
		return nil
	}
	if reject := result.RejectMetadata; reject != nil {
		if !q.Resource.ModuleChecksumDocument || q.CacheOnly || !p.UpstreamNetworkAllowed || q.Repo.Offline != nil && *q.Repo.Offline {
			result.RejectMetadata = nil
		} else {
			result.RejectMetadata = func(current context.Context) error {
				if err := result.Revalidate(current); err != nil {
					return err
				}
				return safeError(reject(current))
			}
		}
	}
	check := func(current context.Context, path string, folder, policy bool) error {
		scope := q.Resource.Path
		if q.Resource.PermissionRoot {
			scope = ""
		} else if q.Resource.PermissionFolder {
			scope = q.Resource.PermissionPath
		}
		if path != scope &&
			(!q.Resource.PermissionFolder && !q.Resource.PermissionRoot || (scope != "" && !strings.HasPrefix(path, scope+"/"))) {
			return ErrDenied
		}
		exact := q
		exact.Resource = Resource{
			Kind:           ResourceKindArtifact,
			Path:           path,
			Method:         http.MethodGet,
			permissionOnly: !policy,
		}
		if folder {
			if !q.Resource.PermissionFolder && !q.Resource.PermissionRoot {
				return ErrDenied
			}
			exact.Resource.Kind = ResourceKindMetadata
			exact.Resource.PermissionFolder = true
			exact.Resource.PermissionPath = path
		}
		if err := authorize(exact); err != nil {
			return safeError(err)
		}
		if err := result.Revalidate(current); err != nil {
			return err
		}
		return s.revalidate(current, exact, p)
	}
	result.CheckRead = func(ctx context.Context, path string) error {
		return check(ctx, path, false, true)
	}
	result.CheckFolder = func(ctx context.Context, path string) error {
		return check(ctx, path, true, true)
	}
	result.CheckPermission = func(ctx context.Context, path string) error {
		return check(ctx, path, false, false)
	}
}

func authorize(q Request) error {
	r := q.Resource
	if r.CocoaPodsGit != nil && q.Repo.PackageType != repo.CocoaPods {
		return ErrInvalidRequest
	}
	if q.Repo.Class != repo.Remote {
		return ErrUnsupported
	}
	if r.Kind < ResourceKindArtifact || r.Kind > ResourceKindVersions ||
		(r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost) ||
		r.Path != strings.Trim(r.Path, "/") || strings.ContainsAny(r.Path, "\r\n") {
		return ErrInvalidRequest
	}
	if r.EscapedPath != "" {
		decoded, err := url.PathUnescape(r.EscapedPath)
		if err != nil || decoded != r.Path || strings.ContainsAny(r.EscapedPath, "?#") {
			return ErrInvalidRequest
		}
	}
	if _, _, _, err := kernel.SplitItemPath(r.Path); err != nil {
		return ErrInvalidRequest
	}
	if r.UpstreamPath != "" {
		decoded, err := url.PathUnescape(r.UpstreamPath)
		if err != nil || decoded != strings.Trim(decoded, "/") ||
			strings.ContainsAny(r.UpstreamPath, "?#\r\n") ||
			strings.ContainsAny(decoded, "\r\n") {
			return ErrInvalidRequest
		}
		if _, _, _, err := kernel.SplitItemPath(decoded); err != nil {
			return ErrInvalidRequest
		}
	}
	if r.ExternalURL != "" && r.UpstreamPath != "" ||
		(r.Validate != nil || r.ValidateMetadata != nil) && r.Variant == "" {
		return ErrInvalidRequest
	}
	if err := validateRetrievalContract(q); err != nil {
		return err
	}
	if err := validateAdapterContract(r); err != nil {
		return err
	}
	checkedPath, err := permissionPath(r)
	if err != nil {
		return err
	}
	return authorizePath(q, checkedPath)
}

func validateMetadataMethod(q Request) error {
	r := q.Resource
	if r.RefreshMetadata && (r.Kind != ResourceKindMetadata || r.Method != http.MethodGet) {
		return ErrInvalidRequest
	}
	if r.Method != http.MethodPost {
		if r.PullStorage {
			return validatePullStorageGET(r)
		}
		if len(r.PostBody) != 0 || r.Transient &&
			(q.Repo.PackageType != repo.GitLFS || validateGitLFSLocksGET(r) != nil) {
			return ErrInvalidRequest
		}
		return nil
	}
	if q.Repo.PackageType == repo.GitLFS {
		return validateGitLFSPOST(r)
	}
	if r.Transient {
		return ErrInvalidRequest
	}
	return validateGalleryPOST(q)
}

// validateGitLFSLocksGET admits one fresh, read-only upstream lock listing.
// In particular, its caller cannot turn the remote source into a generic
// metadata proxy or cache a stale "no locks" response.
func validateGitLFSLocksGET(r Resource) error {
	if r.Kind != ResourceKindMetadata || r.Method != http.MethodGet ||
		r.Path != "locks" || r.UpstreamPath != "locks" || r.ExternalURL != "" ||
		r.CheckURL == nil || r.EscapedPath != "" ||
		r.Variant != "gitlfs-locks-v1" || !r.Transient ||
		r.Accept != "application/vnd.git-lfs+json" ||
		r.ExpectedContentType != "application/vnd.git-lfs+json" ||
		r.ValidateMetadata == nil || r.Validate != nil ||
		!r.PermissionFolder || r.PermissionPath != "" || r.PermissionRoot ||
		r.Checksums != (kernel.Checksums{}) || len(r.PostBody) != 0 ||
		r.Range != "" || r.IfRange != "" || r.IfNoneMatch != "" ||
		r.IfModifiedSince != "" || len(r.Query) > 4096 ||
		galleryPOSTHasUnsupportedOptions(r) {
		return ErrInvalidRequest
	}
	values, err := url.ParseQuery(r.Query)
	if err != nil {
		return ErrInvalidRequest
	}
	for key, parts := range values {
		if !slices.Contains([]string{"path", "id", "cursor", "limit", "refspec"}, key) ||
			len(parts) != 1 || len(parts[0]) > 2048 {
			return ErrInvalidRequest
		}
	}
	return nil
}

func validateGalleryPOST(q Request) error {
	r := q.Resource
	if q.Repo.PackageType != repo.AIEditorExtensions || r.Kind != ResourceKindMetadata ||
		galleryPOSTHasUnsupportedOptions(r) ||
		r.UpstreamPath != "extensionquery" ||
		r.ExternalURL != "" || r.CheckURL != nil || r.Query != "" ||
		r.EscapedPath != "" || r.Range != "" || r.IfRange != "" ||
		r.IfNoneMatch != "" || r.IfModifiedSince != "" ||
		r.Variant != "aieditorextensions-gallery-v1" ||
		r.Accept != "application/json;api-version=3.0-preview.1" ||
		r.ExpectedContentType != "application/json" ||
		len(r.ExpectedContentTypes) != 0 || r.ValidateMetadata == nil ||
		r.Validate != nil || !r.PermissionFolder || r.PermissionRoot ||
		r.Checksums != (kernel.Checksums{}) || len(r.PostBody) == 0 ||
		len(r.PostBody) > 64<<10 || !json.Valid(r.PostBody) {
		return ErrInvalidRequest
	}
	sum := sha256.Sum256(r.PostBody)
	if r.Path != "gallery/queries/"+hex.EncodeToString(sum[:])+".json" {
		return ErrInvalidRequest
	}
	return nil
}

func validateGitLFSPOST(r Resource) error {
	const lfsMedia = "application/vnd.git-lfs+json"
	if r.Kind != ResourceKindMetadata || r.UpstreamPath != "objects/batch" ||
		r.ExternalURL != "" || r.CheckURL != nil || r.Query != "" ||
		r.EscapedPath != "" || r.Range != "" || r.IfRange != "" ||
		r.IfNoneMatch != "" || r.IfModifiedSince != "" ||
		r.Variant != "gitlfs-batch-v1" || r.Accept != lfsMedia ||
		r.ExpectedContentType != lfsMedia || len(r.ExpectedContentTypes) != 0 ||
		r.ValidateMetadata == nil || r.Validate != nil || r.PermissionFolder ||
		r.PermissionRoot || r.Checksums != (kernel.Checksums{}) || !r.Transient ||
		len(r.PostBody) == 0 || len(r.PostBody) > 4096 || !json.Valid(r.PostBody) ||
		galleryPOSTHasUnsupportedOptions(r) {
		return ErrInvalidRequest
	}
	var body struct {
		Operation string `json:"operation"`
		Objects   []struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if json.Unmarshal(r.PostBody, &body) != nil || body.Operation != "download" ||
		len(body.Objects) != 1 || body.Objects[0].Size < 0 ||
		r.Path != gitLFSObjectPath(body.Objects[0].OID) {
		return ErrInvalidRequest
	}
	return nil
}

func gitLFSObjectPath(oid string) string {
	if len(oid) != 64 {
		return ""
	}
	for _, ch := range oid {
		if ch < '0' || ch > '9' && ch < 'a' || ch > 'f' {
			return ""
		}
	}
	return "objects/" + oid[:2] + "/" + oid[2:4] + "/" + oid
}

func galleryPOSTHasUnsupportedOptions(r Resource) bool {
	return r.RequireSmart || r.SmartAQL != "" || r.ModuleDownloadLocation || r.ModuleVanityDocument || r.ModuleChecksumDocument ||
		r.NuGetEmptyFeed || r.ChecksumOnly || r.Mutable || r.GoneIsMissing
}

// CheckPolicy applies c's download policy to a read of r whose Read
// permission is checked at path, a folder when r.PermissionFolder or
// r.PermissionRoot says so: at r.PolicyPath instead, as a file, when the
// adapter set one, and only c's blackout when r.BlackoutOnly is set
// (generic.CheckDownload, generic.CheckBlackedOut), and then c's excludes at
// r.ExcludePaths (CheckExcludes). Service.Read and the
// application's Revalidate both check it, so a read is refused, and a
// result fenced, by the same rule. A descendant Result.CheckPermission
// checks has no policy to apply.
func (r Resource) CheckPolicy(c repo.Config, path string) error {
	if r.permissionOnly {
		return nil
	}
	folder := r.PermissionFolder || r.PermissionRoot
	if r.PolicyPath != "" {
		path, folder = r.PolicyPath, false
	}
	var err error
	if r.BlackoutOnly {
		err = generic.CheckBlackedOut(c, path)
	} else {
		err = generic.CheckDownload(c, path, folder)
	}
	if err == nil {
		err = r.CheckExcludes(c)
	}
	if err != nil {
		return fmt.Errorf("download policy: %w", err)
	}
	return nil
}

// CheckExcludes applies c's exclude patterns to r.ExcludePaths. CheckPolicy
// does so for the remote read itself; a caller that checks another
// repository's policy, such as the virtual one a read came through, asks it.
func (r Resource) CheckExcludes(c repo.Config) error {
	if r.BlackoutOnly {
		return nil
	}
	for _, path := range r.ExcludePaths {
		if err := generic.CheckExcluded(c, path); err != nil {
			return err //nolint:wrapcheck // the refusal is the answer
		}
	}
	return nil
}

// JudgedPaths are the paths, PolicyPath and ExcludePaths, that the patterns
// judge r's file by in place of its permission path. They are kept with the
// copy, since a route that reaches it by its path cannot derive them: the
// URL a redirect ended at does not give the one the package's index names.
// A BlackoutOnly read asks no pattern and has none.
func (r Resource) JudgedPaths() []string {
	if r.BlackoutOnly {
		return nil
	}
	if r.PolicyPath == "" {
		return r.ExcludePaths
	}
	return append([]string{r.PolicyPath}, r.ExcludePaths...)
}

// ReadPath is the path a read of r asks Read at, path unless r names a
// holder. Service.Read and the application's Revalidate both ask it.
func (r Resource) ReadPath(path string) string {
	if r.HolderPath != "" {
		return r.HolderPath
	}
	return path
}

// validHolderPath reports whether r's HolderPath, when set, is a decoded
// repository-relative item path on a read of pinned content, the only kind
// another file can be known to hold.
func validHolderPath(r Resource) bool {
	if r.HolderPath == "" {
		return true
	}
	if r.Kind != ResourceKindArtifact || r.Checksums.SHA256 == "" ||
		r.HolderPath != strings.Trim(r.HolderPath, "/") || strings.ContainsAny(r.HolderPath, "\r\n") {
		return false
	}
	_, _, _, err := kernel.SplitItemPath(r.HolderPath)
	return err == nil
}

// validPolicyPath reports whether r's PolicyPath, when set, and its
// ExcludePaths are decoded repository-relative item paths, as Path must be.
func validPolicyPath(r Resource) bool {
	valid := func(path string) bool {
		if path != strings.Trim(path, "/") || strings.ContainsAny(path, "\r\n") {
			return false
		}
		_, _, _, err := kernel.SplitItemPath(path)
		return err == nil
	}
	return (r.PolicyPath == "" || valid(r.PolicyPath)) &&
		!slices.ContainsFunc(r.ExcludePaths, func(path string) bool { return !valid(path) })
}

func authorizePath(q Request, checkedPath string) error {
	r := q.Resource
	if q.Access == nil {
		return ErrDenied
	}
	allows, at := q.Access.Allows, r.ReadPath(checkedPath)
	if r.PermissionFolder {
		allows = q.Access.AllowsFolder
	}
	if !allows(accessapi.ResourceArtifact,
		port.Target(q.Repo),
		at, accessapi.ActionRead) {
		return ErrDenied
	}
	if err := r.CheckPolicy(q.Repo, checkedPath); err != nil {
		return fmt.Errorf("source download: %w", err)
	}
	return nil
}

func permissionPath(r Resource) (string, error) {
	if !validPolicyPath(r) || !validHolderPath(r) {
		return "", ErrInvalidRequest
	}
	checkedPath := r.Path
	if r.PermissionRoot {
		if r.Kind == ResourceKindArtifact || r.Method != http.MethodGet || r.PermissionFolder ||
			r.PermissionPath != "" || r.Variant == "" || r.Validate == nil && r.ValidateMetadata == nil {
			return "", ErrInvalidRequest
		}
		checkedPath = ""
	}
	if r.PermissionFolder {
		if r.Kind == ResourceKindArtifact ||
			r.PermissionPath != strings.Trim(r.PermissionPath, "/") {
			return "", ErrInvalidRequest
		}
		if _, _, _, err := kernel.SplitItemPath(
			r.PermissionPath,
		); r.PermissionPath != "" &&
			err != nil {
			return "", ErrInvalidRequest
		}
		checkedPath = r.PermissionPath
	}
	if r.ChecksumOnly {
		file, ok := ChecksumSubject(checkedPath)
		if r.Kind != ResourceKindArtifact || !ok {
			return "", ErrInvalidRequest
		}
		checkedPath = file
	}
	return checkedPath, nil
}

// ChecksumSubject returns the file a ChecksumOnly resource's path names,
// less its .sha256, .sha512, .sha1 or .md5, and false for any other path.
func ChecksumSubject(path string) (string, bool) {
	for _, ext := range []string{".sha256", ".sha512", ".sha1", ".md5"} {
		if file, ok := strings.CutSuffix(path, ext); ok && file != "" &&
			!strings.HasSuffix(file, "/") {
			return file, true
		}
	}
	return "", false
}

func (s *Service) revalidate(ctx context.Context, q Request, p Permit) error {
	if s.Revalidate != nil {
		if err := s.Revalidate(ctx, q, p); err != nil {
			return safeError(err)
		}
	}
	return safeError(q.CheckPublication(ctx))
}

func validateResult(q Request, r Result) error {
	if (r.Item == nil) == (r.Stream == nil) {
		return ErrInvalidResult
	}
	if r.Item != nil {
		if r.Item.RepoKey != q.Repo.Key || !r.Item.Cached || r.Item.FullPath() != q.Resource.Path ||
			r.Item.Folder {
			return ErrInvalidResult
		}
		return nil
	}
	if r.Stream.Body == nil || r.Stream.Size < -1 ||
		(r.Stream.Status != http.StatusOK && r.Stream.Status != http.StatusPartialContent && r.Stream.Status != http.StatusNotModified) {
		return ErrInvalidResult
	}
	return nil
}

func closeResult(r Result) {
	if r.Stream != nil && r.Stream.Body != nil {
		_ = r.Stream.Body.Close()
	}
}

type ownedBody struct {
	io.ReadCloser
	once sync.Once
	stop func() bool
	err  error
}

func (b *ownedBody) close() error {
	b.once.Do(func() { b.err = b.ReadCloser.Close() })
	return b.err
}

func (b *ownedBody) Close() error {
	b.stop()
	return b.close()
}

// Keep a validated temporary file or stored metadata seekable so delivery can
// apply ranges and conditional requests without buffering it again.
type ownedSeekBody struct {
	*ownedBody
	seeker io.Seeker
}

func (b *ownedSeekBody) Seek(offset int64, whence int) (int64, error) {
	pos, err := b.seeker.Seek(offset, whence)
	if err != nil {
		return pos, fmt.Errorf("seek source body: %w", err)
	}
	return pos, nil
}

// Safe failures are protocol-independent. Routers map them to their own error
// envelopes; upstream response bodies, URLs and credentials are never messages.
var (
	ErrDenied         = errors.New("source: source read denied")
	ErrInvalidRequest = errors.New("source: invalid source request")
	ErrUnsupported    = errors.New("source: source kind or operation is not implemented")
	ErrUnavailable    = errors.New("source: source unavailable")
	ErrSuperseded     = errors.New("source: source configuration changed during retrieval")
	ErrInvalidResult  = errors.New("source: invalid source result")
)

// FailureKind distinguishes status-bearing faults for freshness policy.
type FailureKind int

// The failure kinds an HTTPError carries, which say what failed rather than
// which status to answer: an upstream HTTP status, an unreachable upstream,
// a timeout, a refused destination or TLS check, bytes that failed
// validation, or a response the protocol does not allow. The remote policy
// reads them to decide whether a stale entry may be served and whether the
// assumed-offline circuit counts the failure; adapters map the error to
// their own status and envelope.
const (
	FailureKindHTTP FailureKind = iota + 1
	FailureKindConnectivity
	FailureKindTimeout
	FailureKindSecurity
	FailureKindIntegrity
	FailureKindProtocol
)

// HTTPError preserves an approved status without its upstream body, URL or
// authentication challenge. Confirmed 404 uses kernel.ErrNotFound; other failures
// must never be recorded as negative cache entries.
type HTTPError struct {
	Kind       FailureKind
	Status     int
	RetryAfter time.Duration
}

// Error returns "source: " and the standard text of f's Status, never the
// upstream's body, URL or challenge, so the error is safe to log.
func (f *HTTPError) Error() string { return "source: " + http.StatusText(f.Status) }

func safeError(err error) error {
	if err == nil {
		return nil
	}
	// A failure of the server's own storage, including database lookups and
	// reads of its copy under check, is a server fault in the store's words, never the
	// upstream's, so it passes as it is and a router answers it 500
	// "internal error" as any other fault, not the 502 ErrUnavailable
	// would give.
	if errors.Is(err, format.ErrStorageFault) || errors.Is(err, kernel.ErrStore) {
		return err
	}
	// A transaction that a busy store could not begin is such a failure too,
	// but carries neither mark (kernel.ErrStoreBusy), and the callers that pass
	// over an upstream's failure recognise the server's by them.
	if errors.Is(err, kernel.ErrStoreBusy) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", format.ErrStorageFault, err)
	}
	// The storage quota's refusal of a cache fill is this server's own
	// answer, 7.x's 413, which names no upstream and no other caller.
	if errors.Is(err, kernel.ErrDiskQuota) || errors.Is(err, kernel.ErrStorageQuota) {
		return err
	}
	// A hardFail remote's failure names only the remote and the path.
	var hard *HardFailure
	if errors.As(err, &hard) {
		return &HardFailure{Repo: hard.Repo, Path: hard.Path, Err: safeError(hard.Err)}
	}
	var failure *HTTPError
	if errors.As(err, &failure) {
		if failure.Status == 401 || failure.Status == 403 || failure.Status == 429 ||
			(failure.Status >= 500 && failure.Status <= 599) {
			copy := *failure
			if copy.RetryAfter < 0 {
				copy.RetryAfter = 0
			}
			if copy.RetryAfter > 5*time.Minute {
				copy.RetryAfter = 5 * time.Minute
			}
			return &copy
		}
		return ErrUnavailable
	}
	// The download policy's refusal is the repository's own answer, in
	// messages artifactweave writes: a listing that checks each disclosed
	// release with CheckRead keeps a release whose file is refused, and a
	// read answers the policy's 404 rather than a gateway failure.
	if errors.As(err, new(*format.RejectionError)) {
		return err
	}
	// A refused cache fill names only the caller, the repository and the
	// path, which the item route answers in 7.x's words.
	if errors.As(err, new(*CacheFillDenied)) {
		return err
	}
	for _, allowed := range []error{
		ErrDenied, ErrInvalidRequest, ErrUnsupported,
		ErrUnavailable, ErrSuperseded, ErrInvalidResult, ErrAssumedOffline, kernel.ErrNotFound,
		context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, allowed) {
			return allowed
		}
	}
	return ErrUnavailable
}

func validateAdapterContract(r Resource) error {
	if err := validatePullStorageContract(r); err != nil {
		return err
	}
	if err := validateCocoaPodsGitContract(r); err != nil {
		return err
	}
	if r.Variant == "gitlfs-locks-v1" && validateGitLFSLocksGET(r) != nil {
		return ErrInvalidRequest
	}
	if invalidGitLFSObjectResource(r) {
		return ErrInvalidRequest
	}
	if invalidAdapterURLGuard(r) {
		return ErrInvalidRequest
	}
	if err := validateModuleLocationContract(r); err != nil {
		return err
	}
	if err := validateNuGetEmptyFeedContract(r); err != nil {
		return err
	}
	if err := validateSmartAQLContract(r); err != nil {
		return err
	}
	if err := validateSmartContract(r); err != nil {
		return err
	}
	if (r.Validate != nil || r.ValidateMetadata != nil) && r.Variant == "" {
		return ErrInvalidRequest
	}
	if r.ValidateMetadata != nil && (r.Kind == ResourceKindArtifact || r.Validate != nil) {
		return ErrInvalidRequest
	}
	if len(r.ExpectedContentTypes) > 0 {
		if r.Kind == ResourceKindArtifact || r.ExpectedContentType != "" ||
			(r.Validate == nil && r.ValidateMetadata == nil) ||
			len(r.ExpectedContentTypes) > 16 {
			return ErrInvalidRequest
		}
		seen := map[string]bool{}
		for _, raw := range r.ExpectedContentTypes {
			mt, params, err := mime.ParseMediaType(raw)
			if err != nil || mt != raw || len(params) != 0 || strings.Count(mt, "/") != 1 ||
				strings.Contains(mt, "*") ||
				seen[mt] {
				return ErrInvalidRequest
			}
			seen[mt] = true
		}
	}
	return nil
}

func validatePullStorageContract(r Resource) error {
	if !r.PullStorage {
		return nil
	}
	return validatePullStorageGET(r)
}

func validPullStorageRepresentation(r Resource) bool {
	return r.Kind == ResourceKindMetadata && r.Method == http.MethodGet && r.Transient && r.NoCacheFile &&
		r.ExternalURL != "" && r.CheckURL != nil && r.UpstreamPath == "" && r.EscapedPath == "" &&
		r.Variant == "replication-storage-v1" && r.ValidateMetadata != nil && r.Validate == nil &&
		!r.RequireSmart && r.SmartAQL == "" && len(r.PostBody) == 0 && !r.ChecksumOnly && !r.RepositoryFile &&
		r.SelectedContent == nil && r.Checksums == (kernel.Checksums{}) && r.Range == "" &&
		r.IfRange == "" && r.IfNoneMatch == "" && r.IfModifiedSince == ""
}

func validatePullStorageGET(r Resource) error {
	if !validPullStorageRepresentation(r) {
		return ErrInvalidRequest
	}
	u, err := url.Parse(r.ExternalURL)
	if err != nil || u.User != nil || u.Fragment != "" || !strings.Contains(u.Path, "/api/storage/") {
		return ErrInvalidRequest
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return ErrInvalidRequest
	}
	if len(query) == 0 || len(query) == 1 && len(query["properties"]) == 1 && query.Get("properties") == "" || validPullStorageList(query) {
		return nil
	}
	return ErrInvalidRequest
}

func validPullStorageList(query url.Values) bool {
	if len(query) != 3 && len(query) != 4 {
		return false
	}
	if len(query) == 4 && (len(query["mdTimestamps"]) != 1 || query.Get("mdTimestamps") != "1") {
		return false
	}
	return len(query["list"]) == 1 && query.Get("list") == "" &&
		len(query["deep"]) == 1 && (query.Get("deep") == "0" || query.Get("deep") == "1") &&
		len(query["listFolders"]) == 1 && query.Get("listFolders") == "0"
}

func invalidAdapterURLGuard(r Resource) bool {
	// Only a target outside the upstream may leave the upstream's state alone,
	// and its host must not be given the upstream's credentials.
	if r.SeparateHost && (r.ExternalURL == "" || !r.NoCrossOriginAuth || r.RequireSmart || r.SmartAQL != "") {
		return true
	}
	return r.CheckURL != nil &&
		(r.ExternalURL == "" && r.Variant != "gitlfs-locks-v1" || r.Variant == "")
}

func invalidGitLFSObjectResource(r Resource) bool {
	if len(r.GitLFSActionHeaders) > 0 &&
		(r.Variant != "gitlfs-object-v1" || r.ExternalURL == "" || !r.NoCrossOriginAuth) {
		return true
	}
	return r.Variant == "gitlfs-object-v1" &&
		(r.Kind != ResourceKindArtifact || r.Method != http.MethodGet ||
			r.Path != gitLFSObjectPath(r.Checksums.SHA256) ||
			r.Checksums.SHA256 == "" || r.Query != "" ||
			r.UpstreamPath != "" || r.Validate == nil)
}

func validateModuleLocationContract(r Resource) error {
	if !r.ModuleDownloadLocation && !r.ModuleVanityDocument && !r.ModuleChecksumDocument {
		return nil
	}
	if r.ModuleVanityDocument && r.ModuleChecksumDocument {
		return ErrInvalidRequest
	}
	if (r.ModuleVanityDocument || r.ModuleChecksumDocument) && (r.ModuleDownloadLocation || r.NuGetEmptyFeed || r.RequireSmart || r.SmartAQL != "" ||
		r.ExternalURL == "" || r.CheckURL == nil) {
		return ErrInvalidRequest
	}
	if r.Kind != ResourceKindMetadata || r.Method != http.MethodGet ||
		r.ValidateMetadata == nil || r.Variant == "" || r.Checksums != (kernel.Checksums{}) ||
		r.ExpectedContentType != "application/json" || len(r.ExpectedContentTypes) > 0 {
		return ErrInvalidRequest
	}
	return nil
}

func validateNuGetEmptyFeedContract(r Resource) error {
	if !r.NuGetEmptyFeed {
		return nil
	}
	if r.Kind != ResourceKindMetadata || r.Method != http.MethodGet ||
		r.ValidateMetadata == nil || r.Variant == "" || r.Checksums != (kernel.Checksums{}) ||
		(r.ExpectedContentType != "application/atom+xml" && !slices.Contains(r.ExpectedContentTypes, "application/atom+xml")) {
		return ErrInvalidRequest
	}
	return nil
}

func validateSmartContract(r Resource) error {
	if r.RequireSmart &&
		(r.Kind != ResourceKindMetadata || r.ExternalURL == "" || r.Variant == "" || r.Validate == nil && r.ValidateMetadata == nil) {
		return ErrInvalidRequest
	}
	return nil
}

func validateSmartAQLContract(r Resource) error {
	if r.SmartAQL == "" {
		return nil
	}
	if !r.RequireSmart || r.Method != http.MethodGet || r.ValidateMetadata == nil ||
		r.ExpectedContentType != "application/json" ||
		len(r.ExpectedContentTypes) > 0 ||
		r.ModuleDownloadLocation || r.ModuleVanityDocument || r.ModuleChecksumDocument ||
		!r.PermissionFolder ||
		r.PermissionPath != "" ||
		r.Checksums != (kernel.Checksums{}) {
		return ErrInvalidRequest
	}
	parsed, err := aql.Parse(r.SmartAQL)
	if err != nil || parsed.Transitive || !parsed.HasLimit || parsed.Limit > 10001 {
		return ErrInvalidRequest
	}
	if _, err = parsed.TransitiveTarget(); err != nil {
		return ErrInvalidRequest
	}
	return nil
}
