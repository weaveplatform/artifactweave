package item

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Errors the HTTP layer maps onto statuses.
var (
	// ErrChecksumMismatch is a declared checksum that differs from the
	// content under the client-checksums policy (409).
	ErrChecksumMismatch = errors.New("item: checksum mismatch")
	// ErrBadChecksum is a declared checksum that is not hex of a known
	// length (400).
	ErrBadChecksum = errors.New("item: malformed checksum")
	// ErrNoBlob is a checksum deploy for content the server does not hold
	// (404, after which the client uploads the content).
	ErrNoBlob = errors.New("item: no stored content has the checksum")
	// ErrConflict is a file where a folder must go, or the reverse (409).
	ErrConflict = errors.New("item: path conflict")
	// ErrCollected is content garbage collection removed while it was being
	// deployed: nothing was stored, and the deploy must be repeated (503,
	// which the JFrog CLI retries).
	ErrCollected = errors.New(
		"item: the content was removed by garbage collection while it was deployed; deploy it again",
	)
	// ErrNotFound is a missing item.
	ErrNotFound = kernel.ErrNotFound
	// ErrExists is a deploy with IfAbsent to a path that holds an item.
	ErrExists = errors.New("item: the path already holds an item")
	// ErrPermissionDenied marks a current action refusal, separately from an
	// ended credential or unavailable policy. A publication adapter wraps it
	// alongside its HTTP refusal; only a denied Delete may use the identical
	// content overwrite exception.
	ErrPermissionDenied = errors.New("item: current action is not permitted")
)

// Store is what the item service reads and writes: what its formats see
// (format.Store), with the blob index, the trash can, the settings and
// configuration documents, the work queue and the lease table. Every call
// joins the transaction ctx carries, and the service runs each operation as
// one transaction through Tx, or ReadTx when it only reads, so the blob
// references, the trash entries and the work a write queues commit or roll
// back with the item. Each composite store in app is a Store.
type Store interface {
	format.Store
	tx.ReadRunner
	Blobs() port.BlobIndex
	Trash() port.TrashStore
	Settings() settings.SettingsStore
	Configs() configdoc.ConfigStore
	WorkQueue() work.WorkQueue
	Leases() work.LeaseStore
	Instance() instance.InstanceStore
	Events() outbox.EventStore
	// ItemFeed is told of each change a client or a policy makes to an
	// item (artapi.ItemFeed); nil when nothing listens. It is the store's,
	// not a Service field, because every service the server builds over
	// one store must report to it: a service built without the field
	// would leave its writes out of every federated repository's stream,
	// with nothing to show for it.
	ItemFeed() artapi.ItemFeed
}

