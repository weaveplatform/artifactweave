package inmem

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Versions returns the release bundle v2 version store (decision 0046).
func (s *Store) Versions() port.VersionStore { return versionStore{s} }

// VersionFiles returns the store of the versions' files.
func (s *Store) VersionFiles() port.VersionFileStore { return versionFileStore{s} }

// Promotions returns the store of the versions' promotions and the files
// each has at its targets.
func (s *Store) Promotions() port.PromotionStore { return promotionStore{s} }

// DeletedVersions returns the store of deleted versions.
func (s *Store) DeletedVersions() port.DeletedVersionStore { return deletedVersionStore{s} }

// promotionKey addresses a promotion: its version and its creation time in
// Unix milliseconds, the precision the SQL stores key it by.
type promotionKey struct {
	Version model.VersionKey
	Created int64
}

func promotionAt(k model.VersionKey, created time.Time) promotionKey {
	return promotionKey{k, model.Millis(created).UnixMilli()}
}

func (s *Store) v2Versions() *memtx.Table[model.VersionKey, model.Version] {
	return memtx.TableOf[model.VersionKey, model.Version](s.Store, "release_bundle_v2_versions")
}

func (s *Store) v2Files() *memtx.Table[model.VersionKey, []model.VersionFile] {
	return memtx.TableOf[model.VersionKey, []model.VersionFile](s.Store, "release_bundle_v2_files")
}

func (s *Store) v2Promotions() *memtx.Table[promotionKey, model.Promotion] {
	return memtx.TableOf[promotionKey, model.Promotion](s.Store, "release_bundle_v2_promotions")
}

func (s *Store) v2PromotedFiles() *memtx.Table[promotionKey, []model.PromotedFile] {
	return memtx.TableOf[promotionKey, []model.PromotedFile](s.Store, "release_bundle_v2_promoted_files")
}

func (s *Store) v2Deleted() *memtx.Table[model.VersionKey, model.DeletedVersion] {
	return memtx.TableOf[model.VersionKey, model.DeletedVersion](s.Store, "release_bundle_v2_deleted")
}

// window returns the rows of one window of a sorted list, copied, and the
// length of the whole list.
func window[V any](rows []V, w port.Window) ([]V, int) {
	from := min(w.Offset, len(rows))
	to := min(from+w.Limit, len(rows))
	return kernel.Normalise(slices.Clone(rows[from:to])), len(rows)
}

// directed turns an ascending comparison into the list's direction.
func directed(asc bool, c int) int {
	if asc {
		return c
	}
	return -c
}

func compareKeys(a, b model.VersionKey) int {
	return cmp.Or(
		strings.Compare(a.Repository, b.Repository),
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.Version, b.Version),
	)
}

// --- Versions ----------------------------------------------------------------

type versionStore struct{ s *Store }

func (v versionStore) LockName(ctx context.Context, _, _ string) error {
	if !v.s.InTx(ctx) {
		return fmt.Errorf("lock release bundle v2 name outside transaction: %w", kernel.ErrStore)
	}
	return nil
}

func (v versionStore) Create(ctx context.Context, rb model.Version) error {
	return v.s.Do(ctx, func() error {
		if v.s.v2Versions().Has(rb.Key) {
			return memtx.Conflict("release bundle v2 version", rb.Key)
		}
		v.s.v2Versions().Put(rb.Key, rb.Normal())
		return nil
	})
}

func (v versionStore) Get(ctx context.Context, k model.VersionKey) (model.Version, error) {
	var out model.Version
	err := v.s.Do(ctx, func() error {
		rb, ok := v.s.v2Versions().Get(k)
		if !ok {
			return memtx.NotFound("release bundle v2 version", k)
		}
		out = rb
		return nil
	})
	return out, err
}

// GetForUpdate is Get: a transaction holds the whole store.
func (v versionStore) GetForUpdate(ctx context.Context, k model.VersionKey) (model.Version, error) {
	return v.Get(ctx, k)
}

