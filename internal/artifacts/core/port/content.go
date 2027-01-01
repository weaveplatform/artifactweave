package port

import (
	"context"
	"errors"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
)

// RepoFilter narrows repository listings; empty fields match everything.
type RepoFilter struct {
	Class       repo.Class
	PackageType repo.PackageType
	ProjectKey  string
}

// RepoSet is a set of repositories: every one, or those of the listed
// classes together with those of the listed keys. The zero RepoSet holds
// none.
type RepoSet struct {
	Every   bool
	Classes []repo.Class
	Keys    []string
	// RemoteKeys hold a repository of their key only when it is a remote.
	RemoteKeys []string
}

// RepoListing asks RepoStore.Page for a window of the repository list
// ordered by key. Visible narrows it to the repositories every one of its
// sets holds, which is how a caller's visibility reaches the query; no set
// lists every repository.
type RepoListing struct {
	Class      repo.Class
	ProjectKey string
	// PackageTypes, when not nil, lists only repositories of one of them.
	PackageTypes []repo.PackageType
	Visible      []RepoSet
	// Limit caps the window, and 0 lists every matching repository. Offset
	// skips that many matching repositories before a capped window; it
	// needs a Limit, as Get Repositories' offset does.
	Offset, Limit int
	// After, when set, starts the list after the repository of that key:
	// the keyset continuation of a caller that walks the whole list a
	// window at a time (#1409). A repository created or removed during the
	// walk shifts no later window, as an Offset would.
	After string
	// Count asks for Total, the number of matching repositories on every
	// page together.
	Count bool
}

// RepoSummary is the part of a repository's configuration a list shows.
// A remote's entry shows its upstream URL and, when it shares its
// configuration, where to read it (7.161.26's
// RepositoriesResource.addRemoteRepoDetails), so URL and Shared are set for
// a remote repository only.
type RepoSummary struct {
	Key         string
	Class       repo.Class
	PackageType repo.PackageType
	Description string
	URL         string
	Shared      bool
	// UpstreamRepoKey is the repository a project-scoped remote reads,
	// empty for every other repository.
	UpstreamRepoKey string
}

// SummaryOf is the RepoSummary of the repository c.
func SummaryOf(c repo.Config) RepoSummary {
	s := RepoSummary{
		Key:         c.Key,
		Class:       c.Class,
		PackageType: c.PackageType,
		Description: c.Description,
	}
	if c.Class == repo.Remote {
		s.URL = c.URL
		s.Shared = c.ShareConfiguration != nil && *c.ShareConfiguration
	}
	if c.ProjectScoped() {
		s.URL, s.UpstreamRepoKey = "", c.UpstreamRepoKey
	}
	return s
}

// RepoPage is one window of a RepoListing: its repositories, whether more
// match after them, and the total when the listing asked for a count.
type RepoPage struct {
	Repos []RepoSummary
	More  bool
	Total int
}

// RepoStore persists repository configurations. Remote passwords and sensitive
// HTTP header values are sealed outside their documents; the virtual member
// list and the primary and secondary key pair references are mirrored into
// tables so Including is an indexed lookup and UsingKeypair reads the
// documents of virtual repositories only.
type RepoStore interface {
	// ProjectRepositories projects current ownership/environment facts without
	// secrets or row locks, ordered by key using the project ownership index.
	ProjectRepositories(ctx context.Context, projectKey string, page kernel.Page) ([]artapi.ProjectRepository, string, error)
	// ProjectRepository reads the canonical class, owner and environments for
	// one key before administration opens any sealed repository configuration.
	ProjectRepository(ctx context.Context, repoKey string) (artapi.ProjectRepository, error)
	// Create stores c; kernel.ErrConflict when the key exists.
	Create(ctx context.Context, c repo.Config) error
	// Get returns the configuration, including passwords and sensitive headers.
	Get(ctx context.Context, key string) (repo.Config, error)
	// EventContext reads only the descriptive key/project/type tuple. It joins
	// the current snapshot without unsealing credentials or adding late locks;
	// it is not an authorization or repository-lifetime fence.
	EventContext(ctx context.Context, key string) (RepoEventContext, error)
	// Update replaces the stored configuration; kernel.ErrNotFound when absent.
	Update(ctx context.Context, c repo.Config) error
	// Delete removes the configuration only. Content is removed through
	// ItemStore.Delete and the package index through PackageStore.
	Delete(ctx context.Context, key string) error
	// List returns every matching repository ordered by key. Artifactory
	// lists repositories unpaged, so this does too.
	List(ctx context.Context, f RepoFilter) ([]repo.Config, error)
	// Page returns one window of the repositories l matches, ordered by key:
	// the filters, the visibility, OFFSET and LIMIT apply in the store, which
	// reads one repository past the window to tell whether more follow, and
	// counts the matches only when l asks. It reads no secret.
	Page(ctx context.Context, l RepoListing) (RepoPage, error)
	// Including returns the keys of the virtual repositories that list key
	// as a member, ordered.
	Including(ctx context.Context, key string) ([]string, error)
	// UsingKeypair returns the keys of repositories whose primary or
	// secondary key pair is name, and of virtual repositories whose keyPair
	// is, ordered. An empty name matches nothing.
	UsingKeypair(ctx context.Context, name string) ([]string, error)
}

