package itemkit

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Store is what the item kit reads and writes, and what it hands on to its
// overlays and to the handlers built on it (Content): the item service's
// store (item.Store), over which the kit builds the item service and queues
// and awaits derived work, with the upload sessions, which the Docker REST
// operations' registry service keeps (registry.Store). It names no access
// or configuration-module store: the kit reaches the access module through
// Deps.Access. Durable hosted-response admission is part of this contract so
// interface-embedding wrappers retain it. Each composite store in app is a Store.
type Store interface {
	item.Store
	CleanupExclusions() artifactsapi.CleanupExclusions
	Uploads() session.UploadStore
	VirtualCopies() virtual.CopyStore
}

// Deps is what the item kit reads: the stores and services an item request
// reaches, and the hooks the composition supplies. The kit never reads the
// configuration module's core: the descriptor reaches it as
// DownloadRedirectMinSize.
type Deps struct {
	// Store is the metadata store; nil answers every item route like an
	// unimplemented operation (Content).
	Store Store
	// Blobs is the blob store files are served from and written to.
	Blobs blob.Store
	// Keys derives the key for short-lived download URLs.
	Keys *crypt.Keyring
	// Redirect tunes the download redirect policy (decision 0029).
	Redirect Redirect
	// RemoteSources is the direct remote read boundary; nil keeps remote
	// repositories cache-only. RegistrySources is Docker's, OCI's and OCI
	// Helm's.
	RemoteSources, RegistrySources *source.Service
	// Work is the runtime's work queue; nil writes derived work to the
	// store's queue directly (decision 0033).
	Work *work.Queue
	// Formats returns a package type's format; nil means FormatSettings.For.
	Formats format.Registry
	// FormatSettings are the formats' server-wide options.
	FormatSettings ecosystem.Settings
	// Access is the access module's API: the authorizer behind ItemCaller
	// and AccessFor, the key pairs and the reindex authentication.
	Access accessapi.API
	// EdgeRole makes this instance an edge (distribution.edge_role): the
	// item service it builds refuses a client's write into every local or
	// federated repository but artifactory-edge-uploads (item.Service
	// .EdgeRole), and the repositories API applies the edge's refusals
	// (decision 0023, "Edge role").
	EdgeRole bool
	// Gate is the before-action gate the artifacts module holds
	// (RegisterGate): every download of an item's content asks it first
	// (beforeDownload). Nil lets every download proceed.
	Gate artifactsapi.Gate
	// Protector says which files a live promotion of a release bundle v2
	// version holds (the releases module's binding). Items copies it into
	// the item service, which refuses a delete, a write over and a move of
	// such a file. Nil protects nothing.
	Protector artifactsapi.ItemProtector
	// ManifestAnnotations decides a client's property change on the signed
	// statement of a release bundle v2 version (the releases module's
	// binding). Items does not copy it: only the storage API's property
	// routes give it to the service they build, so AQL and every other
	// road keep the storing repository's refusal. Nil keeps it for all.
	ManifestAnnotations artifactsapi.ManifestAnnotations
	// After is the after-action hook the artifacts module holds
	// (RegisterAfterHook): TrackDownloads hands it every download's
	// outcome (HOOK-09). Nil stages nothing and tracks nothing.
	After artifactsapi.AfterHook
	// Remote is the remote Workers the artifacts module holds
	// (RegisterRemoteHooks), which its remote policies run (HOOK-10, HOOK-11):
	// TrackRemoteReads hands them each read's downstream request. Nil
	// hands nothing.
	Remote artifactsapi.RemoteHooks
	// EnforceIdenticalChecksumDeploy makes a deploy that declares checksums,
	// over a file with the same content, need the delete permission
	// (MayBeIdentical).
	EnforceIdenticalChecksumDeploy bool
	// DownloadRedirectMinSize reads the descriptor's minimum redirect size
	// on each redirect: ok false leaves Redirect.MinSize, and an error is
	// logged and leaves it too. Nil means no descriptor.
	DownloadRedirectMinSize func(context.Context) (int64, bool, error)
	// Logger receives the kit's logs; nil means slog.Default.
	Logger *slog.Logger
	// Overlays are the format routes an item GET tries before the generic
	// lookup, in dispatch order; GetItem stops at the first that answers.
	// Order matters: a format route takes precedence over the generic
	// lookup, and over every overlay after it.
	Overlays []Overlay
	// Private reports a path only its format's own protocol serves, whose
	// content the generic routes never hand out: a checksum deploy may not
	// reuse such a file's content. Nil reports no path private. Trash and
	// transfer test the format predicates themselves, because each one
	// relocates and archives its paths by its own rule.
	Private func(c repo.Config, path string) bool
	// PackageOptions are the router kit's options, which an overlay that
	// merges a virtual repository's index builds its kit over (Packages):
	// the store the walk reads members in, the merged metadata cache and
	// the logger. The artifacts partial sets them to its protocols'
	// (artifactshttp.New); without a store Packages fails.
	PackageOptions pkgroute.Options
}

// Overlay answers an item GET that a format serves itself, such as a
// virtual repository's generated index, and reports whether it wrote the
// response; false hands the request to the next overlay and then to the
// generic lookup. acc is the caller's access, and cached whether c's key
// named a remote repository's cache.
type Overlay func(
	k *Kit,
	w http.ResponseWriter,
	r *http.Request,
	st Store,
	c repo.Config,
	cached bool,
	req ItemRequest,
	p kernel.Principal,
	acc Access,
) bool

// Kit holds the item helpers that the artifacts management handlers and the
// ecosystem root handlers share. Build one with New, which sets what the
// zero value lacks.
type Kit struct {
	Deps
	// signWarn throttles the log line for a failing download-redirect
	// signer.
	signWarn *throttle
}

// New returns a kit over d. It does no I/O.
func New(d Deps) *Kit {
	if d.Private == nil {
		d.Private = func(repo.Config, string) bool { return false }
	}
	return &Kit{Deps: d, signWarn: newThrottle(signWarnEvery)}
}

// Content returns the store. A router built without one (tests of the
// routing alone) answers like an unimplemented operation.
func (s *Kit) Content() (Store, error) {
	if s.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	return s.Store, nil
}

// InternalError logs err and returns a 500 that names nothing internal, or,
// where a busy store made a GET or HEAD fail, httpkit.BusyRead's 503.
func (s *Kit) InternalError(ctx context.Context, op string, err error) error {
	s.Log().ErrorContext(ctx, op, "request_id", httpkit.RequestIDFrom(ctx), "error", err)
	return httpkit.MarkBusy(err, apierror.New(http.StatusInternalServerError, "internal error")) //nolint:wrapcheck // the answer the route writes
}

// Log is the configured logger, or slog's default for handlers built
// without one in tests.
func (s *Kit) Log() *slog.Logger {
	if s.Logger == nil {
		return slog.Default()
	}
	return s.Logger
}

// NotFoundRepo is the 404 for a repository key that names none.
func NotFoundRepo(key string) error {
	return apierror.New(http.StatusNotFound, fmt.Sprintf("Repository '%s' does not exist", key))
}

// View is the configuration a reader receives: everything but secrets, with
// the fields 7.x's read model derives (repo.Full), when whole, as an
// administrator reads it, and the public subset otherwise.
func View(whole bool, c repo.Config) repo.Config {
	if whole {
		return repo.Full(c)
	}
	return repo.Public(c)
}