// Service writes items into a store and its blob store.
type Service struct {
	Store Store
	Blobs blob.Store
	// Keys is the format.Env.Keys of every operation, which the formats'
	// derived work signs Alpine, Debian, Opkg and RPM metadata with. Nil
	// leaves Env.Keys nil, so a service that runs derived work for a
	// repository that names a signing key pair must set it.
	Keys accessapi.Keys
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// Formats returns a package type's format; nil means the generic
	// handler for every type, which indexes nothing, so a service that
	// writes to other formats' repositories must set it. Tests substitute
	// formats that record or fail their hooks.
	Formats format.Registry
	// Work takes the derived work formats ask for. Nil writes it to the
	// store's queue directly, where every node's workers find it on their
	// next poll; a queue also wakes its own idle workers on commit.
	Work Enqueuer
	// Periodic names the kinds of derived work RegisterWork runs on a timer
	// rather than as soon as they are due, each with its interval
	// (work.Queue.HandleEvery).
	Periodic map[string]time.Duration
	// ReindexAuthorize checks the original caller of queued remote maintenance.
	// A remote job fails closed when this runtime hook is absent.
	ReindexAuthorize func(context.Context, repo.Config, format.WorkRequest) error
	// GuardAuthority takes the current project/credential fence at transaction
	// entry, before source or item locks. Nil is a service without access policy.
	GuardAuthority func(context.Context) error
	// CacheOrigin names what c, a project-scoped remote, reads through now
	// (projectsource.Shares.Origin), empty while it reads nothing. Nil leaves
	// a cache this service fills unbound, which the readers withhold, so a
	// service that fills caches must set it.
	CacheOrigin func(ctx context.Context, c repo.Config) (string, error)
	// ProjectIncarnation reads the original repository's project lifetime
	// while archive publication holds GuardAuthority.
	ProjectIncarnation func(context.Context, string) (string, error)
	// EdgeRole makes every client write into a local or federated
	// repository but artifactory-edge-uploads answer EdgeGate's 403 before
	// it stores anything (decision 0023, "Edge role"). The services that
	// serve client requests set it on an edge; those that make the server's
	// own writes (derived work, cleanup, bundle and federated writes) leave
	// it off.
	EdgeRole bool
	// Gate is the before-action gate (HOOK-03) a client's writes ask:
	// BEFORE_UPLOAD before a deploy's body is read, and BEFORE_CREATE
	// before each item is recorded. Nil means no workers, and so do the
	// writes Service.wants exempts. Like EdgeRole, only the services that
	// serve client requests set it; those that make the server's own
	// writes leave it nil.
	Gate artapi.Gate
	// Protector says which files a live promotion of a release bundle v2
	// version holds: a delete, a write over one and a move of one are
	// refused with its *artapi.ProtectedError, inside the transaction that
	// would make the change. Nil protects nothing. Unlike Gate, every
	// service that removes or replaces a client-visible file carries it,
	// the server's own included: the releases module's removals pass
	// because it drops or marks its rows before it touches a file.
	Protector artapi.ItemProtector
	// ManifestAnnotations decides a client's property change on the signed
	// statement of a release bundle v2 version; the format of a storing
	// repository asks it through Env. Nil, which every service but the
	// storage API's property routes keeps, refuses the change like any other
	// in such a repository.
	ManifestAnnotations artapi.ManifestAnnotations
	readLayouts         map[string]readLayout
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

// Target is where a write lands: a repository (or its remote cache) and a
// repository-relative path without a leading slash.
type Target struct {
	Repo   repo.Config
	Cached bool
	Path   string
	// ExactCache limits retrieval invalidation to this file and its normal
	// format companions. It is not recursive user deletion or a folder target.
	ExactCache bool
	// KeepEvidence leaves the evidence about what a delete removes, or
	// about what a move takes from here, where it is: the removal is one
	// half of an overwrite, and an overwrite hides evidence without
	// destroying it (decision 62). A move still takes a copy of the
	// evidence of the content it moves. The registry sets it when a push
	// replaces a tag's image.
	KeepEvidence bool
	// CheckCurrent rechecks the original client's operation inside publication,
	// using its transaction context and the actual admitted path. The owning
	// adapter supplies it for client writes; server-derived metadata keeps its
	// owner's separate authority check. It must acquire the shared authority
	// guard before reading identity/policy and retain it through this transaction.
	// Action refusals wrap ErrPermissionDenied; credential and policy failures
	// must not, so they cannot use the identical-content overwrite exception.
	CheckCurrent func(ctx context.Context, path string, folder bool, want accessapi.Actions) error `json:"-"`
}

func (t Target) checkCurrent(ctx context.Context, path string, folder bool, want accessapi.Actions) error {
	if t.CheckCurrent != nil {
		if err := t.CheckCurrent(ctx, path, folder, want); err != nil {
			return fmt.Errorf("item: current publication authority: %w", err)
		}
	}
	return nil
}

// Deploy is a file write.
type Deploy struct {
	// cachePolicy is populated only by source cache publication.
	cachePolicy format.CachePolicy
	// shouldReplaceProperties is internal to validated remote snapshots, including an
	// explicitly empty snapshot. Ordinary client deploy semantics stay unchanged.
	shouldReplaceProperties bool
	Target
	// Body is streamed into the blob store; a checksum deploy ignores it.
	Body io.Reader
	// ResolvePath derives a destination from the format inspection before any
	// transaction begins, for uploads whose content names their canonical path.
	// Its error refuses the write without publishing items or package metadata.
	ResolvePath func(inspection any) (string, error)
	// Declared holds the checksums the client sent.
	Declared kernel.Checksums
	// Properties are set on the item (matrix parameters).
	Properties model.Properties
	// Requested are the matrix parameters as sent, which Properties may
	// leave out; see format.Write.Requested.
	Requested model.Properties
	By        string
	// IfAbsent stores the file only when nothing is at its path, and
	// refuses with ErrExists otherwise, for a file published once, such as
	// an npm version's tarball. The check is made in the write's
	// transaction, after the content is stored.
	IfAbsent bool
	// CanOverwritePath, when set, is the caller's right to replace the file
	// at a full path. It is asked about the path the format admits, which a
	// format may rename (Maven's unique snapshots), so a caller's check of
	// the path it sent does not cover it; an *OverwriteDeniedError naming
	// that path and By when it says no.
	CanOverwritePath func(fullPath string) bool
	// OverwriteIdentical replaces a file without CanOverwritePath's consent
	// when the deploy declares the file's content (DeclaresContentOf) and
	// stores exactly that content, as Artifactory lets a re-deploy of
	// identical content through without the delete permission. The stored
	// content is compared too, because a declaration alone is only the
	// client's claim: under server-generated-checksums nothing checks it.
	OverwriteIdentical bool

	// Trusted records the computed checksums as the client's, as
	// Artifactory does for the files it writes itself (6.20
	// InternalArtifactoryRequest.isTrustServerChecksums) and for a checksum
	// deploy. A file the server writes, such as a build-info document or a
	// registry's manifest, has no client to send its checksums, and under
	// client-checksums its checksum files would otherwise answer 404.
	Trusted bool
	// Reusable, when set, decides whether a checksum deploy may store the
	// content it found; when it says no, the deploy fails with ErrNoBlob as
	// if the content were not there, so the answer does not reveal that it
	// is. A caller's checksum deploy sets it (knowing a checksum must not
	// copy content the caller cannot read); a write that already holds the
	// content, such as a registry upload's completion, leaves it nil.
	Reusable func(ctx context.Context, b blob.Blob) (bool, error)
	// Retarget moves the deploy to repoKey/path, a BEFORE_UPLOAD worker's
	// modifiedRepoPath (HOOK-03), and returns it as it goes there: the
	// caller resolves the repository and checks that the client may deploy
	// to the path, as it did for d's own, and binds CheckCurrent and
	// CanOverwritePath to it. A refusal is a *format.RejectionError, or
	// wraps kernel.ErrForbidden or kernel.ErrNotFound; the deploy answers
	// 403 for each. Nil refuses every modifiedRepoPath.
	Retarget func(ctx context.Context, d Deploy, repoKey, path string) (Deploy, error) `json:"-"`
}

// ParseChecksums checks declared checksums: lowercase hex of the length of
// their algorithm, or empty.
func ParseChecksums(c kernel.Checksums) (kernel.Checksums, error) {
	out := kernel.Checksums{
		SHA256: strings.ToLower(strings.TrimSpace(c.SHA256)),
		SHA512: strings.ToLower(strings.TrimSpace(c.SHA512)),
		SHA1:   strings.ToLower(strings.TrimSpace(c.SHA1)),
		MD5:    strings.ToLower(strings.TrimSpace(c.MD5)),
	}
	for _, f := range []struct {
		v    string
		size int
	}{{out.SHA256, 64}, {out.SHA512, 128}, {out.SHA1, 40}, {out.MD5, 32}} {
		if f.v == "" {
			continue
		}
		if _, err := hex.DecodeString(f.v); err != nil || len(f.v) != f.size {
			return out, fmt.Errorf("%w: %q", ErrBadChecksum, f.v)
		}
	}
	return out, nil
}

// DeclaresContentOf reports whether parsed declared checksums name f's
// content: a SHA-1 or SHA-256 that equals f's, and neither that differs.
// MD5 and SHA-512 do not count, as in Artifactory 6.20's isFileOverwrite,
// which compares the SHA-1 and SHA-256 alone.
func DeclaresContentOf(declared kernel.Checksums, f model.Item) bool {
	if declared.SHA1 == "" && declared.SHA256 == "" {
		return false
	}
	return (declared.SHA1 == "" || declared.SHA1 == f.Actual.SHA1) &&
		(declared.SHA256 == "" || declared.SHA256 == f.Actual.SHA256)
}

// clientPolicy reports whether declared checksums must match: everywhere but
// a local repository set to server-generated-checksums, where a mismatch is
// recorded for the bad-checksum search instead (decision 0004).
func clientPolicy(c repo.Config) bool {
	return c.ChecksumPolicyType != repo.ServerGeneratedChecksums
}

// Deploy streams d.Body into the blob store and stores the item. A
// BEFORE_UPLOAD worker may move it (Deploy.Retarget) before anything is
// read.
func (s *Service) Deploy(ctx context.Context, d Deploy) (model.Item, error) {
	info, err := s.upload(ctx, &d, true)
	if err != nil {
		return model.Item{}, err
	}
	return s.DeployCommitted(ctx, d, info)
}

// Upload streams d.Body into the blob store and commits it under the
// repository's checksum policy, as Deploy does, but stores no item, for a
// caller that must see the content's digests before deciding what to
// store: DeployCommitted then stores it. Content no item comes to
// reference is collected as an orphan. Its caller stores the item at a
// path of its own choosing, so a BEFORE_UPLOAD worker's modifiedRepoPath
// cannot move it and refuses it instead.
func (s *Service) Upload(ctx context.Context, d Deploy) (blob.Info, error) {
	return s.upload(ctx, &d, false)
}

// upload is Upload, leaving *d as BEFORE_UPLOAD left it: moved when
// retarget is set and a worker moved it.
func (s *Service) upload(ctx context.Context, d *Deploy, retarget bool) (blob.Info, error) {
	if err := s.EdgeGate(ctx, d.Repo, d.Cached); err != nil {
		return blob.Info{}, err
	}
	if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
		return blob.Info{}, err
	}
	// After the edge's refusal, which needs no worker, and before the
	// checksums are read or anything streamed, so a refusal stores nothing.
	if err := s.beforeUpload(ctx, d, retarget); err != nil {
		return blob.Info{}, err
	}
	declared, err := ParseChecksums(d.Declared)
	if err != nil {
		return blob.Info{}, err
	}
	// A declared SHA-256 that the repository enforces lets the object stores
	// write the content key directly: S3 and Azure then skip the copy out of
	// a temporary object. Under server-generated checksums a mismatch is only
	// recorded, so there the digest must not become a commit condition.
	var opts []blob.UploadOption
	if clientPolicy(d.Repo) && declared.SHA256 != "" {
		opts = append(opts, blob.WithExpectedSHA256(declared.SHA256))
	}
	u, err := s.Blobs.BeginUpload(ctx, opts...)
	if err != nil {
		return blob.Info{}, fmt.Errorf("item: begin upload: %w", err)
	}
	if _, err := u.Append(ctx, d.Body); err != nil {
		_ = u.Abort(context.WithoutCancel(ctx))
		return blob.Info{}, fmt.Errorf("item: upload: %w", err)
	}
	var want blob.Digests
	if clientPolicy(d.Repo) {
		want = blob.Digests{
			SHA256: declared.SHA256,
			SHA512: declared.SHA512,
			SHA1:   declared.SHA1,
			MD5:    declared.MD5,
		}
	}
	info, err := u.Commit(ctx, want)
	if errors.Is(err, blob.ErrDigestMismatch) {
		return blob.Info{}, ErrChecksumMismatch
	}
	if err != nil {
		_ = u.Abort(context.WithoutCancel(ctx))
		return blob.Info{}, fmt.Errorf("item: commit upload: %w", err)
	}
	return info, nil
}

