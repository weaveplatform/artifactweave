package port

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Window is one window of a list, chosen by position as the Lifecycle
// API's offset and limit choose it. Every list that takes one also returns
// how many entries the whole list holds.
type Window struct{ Offset, Limit int }

// Check refuses a window no list serves: a limit that is not positive, so
// that a caller states its bound, and a negative offset.
func (w Window) Check() error {
	if w.Limit <= 0 || w.Offset < 0 {
		return fmt.Errorf("window offset %d, limit %d: %w", w.Offset, w.Limit, kernel.ErrInvalid)
	}
	return nil
}

// The orders of a version list. Each sorts descending unless the query
// asks for ascending, and ties fall back on name and then version,
// ascending. OrderPromotionCreated lists the versions never promoted last
// in both directions, and OrderSemver the versions that are not semantic
// ones, as JFrog documents both.
const (
	OrderCreated          = "created"
	OrderCreatedBy        = "created_by"
	OrderName             = "release_bundle_name"
	OrderVersion          = "release_bundle_version"
	OrderPromotionCreated = "promotion_created"
	// OrderSemver orders by semantic version precedence (SortSemver). It
	// orders only the SemverScan versions created last among those the
	// query selects, the bound JFrog documents for this order.
	OrderSemver = "release_bundle_semver"
)

// SemverScan is how many versions OrderSemver orders.
const SemverScan = 1000

// VersionQuery selects and orders the versions of one storing repository.
// An empty field does not narrow the list.
type VersionQuery struct {
	Repository    string // required
	Name          string
	Origin        model.BundleOrigin
	Tag           string
	ReleaseStatus model.ReleaseStatus
	Statuses      []model.VersionStatus
	// Stage keeps the versions whose current stage it is.
	Stage string
	// Tags keeps the versions whose tag one of these patterns matches
	// (MatchTag): a tag, or the start of one followed by "*".
	Tags []string
	// ReleaseStatuses keeps the versions with one of these release statuses.
	ReleaseStatuses []model.ReleaseStatus
	// Prefix keeps the versions whose version or creator starts with it,
	// with regard to case, as captured.
	Prefix string
	// Allowed keeps the versions it accepts; nil keeps all. A permission is
	// a pattern of a permission target and no column, so the store takes it
	// as a predicate and applies it before it counts and cuts the window:
	// the total and the window describe what the caller may read.
	// It must not read the store: it runs while the list's rows are open.
	Allowed func(k model.VersionKey) bool
	OrderBy string // OrderCreated when empty
	Asc     bool
	Window
}

// Normalize applies the default order, and refuses a query without a
// repository, with an order the list does not have, or with a window Check
// refuses, as every store's List does.
func (q VersionQuery) Normalize() (VersionQuery, error) {
	if q.Repository == "" {
		return q, fmt.Errorf("version list without a repository: %w", kernel.ErrInvalid)
	}
	switch q.OrderBy {
	case "":
		q.OrderBy = OrderCreated
	case OrderCreated, OrderCreatedBy, OrderName, OrderVersion, OrderPromotionCreated, OrderSemver:
	default:
		return q, fmt.Errorf("version list order %q: %w", q.OrderBy, kernel.ErrInvalid)
	}
	return q, q.Check()
}

// VersionStore persists release bundle v2 versions (decision 0046). Every
// method joins the transaction in ctx; a missing version is
// kernel.ErrNotFound; no method checks a permission.
type VersionStore interface {
	// LockName serializes creates and deletes for a bundle name of a
	// repository until the current transaction ends, including before its
	// first version exists.
	LockName(ctx context.Context, repository, name string) error
	// Create stores v; kernel.ErrConflict when the key exists, in any
	// status.
	Create(ctx context.Context, v model.Version) error
	// Get returns one version.
	Get(ctx context.Context, k model.VersionKey) (model.Version, error)
	// GetForUpdate is Get that, inside a transaction, also locks the
	// version until it ends.
	GetForUpdate(ctx context.Context, k model.VersionKey) (model.Version, error)
	// Update replaces the version's record, the current stage, promotion
	// time and release status included; its files and promotions are
	// unchanged.
	Update(ctx context.Context, v model.Version) error
	// Delete removes the version with its files, promotions and promoted
	// files.
	Delete(ctx context.Context, k model.VersionKey) error
	// SetProject makes project the one every version of repository belongs
	// to, and changes nothing else of them, their update time included. A
	// repository without versions is no error.
	SetProject(ctx context.Context, repository, project string) error
	// ForgetRepository removes every version of repository with its files,
	// promotions and promoted files: what is left of a storing repository
	// that is deleted. A repository without versions is no error.
	ForgetRepository(ctx context.Context, repository string) error
	// List returns one window of the versions q selects, in q's order, and
	// how many q selects in all; kernel.ErrInvalid for a query Normalize
	// refuses.
	List(ctx context.Context, q VersionQuery) ([]model.Version, int, error)
	// Names returns, ordered, the distinct names that have a version of
	// repository in one of statuses; an empty list means every status.
	Names(ctx context.Context, repository string, statuses []model.VersionStatus) ([]string, error)
	// Groups returns one window of the bundle names q selects, each with a
	// summary of its versions, in q's order, and how many q selects in
	// all; kernel.ErrInvalid for a query Normalize refuses. It reads the
	// names with one query, never version by version.
	Groups(ctx context.Context, q GroupQuery) ([]model.VersionGroup, int, error)
}

