package remote

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Store is the persistence that the policy, Smart Remote and the ecosystem
// remote rules reach through Policy.Store: the remote cache, repositories
// and items, the work queue and the lease table, in transactions. Every
// call made inside a policy transaction joins it, and work.New builds the
// Smart and Maven companion queues on it, so work they enqueue exists
// exactly when the change that needs it commits (decision 0033).
// CheckCurrent is handed it. It names no access store: credentials reach
// the policy through Options. Each composite store in app is a Store.
type Store interface {
	tx.Runner
	tx.ReadRunner
	RemoteCache() port.RemoteCacheStore
	Repos() port.RepoStore
	Items() port.ItemStore
	WorkQueue() work.WorkQueue
	Leases() work.LeaseStore
}

// Policy implements the shared remote retrieval table. Authorization belongs to
// source.Service; CheckCurrent repeats it inside the short publication transaction
// and verifies the effective credential revision without network access.
type Policy struct {
	// Recorder is nil when metrics are disabled.
	Recorder *Recorder
	// MetadataChanged observes successful metadata publication or a remote miss.
	// Composition uses it for Helm merged-index invalidation only.
	MetadataChanged func(context.Context, repo.Config, string)
	// Smart reads, in place of the policy, every request whose context
	// carries no WithSmart mark; NewSmart in artifacts/core/remote/smart
	// installs itself here. Nil leaves every read to the policy.
	Smart Interceptor
	// Fetch overrides only the protocol exchange. Authentication adapters retain
	// the source identity and credential revision used by this cache operation.
	Fetch func(context.Context, source.Request, source.Permit, Options, Request) (*http.Response, error)
	// GitFetch answers a request for a CocoaPods Git checkout (q.Resource.CocoaPodsGit
	// set). The application installs cocoapods.FetchCocoaPodsGit; nil answers
	// source.ErrUnsupported, as a policy without a pool does.
	GitFetch func(ctx context.Context, p *Policy, q source.Request, permit source.Permit, opts Options) (*http.Response, error)
	// PrepareUpload performs bounded adapter work outside SQL, after the main
	// response succeeds and before validation/publication. It uses the same
	// transport security and cannot replace the final CheckCurrent fence.
	PrepareUpload func(context.Context, source.Request, source.Permit, Options, *item.CacheUpload) error
	// ProjectResponse may rewrite an upstream response before admission, for a
	// format whose protocol gives a status a meaning of its own (NuGet v2 reads a
	// bodyless 204 as an empty feed). It runs after the module-location projection
	// and before missing-status normalisation; nil leaves every response as sent.
	// The application installs nuget.ProjectEmptyFeed. A hook that replaces
	// res.Body closes the body it replaces; the policy closes whichever body res
	// holds when the fetch ends. An error it returns ends the fetch as it is, with
	// no fallback to a cached copy, so it is one of the source service's errors.
	ProjectResponse func(q source.Request, res *http.Response) error
	Store           Store
	Blobs           blob.Store
	Items           *item.Service
	// Pool opens the upstream connections. Left nil, with Fetch nil too, every
	// read that needs the network answers source.ErrUnavailable. Assign a
	// *Pool only when it is not nil: a nil *Pool is a non-nil Upstream, which
	// passes that check and the format rules' own.
	Pool         Upstream
	Options      func(context.Context, repo.Config) (Options, error)
	CheckCurrent func(context.Context, Store, source.Request, source.Permit, string) error
	// GuardAuthority joins publication's transaction before a source, work or
	// admission lock. CheckCurrent still refreshes the credential and policy.
	GuardAuthority func(context.Context) error
	// EdgeRole refuses, on an edge, a read that would ask the upstream of a
	// remote repository that is not a Smart Remote (edgeRefusal).
	EdgeRole bool
	// Hooks runs the remote Workers (HOOK-10, HOOK-11): ALT_REMOTE_PATH
	// before a read's first upstream exchange, BEFORE_REMOTE_INFO and
	// BEFORE_REMOTE_DOWNLOAD just before the exchanges they concern,
	// ALT_ALL_RESPONSES, ALT_RESPONSE and ALT_REMOTE_CONTENT on the
	// response, AFTER_REMOTE_DOWNLOAD once a fill has committed. The
	// workers module implements it and internal/app installs it through
	// the artifacts module. Nil runs none, and a read no worker wants
	// pays map lookups.
	Hooks artapi.RemoteHooks
	// Log receives the WARN line of an ALT_REMOTE_PATH worker's path the
	// policy ignores (HOOK-11); nil is slog.Default().
	Log *slog.Logger
	// Key is a stable keyring-derived HMAC key, never a logged cache identifier.
	Key           []byte
	Now           func() time.Time
	MetadataLimit int64
	flights       FlightGroup[fillResult]
	probes        FlightGroup[fillResult]
	capacity      Admission
}