// DeployCommitted stores the item for content the caller already committed
// to the blob store, the second half of Deploy. A registry upload commits
// in a later request than it began, so it cannot hand Deploy a body.
func (s *Service) DeployCommitted(
	ctx context.Context,
	d Deploy,
	info blob.Info,
) (model.Item, error) {
	if err := s.EdgeGate(ctx, d.Repo, d.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
		return model.Item{}, err
	}
	declared, err := ParseChecksums(d.Declared)
	if err != nil {
		return model.Item{}, err
	}
	if err := s.beforeCreate(ctx, d, info.Size, false); err != nil {
		return model.Item{}, err
	}
	return s.storeCommitted(ctx, d, info, declared)
}

func (s *Service) storeCommitted(
	ctx context.Context,
	d Deploy,
	info blob.Info,
	declared kernel.Checksums,
) (model.Item, error) {
	actual := digestsOf(info)
	stored, err := s.storeFile(ctx, d, actual, info.Size, declared)
	if errors.Is(err, port.ErrDeleting) {
		s.finishCollection(ctx, actual.SHA256)
	}
	return stored, err
}

// inspected returns the environment of a deploy's hooks, with what the
// format's Inspect read from the stored content.
func (s *Service) inspected(
	ctx context.Context,
	d Deploy,
	actual kernel.Checksums,
	size int64,
) (format.Env, error) {
	return inspect(ctx, s.format(d.Repo.PackageType), s.env(), d.Repo, format.Write{
		Op: format.OpDeploy, Path: strings.Trim(d.Path, "/"), Cached: d.Cached, By: d.By,
		Properties: d.Properties, Requested: d.Requested, Size: size, Checksums: actual,
	})
}

// finishCollection completes a garbage collection that is removing sha's
// content, as the collector would. A deleting row has no references and can
// gain none, so whoever finishes the removal is safe; doing it here means a
// collector that crashed halfway refuses deploys of this content once rather
// than until its next pass. Best effort: the collector finishes what fails.
func (s *Service) finishCollection(ctx context.Context, sha string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.Blobs.Delete(ctx, sha); err != nil && !errors.Is(err, blob.ErrNotFound) {
		return
	}
	_ = s.Store.Blobs().FinishDelete(ctx, sha, s.now())
}

// DeployByChecksum stores the item from content the server already holds,
// found by the strongest declared checksum. Every other declared checksum
// must match too, and d.Reusable must allow it; otherwise, and when the
// content is gone, ErrNoBlob.
func (s *Service) DeployByChecksum(ctx context.Context, d Deploy) (model.Item, error) {
	if err := s.EdgeGate(ctx, d.Repo, d.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
		return model.Item{}, err
	}
	// A checksum deploy is a client's deploy request, so BEFORE_UPLOAD runs
	// for it, and may move it, before the content is looked up.
	if err := s.beforeUpload(ctx, &d, true); err != nil {
		return model.Item{}, err
	}
	declared, err := ParseChecksums(d.Declared)
	if err != nil {
		return model.Item{}, err
	}
	if declared == (kernel.Checksums{}) {
		return model.Item{}, fmt.Errorf("%w: a checksum deploy needs a checksum", ErrBadChecksum)
	}
	b, err := s.Store.Blobs().Find(ctx, declared)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Item{}, ErrNoBlob
	}
	if err != nil {
		return model.Item{}, fmt.Errorf("item: find blob: %w", err)
	}
	for _, pair := range [][2]string{
		{declared.SHA256, b.Checksums.SHA256},
		{declared.SHA512, b.Checksums.SHA512},
		{declared.SHA1, b.Checksums.SHA1},
		{declared.MD5, b.Checksums.MD5},
	} {
		if pair[0] != "" && pair[0] != pair[1] {
			return model.Item{}, ErrNoBlob
		}
	}
	if d.Reusable != nil {
		ok, err := d.Reusable(ctx, b)
		if err != nil {
			return model.Item{}, fmt.Errorf("item: may reuse content: %w", err)
		}
		if !ok {
			return model.Item{}, ErrNoBlob
		}
	}
	// The index can name content that garbage collection already removed.
	if ok, err := s.Blobs.Exists(ctx, b.Checksums.SHA256); err != nil {
		return model.Item{}, fmt.Errorf("item: blob exists: %w", err)
	} else if !ok {
		return model.Item{}, ErrNoBlob
	}
	// Artifactory trusts the found content's checksums (6.20
	// UploadServiceUtils.setFileInfoChecksums); since 7.161.15 (RTDEV-80481)
	// a deploy that sent only a SHA-256 no longer lacks a client SHA-1.
	d.Trusted = true
	if err := s.beforeCreate(ctx, d, b.Size, false); err != nil {
		return model.Item{}, err
	}
	stored, err := s.storeFile(ctx, d, b.Checksums, b.Size, declared)
	if errors.Is(err, ErrCollected) {
		// Collected since it was found: a miss, so the client uploads it.
		return model.Item{}, ErrNoBlob
	}
	return stored, err
}