func (v versionStore) Update(ctx context.Context, rb model.Version) error {
	return v.s.Do(ctx, func() error {
		if !v.s.v2Versions().Has(rb.Key) {
			return memtx.NotFound("release bundle v2 version", rb.Key)
		}
		v.s.v2Versions().Put(rb.Key, rb.Normal())
		return nil
	})
}

func (v versionStore) Delete(ctx context.Context, k model.VersionKey) error {
	return v.s.Do(ctx, func() error {
		if !v.s.v2Versions().Del(k) {
			return memtx.NotFound("release bundle v2 version", k)
		}
		v.s.v2Files().Del(k)
		of := func(p promotionKey) bool { return p.Version == k }
		v.s.v2Promotions().DeleteWhere(func(p promotionKey, _ model.Promotion) bool { return of(p) })
		v.s.v2PromotedFiles().DeleteWhere(func(p promotionKey, _ []model.PromotedFile) bool { return of(p) })
		return nil
	})
}

func (v versionStore) SetProject(ctx context.Context, repository, project string) error {
	return v.s.Do(ctx, func() error {
		moved := v.s.v2Versions().Sorted(func(k model.VersionKey, _ model.Version) bool { return k.Repository == repository },
			func(a, b model.Version) int { return strings.Compare(a.Key.String(), b.Key.String()) })
		for _, rb := range moved {
			rb.ProjectKey = project
			v.s.v2Versions().Put(rb.Key, rb)
		}
		return nil
	})
}

func (v versionStore) ForgetRepository(ctx context.Context, repository string) error {
	return v.s.Do(ctx, func() error {
		v.s.v2Versions().DeleteWhere(func(k model.VersionKey, _ model.Version) bool { return k.Repository == repository })
		v.s.v2Files().DeleteWhere(func(k model.VersionKey, _ []model.VersionFile) bool { return k.Repository == repository })
		of := func(p promotionKey) bool { return p.Version.Repository == repository }
		v.s.v2Promotions().DeleteWhere(func(p promotionKey, _ model.Promotion) bool { return of(p) })
		v.s.v2PromotedFiles().DeleteWhere(func(p promotionKey, _ []model.PromotedFile) bool { return of(p) })
		return nil
	})
}

// compareVersions orders a version list as the SQL stores' versionOrder
// does: by the query's field in its direction, then by name and version.
func compareVersions(orderBy string, asc bool) func(a, b model.Version) int {
	byName := func(a, b model.Version) int { return strings.Compare(a.Key.Name, b.Key.Name) }
	byVersion := func(a, b model.Version) int { return strings.Compare(a.Key.Version, b.Key.Version) }
	var first func(a, b model.Version) int
	switch orderBy {
	case port.OrderName:
		return func(a, b model.Version) int { return cmp.Or(directed(asc, byName(a, b)), byVersion(a, b)) }
	case port.OrderVersion:
		return func(a, b model.Version) int { return cmp.Or(directed(asc, byVersion(a, b)), byName(a, b)) }
	case port.OrderCreatedBy:
		first = func(a, b model.Version) int { return strings.Compare(a.CreatedBy, b.CreatedBy) }
	case port.OrderPromotionCreated:
		// A version never promoted is last whichever way the list runs.
		return func(a, b model.Version) int {
			switch za, zb := a.CurrentPromotion.IsZero(), b.CurrentPromotion.IsZero(); {
			case za != zb && za:
				return 1
			case za != zb:
				return -1
			}
			return cmp.Or(directed(asc, a.CurrentPromotion.Compare(b.CurrentPromotion)), byName(a, b), byVersion(a, b))
		}
	default:
		first = func(a, b model.Version) int { return a.Created.Compare(b.Created) }
	}
	return func(a, b model.Version) int {
		return cmp.Or(directed(asc, first(a, b)), byName(a, b), byVersion(a, b))
	}
}