// VersionFileStore persists the files of release bundle v2 versions.
type VersionFileStore interface {
	// Add adds files to the version; kernel.ErrNotFound when the version
	// does not exist, kernel.ErrConflict when a (package type, path) is
	// stored already or given twice, and then nothing is added.
	Add(ctx context.Context, k model.VersionKey, files []model.VersionFile) error
	// Replace replaces the version's files with files, under Add's rules.
	Replace(ctx context.Context, k model.VersionKey, files []model.VersionFile) error
	// List returns one window of the version's files by Position, and then
	// by package type and path, and how many it has; kernel.ErrNotFound
	// when the version does not exist.
	List(ctx context.Context, k model.VersionKey, w Window) ([]model.VersionFile, int, error)
	// ListByPath is List by path, then source repository and then package
	// type, each compared byte by byte: an order no rewrite of the
	// version's files changes, which a cursor can count in.
	ListByPath(ctx context.Context, k model.VersionKey, w Window) ([]model.VersionFile, int, error)
	// Containing returns, ordered, the versions that hold a file: one that
	// has each of the sha256, the source repository and the path that is
	// given. A sha256 or a path is required; neither is
	// kernel.ErrInvalid. An
	// empty repository searches every storing repository.
	Containing(ctx context.Context, repository, sha256, sourceRepository, path string) ([]model.VersionKey, error)
}

// OrderEnvironment orders a promotion list by stage. A promotion list
// takes it, OrderCreated, OrderCreatedBy and OrderVersion. Each sorts
// descending unless the query asks for ascending, and ties fall back on the
// creation time, in the same direction, and then on the version.
const OrderEnvironment = "environment"

// PromotionQuery selects and orders the promotions of one bundle name.
type PromotionQuery struct {
	Repository, Name string // required
	Version, Stage   string
	// Prefix keeps the promotions whose version, stage or creator starts
	// with it, with regard to case, as captured.
	Prefix  string
	OrderBy string // OrderCreated when empty
	Asc     bool
	Window
}

// Normalize applies the default order, and refuses a query without a
// repository or a name, with an order the list does not have, or with a
// window Check refuses.
func (q PromotionQuery) Normalize() (PromotionQuery, error) {
	if q.Repository == "" || q.Name == "" {
		return q, fmt.Errorf("promotion list without a repository and a name: %w", kernel.ErrInvalid)
	}
	switch q.OrderBy {
	case "":
		q.OrderBy = OrderCreated
	case OrderCreated, OrderCreatedBy, OrderEnvironment, OrderVersion:
	default:
		return q, fmt.Errorf("promotion list order %q: %w", q.OrderBy, kernel.ErrInvalid)
	}
	return q, q.Check()
}