// storeFile writes the item for stored content in one transaction
// (putFile), once the format inspected it.
func (s *Service) storeFile(
	ctx context.Context,
	d Deploy,
	actual kernel.Checksums,
	size int64,
	declared kernel.Checksums,
) (model.Item, error) {
	env, err := s.inspected(ctx, d, actual, size)
	if err != nil {
		return model.Item{}, err
	}
	if d.ResolvePath != nil {
		d.Path, err = d.ResolvePath(env.Inspection)
		if err != nil {
			return model.Item{}, err
		}
	}
	if err := s.settleOwed(ctx, d.Repo, d.Cached, strings.Trim(d.Path, "/")); err != nil {
		return model.Item{}, err
	}
	var stored model.Item
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		if d.CheckCurrent != nil && d.Reusable != nil {
			// A checksum lookup before publication cannot retain source Read
			// after a role/group changes. Repeat its local-only gate in this
			// transaction; the adapter takes the authority guard first.
			allowed, err := d.Reusable(ctx, blob.Blob{Checksums: actual, Size: size})
			if err != nil {
				return fmt.Errorf("item: current reusable content: %w", err)
			}
			if !allowed {
				return ErrNoBlob
			}
		}
		var err error
		stored, err = s.putFile(ctx, env, d, actual, size, declared, s.now())
		return err
	})
	if err != nil {
		return model.Item{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return stored, nil
}

// putFile writes, inside the caller's transaction, the item for stored
// content as the format admits it, then runs the format's hooks: Deployed,
// and Annotated for the properties the deploy set.
func (s *Service) putFile(
	ctx context.Context,
	env format.Env,
	d Deploy,
	actual kernel.Checksums,
	size int64,
	declared kernel.Checksums,
	now time.Time,
) (model.Item, error) {
	if err := d.checkCurrent(ctx, d.Path, false, accessapi.ActionWrite); err != nil {
		return model.Item{}, err
	}
	// Asked here too, for the callers that reach putFile with a path of
	// their own: an archive's entry, and a path read from the content.
	if err := s.EvidenceGate(ctx, d.Repo, d.Cached, d.Path); err != nil {
		return model.Item{}, err
	}
	h := s.format(d.Repo.PackageType)
	// Only properties the client sent replace the file's: those a format
	// adds in Admit, such as Maven's plugin mark, join the file's, as
	// 6.20's interceptors add theirs after saveProperties.
	replace := d.shouldReplaceProperties || len(d.Properties) > 0
	w := format.Write{
		CachePolicy: d.cachePolicy,
		Op:          format.OpDeploy, Path: strings.Trim(d.Path, "/"), Cached: d.Cached, By: d.By,
		Properties: d.Properties, Requested: d.Requested, Size: size, Checksums: actual,
	}
	if err := guardWrite(ctx, h, env, d.Repo, w); err != nil {
		return model.Item{}, hookFault(ctx, d, err)
	}
	w, err := admit(ctx, h, env, d.Repo, w)
	if err != nil {
		return model.Item{}, hookFault(ctx, d, err)
	}
	if w.Path != d.Path {
		if err := d.checkCurrent(ctx, w.Path, false, accessapi.ActionWrite); err != nil {
			return model.Item{}, err
		}
		// A format may rename the path it admits.
		if err := s.EvidenceGate(ctx, d.Repo, d.Cached, w.Path); err != nil {
			return model.Item{}, err
		}
	}
	d.Path, d.Properties = w.Path, w.Properties
	written, err := s.writeFile(ctx, d, fileWrite{
		actual: actual, size: size, declared: declared, shouldReplace: replace,
	}, now)
	if err != nil {
		if d.Cached {
			// The remote cache's write of a file it keeps: a failed call of
			// the store is the server's, not the upstream's (Cache).
			return model.Item{}, storeFault(ctx, err)
		}
		return model.Item{}, err
	}
	stored := written.Item
	ctx = ownPropertyEvents(ctx, stored.ID, d.By)
	if err := h.Deployed(ctx, env, d.Repo, stored); err != nil {
		return model.Item{}, hookFault(ctx, d, err)
	}
	if err := s.annotated(ctx, h, env, d.Repo, stored,
		format.Annotation{Set: d.Properties, At: now}); err != nil {
		return model.Item{}, hookFault(ctx, d, err)
	}
	if err := s.emitWritten(ctx, stored, d.By, now); err != nil {
		return model.Item{}, err
	}
	if err := s.emitPropertyChanges(ctx, stored, written.Before, d.By, now); err != nil {
		return model.Item{}, err
	}
	if err := s.feed(ctx, stored, written.Operation); err != nil {
		return model.Item{}, err
	}
	return stored, nil
}

// fileWrite is the content writeFile stores, and how its properties land.
type fileWrite struct {
	actual kernel.Checksums
	size   int64
	// declared are the checksums the client sent.
	declared kernel.Checksums
	// shouldReplace makes the deploy's properties replace the file's rather than
	// join them: a client's matrix parameters, or a format's own set for an
	// item it derives.
	shouldReplace bool
	// derived is a format's write of a file it derives (Env.Derive), a
	// consequence of a write that was itself admitted: the protector is
	// not asked, so a deploy beside a promoted index still succeeds.
	derived bool
}

type writtenFile struct {
	Operation artapi.ItemOperation
	Item      model.Item
	Before    model.Properties
}

// admitReplace refuses the write of d at full, where old is, unless it may
// take old's place.
func (s *Service) admitReplace(ctx context.Context, d Deploy, fw fileWrite, old model.Item, full string) error {
	// Identical content is refused as other content is, as captured.
	protect := func() error {
		if fw.derived {
			return nil
		}
		return s.protectWrite(ctx, d.Target, full)
	}
	if d.IfAbsent {
		// A file published once is refused as existing. One a promotion
		// holds says so as well, for the routes that would otherwise
		// answer as if a delete could make room; it stays ErrExists for
		// the callers that read "already there" as done.
		err := protect()
		var protected *artapi.ProtectedError
		switch {
		case errors.As(err, &protected):
			return fmt.Errorf("%w: %w", ErrExists, err)
		case err != nil:
			return err
		}
		return fmt.Errorf("%w: %s", ErrExists, full)
	}
	if old.Folder {
		return fmt.Errorf("%w: %s is a folder", ErrConflict, full)
	}
	allowed, err := d.mayReplace(ctx, full, old, fw.declared, fw.actual)
	if err != nil {
		return err
	}
	if !allowed {
		return &OverwriteDeniedError{Repo: d.Repo.Key, Path: full, User: d.By}
	}
	// Protection is no permission, so it is asked after it.
	return protect()
}

// writeFile writes, inside the caller's transaction, the item for stored
// content without any hook: parent folders, the item (replacing a file at
// the path), the blob reference (and the release of an overwritten file's)
// and the properties.
func (s *Service) writeFile(
	ctx context.Context,
	d Deploy,
	fw fileWrite,
	now time.Time,
) (writtenFile, error) {
	actual, size, declared := fw.actual, fw.size, fw.declared
	full := strings.Trim(d.Path, "/")
	if err := s.ensureFolders(ctx, d.Target, path.Dir(full), d.By, now); err != nil {
		return writtenFile{}, err
	}
	items := s.Store.Items()
	// Otherwise Artifactory records the SHA-256 it computes as the client's
	// when the client sent none ("Identical"), so a .sha256 file is served
	// under client-checksums for every deploy (ServedChecksum).
	// The overwrite check below reads declared, what the client sent: the
	// SHA-256 filled in here is the server's own, and counting it as a
	// declaration would let any re-upload of the same bytes replace a file
	// without the delete permission.
	original := declared
	switch {
	case d.Trusted:
		original = actual
	case original.SHA256 == "":
		original.SHA256 = actual.SHA256
	}
	it := model.Item{
		RepoKey: d.Repo.Key, Cached: d.Cached, Name: full,
		Size: size, Actual: actual, Original: original, MimeType: MimeType(full),
		Created: now, CreatedBy: d.By, Modified: now, ModifiedBy: d.By, Updated: now,
	}
	old, err := items.Get(ctx, d.Repo.Key, d.Cached, full)
	switch {
	case err == nil:
		if err := s.admitReplace(ctx, d, fw, old, full); err != nil {
			return writtenFile{}, err
		}
		it.Created, it.CreatedBy = old.Created, old.CreatedBy
	case !errors.Is(err, kernel.ErrNotFound):
		return writtenFile{}, fmt.Errorf("item: get %s: %w", full, err)
	}
	write := items.Put
	if d.IfAbsent {
		write = items.Create
	}
	stored, err := write(ctx, it)
	if d.IfAbsent && errors.Is(err, kernel.ErrConflict) {
		return writtenFile{}, fmt.Errorf("%w: %s", ErrExists, full)
	}
	if err != nil {
		return writtenFile{}, fmt.Errorf("item: put %s: %w", full, err)
	}
	// Put holds the item guard; capture before changing normalized properties.
	before, err := s.propertySnapshot(ctx, stored)
	if err != nil {
		return writtenFile{}, err
	}
	ref, err := s.Store.Blobs().Ref(ctx, blob.Blob{
		Checksums: actual, Size: size, Created: now,
	}, 1)
	if errors.Is(err, port.ErrDeleting) {
		return writtenFile{}, fmt.Errorf("%w: %w", ErrCollected, err)
	}
	if err != nil {
		return writtenFile{}, fmt.Errorf("item: reference blob: %w", err)
	}
	// Content garbage collection removed recently may have gone after this
	// deploy wrote it: the row only says when it went. Checked inside the
	// transaction, so a miss rolls the whole deploy back; content never
	// collected costs nothing here.
	if !ref.Deleted.IsZero() {
		ok, err := s.Blobs.Exists(ctx, actual.SHA256)
		if err != nil {
			return writtenFile{}, fmt.Errorf("item: blob exists: %w", err)
		}
		if !ok {
			return writtenFile{}, ErrCollected
		}
	}
	if old.ID != 0 && old.Actual.SHA256 != "" {
		if _, err := s.Store.Blobs().Unref(ctx, old.Actual.SHA256, 1); err != nil {
			return writtenFile{}, fmt.Errorf("item: release overwritten blob: %w", err)
		}
	}
	fresh := old.ID != 0 && old.Actual.SHA256 != actual.SHA256 && !nonUniqueSnapshot(full)
	if err := s.settle(ctx, stored, d.Properties, fresh, fw.shouldReplace, now); err != nil {
		return writtenFile{}, err
	}
	return writtenFile{Item: stored, Before: before, Operation: writeOperation(old.ID != 0)}, nil
}

// settle gives a file just written its properties and statistics. With
// fresh, it overwrote a file of other content, which Artifactory treats as
// a new file at the old path: 6.20's DbStoringRepoMixin.clearOldFileData
// drops "all the existing metadata", every property and the download
// statistics, unless the path is a Maven non-unique snapshot, which every
// build overwrites (RTFACT-16387 shows the properties "completely gone"
// from a user's side). Otherwise a deploy's dist-tags, deprecation or
// build properties would go on describing content they were never set on.
// With replace, props then replace the file's properties, even over the
// same content, as 6.20's saveProperties sets them with setProperties,
// which clears first. [I] 7.x documents neither (#216).
func (s *Service) settle(
	ctx context.Context,
	it model.Item,
	props model.Properties,
	fresh, replace bool,
	now time.Time,
) error {
	items := s.Store.Items()
	switch {
	case fresh || replace:
		if err := items.SetProperties(ctx, it.ID, props, now); err != nil {
			return fmt.Errorf("item: properties of %s: %w", it.FullPath(), err)
		}
	case len(props) > 0:
		if err := items.PatchProperties(ctx, it.ID, props, nil, now); err != nil {
			return fmt.Errorf("item: properties of %s: %w", it.FullPath(), err)
		}
	}
	if !fresh {
		return nil
	}
	stats, err := items.Stats(ctx, it.ID)
	if err != nil {
		return fmt.Errorf("item: statistics of %s: %w", it.FullPath(), err)
	}
	if stats == (model.ItemStats{}) {
		return nil
	}
	if err := items.PutStats(ctx, it.ID, model.ItemStats{}); err != nil {
		return fmt.Errorf("item: statistics of %s: %w", it.FullPath(), err)
	}
	return nil
}

// nonUniqueSnapshot is maven.IsNonUniqueSnapshot (Artifactory's
// MavenNaming), copied because the Maven slice imports core/remote, which
// imports this package. It applies to every package type, as before.
// TestUnitNonUniqueSnapshotMatchesMaven keeps them equal.
func nonUniqueSnapshot(p string) bool {
	if !strings.HasSuffix(path.Dir(p), "-SNAPSHOT") {
		return false
	}
	name := path.Base(p)
	return strings.Contains(name, "-SNAPSHOT.") || strings.Contains(name, "-SNAPSHOT-")
}

// OverwriteNeedsDelete reports whether replacing the file at full needs the
// Delete permission. 7.161.26's shouldProtectPathDeletion
// (DbStoringRepoMixin 932-966) lets anyone who may deploy a file replace a
// checksum file (the application/x-checksum media type), Maven metadata
// (MavenNaming.isMavenMetadata) and a Maven non-unique snapshot
// (NonUniqueSnapshotArtifactExpirableOrOverridable, for every package
// type), since clients rewrite all three on every build. Closed 7.x code
// may add more (LocalNonCacheOverridable).
func OverwriteNeedsDelete(full string) bool {
	name := path.Base(full)
	return MimeType(name) != "application/x-checksum" && name != mavenMetadata &&
		!strings.HasSuffix(name, ":"+mavenMetadata) && !nonUniqueSnapshot(full)
}

// mayReplace reports whether d may replace old, the file at full, with
// content whose digests are actual: the file needs no Delete
// (OverwriteNeedsDelete), CanOverwritePath allows it, or
// OverwriteIdentical does and the deploy declares and stores old's own
// content.
func (d *Deploy) mayReplace(ctx context.Context, full string, old model.Item, declared, actual kernel.Checksums) (bool, error) {
	if !OverwriteNeedsDelete(full) {
		return true, nil
	}
	if d.CheckCurrent != nil {
		err := d.checkCurrent(ctx, full, false, accessapi.ActionDelete)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, ErrPermissionDenied) {
			// Invalid credentials or storage faults cannot borrow the identical
			// content exception, which removes only a Delete requirement.
			return false, err
		}
	} else if d.CanOverwritePath == nil || d.CanOverwritePath(full) {
		return true, nil
	}
	return d.OverwriteIdentical && DeclaresContentOf(declared, old) &&
		actual.SHA256 == old.Actual.SHA256, nil
}

