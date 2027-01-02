package format

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Handler is one package type's required hooks. All run inside the
// transaction that changes the item, so an error rolls the change back.
type Handler interface {
	// Deployed runs after a file was stored at it (new or overwritten), by a
	// deploy, a copy, a move or a restore, once its properties are set.
	Deployed(ctx context.Context, env Env, c repo.Config, it model.Item) error
	// Deleting runs for each file before it is removed from the tree.
	Deleting(ctx context.Context, env Env, c repo.Config, it model.Item) error
	// Deleted runs once after a delete or a move removed items from the tree
	// and the item service pruned the versions left without files. A format
	// whose versions or packages depend on more than their own files (a
	// Docker tag exists while its folder holds a manifest) corrects the
	// index here.
	Deleted(ctx context.Context, env Env, c repo.Config, removed []model.Item) error
}

// ArchiveDeleting refreshes metadata before removal of exactly one verified
// file. It can inspect metadata and enqueue work in the transaction; blob
// reads and file-changing helpers are unavailable.
type ArchiveDeleting interface {
	ArchiveDeleting(context.Context, Env, repo.Config, model.Item) error
}

// ArchiveDeleted refreshes metadata after the verified files and empty
// package versions have been removed. wholeVersion reports a package move.
// Hooks can use ReindexArchive when reconstruction needs surviving content.
type ArchiveDeleted interface {
	ArchiveDeleted(ctx context.Context, env Env, cfg repo.Config, files []model.Item, wholeVersion bool) error
}

// Registry returns the format handler of a package type. The application
// builds it from the format registry's Settings.For; core services take it as
// a value because importing the registry would import every ecosystem slice,
// and the slices import core.
type Registry func(t repo.PackageType) Handler

// Store is what a format reads and writes through Env.Store, inside the
// operation's transaction: repositories, items, the package index and the
// remote cache. Every call joins the transaction ctx carries; inside a hook,
// Tx joins the operation's transaction rather than starting one of its own
// (tx.Runner). It has no blob index: a format reads content only through
// Env.Blobs (decision 0004). Each composite store in app is a Store, so
// every builder of Env keeps the value it passes.
type Store interface {
	tx.Runner
	Repos() port.RepoStore
	Items() port.ItemStore
	Packages() port.PackageStore
	RemoteCache() port.RemoteCacheStore
}