// Guard takes the application's authority fence before consumer-owned locks.
// A standalone policy without project authorization has no guard to acquire.
func (p *Policy) Guard(ctx context.Context) error {
	if p.GuardAuthority == nil {
		return nil
	}
	return p.GuardAuthority(ctx) //nolint:wrapcheck // preserve the authority refusal
}

type fillResult struct {
	result      string
	key         model.RemoteCacheKey
	entry       model.RemoteCacheEntry
	isTransient bool
	failure     error
	// refused is the MIME refusal an expired entry was served despite
	// (Policy.refuse).
	refused *source.MIMERefusal
}

func (p *Policy) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Acquire waits for a slot of the policy's upstream capacity for repoKey,
// which Smart Remote's own peer requests share with the policy's fills: at
// most 8 active exchanges per repository and 64 in all, with up to 256
// callers queued per repository. It returns the release, which is safe to
// call more than once, or ErrBusy when the repository's queue is full, or
// the context's error, wrapped, when ctx ends first.
func (p *Policy) Acquire(ctx context.Context, repoKey string) (func(), error) {
	return p.capacity.Acquire(ctx, repoKey)
}

// BindAuthority pins the options revision for a format's cached intermediate.
// Cache-only/offline reads intentionally avoid credential resolution, just as
// Read does. Check is the existing no-network publication/delivery fence.
func (p *Policy) BindAuthority(ctx context.Context, q source.Request, permit source.Permit) (source.AuthorityBinding, error) {
	if permit.Intent == source.RetrievalIntentCacheOnly || !permit.UpstreamNetworkAllowed || enabled(q.Repo.Offline) {
		return source.AuthorityBinding{}, nil
	}
	if p.Options == nil {
		return source.AuthorityBinding{}, source.ErrUnavailable
	}
	opts, err := p.Options(ctx, q.Repo)
	if err != nil {
		return source.AuthorityBinding{}, PolicyError(err)
	}
	if err := p.Check(ctx, q, permit, opts.Revision); err != nil {
		return source.AuthorityBinding{}, err
	}
	return source.AuthorityBinding{Revision: opts.Revision, Revalidate: func(ctx context.Context) error {
		return p.Check(ctx, q, permit, opts.Revision)
	}}, nil
}

// Read is the source.Backend that the source service's HTTP kind calls once
// it has authorised q. It serves a fresh cached entry, otherwise revalidates
// or fetches from the upstream (one shared fill per cache key and source
// identity, within Acquire's capacity), and falls back to a stale entry on
// the failures decision 0007 allows. A cache-only intent, a permit without
// upstream network access, an offline repository and a derived resource
// read the cache alone. A HEAD fills the cache as a GET does and is answered
// from the copy kept; a read that keeps nothing (storeArtifactsLocally
// false, a checksum-only or transient resource) and a checksum request's
// HEAD have an upstream exchange of their own, a HEAD for a HEAD. A caller
// who may not fill the cache (source.AuthorizeFill) is answered from the
// upstream's info alone (withoutFill), and while the upstream is assumed
// offline a read asks it nothing (offline). With an Interceptor installed,
// a read that WithSmart has not marked goes to it first. Errors:
// source.ErrUnavailable when the hooks a fetch needs are not installed,
// a *source.CacheFillDenied for a file such a caller would fill,
// source.ErrAssumedOffline for a miss while the upstream is assumed
// offline, kernel.ErrNotFound for a fresh negative entry,
// source.ErrSuperseded when the credential revision moved on, and
// PolicyError's mapping of upstream and capacity failures. A successful
// result's Revalidate repeats Check before disclosure.
func (p *Policy) Read(
	ctx context.Context,
	q source.Request,
	permit source.Permit,
) (out source.Result, retErr error) {
	// Smart delegates cache reads back here. Only the inner call owns the
	// cache result, including for each waiter on a shared fill.
	if p.Smart != nil && ctx.Value(smartKey{}) == nil {
		out, retErr = p.Smart.Read(ctx, q, permit)
		return selectedAnswer(q, out, retErr)
	}
	kind := "miss"
	out, retErr = p.readCache(ctx, q, permit, &kind)
	out, retErr = selectedAnswer(q, out, retErr)
	if p.Recorder != nil {
		p.Recorder.read(ctx, q.Repo.Key, kind, retErr)
	}
	return out, retErr
}

