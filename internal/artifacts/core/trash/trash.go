package trash

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

const (
	// Repository is the key Artifactory shows the trash can under.
	Repository = "auto-trashcan"
	// DefaultRetentionDays is Artifactory's default trash can retention.
	DefaultRetentionDays = 14
	// DefaultBatch bounds the entries one transaction restores or purges,
	// so emptying a large trash can never holds one long transaction.
	DefaultBatch = 500
)

// ErrNothingTrashed is a restore from a path with no trashed items.
var ErrNothingTrashed = errors.New("trash: nothing is trashed at the path")

// ErrNotPermitted is a restore that selected an item its permit refused.
var ErrNotPermitted = errors.New("trash: restoring an item is not permitted")

// Settings returns the trash can settings. Unset means on with Artifactory's
// 14 days, and so does a document that carries only "enabled". A stored
// retention of zero days is kept: it purges what is trashed at the next
// collection pass, as Artifactory's trash can accepts 0 (its settings form's
// minimum) and expires entries older than now minus the period.
func Settings(
	ctx context.Context,
	st interface{ Settings() settings.SettingsStore },
) (model.TrashcanSettings, error) {
	t := model.TrashcanSettings{Enabled: true, RetentionDays: DefaultRetentionDays}
	err := st.Settings().Get(ctx, settings.SettingTrashcan, &t)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.TrashcanSettings{Enabled: true, RetentionDays: DefaultRetentionDays}, nil
	case err != nil:
		return t, fmt.Errorf("trash: settings: %w", err)
	}
	if t.RetentionDays < 0 {
		t.RetentionDays = DefaultRetentionDays
	}
	return t, nil
}

// Store is what the trash can reads and writes: its entries, the items
// they were taken from, the trash can settings and the blob references an
// entry holds. Every call joins the transaction ctx carries; the service
// runs its own transactions through Tx, a batch of entries at a time.
// Each composite store in app is a Store, and so is the item service's
// store.
type Store interface {
	tx.Runner
	Trash() port.TrashStore
	Items() port.ItemStore
	Settings() settings.SettingsStore
	Blobs() port.BlobIndex
}