// Env is what a hook runs with. The item service builds one per operation;
// inside a hook, ctx carries the operation's transaction, which Store,
// Leases, WorkQueue, Keys, Derive and Enqueue join.
type Env struct {
	// ManifestAnnotation decides a client's property change on the signed
	// statement of a release bundle v2 version (artifacts/api
	// .ManifestAnnotations). It is nil in every service but the one that
	// serves the storage API's property routes, so every other road to a
	// property change keeps the storing repository's refusal.
	ManifestAnnotation func(ctx context.Context, repository, name, version string) error
	// Store is the metadata store, narrowed to what formats use.
	Store Store
	// Leases is the store's lease table. A format takes a write lock through
	// it inside the operation's transaction: Acquire and Release join the
	// transaction in ctx, so it must be the same store as Store.
	Leases work.LeaseStore
	// WorkQueue reads queued work, such as whether an index rebuild is
	// pending. A format asks for new work only through Enqueue, which waits
	// for the commit.
	WorkQueue work.WorkQueue
	// Keys reads the key pairs a format signs its metadata with, named by a
	// repository's primaryKeyPairRef or keyPair. Their private keys come
	// back unsealed, so a format never logs them (decision 0017). Like Store
	// it joins the transaction ctx carries. It is nil when the item service
	// has none, so a service that runs the derived work of a repository that
	// names a key pair must set it.
	Keys accessapi.Keys
	// Blobs reads stored content, such as the file a hook indexes. Formats
	// write content only through Derive and remove it only through
	// Underive.
	Blobs Blobs
	// Now is the clock.
	Now func() time.Time
	// Layouts resolves repository layouts by name, compiling each at most
	// once per operation.
	Layouts Layouts
	// Derive writes a derived item, such as maven-metadata.xml, inside the
	// current transaction without calling any hook, so a format's own
	// output never re-enters it. A format must not derive an item another
	// format would need to index.
	Derive func(ctx context.Context, d Derived) (model.Item, error)
	// Underive removes the file at path, which the format derived, without
	// any hook and past the trash can, releasing its content; nothing at
	// path is no error. A restore would bring back data the format
	// recomputes anyway. It does not ask whether a promotion holds the
	// file. Nix also removes a client's upload with it, the archive held
	// for a narinfo, so it asks Protected first.
	Underive func(ctx context.Context, c repo.Config, cached bool, path string) error
	// Protected reports whether a live promotion holds the file at path,
	// so that nothing but the promotion may remove it. It reads in the
	// transaction ctx carries. Nil, as in a service that only reads, means
	// that nothing is held.
	Protected func(ctx context.Context, c repo.Config, cached bool, path string) (bool, error)
	// Remove deletes the files at paths, of c's own content, as a client's
	// delete does: through every hook, the format's own included, and into
	// the trash can when it is on, recorded as deleted by by. It then
	// prunes the folders those deletes left empty, up to the repository
	// root. A path with nothing at it is skipped. It is one transaction, so
	// a failure removes none. Derived work removes deployed files with it,
	// such as Maven's maxUniqueSnapshots cleanup.
	Remove func(ctx context.Context, c repo.Config, paths []string, by string) error
	// Enqueue asks the persistent work queue for kind's work on key
	// (decision 0033). Called with a hook's ctx, the work is asked for
	// exactly when the write commits, and not at all after a rollback.
	Enqueue func(ctx context.Context, kind, key string, payload []byte) error
	// ReindexArchive queues maintenance for this archive's repository and
	// incarnation. It is available only inside archive metadata hooks.
	ReindexArchive func(context.Context) error
	// Move moves the file at from to to, both in c, as a move by the REST
	// API makes it, with every hook, by as its mover, and never over an
	// item at to. It returns why the file did not move, or "" once it has.
	// It is for a format's Work, such as npm's strict-layout conversion,
	// which moves files a client stored where the format cannot index them.
	Move func(ctx context.Context, c repo.Config, from, to, by string) (string, error)
	// Inspection is what the format's Inspect returned for the file being
	// written. It is nil when the format inspects nothing, and on a
	// restore, which runs inside its caller's transaction: a hook that needs
	// one then inspects the content itself.
	Inspection any
	// ReindexSource binds a remote rebuild to the source accepted when queued.
	// The format must recheck it in its publication transaction.
	ReindexSource *model.SourceIdentity
	// CheckReindex revalidates the original caller before publication of queued
	// remote maintenance. Trusted direct maintenance leaves it nil.
	CheckReindex func(context.Context) error
	// SkipProperties is set only by an explicit reindex operation that asks
	// the format to rebuild metadata without rewriting item properties.
	SkipProperties bool
}

// Blobs reads stored content: the read half of blob.Store.
type Blobs interface {
	// Open returns the content stored under a SHA-256 for random access;
	// the caller closes it.
	Open(ctx context.Context, sha256 string) (io.ReadSeekCloser, blob.Info, error)
	// Stat returns a blob's Info without opening it.
	Stat(ctx context.Context, sha256 string) (blob.Info, error)
}

// Layouts resolves a repository layout by name: one the descriptor stored,
// else a bundled one.
type Layouts interface {
	Layout(ctx context.Context, name string) (*layout.Layout, error)
}

// Derived is an item a format writes itself. Its content goes into the blob
// store and the item into the tree, replacing a file at Path; a folder in
// the way is an error.
type Derived struct {
	Repo   repo.Config
	Cached bool
	// Path is repository-relative, without a leading slash.
	Path       string
	Body       io.Reader
	Properties model.Properties
	// By is recorded as the item's creator and modifier.
	By string
}

// Op is the kind of write Admit is asked about.
type Op int