func hasStatus(statuses []model.VersionStatus, st model.VersionStatus) bool {
	return len(statuses) == 0 || slices.Contains(statuses, st)
}

func (v versionStore) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.Version
		total int
	)
	err = v.s.Do(ctx, func() error {
		order := compareVersions(q.OrderBy, q.Asc)
		if q.OrderBy == port.OrderSemver {
			order = compareVersions(port.OrderCreated, false)
		}
		rows := v.s.v2Versions().Sorted(func(k model.VersionKey, rb model.Version) bool {
			return k.Repository == q.Repository &&
				(q.Name == "" || k.Name == q.Name) &&
				(q.Origin == "" || rb.Origin == q.Origin) &&
				(q.Tag == "" || rb.Tag == q.Tag) &&
				(q.ReleaseStatus == "" || rb.ReleaseStatus == q.ReleaseStatus) &&
				(q.Stage == "" || rb.CurrentStage == q.Stage) &&
				(len(q.Tags) == 0 || port.MatchTag(q.Tags, rb.Tag)) &&
				(len(q.ReleaseStatuses) == 0 || slices.Contains(q.ReleaseStatuses, rb.ReleaseStatus)) &&
				(strings.HasPrefix(k.Version, q.Prefix) || strings.HasPrefix(rb.CreatedBy, q.Prefix)) &&
				hasStatus(q.Statuses, rb.Status) &&
				(q.Allowed == nil || q.Allowed(k))
		}, order)
		all := len(rows)
		if q.OrderBy == port.OrderSemver {
			rows = slices.Clone(rows[:min(len(rows), port.SemverScan)])
			port.SortSemver(rows, q.Asc)
		}
		out, _ = window(rows, q.Window)
		total = all
		return nil
	})
	return out, total, err
}

func (v versionStore) Names(ctx context.Context, repository string, statuses []model.VersionStatus) ([]string, error) {
	var out []string
	err := v.s.Do(ctx, func() error {
		for k, rb := range v.s.v2Versions().Rows {
			if k.Repository == repository && hasStatus(statuses, rb.Status) {
				out = append(out, k.Name)
			}
		}
		slices.Sort(out)
		out = slices.Compact(out)
		return nil
	})
	return out, err
}

// Groups builds every name's summary from the versions and leaves the
// selection to the query, as the SQL stores do.
func (v versionStore) Groups(ctx context.Context, q port.GroupQuery) ([]model.VersionGroup, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.VersionGroup
		total int
	)
	err = v.s.Do(ctx, func() error {
		groups := map[string]*model.VersionGroup{}
		inRange := map[string]bool{}
		for k, rb := range v.s.v2Versions().Rows {
			if k.Repository != q.Repository {
				continue
			}
			g := groups[k.Name]
			if g == nil {
				g = &model.VersionGroup{Name: k.Name}
				groups[k.Name] = g
			}
			g.Versions++
			if g.Versions == 1 || cmp.Or(rb.Created.Compare(g.Created), strings.Compare(k.Version, g.LatestVersion)) > 0 {
				g.LatestVersion, g.Created, g.Draft, g.ServiceID = k.Version, rb.Created, rb.Draft(), rb.ServiceID
			}
			if at, ok := q.EventTime(rb); q.Event == "" || ok && q.InRange(at) {
				inRange[k.Name] = true
			}
		}
		all := make([]model.VersionGroup, 0, len(groups))
		for name, g := range groups {
			if inRange[name] {
				all = append(all, *g)
			}
		}
		out, total = q.Select(all)
		return nil
	})
	return out, total, err
}

// --- Version files -----------------------------------------------------------

type versionFileStore struct{ s *Store }