// Service works on the trash can of one store.
type Service struct {
	// AuthorizeBatch refreshes the client's authority before each batch takes
	// item/blob locks. A refusal keeps earlier committed batches, matching the
	// service's partial-progress contract. Maintenance services leave it nil.
	AuthorizeBatch func(context.Context, []model.TrashEntry) error

	Store Store
	// Items recreates restored items; only Restore needs it.
	Items *item.Service
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// Batch bounds the entries per transaction; zero means DefaultBatch.
	Batch int
	// page bounds the entries a Walk reads per store page; zero means
	// kernel.MaxLimit. Tests set it small to cross page boundaries.
	page int
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

func (s *Service) batch() int { return cmp.Or(s.Batch, DefaultBatch) }

// Entries returns every entry trashed from repoKey at or below prefix ("" for
// the whole repository; a repoKey of "" for the whole trash can).
func (s *Service) Entries(ctx context.Context, repoKey, prefix string) ([]model.TrashEntry, error) {
	var out []model.TrashEntry
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Store.Trash().List(ctx, repoKey, strings.Trim(prefix, "/"), page)
		if err != nil {
			return nil, fmt.Errorf("trash: list %s/%s: %w", repoKey, prefix, err)
		}
		out = append(out, batch...)
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// Keep records every item of c's own content as trashed by by, as a delete
// of the repository's root through the item service records them, so a
// deleted repository can be restored. It changes nothing else: call it
// inside the transaction that then deletes the items, which hands each
// file's blob reference to its entry instead of releasing it. It returns
// how many references the entries hold per sha256, for that delete to
// release only the ones no entry took over. The root's own properties are
// kept too (model.TrashRecord.RootProperties), unless the repository holds
// nothing: the trash can then has no folder of it to keep them on.
//
// It pages through the items rather than listing them at once, so a large
// repository costs one page of memory, not all of it.
func (s *Service) Keep(ctx context.Context, c repo.Config, by string) (map[string]int64, error) {
	held := map[string]int64{}
	now := s.now()
	root, err := s.rootProperties(ctx, c.Key)
	if err != nil {
		return nil, err
	}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Store.Items().Descendants(ctx, c.Key, false, "", page)
		if err != nil {
			return nil, fmt.Errorf("trash: list %s: %w", c.Key, err)
		}
		for _, it := range batch {
			props, err := s.Store.Items().Properties(ctx, it.ID)
			if err != nil {
				return nil, fmt.Errorf("trash: properties of %s/%s: %w", c.Key, it.FullPath(), err)
			}
			rec := model.TrashRecord{
				Item: it, Properties: props, PackageType: string(c.PackageType),
				RootProperties: model.Properties{},
			}
			if it.Path == kernel.RootPath {
				rec.RootProperties = root
			}
			if _, err := s.Store.Trash().Add(ctx, model.TrashEntry{
				Record: rec, DeletedAt: now, DeletedBy: by,
			}); err != nil {
				return nil, fmt.Errorf("trash: keep %s/%s: %w", c.Key, it.FullPath(), err)
			}
			// purge releases one reference per file entry with content, so
			// this counts exactly what it will release.
			if !it.Folder && it.Actual.SHA256 != "" {
				held[it.Actual.SHA256]++
			}
		}
		if next == "" {
			return held, nil
		}
		page.After = next
	}
}

// rootProperties are the properties of repoKey's root, empty but never nil
// for a root without any.
func (s *Service) rootProperties(ctx context.Context, repoKey string) (model.Properties, error) {
	root, err := s.Store.Items().Root(ctx, repoKey, false)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Properties{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("trash: root of %s: %w", repoKey, err)
	}
	props, err := s.Store.Items().Properties(ctx, root.ID)
	if err != nil {
		return nil, fmt.Errorf("trash: properties of %s: %w", repoKey, err)
	}
	if props == nil {
		props = model.Properties{}
	}
	return props, nil
}

// Root returns the root of repoKey as the repository's latest delete left it
// in the trash can: an entry without an ID, for the root's item, with the
// root's own properties and when and by whom the repository was deleted. It
// is kernel.ErrNotFound when nothing of a deleted repository is trashed
// under the key. It reads every entry of the repository, a page at a time.
func (s *Service) Root(ctx context.Context, repoKey string) (model.TrashEntry, error) {
	var root *model.TrashEntry
	page := kernel.Page{Limit: s.pageSize()}
	for {
		batch, next, err := s.Store.Trash().List(ctx, repoKey, "", page)
		if err != nil {
			return model.TrashEntry{}, fmt.Errorf("trash: list %s: %w", repoKey, err)
		}
		root = latestRoot(root, batch)
		if next == "" {
			break
		}
		page.After = next
	}
	if root == nil {
		return model.TrashEntry{}, kernel.ErrNotFound
	}
	return model.TrashEntry{
		Record: model.TrashRecord{
			Item:        model.RootItem(repoKey, false),
			Properties:  root.Record.RootProperties,
			PackageType: root.Record.PackageType,
		},
		DeletedAt: root.DeletedAt, DeletedBy: root.DeletedBy,
	}, nil
}

// latestRoot is the entry among cur and entries that records the root's
// properties at the repository's latest delete, one that has some before one
// of an item deeper down, which has none; nil when none records any.
func latestRoot(cur *model.TrashEntry, entries []model.TrashEntry) *model.TrashEntry {
	for _, e := range entries {
		if e.Record.RootProperties != nil && (cur == nil || outranks(e, *cur)) {
			cur = &e
		}
	}
	return cur
}

// outranks reports whether latestRoot takes e rather than cur.
func outranks(e, cur model.TrashEntry) bool {
	some, had := len(e.Record.RootProperties) > 0, len(cur.Record.RootProperties) > 0
	if e.DeletedAt.Equal(cur.DeletedAt) && some != had {
		return some
	}
	return newer(e, cur)
}

// Newest keeps, for each original path, the most recently trashed entry,
// ordered so folders come before what they contain.
func Newest(entries []model.TrashEntry) []model.TrashEntry {
	newest := map[string]model.TrashEntry{}
	for _, e := range entries {
		k := e.Record.Item.RepoKey + "/" + e.Record.Item.FullPath()
		cur, ok := newest[k]
		if !ok || e.DeletedAt.After(cur.DeletedAt) ||
			(e.DeletedAt.Equal(cur.DeletedAt) && e.ID > cur.ID) {
			newest[k] = e
		}
	}
	out := make([]model.TrashEntry, 0, len(newest))
	for _, e := range newest {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b model.TrashEntry) int {
		return cmp.Or(
			cmp.Compare(depth(a.Record.Item.FullPath()), depth(b.Record.Item.FullPath())),
			strings.Compare(a.Record.Item.FullPath(), b.Record.Item.FullPath()),
		)
	})
	return out
}