// Writes a format admits.
const (
	// OpDeploy stores content at a path: by upload, by checksum, or as an
	// entry of an exploded archive.
	OpDeploy Op = iota + 1
	// OpChecksum records a client checksum for the file at the path, from a
	// sidecar upload ("a/b.jar.sha1" names the file "a/b.jar").
	OpChecksum
	// OpCopy and OpMove land an existing file at the path.
	OpCopy
	OpMove
)

// Write is a file write as a format sees it before it happens.
type Write struct {
	// CachePolicy is a source-owned binding for cache publication only.
	// Ordinary deploys, copies and moves carry its zero value.
	CachePolicy CachePolicy
	// By is the actor recorded for a deploy, empty for other write kinds.
	// It binds staged publication to its creator without HTTP dependencies.
	By string
	Op Op
	// Path is the repository-relative target. Admit may change it, and the
	// write then lands there.
	Path   string
	Cached bool
	// Properties are set on the item with the write: a deploy's matrix
	// parameters, or the properties a copy or move carries over. Admit may
	// add or change them.
	Properties model.Properties
	// Requested are the matrix parameters a deploy was sent with, whether or
	// not they are stored: a caller who may not annotate stores none, yet
	// 7.161.26 still names a Maven snapshot from its build.timestamp
	// (UploadServiceUtils.adjustMavenSnapshotPath reads the request). Nil
	// for every other write.
	Requested model.Properties
	// Size and Checksums describe the content. For OpChecksum, Checksums is
	// empty and Size is the length of the sidecar's body as the client
	// declared it, or -1.
	Size      int64
	Checksums kernel.Checksums
	// From is the source of a copy or move.
	From model.Item
}

// RemoteCopy reports whether w keeps, in the cache of c, a remote
// repository, a file its upstream served. A format that refuses a deploy
// outside its layout admits such a copy as a plain file, which it indexes
// nothing from, and holds a copy inside its layout to every check of its
// content, as a deploy is held. 7.161.26 checks a package's layout only for
// a local repository's own deploys (PackageStorageInterceptorImpl.beforeCreate
// skips a cache), and its remote interceptors refuse no path, so a remote
// keeps whatever its download fetches (RemoteRepoBase.downloadAndSave). The
// per-type Pro interceptors are not in the OSS tree, so this is inferred for
// the types whose deploy checks the layout [I] (#1575).
func RemoteCopy(c repo.Config, w Write) bool { return w.Cached && c.Class == repo.Remote }

// Inspector is a format that reads deployed content before the write's
// transaction, so no decompression or parsing holds the database's write
// lock. The item service calls Inspect once the content is in the blob
// store and hands the result to Admit and Deployed as Env.Inspection. A
// write the transaction then refuses leaves the content for garbage
// collection.
type Inspector interface {
	Inspect(ctx context.Context, env Env, c repo.Config, w Write) (any, error)
}

// Admitter is a format that checks a file write before it is made: a
// deploy or a checksum upload inside the write's transaction, and the
// target of a copy or move while it is planned. It returns the write as it
// should happen, with the path rewritten or properties added, or refuses
// it with a *RejectionError. A refused copy or move target is reported and
// skipped, as other per-item failures are. The generic format, which every
// format embeds, checks blackedOut, includesPattern and excludesPattern
// here; a format that overrides Admit calls those checks itself.
type Admitter interface {
	Admit(ctx context.Context, env Env, c repo.Config, w Write) (Write, error)
}

// TransferSourceGuard checks whether a stored file may leave its source format
// through a copy or move. It runs for each file, including folder descendants,
// before destination inspection. RejectionError reports and skips that file;
// other errors abort planning before any items change. Destination admission
// remains the target format's responsibility.
type TransferSourceGuard interface {
	GuardTransferSource(ctx context.Context, env Env, c repo.Config, it model.Item) error
}