// RepoEventContext is the secret-free storage projection used by producers.
type RepoEventContext struct {
	Key         string
	ProjectKey  string
	PackageType repo.PackageType
}

// Download is one recorded download of an item. Remote marks a download
// served to another instance through a smart remote repository, which
// Artifactory counts separately along with where it went.
type Download struct {
	By     string
	At     time.Time
	Remote bool
	Origin string
	Path   string
}

// DeleteResult summarises an ItemStore.Delete. BlobRefs counts, per sha256,
// the file references removed, which is what the caller passes to
// BlobIndex.Unref.
type DeleteResult struct {
	// Removed contains the actual deleted rows, ordered by full path, so
	// producers do not mistake a pre-delete listing for the committed set.
	Removed  []model.Item
	Files    int64
	Folders  int64
	Bytes    int64
	BlobRefs map[string]int64
}

// RepoUsage is one repository's (or one remote cache's) content totals for
// the storage summary.
type RepoUsage struct {
	RepoKey string
	Cached  bool
	Files   int64
	Folders int64
	Bytes   int64
}

// ItemStore persists items in the canonical form of decision 0004, with
// their properties and download statistics. An item's natural key is
// (RepoKey, Cached, Path, Name); its ID is assigned by the store. Paths are
// repository-relative without a leading slash; "" and "." both name the
// repository root.
//
// A repository root has a record (model.RootItem) once properties are set
// on it, so they are kept and found by item ID like any item's. Only Root,
// EnsureRoot, GetByID and Search return it; Get, Children, Descendants,
// FindByChecksum and Usage leave it out, as does the result of Delete.
type ItemStore interface {
	// Create inserts an item only if its natural key is absent. A collision
	// returns kernel.ErrConflict without changing the existing item. Path
	// handling and assigned IDs are the same as Put.
	Create(ctx context.Context, it model.Item) (model.Item, error)
	// Put creates the item or replaces the one at the same natural key,
	// keeping that item's ID, and returns it as stored. The store derives
	// Path, Name and Depth from FullPath, so callers may set either Path and
	// Name or a full path in Name; kernel.ErrInvalid when it does not split
	// (kernel.SplitItemPath). Parent folders are not created.
	Put(ctx context.Context, it model.Item) (model.Item, error)
	// Get returns the item at fullPath.
	Get(ctx context.Context, repoKey string, cached bool, fullPath string) (model.Item, error)
	// GetByID returns the item with id.
	GetByID(ctx context.Context, id int64) (model.Item, error)
	// Children lists the items directly inside folder, ordered by name.
	Children(
		ctx context.Context, repoKey string, cached bool, folder string, p kernel.Page,
	) ([]model.Item, string, error)
	// Descendants lists every item below folder, ordered by (path, name).
	Descendants(
		ctx context.Context, repoKey string, cached bool, folder string, p kernel.Page,
	) ([]model.Item, string, error)
	// DescendantsByFullPath lists every item below folder, ordered by full
	// path byte by byte: the order of the storage API's file list, which
	// sorts its entries by their uri, so that list can be written a page at
	// a time (#1409). Children's name order is the same order one level
	// down.
	DescendantsByFullPath(
		ctx context.Context, repoKey string, cached bool, folder string, p kernel.Page,
	) ([]model.Item, string, error)
	// Delete removes the item at fullPath and, for a folder, everything below
	// it, with their properties and statistics. A root path removes all of
	// (repoKey, cached) but the root's record, which belongs to the repository
	// rather than its content, and returns a zero result for an empty
	// repository; any other path returns kernel.ErrNotFound when nothing is
	// there.
	Delete(ctx context.Context, repoKey string, cached bool, fullPath string) (DeleteResult, error)
	// Root returns the record of the root of (repoKey, cached),
	// kernel.ErrNotFound while it has none.
	Root(ctx context.Context, repoKey string, cached bool) (model.Item, error)
	// EnsureRoot returns the record of the root of (r.RepoKey, r.Cached),
	// creating it as model.RootItem with r's times and actors when absent;
	// kernel.ErrInvalid without a repository key.
	EnsureRoot(ctx context.Context, r model.Item) (model.Item, error)
	// DeleteRoot removes the record of the root of (repoKey, cached) with
	// its properties, when the repository itself is removed. A root without
	// a record is not an error.
	DeleteRoot(ctx context.Context, repoKey string, cached bool) error
	// FindByChecksum lists files whose actual checksum matches the
	// strongest digest set in c (sha256, then sha1, then md5), ordered by
	// ID. SHA512 is not a lookup key: whatever holds one holds the sha256.
	FindByChecksum(
		ctx context.Context,
		c kernel.Checksums,
		p kernel.Page,
	) ([]model.Item, string, error)
	// Usage returns content totals per repository and cache, ordered by
	// (repository, cached).
	Usage(ctx context.Context) ([]RepoUsage, error)
	// Search runs an AQL items query: the matching items in the query's
	// order (then by ID), after its offset and within its limit, or within
	// o.Limit when it has none. Hits carry their properties only when the
	// query includes them. Every backend returns the same rows in the same
	// order as aql.Select.
	Search(ctx context.Context, q *aql.Query, o aql.Options) ([]aql.Hit, error)
	// DockerPages reads the image layout a page at a time (docker_page.go).
	DockerPages() DockerPageStore

	// PropertyValuesBelow returns, sorted and distinct, the values of the
	// property key on the items of (repoKey, cached) that are the path
	// prefix or lie below it by whole segments: "app/1" finds "app/1" and
	// "app/1/x", never "app/10". An empty prefix finds every value. It is
	// how a folder's delete finds the evidence that names a file below it
	// when that file is gone (P23 LIFE-01c).
	PropertyValuesBelow(ctx context.Context, repoKey string, cached bool, key, prefix string) ([]string, error)
	// Properties returns the item's properties (empty when it has none). This
	// and the other property and statistics methods return kernel.ErrNotFound
	// for a missing item. A key given with no values is not stored.
	// Inside a transaction Properties holds the item guard until that outer
	// transaction ends, so a read/change/read captures actual serialized deltas.
	//
	// SetProperties and PatchProperties take the time of the write, at. A write
	// that changes the properties sets the item's PropertiesModified to at, or
	// to zero when it leaves none; a write that changes nothing leaves it
	// alone, as Artifactory 6.20 touches its node_meta_infos row only when
	// PropertiesService.setProperties reports a change.
	Properties(ctx context.Context, id int64) (model.Properties, error)
	// SetProperties replaces all of the item's properties.
	SetProperties(ctx context.Context, id int64, props model.Properties, at time.Time) error
	// PatchProperties removes the keys in remove, then replaces the values of
	// the keys in set (so a key in both ends with the set values), leaving
	// other keys alone.
	PatchProperties(
		ctx context.Context, id int64, set model.Properties, remove []string, at time.Time,
	) error

	// Stats returns the item's statistics, zero when nothing was recorded.
	Stats(ctx context.Context, id int64) (model.ItemStats, error)
	// RecordDownload counts one download.
	RecordDownload(ctx context.Context, id int64, d Download) error
	// PutStats replaces the statistics, for import and federation sync.
	PutStats(ctx context.Context, id int64, s model.ItemStats) error
}