func (p *Policy) readCache(ctx context.Context, q source.Request, permit source.Permit, resultKind *string) (out source.Result, retErr error) {
	var revision string
	defer func() {
		if retErr == nil && revision != "" {
			out.Revalidate = func(current context.Context) error { return p.Check(current, q, permit, revision) }
			out.RejectMetadata = p.fenceModuleChecksumRejection(q, permit, revision, out.RejectMetadata)
		}
	}()
	if enabled(q.Repo.Offline) {
		*resultKind = "stale"
		return p.cachedOnly(ctx, q)
	}
	if permit.Intent == source.RetrievalIntentCacheOnly || !permit.UpstreamNetworkAllowed || p.kind(q) == model.RemoteDerived {
		*resultKind = "hit"
		return p.cachedOnly(ctx, q)
	}
	if p.Options == nil || (p.Pool == nil && p.Fetch == nil) || len(p.Key) == 0 {
		return source.Result{}, source.ErrUnavailable
	}
	opts, err := p.Options(ctx, q.Repo)
	if err != nil {
		return source.Result{}, PolicyError(err)
	}
	if !mavenCompanionRevision(ctx, opts.Revision) {
		return source.Result{}, source.ErrSuperseded
	}
	revision = opts.Revision
	key := p.CacheKey(q, opts.Revision)
	noStore := transientResource(q)
	if !noStore {
		if result, kind, readErr := p.cachedAnswer(ctx, q, permit, key); kind != "" {
			*resultKind = kind
			return result, readErr
		}
	}
	responseCtx := ctx
	ctx, cancel := MetadataContext(ctx, q)
	defer cancel()
	release, err := p.admitUpstream(ctx, q, opts.Revision)
	if err != nil {
		return source.Result{}, err
	}
	defer release()
	// The remote Workers (HOOK-10) run inside the exchanges they concern,
	// just before each is sent, so a read the cache, an offline state or a
	// cooldown answers runs none. A read one of them could select never
	// shares a flight: the headers and the refusal its workers decide are
	// for its own exchange [I].
	hooks := p.hooksFor(q)
	ctx = withHooks(ctx, hooks)
	// Checked before the read joins a flight: 7.x checks the deploy path
	// before it waits on another request's download of the same path
	// (RemoteRepoBase.downloadAndSave), so a caller who may not fill the
	// cache never takes a copy another caller is fetching.
	if denied := fillDenied(q, noStore); denied != nil {
		return p.withoutFill(ctx, responseCtx, q, permit, opts, key, denied, resultKind)
	}
	if noStore || q.Resource.Method == http.MethodHead && q.Resource.ChecksumRequest {
		// These requests own their response: a stream or a bodyless HEAD
		// must never become the shared result of a persistent fill. A
		// checksum request's HEAD sends the upstream a HEAD only: 7.161.26's
		// DownloadServiceImpl.respond hands a checksum request, HEAD or GET,
		// to respondForChecksumRequest, which answers from the file's info
		// and never downloads it. The item route sends a checksum request
		// for a file the cache does not hold as a HEAD (#1476); one for a
		// copy the cache holds stays a GET, which reads that copy and may
		// refresh it, as the remote retrieval contract records.
		return p.direct(ctx, q, permit, opts, key, noStore, resultKind)
	}
	// A returning hop into this exact fill must reach the next HTTP hop's
	// recursion guard without joining itself or superseding its cache token.
	// The original fill owns persistence; this nested read owns its response.
	if returningOrigin(ctx) && p.flights.Active(p.selectedFlightKey(q, key, permit.Identity)) {
		return p.direct(ctx, q, permit, opts, key, true, resultKind)
	}
	filled, served, err := p.fillShared(ctx, responseCtx, q, permit, opts, key, hooks != nil)
	if filled.result != "" {
		*resultKind = filled.result
	}
	if served != nil {
		*resultKind = "hit"
		return *served, nil
	}
	if err != nil {
		return source.Result{}, err
	}
	if err = p.Check(ctx, q, permit, opts.Revision); err != nil {
		return source.Result{}, PolicyError(err)
	}
	if filled.isTransient {
		// A previously unknown no-store/Vary response cannot be handed to
		// multiple owners. Discard the shared candidate and fetch one owned
		// transient representation per caller; no persistent entry is made.
		return p.direct(ctx, q, permit, opts, key, true, resultKind)
	}
	if filled.failure != nil {
		filled, err = p.fallback(q, key, filled.entry, filled.failure)
		if err != nil {
			return source.Result{}, err
		}
	}
	result, err := p.resultFor(responseCtx, q, filled.entry)
	result.Refused = filled.refused
	return result, err
}

// fillShared fills the cache for q through the flight its path shares,
// or, for a read remote Workers select (hooked), alone. served is the
// cache's answer where a hooked fill was superseded by another's.
func (p *Policy) fillShared(
	ctx, responseCtx context.Context, q source.Request, permit source.Permit, opts Options,
	key model.RemoteCacheKey, hooked bool,
) (filled fillResult, served *source.Result, err error) {
	// 7.161.26's DownloadServiceImpl.respond answers a HEAD from the
	// upstream's info alone only where the remote stores nothing,
	// "otherwise download the artifact normally and return the full info
	// for the head request". Filled as a GET, a HEAD joins a GET's flight
	// for the same path, and its answer is the kept copy's, as a warm
	// HEAD's is.
	fillQ := q
	if q.Resource.Method == http.MethodHead {
		fillQ.Resource.Method = http.MethodGet
	}
	if !hooked {
		filled, err = p.flights.Do(ctx, p.selectedFlightKey(q, key, permit.Identity),
			func(shared context.Context) (fillResult, error) { return p.fill(shared, fillQ, permit, opts, key) })
		return filled, nil, err
	}
	filled, err = p.fill(ctx, fillQ, permit, opts, key)
	// Two such reads of one path fill side by side, and the one whose
	// cache token the other's publication moved on is superseded. It
	// serves the copy the other published, as a flight's joiner would
	// have [I]; a source that really changed has no such copy.
	if errors.Is(err, source.ErrSuperseded) {
		if result, kind, readErr := p.cachedAnswer(responseCtx, q, permit, key); kind == "hit" && readErr == nil {
			return filled, &result, nil
		}
	}
	return filled, nil, err
}

