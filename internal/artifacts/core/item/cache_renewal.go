package item

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// KindCacheRenewal is the work item, keyed by the repository, that empties a
// project-scoped remote's cache once what it was read from is another
// repository or project under the same key, CacheCleanupBatch items to a run.
// The string is persisted in work items, so it never changes.
const KindCacheRenewal = "remote.cache-renewal"

// KindCacheLeaving is the same work for a remote that was project-scoped and
// now has a URL. The update that gives it the URL queues it in its own
// transaction (repos), and nothing else does, so as long as the item is there
// what the cache holds came through a share. That is kept here and not in
// RemoteSourceState because a node of an older version, which writes that
// document without the fields it does not know, must not be able to lose it
// and so open the cache. The string is persisted, so it never changes.
//
// Deleting a repository leaves its items in the queue, and this one empties a
// remote that no longer says it was project-scoped. So its payload names the
// lifetime of the repository it was queued for, without which it would empty
// another remote created under the same key. KindCacheRenewal needs no such
// name: it acts only on a cache whose recorded origin is not the current one.
const KindCacheLeaving = "remote.cache-leaving"

// cacheLeaving is the payload of KindCacheLeaving.
type cacheLeaving struct {
	Incarnation model.RepositoryIncarnation `json:"incarnation"`
}

// leavingIsFor reports whether it, of KindCacheLeaving, was queued for the
// repository whose state is given. A payload that does not say counts as its
// own: files fetched again cost less than files of a share left open.
func leavingIsFor(it work.WorkItem, state model.RemoteSourceState) bool {
	var p cacheLeaving
	return json.Unmarshal(it.Payload, &p) != nil || p.Incarnation == state.Source.Repository
}

// QueueCacheLeaving queues the emptying of the cache of key, a remote that
// was project-scoped and is being given a URL. It belongs in the transaction
// of that update.
func QueueCacheLeaving(ctx context.Context, st CacheStore, key string, now time.Time) error {
	state, err := st.RemoteCache().State(ctx, key)
	if err != nil {
		return fmt.Errorf("item: queue the emptying of the cache of %s: %w", key, err)
	}
	payload, err := json.Marshal(cacheLeaving{Incarnation: state.Source.Repository})
	if err != nil {
		return fmt.Errorf("item: encode the emptying of the cache of %s: %w", key, err)
	}
	if err := st.WorkQueue().Enqueue(ctx, KindCacheLeaving, key, payload, now); err != nil {
		return fmt.Errorf("item: queue the emptying of the cache of %s: %w", key, err)
	}
	return nil
}

// CacheStore is what says whether a cache holds anything and owes a renewal.
type CacheStore interface {
	Items() port.ItemStore
	RemoteCache() port.RemoteCacheStore
	WorkQueue() work.WorkQueue
}

// HasCacheOrigin reports whether what c's cache was read from is recorded and
// compared: c is a project-scoped remote, or was one and now has a URL
// (LeftCacheOwes). Every other repository costs nothing.
func HasCacheOrigin(c repo.Config) bool { return c.ProjectScoped() || c.LeftProjectSource() }

// cacheOrigin is the origin of the files c, a project-scoped remote, may hold
// now; it is empty when c may hold none.
func (s *Service) cacheOrigin(ctx context.Context, c repo.Config) (string, error) {
	if s.CacheOrigin == nil {
		return "", nil
	}
	origin, err := s.CacheOrigin(ctx, c)
	if err != nil {
		return "", fmt.Errorf("cache origin of %s: %w", c.Key, err)
	}
	return origin, nil
}