// merged returns have with files added, in the order the SQL stores list a
// version's files, or kernel.ErrConflict when two share a package type and
// path.
func merged(k model.VersionKey, have, files []model.VersionFile) ([]model.VersionFile, error) {
	type subject struct{ packageType, path string }
	out := append(slices.Clone(have), files...)
	seen := make(map[subject]bool, len(out))
	for i, f := range out {
		// To the millisecond, in UTC, as the SQL stores keep it.
		out[i].SourceCreated = model.Millis(f.SourceCreated)
		s := subject{f.PackageType, f.Path}
		if seen[s] {
			//nolint:wrapcheck // wraps kernel.ErrConflict
			return nil, memtx.Conflict("release bundle v2 file", k.String()+" "+f.SubjectURI())
		}
		seen[s] = true
	}
	slices.SortStableFunc(out, func(a, b model.VersionFile) int {
		return cmp.Or(
			cmp.Compare(a.Position, b.Position),
			strings.Compare(a.PackageType, b.PackageType),
			strings.Compare(a.Path, b.Path),
		)
	})
	return out, nil
}

func (f versionFileStore) put(ctx context.Context, k model.VersionKey, files []model.VersionFile, replace bool) error {
	return f.s.Do(ctx, func() error {
		if !f.s.v2Versions().Has(k) {
			return memtx.NotFound("release bundle v2 version", k)
		}
		var have []model.VersionFile
		if !replace {
			have, _ = f.s.v2Files().Get(k)
		}
		all, err := merged(k, have, files)
		if err != nil {
			return err
		}
		f.s.v2Files().Put(k, all)
		return nil
	})
}

func (f versionFileStore) Add(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	return f.put(ctx, k, files, false)
}

func (f versionFileStore) Replace(ctx context.Context, k model.VersionKey, files []model.VersionFile) error {
	return f.put(ctx, k, files, true)
}

func (f versionFileStore) List(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	// The rows are kept in List's order.
	return f.list(ctx, k, w, nil)
}

func (f versionFileStore) ListByPath(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	return f.list(ctx, k, w, func(a, b model.VersionFile) int {
		return cmp.Or(
			strings.Compare(a.Path, b.Path),
			strings.Compare(a.SourceRepository, b.SourceRepository),
			strings.Compare(a.PackageType, b.PackageType),
		)
	})
}

// list is one window of the version's files in the order of compare, or as
// they are kept when it is nil.
func (f versionFileStore) list(
	ctx context.Context, k model.VersionKey, w port.Window, compare func(a, b model.VersionFile) int,
) ([]model.VersionFile, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.VersionFile
		total int
	)
	err := f.s.Do(ctx, func() error {
		if !f.s.v2Versions().Has(k) {
			return memtx.NotFound("release bundle v2 version", k)
		}
		rows := f.s.v2Files().Rows[k]
		if compare != nil {
			rows = slices.SortedFunc(slices.Values(rows), compare)
		}
		out, total = window(rows, w)
		return nil
	})
	return out, total, err
}

func (f versionFileStore) Containing(
	ctx context.Context, repository, sha256, sourceRepository, path string,
) ([]model.VersionKey, error) {
	if sha256 == "" && path == "" {
		return nil, fmt.Errorf("versions containing a file need its sha256 or its path: %w", kernel.ErrInvalid)
	}
	var out []model.VersionKey
	err := f.s.Do(ctx, func() error {
		for k, files := range f.s.v2Files().Rows {
			if repository != "" && k.Repository != repository {
				continue
			}
			if slices.ContainsFunc(files, func(file model.VersionFile) bool {
				return (sha256 == "" || file.SHA256 == sha256) &&
					(sourceRepository == "" || file.SourceRepository == sourceRepository) &&
					(path == "" || file.Path == path)
			}) {
				out = append(out, k)
			}
		}
		slices.SortFunc(out, compareKeys)
		return nil
	})
	return out, err
}

// --- Promotions --------------------------------------------------------------

type promotionStore struct{ s *Store }