// cachedAnswer answers q from the entry the cache keeps at key where that
// entry decides the read: a fresh negative entry is the miss, and a fresh
// copy is served. An empty kind sends the read on to the upstream.
func (p *Policy) cachedAnswer(
	ctx context.Context,
	q source.Request,
	permit source.Permit,
	key model.RemoteCacheKey,
) (result source.Result, kind string, err error) {
	entry, err := p.ReadEntry(ctx, key, permit)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return source.Result{}, "", nil
	case err != nil:
		return source.Result{}, "error", err
	case p.negativeFresh(q, entry):
		return source.Result{}, "negative_hit", kernel.ErrNotFound
	case p.fresh(q, entry):
		result, err = p.resultFor(ctx, q, entry)
		return result, "hit", err
	}
	return source.Result{}, "", nil
}

func transientResource(q source.Request) bool {
	return q.Resource.ChecksumOnly || q.Resource.Transient ||
		q.Repo.StoreArtifactsLocally != nil && !*q.Repo.StoreArtifactsLocally
}

// MetadataContext bounds a metadata exchange by the repository's metadata
// retrieval timeout, 60 seconds when unset; an artifact request, or a
// timeout of zero or less, keeps ctx as it is. The caller calls the cancel
// function in every case.
func MetadataContext(ctx context.Context, q source.Request) (context.Context, context.CancelFunc) {
	if q.Resource.Kind == source.ResourceKindArtifact {
		return ctx, func() {}
	}
	seconds := 60
	if q.Repo.MetadataRetrievalTimeoutSecs != nil {
		seconds = *q.Repo.MetadataRetrievalTimeoutSecs
	}
	if seconds <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
}

func (p *Policy) cachedOnly(ctx context.Context, q source.Request) (source.Result, error) {
	// An evidence file is an item with no retrieval entry, whatever kind
	// the request or the format takes its path for.
	if p.kind(q) == model.RemoteMetadata && !artapi.IsEvidencePath(q.Resource.Path) {
		// Cache-only reads deliberately do not resolve credentials or DNS. Retained
		// raw metadata is separate from locally generated package indexes.
		variant := p.CacheKey(q, "").Variant
		var newest model.RemoteCacheEntry
		page := kernel.Page{Limit: 128}
		for {
			entries, next, err := p.Store.RemoteCache().List(ctx, q.Repo.Key, q.Resource.Path, page)
			if err != nil {
				return source.Result{}, fmt.Errorf("list cached metadata: %w", err)
			}
			for _, e := range entries {
				if e.Token.Key.Path == q.Resource.Path && e.Token.Key.Variant == variant &&
					e.Blob.Checksums.SHA256 != "" &&
					(newest.Blob.Checksums.SHA256 == "" || e.FetchedAt.After(newest.FetchedAt)) {
					newest = e
				}
			}
			if next == "" {
				break
			}
			page.After = next
		}
		return p.result(ctx, newest)
	}
	it, err := p.Store.Items().Get(ctx, q.Repo.Key, true, q.Resource.Path)
	if err != nil {
		return source.Result{}, fmt.Errorf("read remote cache: %w", err)
	}
	if q.Resource.Checksums != (kernel.Checksums{}) {
		want, parseErr := item.ParseChecksums(q.Resource.Checksums)
		if parseErr != nil {
			return source.Result{}, PolicyError(parseErr)
		}
		if verifyErr := blob.Verify(
			blob.Digests{SHA256: want.SHA256, SHA512: want.SHA512, SHA1: want.SHA1, MD5: want.MD5},
			blob.Digests{
				SHA256: it.Actual.SHA256,
				SHA512: it.Actual.SHA512,
				SHA1:   it.Actual.SHA1,
				MD5:    it.Actual.MD5,
			},
		); verifyErr != nil {
			return source.Result{}, PolicyError(verifyErr)
		}
	}
	return source.Result{Item: &it}, nil
}