// LeftCacheOwes is the kind of the work that has still to empty the cache of
// key, a remote that left its source (repo.Config.LeftProjectSource) and
// whose state is given; "" when what the cache holds is the remote's own. A
// recorded origin over held files says so too: an update by a node of an
// older version queues nothing.
func LeftCacheOwes(ctx context.Context, st CacheStore, key string, state model.RemoteSourceState) (string, error) {
	it, err := st.WorkQueue().Get(ctx, KindCacheLeaving, key)
	if err == nil && leavingIsFor(it, state) {
		return KindCacheLeaving, nil
	}
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", fmt.Errorf("item: cache renewal of %s: %w", key, err)
	}
	if state.CacheOrigin == "" {
		return "", nil
	}
	holds, err := CacheHolds(ctx, st, key)
	if err != nil || !holds {
		return "", err
	}
	return KindCacheRenewal, nil
}

// bindCacheOrigin records, in the transaction that publishes a file to the
// cache of c, a project-scoped remote, what the cache's files come from
// (model.RemoteSourceState.CacheOrigin). Only an empty cache is bound, so the
// record never claims a file read from a former source; a cache that still
// holds one refuses the new file with kernel.ErrConflict, as a superseded
// read, until its renewal has emptied it. A remote that left its source drops
// the record with its first own file. Other repositories have no record.
func (s *Service) bindCacheOrigin(ctx context.Context, c repo.Config) error {
	if !HasCacheOrigin(c) || c.ProjectScoped() && s.CacheOrigin == nil {
		return nil
	}
	// State locks the remote until the transaction ends, so no other
	// publication or renewal binds the cache meanwhile.
	state, err := s.Store.RemoteCache().State(ctx, c.Key)
	if err != nil {
		return fmt.Errorf("read the cache origin of %s: %w", c.Key, err)
	}
	origin, former := "", false
	if c.ProjectScoped() {
		if origin, err = s.cacheOrigin(ctx, c); err != nil {
			return err
		}
		if former = origin == ""; !former && state.CacheOrigin != origin {
			former, err = CacheHolds(ctx, s.Store, c.Key)
		}
	} else {
		var owes string
		owes, err = LeftCacheOwes(ctx, s.Store, c.Key, state)
		former = owes != ""
	}
	if err != nil {
		return err
	}
	if former {
		return fmt.Errorf("the cache of %s holds files of a former source: %w", c.Key, kernel.ErrConflict)
	}
	if state.CacheOrigin == origin {
		return nil
	}
	state.CacheOrigin = origin
	if err := s.Store.RemoteCache().PutState(ctx, c.Key, state); err != nil {
		return fmt.Errorf("bind the cache of %s: %w", c.Key, err)
	}
	return nil
}

// CacheHolds reports whether the cache of the remote key holds anything a
// source gave it: an item that is not evidence, which its users wrote, or an
// upstream document, which has a retrieval entry and no item. The entries
// are read only when there is no item, and up to the first that has content;
// what an emptied cache leaves are entries without any.
func CacheHolds(ctx context.Context, st CacheStore, key string) (bool, error) {
	first, err := firstCached(ctx, st.Items(), key, "")
	if err != nil || first != nil {
		return first != nil, err
	}
	for page := (kernel.Page{Limit: 128}); ; {
		entries, next, err := st.RemoteCache().List(ctx, key, "", page)
		if err != nil {
			return false, fmt.Errorf("item: list the documents cached by %s: %w", key, err)
		}
		for _, e := range entries {
			if e.ItemID == 0 && e.Blob.Checksums.SHA256 != "" {
				return true, nil
			}
		}
		if next == "" {
			return false, nil
		}
		page.After = next
	}
}

// firstCached is the first thing directly inside folder of key's cache, the
// evidence folder passed over; nil when there is none.
func firstCached(ctx context.Context, items port.ItemStore, key, folder string) (*cachedNode, error) {
	// Two, as the evidence folder may be one of them.
	children, _, err := items.Children(ctx, key, true, folder, kernel.Page{Limit: 2})
	if err != nil {
		return nil, fmt.Errorf("item: list the cache of %s: %w", key, err)
	}
	for _, it := range children {
		if !artapi.IsEvidencePath(it.FullPath()) {
			return &cachedNode{path: it.FullPath(), folder: it.Folder}, nil
		}
	}
	return nil, nil //nolint:nilnil // nothing there is the answer, not a failure
}