// ErrDeleting reports a blob whose content garbage collection is
// removing: it cannot be referenced until the removal has finished.
var ErrDeleting = errors.New("store: blob is being deleted")

// BlobIndex is the content-addressed blob index (the blobs table, and the
// cold_blobs table for the archive tier). Rows are keyed by sha256 and
// reference-counted; garbage collection deletes blobs whose count reached
// zero.
//
// Garbage collection removes a blob in three steps (decision 0010):
// MarkDeleting, then the content delete, then FinishDelete. A deleting row
// refuses references, and the tombstone FinishDelete leaves records when the
// content went, so a deploy that wrote the same content just before it was
// removed finds out and never references missing content.
type BlobIndex interface {
	// Ref adds n references to b and returns the row as updated. An absent row
	// is created live; a tombstone is revived, keeping Deleted. ErrDeleting
	// while the row is deleting; kernel.ErrConflict when the stored size or
	// checksums differ from b's, which means two different contents claim one
	// sha256.
	Ref(ctx context.Context, b blob.Blob, n int64) (blob.Blob, error)
	// Unref removes n references, never going below zero, and returns the
	// row as updated.
	Unref(ctx context.Context, sha256 string, n int64) (blob.Blob, error)
	// Get returns the row for sha256, in whatever state.
	Get(ctx context.Context, sha256 string) (blob.Blob, error)
	// Find returns the live blob matching the strongest digest set in c
	// (sha256, then sha1, then md5). SHA512 is not a lookup key, as for
	// FindByChecksum.
	Find(ctx context.Context, c kernel.Checksums) (blob.Blob, error)
	// Unreferenced lists live blobs with no references, ordered by sha256.
	Unreferenced(ctx context.Context, p kernel.Page) ([]blob.Blob, string, error)
	// MarkDeleting starts removing b's content: an unreferenced live row or a
	// tombstone becomes deleting at at, and content the index has no row for
	// gets a deleting row from b. A row already deleting is returned as it
	// is. kernel.ErrConflict while the row is referenced.
	MarkDeleting(ctx context.Context, b blob.Blob, at time.Time) (blob.Blob, error)
	// FinishDelete turns a deleting row into a tombstone deleted at at, once
	// its content is gone. A tombstone is left as it is; kernel.ErrConflict for
	// a live row, kernel.ErrNotFound when there is no row.
	FinishDelete(ctx context.Context, sha256 string, at time.Time) error
	// Deleting lists the rows being deleted, ordered by sha256, so a pass
	// can finish what a crashed one started.
	Deleting(ctx context.Context, p kernel.Page) ([]blob.Blob, string, error)
	// Prune drops tombstones deleted before before and clears Deleted on
	// live rows deleted before then, returning how many rows changed.
	Prune(ctx context.Context, before time.Time) (int64, error)
	// Totals returns the number of live blobs and their combined size.
	Totals(ctx context.Context) (count, bytes int64, err error)
}