// CacheKey is the remote cache key of q under the credential revision: the
// repository key and resource path, revision as SettingsRevision, and as
// Variant a keyed HMAC-SHA256 (Key) of every term that changes the
// representation. The terms are the resource's kind, mutability, escaped
// path, variant and Accept (the adapter's own, never the client's, so a
// file is cached once whatever clients accept, #1390), its query when the
// repository propagates query parameters, its upstream path, external URL
// (not for a Git LFS object, which its SHA-256 names), checksums and
// expected content type when any is set, and
// each opt-in rule set on it, the NuGet empty feed ("nuget-empty-feed-v1") and
// the accepted media types among them, and a project-scoped remote's caller
// for its metadata. The keyed fingerprint keeps sensitive
// query values out of an observable key. Cached entries are stored under the
// key, so each term's encoding must stay as it is, and a new opt-in term is
// added only when its option is set, which leaves every existing key unchanged.
// It reads neither the store nor the network.
func (p *Policy) CacheKey(q source.Request, revision string) model.RemoteCacheKey {
	query := ""
	if enabled(q.Repo.PropagateQueryParams) {
		query = q.Resource.Query
	}
	identity := []any{
		q.Resource.Kind, q.Resource.Mutable, q.Resource.EscapedPath,
		q.Resource.Variant, q.Resource.Accept, query,
	}
	// Preserve existing generic cache keys across this opt-in extension.
	externalURL := q.Resource.ExternalURL
	// An LFS object is named and validated by its SHA-256. Batch actions may
	// rotate their signed URL, while the verified object keeps one cache key.
	if q.Repo.PackageType == repo.GitLFS && q.Resource.Variant == "gitlfs-object-v1" {
		externalURL = ""
	}
	if q.Resource.UpstreamPath != "" || externalURL != "" ||
		q.Resource.Checksums != (kernel.Checksums{}) || q.Resource.ExpectedContentType != "" {
		identity = append(identity, q.Resource.UpstreamPath, externalURL,
			q.Resource.Checksums, q.Resource.ExpectedContentType)
	}
	if q.Resource.ModuleDownloadLocation {
		identity = append(identity, "module-download-location-v1")
	}
	if q.Resource.ModuleVanityDocument {
		identity = append(identity, "module-vanity-document-v1")
	}
	if q.Resource.ModuleChecksumDocument {
		identity = append(identity, "module-checksum-document-v1")
	}
	if q.Resource.NuGetEmptyFeed {
		identity = append(identity, "nuget-empty-feed-v1")
	}
	if q.Resource.GoneIsMissing {
		identity = append(identity, "gone-is-missing")
	}
	if q.Resource.RequireSmart {
		identity = append(identity, "require-smart-v1")
	}
	if len(q.Resource.ExpectedContentTypes) > 0 {
		identity = append(identity, q.Resource.ExpectedContentTypes)
	}
	// A project-scoped remote's metadata is what the shared repository lists
	// for this caller, filtered by the caller's rights (an npm packument
	// keeps only the versions the caller may read), so each caller's is kept
	// apart and none is served to another (#487) [I].
	if q.Repo.ProjectScoped() && q.Resource.Kind != source.ResourceKindArtifact {
		identity = append(identity, "project-caller-v1", q.Subject.Name)
	}
	b, _ := json.Marshal(identity)
	mac := hmac.New(sha256.New, p.Key)
	_, _ = mac.Write(b)
	return model.RemoteCacheKey{
		RepoKey:          q.Repo.Key,
		Path:             q.Resource.Path,
		Variant:          hex.EncodeToString(mac.Sum(nil)),
		SettingsRevision: revision,
	}
}