type cachedNode struct {
	path   string
	folder bool
}

// QueueCacheRenewal asks for the renewal of key's cache, of kind, unless one
// is already waiting or running. A parked one is asked for again. One of
// KindCacheLeaving that is gone has ended, and asking for it again would
// take the files the remote has fetched from its URL since.
func QueueCacheRenewal(ctx context.Context, q work.WorkQueue, kind, key string, now time.Time) error {
	it, err := q.Get(ctx, kind, key)
	if err == nil && it.State != work.WorkParked {
		return nil
	}
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("item: cache renewal of %s: %w", key, err)
	}
	if err != nil && kind == KindCacheLeaving {
		return nil
	}
	if err := q.Enqueue(ctx, kind, key, it.Payload, now); err != nil {
		return fmt.Errorf("item: queue cache renewal of %s: %w", key, err)
	}
	return nil
}

// queueOwedRenewal queues the renewal c's cache may owe; for a
// project-scoped remote the run finds out whether it does. Readers queue
// theirs as they meet such a cache, but one that reads only inside a
// transaction, as pull replication does, cannot. Nor does any ask for the
// parked work of a remote that lost the mark that it was project-scoped to an
// update by a node of an older version, so every other remote is asked about
// by that work itself.
func (s *Service) queueOwedRenewal(ctx context.Context, c repo.Config) error {
	kind := KindCacheLeaving
	switch {
	case c.ProjectScoped():
		kind = KindCacheRenewal
	case c.LeftProjectSource():
		state, err := s.Store.RemoteCache().PeekState(ctx, c.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil // deleted since it was listed
		}
		if err != nil {
			return fmt.Errorf("item: read the cache origin of %s: %w", c.Key, err)
		}
		if kind, err = LeftCacheOwes(ctx, s.Store, c.Key, state); err != nil {
			return err
		}
	}
	if kind == "" {
		return nil
	}
	return QueueCacheRenewal(ctx, s.Store.WorkQueue(), kind, c.Key, s.now())
}

// AwaitCacheRenewal returns once no renewal of key's cache, of kind, is
// waiting or running, or it has failed and waits to be tried again or is
// parked, or limit has passed; the caller looks at the cache again to learn
// which. It deletes nothing itself: the workers do.
func AwaitCacheRenewal(ctx context.Context, q work.WorkQueue, kind, key string, limit time.Duration) error {
	end := time.NewTimer(limit)
	defer end.Stop()
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 200*time.Millisecond) {
		it, err := q.Get(ctx, kind, key)
		switch {
		case errors.Is(err, kernel.ErrNotFound), err == nil && !renewalUnderWay(it):
			return nil
		case err != nil:
			return fmt.Errorf("item: await cache renewal of %s: %w", key, err)
		}
		next := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			next.Stop()
			return fmt.Errorf("item: await cache renewal of %s: %w", key, ctx.Err())
		case <-end.C:
			next.Stop()
			return nil
		case <-next.C:
		}
	}
}

// renewalUnderWay reports whether it may end soon. Attempts starts again at
// zero after each run that succeeds, so a pending item that has any, or a
// second run, follows a failure.
func renewalUnderWay(it work.WorkItem) bool {
	switch it.State {
	case work.WorkPending:
		return it.Attempts == 0
	case work.WorkLeased:
		return it.Attempts <= 1
	default:
		return false
	}
}