// PromotionStore persists the promotions of release bundle v2 versions and
// the files each has at its targets. A promotion is addressed by its
// version and its creation time, to the millisecond.
type PromotionStore interface {
	// Create stores p; kernel.ErrNotFound when its version does not exist,
	// kernel.ErrConflict when the version has a promotion created at the
	// same millisecond.
	Create(ctx context.Context, p model.Promotion) error
	// Get returns one promotion.
	Get(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error)
	// Update replaces the promotion's record; its files are unchanged.
	Update(ctx context.Context, p model.Promotion) error
	// Delete removes the promotion with its promoted files; the version is
	// unchanged.
	Delete(ctx context.Context, k model.VersionKey, created time.Time) error
	// List returns one window of the promotions q selects, in q's order,
	// and how many q selects in all; kernel.ErrInvalid for a query
	// Normalize refuses.
	List(ctx context.Context, q PromotionQuery) ([]model.Promotion, int, error)
	// Latest returns the version's newest COMPLETED promotion;
	// kernel.ErrNotFound when it has none.
	Latest(ctx context.Context, k model.VersionKey) (model.Promotion, error)
	// AddFiles records files at the promotion's targets;
	// kernel.ErrNotFound when the promotion does not exist,
	// kernel.ErrConflict when a (repository, path) is recorded already or
	// given twice, and then nothing is added.
	AddFiles(ctx context.Context, k model.VersionKey, created time.Time, files []model.PromotedFile) error
	// Files returns one window of the promotion's files by repository and
	// path, and how many it has, the files a move took or a later promotion
	// replaced included, each with its mark; kernel.ErrNotFound when the
	// promotion does not exist.
	Files(ctx context.Context, k model.VersionKey, created time.Time, w Window) ([]model.PromotedFile, int, error)
	// Protecting returns, newest first, every promotion that has a file at
	// path of repository that no move took, whatever its status and whether
	// it placed the file or found it there; the caller filters by status.
	Protecting(ctx context.Context, repository, path string) ([]model.Promotion, error)
	// At returns, newest first, every promotion that lists path of
	// repository with the file it lists there, marked or not: what decides
	// whether a file at the path is one promotion's to remove or replace.
	At(ctx context.Context, repository, path string) ([]model.PromotionFile, error)
	// ProtectingBelow returns the first file at or below folder of
	// repository, "" for its root, whose path sorts after after, that a
	// STARTED or COMPLETED promotion lists and that no move took and no
	// later promotion replaced, with that promotion: the newest when
	// several list the path. Files come in the order of their paths, so a
	// caller that finds the file is not the one the row names asks again
	// with the row's path as after.
	ProtectingBelow(ctx context.Context, repository, folder, after string) (model.Promotion, model.PromotedFile, bool, error)
	// DropMoved forgets every file of the version's promotions that the
	// move of the promotion created at by took: what the deletion of that
	// promotion leaves of the files it removed.
	DropMoved(ctx context.Context, k model.VersionKey, by time.Time) error
	// DropFiles forgets every file of the promotion and keeps its record:
	// what a promotion that failed lists. kernel.ErrNotFound when the
	// promotion does not exist.
	DropFiles(ctx context.Context, k model.VersionKey, created time.Time) error
	// MarkMoved records that the move of the promotion created at by took
	// every file of the promotion that no move had taken before;
	// kernel.ErrNotFound when the promotion does not exist.
	MarkMoved(ctx context.Context, k model.VersionKey, created, by time.Time) error
	// MarkOverwritten records, on every other promotion's file at path of
	// repository that no move took, that the promotion k created at created
	// replaced the content there.
	MarkOverwritten(ctx context.Context, repository, path string, k model.VersionKey, created time.Time) error
	// ByStage returns one window of the promotions to stage in the storing
	// repository, newest first, and how many there are; the caller reduces
	// them to one per version.
	ByStage(ctx context.Context, repository, stage string, w Window) ([]model.Promotion, int, error)
}

// OrderDeleted orders the deleted versions' list by the time of the
// delete, and is its default. The list also takes OrderName and
// OrderVersion. Each sorts descending unless the list asks for ascending, and ties fall
// back on name and then version, ascending.
const OrderDeleted = "deleted"

// DeletedOrder returns the order a deleted versions' list sorts by:
// OrderDeleted for an empty orderBy, and kernel.ErrInvalid for one the list
// does not have.
func DeletedOrder(orderBy string) (string, error) {
	switch orderBy {
	case "":
		return OrderDeleted, nil
	case OrderDeleted, OrderName, OrderVersion:
		return orderBy, nil
	default:
		return "", fmt.Errorf("deleted version list order %q: %w", orderBy, kernel.ErrInvalid)
	}
}

// DeletedVersionStore keeps deleted release bundle v2 versions until they
// are restored or purged.
type DeletedVersionStore interface {
	// Put stores d, replacing an older entry of its key.
	Put(ctx context.Context, d model.DeletedVersion) error
	// Get returns the deleted version of a key.
	Get(ctx context.Context, k model.VersionKey) (model.DeletedVersion, error)
	// List returns one window of repository's deleted versions in
	// DeletedOrder's order, and how many it has; kernel.ErrInvalid for an
	// order or a window the list does not serve.
	List(ctx context.Context, repository, orderBy string, asc bool, w Window) ([]model.DeletedVersion, int, error)
	// Remove forgets the deleted version of a key.
	Remove(ctx context.Context, k model.VersionKey) error
	// Before returns at most limit deleted versions of any repository that
	// were deleted at or before t, the oldest first, then by repository,
	// name and version: what a purge takes next.
	Before(ctx context.Context, t time.Time, limit int) ([]model.DeletedVersion, error)
	// ForgetRepository forgets every deleted version of repository. A
	// repository without any is no error.
	ForgetRepository(ctx context.Context, repository string) error
}