// WriteGuard rechecks invariants that depend on concurrent writes inside the
// transaction, before a deploy, copy or move lands. Unlike Admit, which also
// plans transfers outside a transaction, this hook may acquire database locks
// that must survive until commit. A format RejectionError skips a transfer item,
// as planning refusals do; other errors roll back the operation.
// Restores bypass admission and this guard, preserving their existing semantics.
type WriteGuard interface {
	GuardWrite(ctx context.Context, env Env, c repo.Config, w Write) error
}

// FolderAdmitter is a format that checks a folder create before it is
// made, as Admitter checks a file write: every folder the item service's
// MakeFolder makes, which is a client's folder create and the folder
// entries of an archive exploded without atomicity. The folders a file
// write creates above its file are not asked, since Admit was asked about
// the file.
type FolderAdmitter interface {
	AdmitFolder(ctx context.Context, env Env, c repo.Config, path string) error
}

// AnnotationAdmitter is a format that checks a change to an item's
// properties before it is made, such as the Terraform backend's, whose
// lock properties only its own API changes (decision 0041). The item
// service asks it of every change Service.Annotate makes: the properties
// API, AQL properties.update, a folder create's matrix parameters and a
// promotion's. A deploy's properties reach Admit with the write, and a
// restore brings back, or a copy or move carries, properties that were
// set already, so none of those asks.
type AnnotationAdmitter interface {
	AdmitAnnotation(ctx context.Context, env Env, c repo.Config, it model.Item, a Annotation) error
}

// Download is a file a client asks for.
type Download struct {
	// Path is the requested repository-relative path.
	Path   string
	Cached bool
	// Matrix holds the request's matrix parameters, which the file served
	// must match.
	Matrix model.Matrix
	// Readable reports whether the caller may read a file of the
	// repository; nil reads every file.
	Readable func(fullPath string) bool
}

// Resolver is a format whose downloads may name a file other than the one
// requested, such as a Maven version token. Resolve runs before a GET or
// HEAD looks the path up and returns the path to look up instead.
type Resolver interface {
	Resolve(ctx context.Context, env Env, c repo.Config, d Download) (string, error)
}

// Annotation is a change to an item's properties.
type Annotation struct {
	// Set holds the keys set or replaced, with their new values.
	Set     model.Properties
	Removed []string
	// At is when the change was made. A hook that writes properties in
	// turn writes them at At, so they read as part of the same change
	// (model.Item.PropertiesModified) rather than a later one.
	At time.Time
}

// Annotator is a format whose index follows item properties, as npm's
// dist-tags do. The item service calls Annotated inside the transaction of
// every property write: the properties API, matrix parameters on a deploy
// or a folder, AQL properties.update, a copy or move carrying properties
// over, a restore, and a promotion tagging what it promoted.
type Annotator interface {
	Annotated(ctx context.Context, env Env, c repo.Config, it model.Item, a Annotation) error
}

// Reindexer is a format that can rebuild its index of a repository from
// the item tree, for a JFrog reindex operation and for maintenance. It
// manages its own transactions, so a large repository need not be rebuilt
// in one.
type Reindexer interface {
	Reindex(ctx context.Context, env Env, c repo.Config) error
}

// PathReindexer is a Reindexer that can rebuild the part of its index that
// the files under one path give, for Helm's partial reindex. The item
// service rebuilds the whole repository for a Reindexer that is not one,
// which leaves the same index at a greater cost.
type PathReindexer interface {
	Reindexer
	ReindexPath(ctx context.Context, env Env, c repo.Config, path string) error
}