func notFoundPromotion(k promotionKey) error {
	//nolint:wrapcheck // wraps kernel.ErrNotFound
	return memtx.NotFound("promotion of release bundle v2 version",
		fmt.Sprintf("%s at %d", k.Version, k.Created))
}

func (p promotionStore) Create(ctx context.Context, pr model.Promotion) error {
	return p.s.Do(ctx, func() error {
		if !p.s.v2Versions().Has(pr.Key) {
			return memtx.NotFound("release bundle v2 version", pr.Key)
		}
		k := promotionAt(pr.Key, pr.Created)
		if p.s.v2Promotions().Has(k) {
			return memtx.Conflict("promotion of release bundle v2 version",
				fmt.Sprintf("%s at %d", k.Version, k.Created))
		}
		p.s.v2Promotions().Put(k, pr.Normal())
		return nil
	})
}

func (p promotionStore) Get(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	var out model.Promotion
	err := p.s.Do(ctx, func() error {
		pr, ok := p.s.v2Promotions().Get(promotionAt(k, created))
		if !ok {
			return notFoundPromotion(promotionAt(k, created))
		}
		out = pr
		return nil
	})
	return out, err
}

func (p promotionStore) Update(ctx context.Context, pr model.Promotion) error {
	return p.s.Do(ctx, func() error {
		k := promotionAt(pr.Key, pr.Created)
		if !p.s.v2Promotions().Has(k) {
			return notFoundPromotion(k)
		}
		p.s.v2Promotions().Put(k, pr.Normal())
		return nil
	})
}

func (p promotionStore) Delete(ctx context.Context, k model.VersionKey, created time.Time) error {
	return p.s.Do(ctx, func() error {
		pk := promotionAt(k, created)
		if !p.s.v2Promotions().Del(pk) {
			return notFoundPromotion(pk)
		}
		p.s.v2PromotedFiles().Del(pk)
		return nil
	})
}

// comparePromotions orders a promotion list as the SQL stores'
// promotionOrder does.
func comparePromotions(orderBy string, asc bool) func(a, b model.Promotion) int {
	rest := func(a, b model.Promotion) int {
		return cmp.Or(directed(asc, a.Created.Compare(b.Created)), strings.Compare(a.Key.Version, b.Key.Version))
	}
	switch orderBy {
	case port.OrderCreatedBy:
		return func(a, b model.Promotion) int {
			return cmp.Or(directed(asc, strings.Compare(a.CreatedBy, b.CreatedBy)), rest(a, b))
		}
	case port.OrderEnvironment:
		return func(a, b model.Promotion) int {
			return cmp.Or(directed(asc, strings.Compare(a.Stage, b.Stage)), rest(a, b))
		}
	case port.OrderVersion:
		return func(a, b model.Promotion) int {
			return cmp.Or(directed(asc, strings.Compare(a.Key.Version, b.Key.Version)), rest(a, b))
		}
	default:
		return rest
	}
}

// newestPromotionFirst orders promotions of several versions newest first.
func newestPromotionFirst(a, b model.Promotion) int {
	return cmp.Or(b.Created.Compare(a.Created), compareKeys(a.Key, b.Key))
}

func (p promotionStore) List(ctx context.Context, q port.PromotionQuery) ([]model.Promotion, int, error) {
	q, err := q.Normalize()
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.Promotion
		total int
	)
	err = p.s.Do(ctx, func() error {
		rows := p.s.v2Promotions().Sorted(func(k promotionKey, pr model.Promotion) bool {
			return k.Version.Repository == q.Repository && k.Version.Name == q.Name &&
				(q.Version == "" || k.Version.Version == q.Version) &&
				(q.Stage == "" || pr.Stage == q.Stage) &&
				(strings.HasPrefix(k.Version.Version, q.Prefix) || strings.HasPrefix(pr.Stage, q.Prefix) ||
					strings.HasPrefix(pr.CreatedBy, q.Prefix))
		}, comparePromotions(q.OrderBy, q.Asc))
		out, total = window(rows, q.Window)
		return nil
	})
	return out, total, err
}

