package artifactshttp

import (
	"cmp"
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/multipart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/smart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// ArtifactoryAPI is the artifacts module's partial strict server: the
// repository, build, search, trash, storage summary and reindex operations
// of the artifactory spec, and the handwritten item, transfer, storage and
// search routes that its registrars mount. The router's composite strict
// server adds the other partials and the generated stubs.
type ArtifactoryAPI struct {
	ManagementBodyLimit int64
	// Kit is the item kit every partial shares; New builds it, and a
	// literal without one panics on its first kit call.
	*itemkit.Kit
	cfg Deps
	// folderSlots holds a token for each folder archive download running;
	// nil, in services built only to reach the store, limits nothing.
	folderSlots chan struct{}
}

// Store is what the artifacts handlers read and write, and what they hand
// on: the item kit's store (itemkit.Store) and the protocols'
// (pkgroute.Store, through ProtocolOptions), so that one value serves the
// kit, the handlers, the searches and the build, trash, repository and usage
// services they build. It names no access or configuration-module store: the
// handlers reach the access module through Deps.Access. The receipts of
// keyed operations belong to the shared replay, which the router builds over
// its own store. Each composite store in app is a Store.
type Store interface {
	itemkit.Store
	pkgroute.Store
	ArchivedItems() port.ArchivedItemStore
}

// Deps is what the artifacts handlers need: the item kit's dependencies,
// over which New builds the kit, and the handlers' own.
type Deps struct {
	// Deps are the item kit's: the access module's API, the remote sources,
	// the formats, and the overlays and private predicate the router
	// passes. New sets their Store to this Deps' Store.
	itemkit.Deps
	// Store is the metadata store the handlers read and write, which New
	// gives the kit as its store too; nil answers every route like an
	// unimplemented operation, as the kit's Content does.
	Store Store
	// RepositoryLifecycle joins guarded repository creation/removal to consumer
	// configuration cleanup. Runtime and direct router assembly supply the same binding.
	RepositoryLifecycle artifactsapi.RepositoryLifecycle
	// MemberBase is the base URL a federated repository's own member is
	// read back with (repo.ResolveSelfMember): federatedRepoUrlBase, or
	// urlBase. Nil reads the stored form.
	MemberBase func(context.Context) (string, error)
	// RemoteHTTP drops the connection pool of a repository that is
	// deleted. Assign it only a pool that exists, or leave it nil: a nil
	// *upstream.Pool stored in it is a non-nil interface, so a delete would
	// call Remove on the nil pool, which panics on the pool's lock.
	RemoteHTTP interface{ Remove(key string) }
	// RemoteStatus serves artifactweave-only, administrator-only
	// diagnostics; nil answers them 501.
	RemoteStatus func(context.Context, string, string) (smart.SmartStatus, error)
	// GC is the garbage collector the runtime schedules; POST
	// /api/system/storage/gc runs the same one. Nil builds one per request,
	// for tests.
	GC *gc.Collector
	// GCOnPass records a manual pass when the adapter builds its collector.
	GCOnPass func(gc.Report, time.Duration, error)
	// Multipart serves the JFrog CLI's multipart upload protocol; nil
	// reports it unsupported, so the CLI uploads in one request.
	Multipart *multipart.Service
	// Mirrors administers the blob mirrors; nil when no tier is a mirror.
	Mirrors Mirrors
	// BlobLocation describes the hot blob store in the storage summary.
	BlobLocation usage.Location
	// AQL bounds AQL searches; the zero value has no cap. Its MaxResults
	// caps the GET searches too.
	AQL AQLLimits
	// Releases reads the release bundle versions the AQL releases and
	// release_artifacts domains answer over; nil refuses those domains with
	// 400, as before they were served.
	Releases releasesapi.BundleReader
	// LeadFiles resolves a package version to its lead file; nil answers
	// the operation 501, as a router without a store does.
	LeadFiles artifactsapi.LeadFiles
	// Search limits what the GET searches return; the zero value limits
	// nothing.
	Search SearchLimits
	// AllowDuplicateBuildEntries accepts a build-info publish whose module
	// lists one file twice (build.block_duplicate_entries false); the zero
	// value refuses it, as Artifactory 7.x does by default.
	AllowDuplicateBuildEntries bool
	// FolderDownloadMaxConcurrent is how many folder archive downloads run
	// at once (download.folder.max_concurrent_requests); zero means
	// Artifactory's 10.
	FolderDownloadMaxConcurrent int
	// HuggingFaceXetEnabled turns on Xet in the Hugging Face protocol
	// (huggingface.xet_enabled); the zero value answers its token routes
	// 501 and keeps Git LFS.
	HuggingFaceXetEnabled bool
	// NPMLoginTokenExpiry is how long a token from npm login lasts
	// (npm.login_token_expiry); zero means decision 0034's default.
	NPMLoginTokenExpiry time.Duration
	// NPMMaxPublishSize caps an npm publish request (npm.max_publish_size);
	// zero means decision 0034's default.
	NPMMaxPublishSize int64
	// VirtualCache is the server's merged virtual metadata cache, which
	// the router kit's Merged keeps documents in (decision 0008, R8); nil
	// merges on every request.
	VirtualCache *virtual.Cache
}

// New returns the artifacts partial over d with its own item kit, which the
// router hands to the ecosystem partials as well, so that the routes of the
// whole spec share one set of overlays and one redirect throttle. Every
// artifacts partial is built here: a literal without a kit compiles and then
// panics on its first kit call.
func New(d Deps) ArtifactoryAPI {
	kit := d.Deps
	kit.Store = d.Store
	api := ArtifactoryAPI{
		Kit: itemkit.New(kit),
		cfg: d,
		folderSlots: make(
			chan struct{},
			cmp.Or(d.FolderDownloadMaxConcurrent, defaultFolderSlots),
		),
	}
	// The overlays that merge a virtual repository's index walk its members
	// and keep the merge as the protocols do, so their kit takes the
	// protocols' options, cache included.
	api.PackageOptions = api.ProtocolOptions()
	return api
}

// content returns the handlers' store. A partial built without one (tests of
// the routing alone) answers like an unimplemented operation, as the kit's
// Content does.
func (s ArtifactoryAPI) content() (Store, error) {
	if s.cfg.Store == nil {
		return nil, apierror.ErrNotImplemented
	}
	return s.cfg.Store, nil
}