// The kinds of work the persistent work queue runs for the JFrog reindex
// operations of every format (decision 0033), which 7.x schedules rather
// than runs before it answers. The item service runs them through the
// format of the repository's package type, so a Reindexer needs no kind of
// its own, and a repository that is gone, or whose format keeps no index,
// owes nothing.
const (
	// KindArchiveReindex refreshes native package metadata after an exact archive move.
	KindArchiveReindex = "archive.reindex"
	// KindReindex rebuilds a repository's index, keyed by the repository's
	// key: requests made before a run begins coalesce into it.
	KindReindex = "reindex"
	// KindReindexNoProps keeps Opkg's writeProps=0 request distinct from the
	// normal reindex queue item, so coalescing cannot change its semantics.
	KindReindexNoProps = "reindex.noprops"
	// KindReindexPath rebuilds the part of a repository's index that the
	// files under a path give, keyed by "<repository key>/<path>", since
	// repository keys hold no slash. A key of its own per path keeps one
	// path's request from taking the place of another's, as the payload of
	// a coalesced request would.
	KindReindexPath = "reindex.path"
	// KindAlpineIndex writes an Alpine repository's indexes from its
	// packages, keyed by the repository's key, without the property writes
	// of a reindex. The Alpine format runs it. It is named here because a
	// configuration change asks for it.
	KindAlpineIndex = "alpine.index"
)

// WorkRequest is the payload of the work a JFrog operation queues: who
// asked for it.
type WorkRequest struct {
	// By is recorded as the mover of what npm's strict-layout conversion
	// moves.
	By             string `json:"by,omitempty"`
	SkipProperties bool   `json:"-"`
	// Source fences a queued remote reindex across edits and delete/recreate.
	Source *model.SourceIdentity `json:"source,omitempty"`
	// Credential is an internal reference to the original authenticated caller.
	// It contains no password, bearer token or cached permissions.
	Credential json.RawMessage `json:"credential,omitempty"`
}

// WorkRef names one item of the persistent work queue: a kind and a key.
type WorkRef struct {
	Kind, Key string
}

// Worker is a format that queues derived work with Env.Enqueue and runs it
// from the persistent work queue (decision 0033), such as Maven's metadata.
type Worker interface {
	// WorkKinds are the kinds the format enqueues: code constants, unique
	// across formats.
	WorkKinds() []string
	// Work runs one item of one of the format's kinds, outside any
	// transaction. It must be idempotent and read the state it derives from
	// afresh, since an item can run again and coalesces every request made
	// before the run began.
	Work(ctx context.Context, env Env, item work.WorkItem) error
	// Owed names the work a download of path from c must see done before
	// it is read, so a client never reads derived data that lags a
	// completed write.
	Owed(c repo.Config, cached bool, path string) []WorkRef
}

// Settler is a Worker that also keeps a client's own copy of a file it
// derives, such as Maven's metadata under the deployer snapshot behaviour.
type Settler interface {
	// Settles names the work that must run before a client's file is stored
	// at path in c. Left owed, it would replace that file although nothing
	// changed after it.
	Settles(c repo.Config, cached bool, path string) []WorkRef
}

// Class says what kind of content an item is, for cache expiry (P9),
// replication (P11) and federation (P13).
type Class int

const (
	// ClassUnique is content only its deployer can supply again, such as a
	// jar or an image layer.
	ClassUnique Class = iota + 1
	// ClassMetadata is deployed content that describes others and may
	// change under the same path, such as a Docker tag's manifest.
	ClassMetadata
	// ClassDerived is written by the format itself (Env.Derive), so
	// replication and federation skip it and each side recomputes it.
	ClassDerived
)

// Classifier is a format that tells its classes of item apart.
type Classifier interface {
	Classify(c repo.Config, path string) Class
}

// ClassOf classifies the item at path in c: h's own class when it is a
// Classifier, unique otherwise.
func ClassOf(h Handler, c repo.Config, path string) Class {
	if cl, ok := h.(Classifier); ok {
		return cl.Classify(c, path)
	}
	return ClassUnique
}

// SidecarOwner is a format whose repositories take every upload named as a
// checksum sidecar ("a/b.jar.sha1") as a checksum of its file, as
// Artifactory does: Admit sees each as an OpChecksum, whether or not the
// file exists, and one whose file is missing is refused. In the other
// formats such an upload without its file is stored as a file of its own.
type SidecarOwner interface {
	OwnsSidecars()
}