// ReplicaIndex records which mirror members hold which blobs (decision 0028):
// the blob_replicas table, and cold_blob_replicas for the archive tier.
type ReplicaIndex interface {
	// Put creates or replaces the record (r.SHA256, r.Member);
	// kernel.ErrInvalid without both.
	Put(ctx context.Context, r mirror.BlobReplica) error
	// Get returns one record.
	Get(ctx context.Context, sha256, member string) (mirror.BlobReplica, error)
	// ForBlob returns a blob's records ordered by member.
	ForBlob(ctx context.Context, sha256 string) ([]mirror.BlobReplica, error)
	// List returns matching records oldest update first, by (Updated, SHA256,
	// Member), which is the order the repair worker drains them in.
	List(
		ctx context.Context,
		f mirror.ReplicaFilter,
		p kernel.Page,
	) ([]mirror.BlobReplica, string, error)
	// Delete removes one record.
	Delete(ctx context.Context, sha256, member string) error
	// DeleteBlob removes every record of a blob and returns how many.
	DeleteBlob(ctx context.Context, sha256 string) (int64, error)
	// Counts returns the number and size of records per member and state,
	// ordered by (member, state).
	Counts(ctx context.Context) ([]mirror.ReplicaCount, error)
	// UnderReplicated counts the blobs with fewer than redundancy present
	// records. A blob with a deleting record is being deleted and is not
	// counted; neither is a blob with no records at all, which the repair
	// worker's backfill brings into the index.
	UnderReplicated(ctx context.Context, redundancy int) (int64, error)
	// SoleCopies counts, per member, the blobs whose only present record is
	// on that member. Blobs being deleted are left out, as UnderReplicated
	// leaves them out. A member holding sole copies cannot be removed from
	// a mirror without losing them: repair never reads from a member that
	// is no longer configured.
	SoleCopies(ctx context.Context) (map[string]int64, error)
}