func (p promotionStore) Latest(ctx context.Context, k model.VersionKey) (model.Promotion, error) {
	var out model.Promotion
	err := p.s.Do(ctx, func() error {
		first := p.s.v2Promotions().First(func(pk promotionKey, pr model.Promotion) bool {
			return pk.Version == k && pr.Status == model.PromotionCompleted
		}, newestPromotionFirst, 1)
		if len(first) == 0 {
			return memtx.NotFound("completed promotion of release bundle v2 version", k)
		}
		out = first[0]
		return nil
	})
	return out, err
}

func (p promotionStore) AddFiles(
	ctx context.Context, k model.VersionKey, created time.Time, files []model.PromotedFile,
) error {
	return p.s.Do(ctx, func() error {
		pk := promotionAt(k, created)
		if !p.s.v2Promotions().Has(pk) {
			return notFoundPromotion(pk)
		}
		have, _ := p.s.v2PromotedFiles().Get(pk)
		all := slices.Concat(have, files)
		type target struct{ repository, path string }
		seen := make(map[target]bool, len(all))
		for i, f := range all {
			t := target{f.Repository, f.Path}
			if seen[t] {
				return memtx.Conflict("promoted file", f.Repository+"/"+f.Path)
			}
			seen[t] = true
			all[i].MovedBy = model.Millis(f.MovedBy)
		}
		slices.SortFunc(all, func(a, b model.PromotedFile) int {
			return cmp.Or(strings.Compare(a.Repository, b.Repository), strings.Compare(a.Path, b.Path))
		})
		p.s.v2PromotedFiles().Put(pk, all)
		return nil
	})
}

func (p promotionStore) Files(
	ctx context.Context, k model.VersionKey, created time.Time, w port.Window,
) ([]model.PromotedFile, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.PromotedFile
		total int
	)
	err := p.s.Do(ctx, func() error {
		pk := promotionAt(k, created)
		if !p.s.v2Promotions().Has(pk) {
			return notFoundPromotion(pk)
		}
		out, total = window(p.s.v2PromotedFiles().Rows[pk], w)
		return nil
	})
	return out, total, err
}

func (p promotionStore) Protecting(ctx context.Context, repository, path string) ([]model.Promotion, error) {
	var out []model.Promotion
	err := p.s.Do(ctx, func() error {
		files := p.s.v2PromotedFiles().Rows
		out = p.s.v2Promotions().All(func(pk promotionKey, _ model.Promotion) bool {
			return slices.ContainsFunc(files[pk], func(f model.PromotedFile) bool {
				return f.Repository == repository && f.Path == path && f.MovedBy.IsZero()
			})
		}, newestPromotionFirst)
		return nil
	})
	return out, err
}

func (p promotionStore) At(ctx context.Context, repository, path string) ([]model.PromotionFile, error) {
	var out []model.PromotionFile
	err := p.s.Do(ctx, func() error {
		files := p.s.v2PromotedFiles().Rows
		at := func(pk promotionKey) int {
			return slices.IndexFunc(files[pk], func(f model.PromotedFile) bool {
				return f.Repository == repository && f.Path == path
			})
		}
		listing := p.s.v2Promotions().All(func(pk promotionKey, _ model.Promotion) bool { return at(pk) >= 0 },
			newestPromotionFirst)
		for _, pr := range listing {
			pk := promotionAt(pr.Key, pr.Created)
			out = append(out, model.PromotionFile{Promotion: pr, File: files[pk][at(pk)]})
		}
		return nil
	})
	return out, err
}