// AcceptedError is a format's answer that a write succeeds without being made.
// Artifactory takes some uploads of what it computes itself, such as
// Maven's snapshot metadata and the checksums of any metadata, with a
// success status and stores nothing. Admit returns it, as an error, only
// for an OpDeploy or an OpChecksum; the HTTP layer answers Status with an
// empty body, and an exploded archive skips the entry.
type AcceptedError struct {
	Status int
}

// Error names Status, for logs and wrapped errors. No client reads it: the
// HTTP layer answers Status with an empty body.
func (a *AcceptedError) Error() string {
	return fmt.Sprintf("format: accepted with status %d and not stored", a.Status)
}

// RejectionError is a format's refusal of a request. The HTTP layer answers it
// with Status and Message in the envelope of the surface the request
// arrived on.
type RejectionError struct {
	Status  int
	Message string
	// Policy marks a refusal by the repository's own policy for the path:
	// its blackout, its include and exclude patterns, or a format's release
	// and snapshot handling, the checks 7.x's RealRepoBase.assertValidPath
	// makes. A download on the item route answers it as 7.161.26's download
	// service answers the unfound resource it makes of one, with the path
	// it was asked for after the message (itemkit's lookupRefusal); every
	// other surface answers Status and Message alone, as for any refusal.
	Policy bool
	// Patterns marks the Policy refusal by the include and exclude patterns
	// alone, which the copy and move API answers with 403 and its own
	// message. Policy and Status do not single it out: a Maven repository's
	// snapshot handling refuses with both the same.
	Patterns bool
	// Cause is the typed refusal behind a rejection that is not the
	// format's own, which errors.As finds through Unwrap: a worker's
	// *artifacts/api.GateRefusal (HOOK-03). Carrying it in a RejectionError
	// lets every surface that already answers a format's refusal in its own
	// envelope answer a worker's too; nil for a format's refusal.
	Cause error
	// template and path are a PolicyRefusal's message before the key went
	// in, kept so Named can state it for another key.
	template, path string
}

// Unwrap returns Cause.
func (r *RejectionError) Unwrap() error { return r.Cause }

// Rejectf returns a RejectionError with a formatted message.
func Rejectf(status int, format string, args ...any) *RejectionError {
	return &RejectionError{Status: status, Message: fmt.Sprintf(format, args...)}
}

// PolicyRefusal returns the refusal of the repository key's own policy for
// path (Policy), whose message is template with %[1]s for key and %[2]s
// for path, as each of 7.x's policy exceptions names the repository that
// refuses and the repo path it refuses.
func PolicyRefusal(status int, template, key, path string) *RejectionError {
	return &RejectionError{
		Status:   status,
		Message:  fmt.Sprintf(template, key, path),
		Policy:   true,
		template: template,
		path:     path,
	}
}

// Named is r as the repository key states it. A remote repository's cache
// checks the remote's settings, but 7.161.26's DbCacheRepo checks them
// under its own key, the remote's plus "-cache" (LocalCacheRepoConfig 40),
// and assertValidPath's exceptions name that repository and its repo path
// (RepoBase.getRepoPath 122-123). A refusal PolicyRefusal did not make
// names no key Named can change and is r itself.
func (r *RejectionError) Named(key string) *RejectionError {
	if r.template == "" {
		return r
	}
	named := PolicyRefusal(r.Status, r.template, key, r.path)
	named.Patterns = r.Patterns
	return named
}

// Error returns Message alone, without Status, so a refusal that is wrapped
// or logged reads as the text the client is answered with. The HTTP layer
// takes Status from the struct.
func (r *RejectionError) Error() string { return r.Message }

// ErrStorageFault marks a failure of the server's own storage while it
// keeps a file: a failed read of its copy while a check reads it, such as
// a remote file the remote cache checks with a format's Validate hook
// before it keeps or serves it, or a failed write of that copy or call of
// the store that publishes it. The fault is the server's storage, not the
// content or the upstream that sent it, so unlike a RejectionError or a
// hook's own refusal it answers as any other server fault, 500 "internal
// error". The store's own error is wrapped with it, for the log.
var ErrStorageFault = errors.New("format: storage fault")