// TrashStore persists the trash can.
type TrashStore interface {
	// Add stores e and returns it with its assigned ID.
	Add(ctx context.Context, e model.TrashEntry) (model.TrashEntry, error)
	// Get returns the entry with id.
	Get(ctx context.Context, id int64) (model.TrashEntry, error)
	// Find returns the entries for an original repository and full path,
	// newest first (entries without a deletion time last). A path that does
	// not split into parent and name matches nothing.
	Find(ctx context.Context, repoKey, fullPath string) ([]model.TrashEntry, error)
	// List returns entries from repoKey ("" for every repository) whose
	// original full path is prefix or below it ("" for all), ordered by
	// (repository, path, name, ID).
	List(
		ctx context.Context,
		repoKey, prefix string,
		p kernel.Page,
	) ([]model.TrashEntry, string, error)
	// BelowByPath lists the entries below dir in the trash can's tree:
	// every entry for "", else those whose TrashPath starts with dir and a
	// slash. They are ordered by TrashPath byte by byte, then by ID, the
	// order the storage API's views of the trash can list its tree in, so
	// those views read it a page at a time (#1409).
	BelowByPath(
		ctx context.Context,
		dir string,
		p kernel.Page,
	) ([]model.TrashEntry, string, error)
	// Delete removes an entry.
	Delete(ctx context.Context, id int64) error
	// Expired returns entries deleted before t, oldest first, at most limit
	// (kernel.DefaultLimit when zero).
	Expired(ctx context.Context, before time.Time, limit int) ([]model.TrashEntry, error)
}

// PackageStore persists the package index of decision 0018.
type PackageStore interface {
	// Ensure returns the package (p.RepoKey, p.Name), creating it from p
	// when absent.
	Ensure(ctx context.Context, p model.Package) (model.Package, error)
	// Get returns the package with id.
	Get(ctx context.Context, id int64) (model.Package, error)
	// Find returns the package called name in repoKey.
	Find(ctx context.Context, repoKey, name string) (model.Package, error)
	// List returns a repository's packages ordered by name.
	List(ctx context.Context, repoKey string, p kernel.Page) ([]model.Package, string, error)
	// SearchNpm returns, ordered by name, an npm search's candidates (npm_search.go).
	SearchNpm(ctx context.Context, q NpmSearch, p kernel.Page) ([]SearchCandidate, string, error)
	// SearchNuGet returns, ordered by name, a NuGet search's candidates (nuget_search.go).
	SearchNuGet(
		ctx context.Context,
		q NuGetSearch,
		p kernel.Page,
	) ([]SearchCandidate, string, error)
	// Delete removes the package with its versions and file links.
	Delete(ctx context.Context, id int64) error

	// PutVersion creates or replaces version (v.PackageID, v.Version), then
	// recomputes OrderKey for every version of the package with the
	// package type's comparator (model.ComparatorFor), and returns v as
	// stored.
	PutVersion(ctx context.Context, v model.PackageVersion) (model.PackageVersion, error)
	// Version returns one version of a package.
	Version(ctx context.Context, packageID int64, version string) (model.PackageVersion, error)
	// Versions returns a package's versions ordered by OrderKey, then
	// version string.
	Versions(ctx context.Context, packageID int64) ([]model.PackageVersion, error)
	// DeleteVersion removes a version and its file links and recomputes the
	// order keys of the rest.
	DeleteVersion(ctx context.Context, id int64) error
	// LinkFile records that an item belongs to a version; linking twice is
	// not an error. kernel.ErrNotFound when the version or the item is missing.
	LinkFile(ctx context.Context, f model.VersionFile) error
	// Files returns the item IDs of a version, ordered.
	Files(ctx context.Context, versionID int64) ([]int64, error)
	// VersionOf returns the version an item belongs to, the one with the
	// lowest ID when several link it.
	VersionOf(ctx context.Context, itemID int64) (model.PackageVersion, error)
	// VersionsOf returns every version linked to the item, in version ID order.
	VersionsOf(ctx context.Context, itemID int64) ([]model.PackageVersion, error)
	// RecordVersionDownload sets the version's LastDownloaded.
	RecordVersionDownload(ctx context.Context, versionID int64, at time.Time) error

	PackageVersionNames
	PackagePages
}