func (p promotionStore) ProtectingBelow(
	ctx context.Context, repository, folder, after string,
) (model.Promotion, model.PromotedFile, bool, error) {
	var (
		pr    model.Promotion
		file  model.PromotedFile
		found bool
	)
	err := p.s.Do(ctx, func() error {
		files := p.s.v2PromotedFiles().Rows
		live := p.s.v2Promotions().All(func(_ promotionKey, pr model.Promotion) bool {
			return pr.Status.Live()
		}, newestPromotionFirst)
		// The promotions come newest first, so a path keeps the first
		// promotion met with it and only a smaller path replaces it.
		for _, candidate := range live {
			for _, f := range files[promotionAt(candidate.Key, candidate.Created)] {
				below := folder == "" || f.Path == folder || strings.HasPrefix(f.Path, folder+"/")
				if f.Repository != repository || !below || f.Path <= after || !f.Holds() {
					continue
				}
				if !found || f.Path < file.Path {
					pr, file, found = candidate, f, true
				}
			}
		}
		return nil
	})
	return pr, file, found, err
}

func (p promotionStore) DropMoved(ctx context.Context, k model.VersionKey, by time.Time) error {
	return p.s.Do(ctx, func() error {
		mark := model.Millis(by)
		for pk, rows := range p.s.v2PromotedFiles().Rows {
			if pk.Version != k || !slices.ContainsFunc(rows, func(f model.PromotedFile) bool { return f.MovedBy.Equal(mark) }) {
				continue
			}
			// A new slice: the rows of the table are never changed in
			// place, so that a transaction that fails finds them as they
			// were.
			kept := make([]model.PromotedFile, 0, len(rows))
			for _, f := range rows {
				if !f.MovedBy.Equal(mark) {
					kept = append(kept, f)
				}
			}
			p.s.v2PromotedFiles().Put(pk, kept)
		}
		return nil
	})
}

func (p promotionStore) DropFiles(ctx context.Context, k model.VersionKey, created time.Time) error {
	return p.s.Do(ctx, func() error {
		pk := promotionAt(k, created)
		if !p.s.v2Promotions().Has(pk) {
			return notFoundPromotion(pk)
		}
		p.s.v2PromotedFiles().Del(pk)
		return nil
	})
}

func (p promotionStore) MarkMoved(ctx context.Context, k model.VersionKey, created, by time.Time) error {
	return p.s.Do(ctx, func() error {
		pk := promotionAt(k, created)
		if !p.s.v2Promotions().Has(pk) {
			return notFoundPromotion(pk)
		}
		// A copy: the rows of the table are never changed in place, so that
		// a transaction that fails finds them as they were.
		files := slices.Clone(p.s.v2PromotedFiles().Rows[pk])
		for i := range files {
			if files[i].MovedBy.IsZero() {
				files[i].MovedBy = model.Millis(by)
			}
		}
		p.s.v2PromotedFiles().Put(pk, files)
		return nil
	})
}

func (p promotionStore) MarkOverwritten(
	ctx context.Context, repository, path string, k model.VersionKey, created time.Time,
) error {
	return p.s.Do(ctx, func() error {
		own := promotionAt(k, created)
		for pk, rows := range p.s.v2PromotedFiles().Rows {
			i := slices.IndexFunc(rows, func(f model.PromotedFile) bool {
				return f.Repository == repository && f.Path == path && f.Holds()
			})
			if pk == own || i < 0 {
				continue
			}
			files := slices.Clone(rows)
			files[i].Overwritten = true
			p.s.v2PromotedFiles().Put(pk, files)
		}
		return nil
	})
}

func (p promotionStore) ByStage(
	ctx context.Context, repository, stage string, w port.Window,
) ([]model.Promotion, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.Promotion
		total int
	)
	err := p.s.Do(ctx, func() error {
		rows := p.s.v2Promotions().Sorted(func(pk promotionKey, pr model.Promotion) bool {
			return pk.Version.Repository == repository && pr.Stage == stage
		}, newestPromotionFirst)
		out, total = window(rows, w)
		return nil
	})
	return out, total, err
}