// FlightKey returns the key under which concurrent fills of key for one
// source identity share a single upstream exchange: the hex SHA-256 of both,
// so that callers with different credentials never share a response. Smart
// Remote keys its discovery flights the same way.
func (p *Policy) FlightKey(key model.RemoteCacheKey, identity model.SourceIdentity) string {
	b, _ := json.Marshal([]any{key, identity})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (p *Policy) kind(q source.Request) model.RemoteKind {
	if q.Resource.Kind != source.ResourceKindArtifact {
		return model.RemoteMetadata
	}
	if q.Resource.Mutable {
		return model.RemoteMutable
	}
	var h format.Handler = generic.Handler{}
	if p.Items != nil && p.Items.Formats != nil {
		h = p.Items.Formats(q.Repo.PackageType)
	}
	switch format.ClassOf(h, q.Repo, q.Resource.Path) {
	case format.ClassDerived:
		return model.RemoteDerived
	case format.ClassMetadata:
		return model.RemoteMetadata
	default:
		return model.RemoteUnique
	}
}

// ReadEntry returns the remote cache entry stored under key for the
// permit's source identity: an entry recorded under another identity
// answers kernel.ErrNotFound, as a missing one does, so a source that
// changed never reads its predecessor's state. A store error comes back
// wrapped.
func (p *Policy) ReadEntry(
	ctx context.Context,
	key model.RemoteCacheKey,
	permit source.Permit,
) (model.RemoteCacheEntry, error) {
	e, err := p.Store.RemoteCache().Read(ctx, key)
	if err != nil {
		// A stored item can have been replaced by another representation at
		// the same path. A miss must discard its former checksum and clock.
		return model.RemoteCacheEntry{}, fmt.Errorf("read remote retrieval state: %w", err)
	}
	if e.Token.Source != permit.Identity {
		return model.RemoteCacheEntry{}, kernel.ErrNotFound
	}
	return e, nil
}

func (p *Policy) fresh(q source.Request, e model.RemoteCacheEntry) bool {
	if selected := q.Resource.SelectedContent; selected != nil && !selected.Matches(e.Blob.Size, e.Blob.Checksums) {
		return false
	}
	if q.Resource.RefreshMetadata && q.Resource.Kind == source.ResourceKindMetadata && !q.CacheOnly {
		return false
	}
	return Fresh(q.Repo, e, p.now())
}

// Fresh reports whether e, the remote cache entry of a copy the remote
// repository c keeps, may be served at now without asking the upstream:
// the rule Read applies to the entry it finds before it revalidates it. An
// entry without content, or one that records a miss, is not fresh. A
// unique file is, unless the upstream's Cache-Control said otherwise; any
// other copy is for c's retrievalCachePeriodSecs (7200 when unset) after
// it was last validated, or the shorter max-age it came with. A walk
// through a virtual repository judges a remote member's cached copy by it
// (itemkit), so the walk and a direct read of the member expire a copy at
// the same moment.
func Fresh(c repo.Config, e model.RemoteCacheEntry, now time.Time) bool {
	if e.Blob.Checksums.SHA256 == "" || !e.NegativeUntil.IsZero() {
		return false
	}
	ttl := 7200 * time.Second
	if c.RetrievalCachePeriodSecs != nil {
		ttl = time.Duration(*c.RetrievalCachePeriodSecs) * time.Second
	}
	return parseCacheRules(
		e.CacheControl,
	).fresh(e.Kind != model.RemoteUnique, e.ValidatedAt, now, ttl)
}

func (p *Policy) negativeFresh(q source.Request, e model.RemoteCacheEntry) bool {
	if q.Resource.SelectedContent != nil {
		return false
	}
	if q.Resource.RefreshMetadata && q.Resource.Kind == source.ResourceKindMetadata && !q.CacheOnly {
		return false
	}
	return (q.Repo.MissedRetrievalCachePeriodSecs == nil || *q.Repo.MissedRetrievalCachePeriodSecs > 0) &&
		e.NegativeUntil.After(p.now())
}

func (p *Policy) resultFor(
	ctx context.Context,
	q source.Request,
	e model.RemoteCacheEntry,
) (source.Result, error) {
	if q.Resource.Method == http.MethodHead && e.ItemID == 0 && e.Blob.Checksums.SHA256 != "" {
		modified, _ := http.ParseTime(e.LastModified)
		return source.Result{
			Metadata: source.MetadataResponse{BaseURL: e.MetadataBaseURL},
			Stream: &source.Stream{
				Body:   http.NoBody,
				Status: 200,
				Representation: source.Representation{
					Size:              e.Blob.Size,
					MediaType:         e.ContentType,
					Modified:          modified,
					Checksums:         e.Blob.Checksums,
					OriginalChecksums: e.OriginalChecksums,
				},
			},
		}, nil
	}
	result, err := p.result(ctx, e)
	if err == nil && q.Resource.ModuleChecksumDocument && !q.CacheOnly && !enabled(q.Repo.Offline) {
		result.RejectMetadata = p.rejectModuleChecksum(e.Token)
	}
	return result, err
}

func (p *Policy) result(ctx context.Context, e model.RemoteCacheEntry) (source.Result, error) {
	if e.ItemID > 0 {
		it, err := p.Store.Items().GetByID(ctx, e.ItemID)
		if err != nil {
			return source.Result{}, fmt.Errorf("read cached artifact: %w", err)
		}
		if it.Actual.SHA256 != e.Blob.Checksums.SHA256 {
			return source.Result{}, kernel.ErrNotFound
		}
		return source.Result{Item: &it, CacheEntry: kernel.Clone(&e), Used: p.used(e.Token)}, nil
	}
	if e.Blob.Checksums.SHA256 == "" {
		return source.Result{}, kernel.ErrNotFound
	}
	body, info, err := p.Blobs.Open(ctx, e.Blob.Checksums.SHA256)
	if err != nil {
		return source.Result{}, &source.ContentOpenError{Err: fmt.Errorf("open cached representation: %w", err)}
	}
	modified, _ := http.ParseTime(e.LastModified)
	return source.Result{
		CacheEntry: kernel.Clone(&e),
		Metadata:   source.MetadataResponse{BaseURL: e.MetadataBaseURL},
		Stream: &source.Stream{Body: body, Status: 200, Representation: source.Representation{
			Size:              info.Size,
			MediaType:         e.ContentType,
			Modified:          modified,
			Checksums:         e.Blob.Checksums,
			OriginalChecksums: e.OriginalChecksums,
		}},
		Used: p.used(e.Token),
	}, nil
}

func (p *Policy) used(token model.RemoteCacheToken) func(context.Context) error {
	return func(ctx context.Context) error {
		err := p.Store.RemoteCache().Touch(ctx, token, p.now())
		if errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("record remote cache use: %w", err)
		}
		return nil
	}
}