func depth(p string) int { return strings.Count(p, "/") }

// Destination is where a restore puts items: a repository and a path. With
// no path the items return to their original paths inside Repo; with one,
// the restored path lands there and what was below it below that.
type Destination struct {
	Repo repo.Config
	Path string
}

// Restore moves the newest trashed copy of everything at or below
// repoKey/from back into dst, each file with the sidecars its delete
// removed (format.SidecarKeeper), and returns how many items it restored.
// Each batch is one transaction that recreates the items and drops their
// entries; a conflict stops the restore with the earlier batches kept.
//
// permit is asked about every selected item, with the path in dst.Repo it
// lands at, before any batch moves, so one refusal restores nothing and
// answers ErrNotPermitted. Asking per batch instead would leave the batches
// before the refused item restored. A nil permit allows every item, for a
// caller such as an administrator that may restore anything.
//
// A restore of a whole deleted repository to the root of dst.Repo also gives
// that root the properties the deleted one had, but those it has itself
// (item.Service.RestoreRoot), and never gives them to an item below it.
func (s *Service) Restore(
	ctx context.Context,
	repoKey, from string,
	dst Destination,
	by string,
	permit func(rec model.TrashRecord, to string) bool,
) (int, error) {
	from = strings.Trim(from, "/")
	// Evidence returns with the file it is about and by no request of its
	// own: one that names the folder is a client's write into it.
	if artapi.IsEvidencePath(from) && item.ReservesEvidence(dst.Repo, false) {
		return 0, item.EvidenceRefusal(dst.Repo) //nolint:wrapcheck // the item service's refusal is the answer
	}
	entries, err := s.Entries(ctx, repoKey, from)
	if err != nil {
		return 0, err
	}
	var root model.Properties
	if from == "" && strings.Trim(dst.Path, "/") == "" {
		if e := latestRoot(nil, entries); e != nil {
			root = e.Record.RootProperties
		}
	}
	newest := Newest(slices.DeleteFunc(entries, isEvidence))
	if len(newest) == 0 {
		return 0, ErrNothingTrashed
	}
	selected, err := s.withSidecars(ctx, from, dst, newest)
	if err != nil {
		return 0, err
	}
	if permit != nil {
		for _, r := range selected {
			if !permit(r.entry.Record, r.path) {
				return 0, fmt.Errorf("%w: %s/%s", ErrNotPermitted,
					r.entry.Record.Item.RepoKey, r.entry.Record.Item.FullPath())
			}
		}
	}
	restored := 0
	// BEFORE_CREATE asks about every item at its destination before any
	// batch's transaction, where no worker may run (HOOK-03), so a refusal
	// restores nothing, as permit's does.
	for _, r := range selected {
		rec := r.entry.Record.Item
		d := item.Deploy{Target: item.Target{Repo: dst.Repo, Path: r.path}, By: by}
		// Asked of every destination before the first batch commits: a
		// later batch refused would leave the earlier ones restored.
		if err := s.Items.EvidenceGate(ctx, dst.Repo, false, r.path); err != nil {
			return 0, err //nolint:wrapcheck // the item service's refusal is the answer
		}
		if err := s.Items.GateCreate(ctx, d, rec.Size, rec.Folder); err != nil {
			return 0, err //nolint:wrapcheck // the item service's refusal is the answer
		}
	}
	evidence, err := s.holdsEvidence(ctx, repoKey)
	if err != nil {
		return 0, err
	}
	if evidence {
		if err := s.withStrays(ctx, repoKey, from, selected); err != nil {
			return 0, err
		}
	}
	for chunk := range slices.Chunk(selected, s.batch()) {
		err := s.Store.Tx(ctx, func(ctx context.Context) error {
			if s.AuthorizeBatch != nil {
				entries := make([]model.TrashEntry, 0, len(chunk))
				for _, r := range chunk {
					entries = append(entries, r.entry)
				}
				if err := s.AuthorizeBatch(ctx, entries); err != nil {
					return fmt.Errorf("trash: current restoration authority: %w", err)
				}
			}
			// With the first batch, which drops entries that record them: a
			// retry of a restore that stopped later may find none left.
			if len(root) > 0 {
				if err := s.Items.RestoreRoot(ctx, dst.Repo, root, by); err != nil {
					return err //nolint:wrapcheck // the item service wraps its own
				}
			}
			for _, r := range chunk {
				t := item.Target{Repo: dst.Repo, Path: r.path}
				if _, err := s.Items.Restore(ctx, t, r.entry.Record, by); err != nil {
					return err //nolint:wrapcheck // the item service's typed errors
				}
				if err := s.Store.Trash().Delete(ctx, r.entry.ID); err != nil {
					return fmt.Errorf("trash: drop restored entry %d: %w", r.entry.ID, err)
				}
				if !evidence {
					continue
				}
				// In the file's own transaction, whatever the batch size: a
				// restore that stops between two batches must leave no file
				// back without its evidence.
				if err := s.restoreEvidence(ctx, dst, r); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return restored, err //nolint:wrapcheck // the transaction returns ours
		}
		root = nil
		restored += len(chunk)
	}
	return restored, nil
}

// restoration is a trash entry a restore brings back, and where to.
type restoration struct {
	entry model.TrashEntry
	path  string
	// strays is, for a folder, the evidence about paths below it that its
	// delete trashed without a file (withStrays).
	strays []stray
}

// withSidecars places each of selected at its destination and adds, after
// each file, the trashed sidecars that the destination's format keeps with
// it (format.SidecarKeeper) and that the same delete removed: the one by
// the same caller at the same moment, which is how the item service trashes
// a file's sidecars with it. Each lands beside the file's destination. A
// sidecar selected in its own right, as a folder's restore selects it,
// keeps its own place, and one a later delete removed stays in the trash
// can.
func (s *Service) withSidecars(
	ctx context.Context,
	from string,
	dst Destination,
	selected []model.TrashEntry,
) ([]restoration, error) {
	have := make(map[string]bool, len(selected))
	for _, e := range selected {
		have[e.Record.Item.RepoKey+"/"+e.Record.Item.FullPath()] = true
	}
	out := make([]restoration, 0, len(selected))
	for _, e := range selected {
		it := e.Record.Item
		to := destination(it.FullPath(), from, dst.Path)
		out = append(out, restoration{entry: e, path: to})
		if it.Folder {
			continue
		}
		beside := s.Items.Sidecars(dst.Repo, to)
		for i, p := range s.Items.Sidecars(dst.Repo, it.FullPath()) {
			if have[it.RepoKey+"/"+p] || i >= len(beside) {
				continue
			}
			found, err := s.Store.Trash().Find(ctx, it.RepoKey, p)
			if err != nil {
				return nil, fmt.Errorf("trash: find %s/%s: %w", it.RepoKey, p, err)
			}
			// Find lists the newest first.
			for _, sc := range found {
				if !sc.Record.Item.Folder && sc.DeletedAt.Equal(e.DeletedAt) &&
					sc.DeletedBy == e.DeletedBy {
					have[it.RepoKey+"/"+p] = true
					out = append(out, restoration{entry: sc, path: beside[i]})
					break
				}
			}
		}
	}
	return out, nil
}

func destination(original, from, to string) string {
	to = strings.Trim(to, "/")
	if to == "" {
		return original
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(original, from), "/")
	if from == "" {
		rel = original
	}
	return strings.Trim(path.Join(to, rel), "/")
}

// Clean purges every entry trashed from repoKey at or below prefix and
// returns how many it purged. With a prefix it also purges the trashed
// evidence about a path at or below the prefix: a file's goes with the
// file (together), and what a folder's delete trashed without a file
// (stray) is named by no other entry, so no clean would ever reach it.
func (s *Service) Clean(ctx context.Context, repoKey, prefix string) (int, error) {
	entries, err := s.Entries(ctx, repoKey, prefix)
	if err != nil {
		return 0, err
	}
	evidence, err := s.holdsEvidence(ctx, repoKey)
	if err != nil {
		return 0, err
	}
	if below := strings.Trim(prefix, "/"); evidence && below != "" {
		about, err := s.evidenceBelow(ctx, repoKey, below)
		if err != nil {
			return 0, err
		}
		listed := make(map[int64]bool, len(entries))
		for _, e := range entries {
			listed[e.ID] = true
		}
		for _, st := range about {
			if !listed[st.entry.ID] {
				entries = append(entries, st.entry)
			}
		}
	}
	return s.purge(ctx, entries, evidence, false)
}

// Empty purges the whole trash can and returns how many entries it purged.
func (s *Service) Empty(ctx context.Context) (int, error) {
	total := 0
	evidence, err := s.holdsEvidence(ctx, "")
	if err != nil {
		return 0, err
	}
	for {
		entries, _, err := s.Store.Trash().List(ctx, "", "", kernel.Page{Limit: s.batch()})
		if err != nil {
			return total, fmt.Errorf("trash: list: %w", err)
		}
		n, err := s.purge(ctx, entries, evidence, true)
		total += n
		// A batch that purged nothing was emptied concurrently; stop rather
		// than spin on entries another pass is removing.
		if err != nil || len(entries) < s.batch() || n == 0 {
			return total, err
		}
	}
}

// PurgeExpired purges the entries older than the retention period and
// returns how many it purged. It purges nothing while the trash can is off,
// as 7.x's small garbage collection, which expires the trash can, does not
// run then (KB "The complete Garbage Collection Guide"; 6.20's
// TrashServiceImpl.getGCCandidatesFromTrash). What was trashed before the
// trash can was turned off stays until it is turned on again and the entry
// expires, or until clean or empty removes it.
func (s *Service) PurgeExpired(ctx context.Context) (int, error) {
	cfg, err := Settings(ctx, s.Store)
	if err != nil || !cfg.Enabled {
		return 0, err
	}
	before := s.now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	total := 0
	evidence, err := s.holdsEvidence(ctx, "")
	if err != nil {
		return 0, err
	}
	for {
		entries, err := s.Store.Trash().Expired(ctx, before, s.batch())
		if err != nil {
			return total, fmt.Errorf("trash: expired: %w", err)
		}
		n, err := s.purge(ctx, entries, evidence, true)
		total += n
		if err != nil || len(entries) < s.batch() || n == 0 {
			return total, err
		}
	}
}

// purge drops entries and releases the blob references their files held,
// one transaction per batch. An entry already gone was purged concurrently;
// its reference was released by whoever removed it, so it is skipped here.
//
// A file is purged in one transaction with the evidence its delete trashed
// with it (together), so a batch may hold more entries than its size. With
// pull, an evidence entry among entries brings its file along; evidence
// says whether any evidence is trashed at all.
func (s *Service) purge(ctx context.Context, entries []model.TrashEntry, evidence, pull bool) (int, error) {
	groups, err := s.together(ctx, entries, evidence, pull)
	if err != nil {
		return 0, err
	}
	purged := 0
	for chunk := range slices.Chunk(groups, s.batch()) {
		n := 0
		err := s.Store.Tx(ctx, func(ctx context.Context) error {
			if s.AuthorizeBatch != nil {
				// Asked about what leads each group: the right to purge a
				// file covers the evidence that goes with it.
				leads := make([]model.TrashEntry, 0, len(chunk))
				for _, group := range chunk {
					leads = append(leads, group[0])
				}
				if err := s.AuthorizeBatch(ctx, leads); err != nil {
					return fmt.Errorf("trash: current purge authority: %w", err)
				}
			}
			n = 0
			for _, e := range slices.Concat(chunk...) {
				err := s.Store.Trash().Delete(ctx, e.ID)
				if errors.Is(err, kernel.ErrNotFound) {
					continue
				}
				if err != nil {
					return fmt.Errorf("trash: purge entry %d: %w", e.ID, err)
				}
				n++
				it := e.Record.Item
				if it.Folder || it.Actual.SHA256 == "" {
					continue
				}
				_, err = s.Store.Blobs().Unref(ctx, it.Actual.SHA256, 1)
				if err != nil && !errors.Is(err, kernel.ErrNotFound) {
					return fmt.Errorf("trash: release blob %s: %w", it.Actual.SHA256, err)
				}
			}
			return nil
		})
		if err != nil {
			return purged, err //nolint:wrapcheck // the transaction returns ours
		}
		purged += n
	}
	return purged, nil
}

// Child is one entry of a trash can folder listing.
type Child struct {
	Name   string
	Folder bool
}

// Children lists what the trash can shows directly inside dir: the
// repositories with trashed items at its root ("" for dir), and below a
// repository the next path segment of every trashed path, as Artifactory's
// auto-trashcan repository does. sees filters as for Below.
func (s *Service) Children(
	ctx context.Context,
	dir string,
	sees func(model.Item) bool,
) ([]Child, error) {
	nodes, err := s.Below(ctx, dir, false, sees)
	if err != nil {
		return nil, err
	}
	out := make([]Child, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, Child{Name: path.Base(n.Path), Folder: n.Folder})
	}
	return out, nil
}

// Node is one item of the trash can's tree, as Artifactory's auto-trashcan
// repository holds it: Path is the original repository key and the item's
// original path, joined.
type Node struct {
	Path   string
	Folder bool
	// Entry is the newest entry trashed at Path. It is nil for a folder that
	// only holds what was trashed below it, such as a repository's folder at
	// the root, or the parent of a file deleted on its own.
	Entry *model.TrashEntry
}

// Below lists the trash can's tree under dir ("" for its root): the direct
// children, or with deep every descendant, sorted by path. It collects
// Walk, which a caller that writes the tree as it reads it uses instead.
//
// sees filters the entries before the tree is derived from them, so a
// repository or folder shows only when an entry the caller sees lies at or
// below it. A nil sees shows every entry, for an administrator. At each
// path the node carries the newest entry the caller sees there, and a file
// trashed where a folder later held trashed items gives way to the folder:
// Artifactory's trash can replaces it with the folder
// (TrashServiceImpl.undeployFileWithSameNameInTrash in 6.20).
func (s *Service) Below(
	ctx context.Context,
	dir string,
	deep bool,
	sees func(model.Item) bool,
) ([]Node, error) {
	w := s.Walk(dir, deep, sees)
	var out []Node
	for {
		nodes, next, err := w.Page(ctx, kernel.Page{Limit: kernel.MaxLimit})
		if err != nil {
			return nil, err
		}
		out = append(out, nodes...)
		if next == "" {
			return out, nil
		}
	}
}

// Find returns the newest entry trashed from repoKey at exactly fullPath.
func (s *Service) Find(ctx context.Context, repoKey, fullPath string) (model.TrashEntry, error) {
	entries, err := s.Store.Trash().Find(ctx, repoKey, strings.Trim(fullPath, "/"))
	if err != nil {
		return model.TrashEntry{}, fmt.Errorf("trash: find %s/%s: %w", repoKey, fullPath, err)
	}
	if len(entries) == 0 {
		return model.TrashEntry{}, kernel.ErrNotFound
	}
	return entries[0], nil
}