// cacheRenewalWork empties the cache of a project-scoped remote that holds
// files of a former source, or of one that left its source, a batch to a run,
// and binds it to the current one in the transaction that removes the last of
// them. Nobody can read such a file meanwhile, so a run that stops halfway
// discloses nothing and the next goes on from what is left. A cache already
// bound to the current source owes nothing, and neither does a remote that
// reads nothing now: a share given back must find the files it had.
func (s *Service) cacheRenewalWork(ctx context.Context, it work.WorkItem) error {
	// The server's own delete, which no BEFORE_DELETE worker guards.
	return s.cacheMaintenanceTx(artifactevents.WithServerWrite(ctx), func(ctx context.Context) error {
		// First, for its lock: the configuration read next is then the one of
		// the same lifetime of the repository until the transaction ends.
		state, err := s.Store.RemoteCache().State(ctx, it.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err //nolint:wrapcheck // cacheMaintenanceTx names the operation
		}
		c, err := s.Store.Repos().Get(ctx, it.Key)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err //nolint:wrapcheck // cacheMaintenanceTx names the operation
		}
		leaving, origin := it.Kind == KindCacheLeaving, ""
		switch {
		case c.Class != repo.Remote, !leaving && !HasCacheOrigin(c):
			return nil
		case leaving && !leavingIsFor(it, state):
			return nil // another repository's, deleted since
		case leaving && c.ProjectScoped():
			// Once more: the recorded origin decides. Any other remote is
			// emptied whether or not it still says what it was, which an
			// update by a node of an older version leaves out.
			return nil
		}
		if c.ProjectScoped() {
			if origin, err = s.cacheOrigin(ctx, c); err != nil || origin == "" {
				return err
			}
		}
		if !leaving && state.CacheOrigin == origin {
			return nil
		}
		more, err := s.dropCached(ctx, c)
		if err != nil {
			return err
		}
		if more {
			// Under the lock: after it, the payload could replace that of a
			// repository created under the key meanwhile.
			return s.Store.WorkQueue().Enqueue(ctx, it.Kind, it.Key, it.Payload, s.now()) //nolint:wrapcheck // cacheMaintenanceTx names the operation
		}
		// Of the root: what is left is the upstream documents, which are no
		// items.
		if _, err := s.Delete(ctx, renewedCache(c, ""), cacheRenewalActor); err != nil {
			return err
		}
		state.CacheOrigin = origin
		return s.Store.RemoteCache().PutState(ctx, c.Key, state) //nolint:wrapcheck // cacheMaintenanceTx names the operation
	})
}

const cacheRenewalActor = "remote-cache-renewal"

// renewedCache keeps the evidence, as every eviction does: it is its
// writer's record about a content, not the source's.
func renewedCache(c repo.Config, path string) Target {
	return Target{Repo: c, Cached: true, Path: path, KeepEvidence: true}
}

// dropCached deletes about CacheCleanupBatch items of c's cache and reports
// whether any may be left. It goes on within the transaction until nothing
// is, rather than after one list, because deleting a package can have a
// format write an index file back.
func (s *Service) dropCached(ctx context.Context, c repo.Config) (more bool, err error) {
	for left := CacheCleanupBatch; left > 0; {
		path, n, err := s.nextCached(ctx, c.Key, left)
		if err != nil || path == "" {
			return false, err
		}
		if _, err := s.Delete(ctx, renewedCache(c, path), cacheRenewalActor); err != nil {
			return false, err
		}
		left -= n
	}
	return true, nil
}

// nextCached is a file of key's cache, or a folder with fewer than limit
// items below it, and how many items go with it; "" when the cache is empty.
// It steps into a folder that holds more, so that one delete stays small.
func (s *Service) nextCached(ctx context.Context, key string, limit int) (path string, n int, err error) {
	for {
		first, err := firstCached(ctx, s.Store.Items(), key, path)
		if err != nil || first == nil {
			return path, 1, err
		}
		if path = first.path; !first.folder {
			return path, 1, nil
		}
		below, next, err := s.Store.Items().Descendants(ctx, key, true, path, kernel.Page{Limit: limit})
		if err != nil {
			return "", 0, fmt.Errorf("item: list the cache of %s: %w", key, err)
		}
		if next == "" {
			return path, 1 + len(below), nil
		}
	}
}