// TransportRequest is the upstream request for q: the resource's escaped
// path, or the path mapped to the upstream's layout, or its external URL,
// with its query, the adapter's Accept header and body. Given e, the cached complete
// representation of the same resource, it adds e's validator
// (If-None-Match, else If-Modified-Since) so that the upstream can answer
// 304; the caller's own validators never reach the upstream. Format rules
// build their extra exchanges, such as Maven's checksum sidecars, from it
// so that they go out as the policy's own requests do.
//
// The request's matrix parameters follow the path, after its last segment,
// as 7.x's HttpRepo.downloadResource (GET) and assembleRetrieveInfoUrl
// (HEAD) append buildRequestMatrixParams to the remote request URL. They
// are not part of the cache key, so the copy they fetch is cached at its
// bare path. An external URL names its own resource and takes none.
// Request.Matrix names them, so that the transport checks them by their
// own rule (CheckedMatrix) and the path before them as any path.
func TransportRequest(q source.Request, e model.RemoteCacheEntry) Request {
	path := q.Resource.EscapedPath
	if path == "" {
		path = (&url.URL{Path: q.Resource.Path}).EscapedPath()
	}
	if q.Resource.UpstreamPath != "" {
		path = q.Resource.UpstreamPath
	}
	query, matrix := q.Resource.Query, ""
	if q.Resource.ExternalURL != "" {
		path, query = "", ""
	} else {
		matrix = upstreamMatrix(q.MatrixParams)
		path += matrix
	}
	headers := make(http.Header)
	if q.Resource.Accept != "" {
		headers.Set("Accept", q.Resource.Accept)
	}
	if q.Repo.PackageType == repo.GitLFS && q.Resource.Variant == "gitlfs-locks-v1" {
		headers.Set("Content-Type", "application/vnd.git-lfs+json")
	}
	// The caller's validators describe downstream bytes. Only validators of
	// this exact complete upstream representation may revalidate its cache.
	selectedMatches := q.Resource.SelectedContent == nil || q.Resource.SelectedContent.Matches(e.Blob.Size, e.Blob.Checksums)
	if selectedMatches && e.Blob.Checksums.SHA256 != "" && !q.Resource.ModuleDownloadLocation && !q.Resource.ModuleVanityDocument && !q.Resource.ModuleChecksumDocument &&
		q.Resource.Method != http.MethodPost {
		if e.ETag != "" {
			headers.Set("If-None-Match", e.ETag)
		} else if e.LastModified != "" {
			headers.Set("If-Modified-Since", e.LastModified)
		}
	}
	return Request{
		Method:              q.Resource.Method,
		Body:                append([]byte(nil), q.Resource.PostBody...),
		Path:                path,
		Matrix:              matrix,
		Query:               query,
		ExternalURL:         q.Resource.ExternalURL,
		CheckURL:            q.Resource.CheckURL,
		NoCrossOriginAuth:   q.Resource.NoCrossOriginAuth,
		GitLFSActionHeaders: q.Resource.GitLFSActionHeaders.Clone(),
		Header:              headers,
		Metadata:            q.Resource.Kind != source.ResourceKindArtifact,
		Management:          q.Resource.PullStorage,
	}
}