// --- Deleted versions --------------------------------------------------------

type deletedVersionStore struct{ s *Store }

func (d deletedVersionStore) Put(ctx context.Context, dv model.DeletedVersion) error {
	return d.s.Do(ctx, func() error {
		d.s.v2Deleted().Put(dv.Version.Key, dv.Normal())
		return nil
	})
}

func (d deletedVersionStore) Get(ctx context.Context, k model.VersionKey) (model.DeletedVersion, error) {
	var out model.DeletedVersion
	err := d.s.Do(ctx, func() error {
		dv, ok := d.s.v2Deleted().Get(k)
		if !ok {
			return memtx.NotFound("deleted release bundle v2 version", k)
		}
		out = dv
		return nil
	})
	return out, err
}

// compareDeleted orders the deleted versions' list as the SQL stores'
// deletedOrder does.
func compareDeleted(orderBy string, asc bool) func(a, b model.DeletedVersion) int {
	byName := func(a, b model.DeletedVersion) int { return strings.Compare(a.Version.Key.Name, b.Version.Key.Name) }
	byVersion := func(a, b model.DeletedVersion) int {
		return strings.Compare(a.Version.Key.Version, b.Version.Key.Version)
	}
	switch orderBy {
	case port.OrderName:
		return func(a, b model.DeletedVersion) int { return cmp.Or(directed(asc, byName(a, b)), byVersion(a, b)) }
	case port.OrderVersion:
		return func(a, b model.DeletedVersion) int { return cmp.Or(directed(asc, byVersion(a, b)), byName(a, b)) }
	default:
		return func(a, b model.DeletedVersion) int {
			return cmp.Or(directed(asc, a.DeletedAt.Compare(b.DeletedAt)), byName(a, b), byVersion(a, b))
		}
	}
}

func (d deletedVersionStore) List(
	ctx context.Context, repository, orderBy string, asc bool, w port.Window,
) ([]model.DeletedVersion, int, error) {
	orderBy, err := port.DeletedOrder(orderBy)
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	var (
		out   []model.DeletedVersion
		total int
	)
	err = d.s.Do(ctx, func() error {
		rows := d.s.v2Deleted().Sorted(func(k model.VersionKey, _ model.DeletedVersion) bool {
			return k.Repository == repository
		}, compareDeleted(orderBy, asc))
		out, total = window(rows, w)
		return nil
	})
	return out, total, err
}

func (d deletedVersionStore) Remove(ctx context.Context, k model.VersionKey) error {
	return d.s.Do(ctx, func() error {
		if !d.s.v2Deleted().Del(k) {
			return memtx.NotFound("deleted release bundle v2 version", k)
		}
		return nil
	})
}

func (d deletedVersionStore) Before(ctx context.Context, t time.Time, limit int) ([]model.DeletedVersion, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("deleted version limit %d: %w", limit, kernel.ErrInvalid)
	}
	var out []model.DeletedVersion
	err := d.s.Do(ctx, func() error {
		// The SQL stores' order: the deletion time, then the key.
		out = d.s.v2Deleted().Sorted(func(_ model.VersionKey, dv model.DeletedVersion) bool {
			return !dv.DeletedAt.After(model.Millis(t))
		}, func(a, b model.DeletedVersion) int {
			return cmp.Or(a.DeletedAt.Compare(b.DeletedAt), strings.Compare(a.Version.Key.Repository, b.Version.Key.Repository),
				strings.Compare(a.Version.Key.Name, b.Version.Key.Name), strings.Compare(a.Version.Key.Version, b.Version.Key.Version))
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return nil
	})
	return out, err
}

func (d deletedVersionStore) ForgetRepository(ctx context.Context, repository string) error {
	return d.s.Do(ctx, func() error {
		d.s.v2Deleted().DeleteWhere(func(k model.VersionKey, _ model.DeletedVersion) bool { return k.Repository == repository })
		return nil
	})
}