// MakeFolder creates the folder at t.Path and its parents, once the format
// admits it (format.FolderAdmitter); an existing folder is returned as it
// is, with props added. BEFORE_CREATE runs before its transaction for each
// folder it would create, parents first; an existing folder is not
// created, so it is not asked about.
func (s *Service) MakeFolder(
	ctx context.Context,
	t Target,
	props model.Properties,
	by string,
) (model.Item, error) {
	return s.makeFolder(ctx, t, props, by, true)
}

// makeFolder is MakeFolder; gate unset skips BEFORE_CREATE, for an explode
// whose validation pass already asked it about every folder.
func (s *Service) makeFolder(
	ctx context.Context,
	t Target,
	props model.Properties,
	by string,
	gate bool,
) (model.Item, error) {
	if err := s.EdgeGate(ctx, t.Repo, t.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, t.Repo, t.Cached, t.Path); err != nil {
		return model.Item{}, err
	}
	if gate {
		if err := s.beforeFolders(ctx, Deploy{Target: t}, strings.Trim(t.Path, "/")); err != nil {
			return model.Item{}, err
		}
	}
	ctx = artifactevents.WithActor(ctx, by)
	now := s.now()
	full := strings.Trim(t.Path, "/")
	var folder model.Item
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := t.checkCurrent(ctx, full, true, accessapi.ActionWrite); err != nil {
			return err
		}
		if a, ok := s.format(t.Repo.PackageType).(format.FolderAdmitter); ok {
			if err := a.AdmitFolder(ctx, s.env(), t.Repo, full); err != nil {
				return err //nolint:wrapcheck // the format's own error
			}
		}
		_, err := s.Store.Items().Get(ctx, t.Repo.Key, t.Cached, full)
		created := errors.Is(err, kernel.ErrNotFound)
		if err != nil && !created {
			return fmt.Errorf("item: get %s: %w", full, err)
		}
		if err := s.ensureFolders(ctx, t, full, by, now); err != nil {
			return err
		}
		if folder, err = s.Store.Items().Get(ctx, t.Repo.Key, t.Cached, full); err != nil {
			return fmt.Errorf("item: get %s: %w", full, err)
		}
		if len(props) > 0 {
			// Annotate reports the folder with its properties.
			return s.Annotate(ctx, t.Repo, folder, props, nil)
		}
		if created {
			// An empty folder a client made is a change of its own; the
			// folders a deploy makes above a file are not, as every member
			// makes them when it applies the file.
			return s.feed(ctx, folder, artapi.ItemCreate)
		}
		return nil
	})
	if err != nil {
		return model.Item{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return folder, nil
}

// EnsureRoot returns the record of the root of t's repository, or of its
// cache when t.Cached, creating it when absent. The record holds the
// properties set on the repository itself (port.ItemStore).
func (s *Service) EnsureRoot(ctx context.Context, t Target, by string) (model.Item, error) {
	now := s.now()
	it, err := s.Store.Items().EnsureRoot(ctx, model.Item{
		RepoKey: t.Repo.Key, Cached: t.Cached,
		Created: now, CreatedBy: by, Modified: now, ModifiedBy: by, Updated: now,
	})
	if err != nil {
		return model.Item{}, fmt.Errorf("item: root of %s: %w", t.Repo.Key, err)
	}
	return it, nil
}

// ensureFolders creates every missing folder from the root down to dir
// ("." or "" is the root, which holds no folder of its own).
func (s *Service) ensureFolders(
	ctx context.Context,
	t Target,
	dir, by string,
	now time.Time,
) error {
	dir = strings.Trim(dir, "/")
	if dir == "" || dir == "." {
		return nil
	}
	segments := strings.Split(dir, "/")
	for i := range segments {
		p := strings.Join(segments[:i+1], "/")
		it, err := s.Store.Items().Get(ctx, t.Repo.Key, t.Cached, p)
		switch {
		case err == nil && !it.Folder:
			return fmt.Errorf("%w: %s is a file", ErrConflict, p)
		case err == nil:
			continue
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("item: get %s: %w", p, err)
		}
		if _, err := s.Store.Items().Put(ctx, model.Item{
			RepoKey: t.Repo.Key, Cached: t.Cached, Name: p, Folder: true,
			Created: now, CreatedBy: by, Modified: now, ModifiedBy: by, Updated: now,
		}); err != nil {
			return fmt.Errorf("item: create folder %s: %w", p, err)
		}
	}
	return nil
}

// Algorithm names a checksum sidecar's digest.
type Algorithm string

// Sidecar algorithms, by file extension.
const (
	SHA256 Algorithm = "sha256"
	SHA512 Algorithm = "sha512"
	SHA1   Algorithm = "sha1"
	MD5    Algorithm = "md5"
)

// Sidecar splits a checksum sidecar path ("a/b.jar.sha1") into the
// artifact's path and the algorithm; ok is false for any other path.
func Sidecar(p string) (artifact string, a Algorithm, ok bool) {
	for _, alg := range []Algorithm{SHA256, SHA512, SHA1, MD5} {
		if base, found := strings.CutSuffix(p, "."+string(alg)); found && base != "" &&
			!strings.HasSuffix(base, "/") {
			return base, alg, true
		}
	}
	return "", "", false
}

// mavenMetadata is the name of Maven's metadata files.
// internal/artifacts/ecosystem/maven names them too, but its tests import
// this package.
const mavenMetadata = "maven-metadata.xml"

// ServedChecksum is the value of the file it that its sidecar for algorithm
// a answers a GET with, where c is the repository that holds the file, as
// Artifactory's LocalRepoChecksumPolicy.getChecksum (6.20) chooses it.
// Under client-checksums it is the client's checksum, and empty while the
// client has sent none, so the sidecar answers 404 until one is deployed, as
// local-repositories documents for 7.x. Under server-generated-checksums,
// for a file named maven-metadata.xml in any repository (the server
// computes those checksums, and drops a client's), and in a remote cache,
// which that policy does not govern, it is the computed checksum.
func ServedChecksum(c repo.Config, it model.Item, a Algorithm) string {
	if it.Cached && c.RemoteRepoChecksumPolicyType == repo.PassThru &&
		path.Base(it.Name) != mavenMetadata {
		if original := a.Of(it.Original); original != "" {
			return original
		}
	}
	if it.Cached || !clientPolicy(c) || path.Base(it.Name) == mavenMetadata {
		return a.Of(it.Actual)
	}
	return a.Of(it.Original)
}

// Of returns the digest a of c.
func (a Algorithm) Of(c kernel.Checksums) string {
	switch a {
	case SHA1:
		return c.SHA1
	case SHA256:
		return c.SHA256
	case SHA512:
		return c.SHA512
	default:
		return c.MD5
	}
}

func (a Algorithm) set(c *kernel.Checksums, v string) {
	switch a {
	case SHA1:
		c.SHA1 = v
	case SHA256:
		c.SHA256 = v
	case SHA512:
		c.SHA512 = v
	default:
		c.MD5 = v
	}
}

// SidecarError is a checksum sidecar upload refused for its file, with
// Artifactory's answer (UploadServiceImpl.validatePathAndUploadChecksum):
// Err is kernel.ErrNotFound for a missing file, ErrConflict for a folder and
// ErrChecksumMismatch for a value the client-checksums policy refuses.
type SidecarError struct {
	Err     error
	Message string
}

// Error returns Message, Artifactory's text for the refusal, which the HTTP
// layer answers with as it is.
func (e *SidecarError) Error() string { return e.Message }

// Unwrap returns Err, so errors.Is tells a missing file, a folder and a
// refused checksum apart.
func (e *SidecarError) Unwrap() error { return e.Err }

// OwnsSidecars reports whether c's format takes every upload named as a
// checksum sidecar as one, even without its file (format.SidecarOwner).
func (s *Service) OwnsSidecars(c repo.Config) bool {
	_, ok := s.format(c.PackageType).(format.SidecarOwner)
	return ok
}

// RecordChecksum is RecordSidecar for a sidecar whose length is unknown.
func (s *Service) RecordChecksum(
	ctx context.Context,
	t Target,
	a Algorithm,
	value string,
) (model.Item, error) {
	return s.RecordSidecar(ctx, t, a, value, -1)
}

// RecordSidecar handles a checksum sidecar upload of size bytes (-1 when
// the client declared none) for the file at t.Path, once the format admits
// it: the client's value is recorded as the file's original checksum, and
// under the client-checksums policy it must equal the content's (decision
// 0004).
func (s *Service) RecordSidecar(
	ctx context.Context,
	t Target,
	a Algorithm,
	value string,
	size int64,
) (model.Item, error) {
	if err := s.EdgeGate(ctx, t.Repo, t.Cached); err != nil {
		return model.Item{}, err
	}
	if err := s.EvidenceGate(ctx, t.Repo, t.Cached, t.Path); err != nil {
		return model.Item{}, err
	}
	received := value
	var stored model.Item
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := t.checkCurrent(ctx, t.Path, false, accessapi.ActionWrite); err != nil {
			return err
		}
		// The format answers first, as Artifactory refuses an oversized
		// sidecar and drops metadata checksums before reading the value.
		w, err := admit(ctx, s.format(t.Repo.PackageType), s.env(), t.Repo, format.Write{
			Op: format.OpChecksum, Path: strings.Trim(t.Path, "/"), Cached: t.Cached, Size: size,
		})
		if err != nil {
			return err
		}
		if w.Path != t.Path {
			if err := t.checkCurrent(ctx, w.Path, false, accessapi.ActionWrite); err != nil {
				return err
			}
			if err := s.EvidenceGate(ctx, t.Repo, t.Cached, w.Path); err != nil {
				return err
			}
		}
		var declared kernel.Checksums
		a.set(&declared, value)
		if declared, err = ParseChecksums(declared); err != nil {
			return err
		}
		value := a.Of(declared)
		it, err := s.Store.Items().Get(ctx, t.Repo.Key, t.Cached, w.Path)
		if errors.Is(err, kernel.ErrNotFound) {
			return &SidecarError{Err: err, Message: fmt.Sprintf(
				"Target file to set checksum on doesn't exist: %s:%s", t.Repo.Key, w.Path)}
		}
		if err != nil {
			return fmt.Errorf("item: get %s: %w", w.Path, err)
		}
		if it.Folder {
			return &SidecarError{Err: ErrConflict, Message: fmt.Sprintf(
				"Checksum only supported for files (but found folder): %s:%s", t.Repo.Key, w.Path)}
		}
		if actual := a.Of(it.Actual); value != actual && clientPolicy(t.Repo) {
			return &SidecarError{Err: ErrChecksumMismatch, Message: fmt.Sprintf(
				"Checksum error for '%s.%s': received '%s' but actual is '%s'",
				strings.Trim(t.Path, "/"), a, received, actual)}
		}
		a.set(&it.Original, value)
		if stored, err = s.Store.Items().Put(ctx, it); err != nil {
			return fmt.Errorf("item: put %s: %w", w.Path, err)
		}
		return s.feed(ctx, stored, artapi.ItemUpdate)
	})
	if err != nil {
		return model.Item{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return stored, nil
}

// TrashEnabled reads the trash can setting; unset means on, as in
// Artifactory.
func TrashEnabled(
	ctx context.Context,
	st interface{ Settings() settings.SettingsStore },
) (bool, error) {
	var t model.TrashcanSettings
	err := st.Settings().Get(ctx, settings.SettingTrashcan, &t)
	if errors.Is(err, kernel.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("item: trash can setting: %w", err)
	}
	return t.Enabled, nil
}

// Delete removes the item at t.Path and everything below it ("" is the
// repository root), with the sidecars its format keeps with each file
// (format.SidecarKeeper). Files of local repositories go to the trash can
// when it is on, keeping their blob references for a restore; otherwise,
// and for remote caches, the references are released for garbage
// collection.
func (s *Service) Delete(ctx context.Context, t Target, by string) (port.DeleteResult, error) {
	if err := s.EdgeGate(ctx, t.Repo, t.Cached); err != nil {
		return port.DeleteResult{}, err
	}
	// Before the evidence gate, so that a storing repository answers every
	// path alike.
	if err := s.StoringGate(ctx, t.Repo, t.Cached, t.Path); err != nil {
		return port.DeleteResult{}, err
	}
	if err := s.EvidenceGate(ctx, t.Repo, t.Cached, t.Path); err != nil {
		return port.DeleteResult{}, err
	}
	trash := !t.Cached
	if trash {
		on, err := TrashEnabled(ctx, s.Store)
		if err != nil {
			return port.DeleteResult{}, err
		}
		trash = on
	}
	if err := s.beforeDelete(ctx, t, trash); err != nil {
		return port.DeleteResult{}, err
	}
	return s.remove(ctx, t, by, trash)
}

// Purge is Delete bypassing the trash can: the references are released at
// once. It is for an item whose record lives elsewhere, such as a build-info
// document (decision 0014), which a restore would bring back without its run.
func (s *Service) Purge(ctx context.Context, t Target) (port.DeleteResult, error) {
	return s.remove(ctx, t, "", false)
}

// PurgeReplaced is Purge of the folder t for content that takes its place,
// except that lead, the file of the folder that names the rest, such as a
// tag's manifest, goes to the trash can when a delete would put it there, as
// deleted by by. BEFORE_DELETE does not run: the write that replaces the
// folder ran its own gates, before its transaction.
func (s *Service) PurgeReplaced(ctx context.Context, t Target, lead model.Item, by string) error {
	trash := !t.Cached
	if trash {
		on, err := TrashEnabled(ctx, s.Store)
		if err != nil {
			return err
		}
		trash = on
	}
	//nolint:wrapcheck // the transaction returns ours
	return s.Store.Tx(ctx, func(ctx context.Context) error {
		if trash {
			of := t
			of.Path = lead.FullPath()
			if _, err := s.remove(ctx, of, by, true); err != nil {
				return err
			}
		}
		_, err := s.Purge(ctx, t)
		return err
	})
}

// aroundEvidence returns removed, the items a delete of full affects,
// without those of the evidence folder when full is the repository's root:
// a delete of everything in a repository leaves the folder. keep reports
// that the folder is there to leave, and top is then the root's other
// children, which are deleted one by one in place of the root.
func (*Service) aroundEvidence(
	ctx context.Context, t Target, full string, removed []model.Item,
) (rest, top []model.Item, keep bool) {
	if full != "" {
		return removed, nil, false
	}
	rest = withoutEvidence(ctx, t.Repo, t.Cached, removed)
	if len(rest) == len(removed) {
		return rest, nil, false
	}
	for _, it := range rest {
		if !strings.Contains(it.FullPath(), "/") {
			top = append(top, it)
		}
	}
	return rest, top, true
}

// deleteAround deletes full with everything below it, or, when the
// evidence folder is kept (aroundEvidence), each of top in its place.
func (s *Service) deleteAround(
	ctx context.Context, t Target, full string, top []model.Item, keepEvidence bool,
) (port.DeleteResult, error) {
	if keepEvidence {
		// deleteSidecars deletes each path it is given and adds up what
		// went, which is what the root's children need too.
		return s.deleteSidecars(ctx, t, top, port.DeleteResult{})
	}
	res, err := s.Store.Items().Delete(ctx, t.Repo.Key, t.Cached, full)
	if err != nil {
		return res, fmt.Errorf("item: delete %s: %w", full, err)
	}
	return res, nil
}

// remove deletes the item at t.Path and everything below it, moving files to
// the trash can when trash is set.
func (s *Service) remove(
	ctx context.Context,
	t Target,
	by string,
	trash bool,
) (port.DeleteResult, error) {
	full := strings.Trim(t.Path, "/")
	now := s.now()
	var res port.DeleteResult
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		ctx = artifactevents.WithActor(ctx, by)
		if err := t.checkCurrent(ctx, full, false, accessapi.ActionDelete); err != nil {
			return err
		}
		invalidated, err := s.invalidateCache(ctx, t, by)
		if err != nil {
			return err
		}
		removed, err := s.affected(ctx, t, full)
		if errors.Is(err, kernel.ErrNotFound) {
			evidence, err := s.removeEvidenceAt(ctx, t, full, now)
			if err != nil {
				return err
			}
			if invalidated > 0 || evidence {
				return nil
			}
		}
		if err != nil {
			return err
		}
		below := folderNamed(full, removed)
		removed, top, keepEvidence := s.aroundEvidence(ctx, t, full, removed)
		// A file's sidecars go with it (format.SidecarKeeper), through the
		// same hooks and into the trash can at the same moment, which is
		// how a restore of the file finds them again.
		sidecars, err := s.sidecarsOf(ctx, t.Repo, t.Cached, removed)
		if err != nil {
			return err
		}
		for _, sc := range sidecars {
			if err := t.checkCurrent(ctx, sc.FullPath(), false, accessapi.ActionDelete); err != nil {
				return err
			}
			if _, err := s.invalidateCache(
				ctx,
				Target{Repo: t.Repo, Cached: t.Cached, Path: sc.FullPath(), ExactCache: t.ExactCache},
				by,
			); err != nil {
				return err
			}
		}
		removed = append(removed, sidecars...)
		// One protected file refuses the whole request, before any hook
		// runs and before anything is removed.
		if err := s.protectRemoval(ctx, t, full, below, sidecars); err != nil {
			return err
		}
		hooks, env := s.format(t.Repo.PackageType), s.env()
		var versions []model.PackageVersion
		for _, it := range removed {
			if !it.Folder {
				if err := hooks.Deleting(ctx, env, t.Repo, it); err != nil {
					return err //nolint:wrapcheck // the format's own error
				}
				pv, ok, err := pkgindex.VersionOf(ctx, s.Store, it.ID)
				if err != nil {
					return err //nolint:wrapcheck // pkgindex wraps its own
				}
				if ok {
					versions = append(versions, pv)
				}
			}
			if !trash {
				continue
			}
			props, err := s.Store.Items().Properties(ctx, it.ID)
			if err != nil {
				return fmt.Errorf("item: properties of %s: %w", it.FullPath(), err)
			}
			if _, err := s.Store.Trash().Add(ctx, model.TrashEntry{
				Record: model.TrashRecord{
					Item: it, Properties: props, PackageType: string(t.Repo.PackageType),
				},
				DeletedAt: now, DeletedBy: by,
			}); err != nil {
				return fmt.Errorf("item: trash %s: %w", it.FullPath(), err)
			}
		}
		if res, err = s.deleteAround(ctx, t, full, top, keepEvidence); err != nil {
			return err
		}
		if res, err = s.deleteSidecars(ctx, t, sidecars, res); err != nil {
			return err
		}
		// Deleting an item drops its version links; versions left empty go.
		if err := pkgindex.Prune(ctx, s.Store, versions); err != nil {
			return err //nolint:wrapcheck // pkgindex wraps its own
		}
		if err := hooks.Deleted(ctx, env, t.Repo, removed); err != nil {
			return err //nolint:wrapcheck // the format's own error
		}
		if err := s.afterRemoval(ctx, t, res.Removed, below, trash, by, now); err != nil {
			return err
		}
		if trash {
			return nil
		}
		for sha, n := range res.BlobRefs {
			if _, err := s.Store.Blobs().Unref(ctx, sha, n); err != nil {
				return fmt.Errorf("item: release blob %s: %w", sha, err)
			}
		}
		return nil
	})
	if err != nil {
		return port.DeleteResult{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return res, nil
}

// Tree lists the item at t.Path (none for the repository root) and every
// item below it, parents before their children.
func (s *Service) Tree(ctx context.Context, t Target) ([]model.Item, error) {
	return s.affected(ctx, t, strings.Trim(t.Path, "/"))
}

// affected lists the item at full (none for the root) and every item below.
func (s *Service) affected(ctx context.Context, t Target, full string) ([]model.Item, error) {
	var out []model.Item
	if full != "" {
		it, err := s.Store.Items().Get(ctx, t.Repo.Key, t.Cached, full)
		if err != nil {
			return nil, fmt.Errorf("item: get %s: %w", full, err)
		}
		out = append(out, it)
		if !it.Folder {
			return out, nil
		}
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Store.Items().Descendants(ctx, t.Repo.Key, t.Cached, full, page)
		if err != nil {
			return nil, fmt.Errorf("item: list below %s: %w", full, err)
		}
		out = append(out, batch...)
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// mimeTypes is Artifactory's default mimetypes.xml, version 17, as the 7.x
// OSS sources ship it (7.161.26, base/config/.../META-INF/default) and a
// fresh install from 7.157.0 reads it. Version 15, in the 7.38.8 and
// 7.125.7 system exports, lacks only md and the xz row. It is a fixed table
// rather than mime.TypeByExtension, whose answer depends on the host's
// mime.types and would differ between servers.
//
// 7.x looks a name up by its last extension alone (NamingUtils.getMimeType),
// so the table's two-part names tar.gz, tar.bz2, tar.xz, nar.xz and
// jar.pack.gz never match: such a file takes its .gz, .bz2 or .xz row, and
// a .jar.pack.gz is application/x-gzip, not the pack200 type its row names.
//
// A file written before a row was added keeps the type it was recorded
// with.
var mimeTypes = map[string]string{
	// An upgraded 7.157 install types md as text/plain+md
	// (MarkdownMimeTypeConverter); a fresh one, as here, as text/plain.
	".txt": "text/plain", ".properties": "text/plain", ".mf": "text/plain",
	".asc": "text/plain", ".log": "text/plain", ".yml": "text/plain",
	".yaml": "text/plain", ".tf": "text/plain", ".md": "text/plain",
	".htm": "text/html", ".html": "text/html",
	".css": "text/css",
	// xsl is in two rows, text/xsl and application/xml. 7.x fills its
	// lookup from a HashSet of the rows, the later one winning, and
	// text/xsl's hash puts it after application/xml.
	".xsl":    "text/xsl",
	".xslt":   "text/xslt",
	".java":   "text/x-java-source",
	".fx":     "text/x-javafx-source",
	".groovy": "text/x-groovy-source", ".gradle": "text/x-groovy-source",
	".h": "text/x-c", ".c": "text/x-c", ".cc": "text/x-c", ".cpp": "text/x-c",
	".dtd":   "application/xml-dtd",
	".xsd":   "application/xml-schema",
	".ent":   "application/xml-external-parsed-entity",
	".xhtml": "application/xhtml+xml",
	".json":  "application/json",
	".py":    "text/x-python",

	".jardiff": "application/x-java-archive-diff",
	".zip":     "application/zip",
	".xz":      "application/x-xz",
	".tar":     "application/x-tar",
	".tgz":     "application/x-gzip", ".gz": "application/x-gzip",
	".bz2":   "application/x-bzip2",
	".7z":    "application/x-7z-compressed",
	".nupkg": "application/x-nupkg",
	".conda": "application/x-conda",
	".rar":   "application/x-rar-compressed",
	".apk":   "application/vnd.android.package-archive",
	".rpm":   "application/x-rpm",
	".gem":   "application/x-rubygems",
	".rz":    "application/x-ruby-marshal",
	".deb":   "application/x-debian-package", ".ddeb": "application/x-debian-package",
	".box":  "application/x-vagrant-box",
	".info": "application/json+info",
	".mod":  "text/plain+mod",
	// 7.x's row reads "text/x-swift " with a trailing space, which its own
	// SwiftMimeTypeConverter does not have; the type is taken without it.
	".swift": "text/x-swift",

	".scala": "text/x-scala-source",
	".rb":    "text/x-ruby-source",
	".sh":    "text/x-script.sh",
	".cs":    "text/x-csharp.sh",

	".xml": "application/xml", ".xsi": "application/xml",
	".pom":    "application/x-maven-pom+xml",
	".ivy":    "application/x-ivy+xml",
	".nuspec": "application/x-nuspec+xml",
	".jnlp":   "application/x-java-jnlp-file",
	".sha1":   "application/x-checksum", ".sha256": "application/x-checksum",
	".md5": "application/x-checksum",
	".jar": "application/java-archive", ".war": "application/java-archive",
	".ear": "application/java-archive", ".sar": "application/java-archive",
	".har": "application/java-archive", ".hpi": "application/java-archive",
	".jpi": "application/java-archive",
}

// MimeType is the media type recorded for a file name.
func MimeType(name string) string {
	if t, ok := mimeTypes[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}