// upstreamMatrix returns params as they follow the upstream path: one or
// more ";"-led parameters, with every byte that a path segment may not
// carry percent-encoded, so that "/", "?", "#" or a space in a key or value
// reaches the upstream as %2F, %3F, %23 or %20 rather than ending the path
// or starting a query or a fragment. A "%" that starts a valid escape is
// kept, since the item route hands over its parameters already escaped
// (pkgroute.UpstreamMatrix); a stray one becomes %25. A backslash, NUL, CR
// or LF travels as %5C, %00, %0D or %0A, the bytes 7.x sends for it
// (CheckedMatrix gives the 7.161.26 source).
//
// Two forms are left off whole, and the upstream is asked for the bare
// path: a string that does not start with ";", which appended as it is
// would join the last segment and name another file; and one CheckedMatrix
// refuses, whose decoded form holds a piece that reads as a dot segment,
// alone or before a ";", "?" or "#". 7.x sends such a value with its "/"
// and dots as they are, so the upstream resolves another file; escaped, it
// would still be a step for an upstream that decodes before it resolves,
// and the transport would refuse it.
func upstreamMatrix(params string) string {
	if !strings.HasPrefix(params, ";") {
		return ""
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(params))
	for i := 0; i < len(params); i++ {
		c := params[i]
		switch {
		case c == '%' && i+2 < len(params) && isHex(params[i+1]) && isHex(params[i+2]):
			b.WriteByte(c)
		case c != '%' && segmentByte(c):
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	out := b.String()
	if CheckedMatrix(out) != nil {
		return ""
	}
	return out
}

// segmentByte reports whether c may stand unescaped in a URL path segment
// (RFC 3986 pchar: unreserved, sub-delims, ":" and "@").
func segmentByte(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-._~!$&'()*+,;=:@", c) >= 0
}

// isHex reports whether c is a hexadecimal digit.
func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// PolicyError classifies a failure of the policy's own work for the source
// service: an error that already carries a *source.HTTPError keeps it; the
// sentinels a caller tests (source.ErrDenied, source.ErrSuperseded,
// kernel.ErrNotFound and context.Canceled) pass through, a store conflict
// reading as superseded; a timeout becomes a 504, a busy pool a 503, a
// security, connection or integrity failure a 502 of that kind, and
// anything else a 502 protocol failure. Format rules in the ecosystem
// slices return it unwrapped, as the policy does, so that the source
// service maps their failures as it maps the policy's own.
//
// A failure of the server's own storage while it keeps a remote file
// (*item.StorageFault: a failed read of the copy under check, a failed
// write of the copy, a failed call of the store that publishes it) passes
// through as it is, a server fault, where the error it brought about maps
// on its own to a 502 that serves no stale copy and that the
// assumed-offline circuit does not count (storageFault). Elsewhere, as for
// a read or write that timed out or ended short, that error maps as
// before, so the stale copy and the circuit are as they were.
func PolicyError(err error) error {
	var fault *item.StorageFault
	if errors.As(err, &fault) {
		return storageFault(err, PolicyError(fault.Err))
	}
	var typed *source.HTTPError
	if errors.As(err, &typed) {
		return typed
	}
	if errors.Is(err, kernel.ErrStoreBusy) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		// A transaction that a busy store could not begin carries no
		// kernel.ErrStore, by which the callers recognise the store's own
		// failures, and would answer 502 as the upstream's.
		return &item.StorageFault{Cause: err, Err: err}
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return &source.HTTPError{Status: 504, Kind: source.FailureKindTimeout}
	}
	switch {
	case errors.Is(err, source.ErrDenied):
		return source.ErrDenied
	case errors.Is(err, source.ErrSuperseded):
		return source.ErrSuperseded
	case errors.Is(err, kernel.ErrNotFound):
		return kernel.ErrNotFound
	case errors.Is(err, kernel.ErrConflict):
		return source.ErrSuperseded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return &source.HTTPError{Status: 504, Kind: source.FailureKindTimeout}
	case errors.Is(err, ErrBusy):
		return &source.HTTPError{Status: 503, Kind: source.FailureKindHTTP}
	case errors.Is(err, ErrSecurity), errors.Is(err, ErrRedirect):
		return &source.HTTPError{Status: 502, Kind: source.FailureKindSecurity}
	case errors.Is(err, ErrConnection), errors.Is(err, io.ErrUnexpectedEOF):
		return &source.HTTPError{Status: 502, Kind: source.FailureKindConnectivity}
	case errors.Is(err, item.ErrChecksumMismatch),
		errors.Is(err, item.ErrBadChecksum),
		errors.Is(err, item.ErrRemoteChecksumRequired),
		errors.Is(err, item.ErrRemoteMIME),
		errors.Is(err, item.ErrRemoteLength),
		errors.Is(err, item.ErrRemoteLimit),
		errors.Is(err, blob.ErrDigestMismatch):
		return &source.HTTPError{Status: 502, Kind: source.FailureKindIntegrity}
	default:
		return &source.HTTPError{Status: 502, Kind: source.FailureKindProtocol}
	}
}

// storageFault is fault, a failure of the server's own storage, when
// before, what the error it brought about maps to on its own, is a
// security, integrity or protocol failure answering 502 Bad Gateway: one
// that serves no stale copy (fallback) and that the assumed-offline
// circuit does not count (RecordFailure). That 502 blamed the upstream for
// a fault of the server's storage, which answers 500 "internal error"
// instead [I]: no JFrog source says what 7.x answers when its own storage
// fails, and a live capture cannot make it fail. Any other mapping is
// kept, so a stale copy is served where it was.
//
// Leaving the fault out of the circuit matches 7.x, which assumes a remote
// offline only for its HTTP client's failures, the upstream's unavailable
// statuses and a failed info request (HttpRepo.doExecuteMethod,
// RemoteRepoBase.interceptResponse and handleGenericException in
// 7.161.26, the only callers of putOffline), never for the save into its
// cache.
func storageFault(fault, before error) error {
	if errors.Is(before, format.ErrStorageFault) {
		// What fault brought about is a busy store's refusal, a fault too.
		return fault
	}
	var failure *source.HTTPError
	if !errors.As(before, &failure) || failure.Status != http.StatusBadGateway {
		return before
	}
	switch failure.Kind {
	case source.FailureKindSecurity, source.FailureKindIntegrity, source.FailureKindProtocol:
		return fault
	default:
		return before
	}
}
