package projectsource

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// GateStore is the metadata store Repositories reads through. InTx reports
// whether a context belongs to one of its transactions.
type GateStore interface {
	Store
	InTx(ctx context.Context) bool
	// CacheStore is for a remote whose cache is of a former source: whether
	// it holds anything, and the work that empties it.
	item.CacheStore
}

// Repositories is st's repository store for what answers a caller from
// stored items: each configuration Get and List return says in Withheld
// whether it is a project-scoped remote whose share is gone or whose cache is
// of a former source (decide), which the permission target then carries to every
// question asked about the repository (port.Target). A repository that
// never was a project-scoped remote costs no read. A share that cannot be read is
// an error, never an answer, so a failing store discloses nothing.
//
// The server's own work, which reads no file for a caller, uses st itself:
// cleanup, garbage collection, federation and the remote reads, whose
// authority checks the share of each read afresh (Shares.Check).
func Repositories(st GateStore, projects accessapi.Projects) port.RepoStore {
	raw := st.Repos()
	gated := repositories{RepoStore: raw, shares: Shares{Projects: projects, Store: st}, st: st, patience: renewalPatience}
	// What readers look for beside RepoStore stays there to be found. The
	// metadata stores have all of it; a test's double may have none.
	if extra, ok := raw.(indexedRepos); ok {
		return indexedRepositories{repositories: gated, indexReader: extra}
	}
	return gated
}

// indexReader is what the metadata stores' repository stores hold beside
// port.RepoStore and readers assert: the package index's repositories and
// the storage totals. None of it returns a configuration.
type indexReader interface {
	port.RepositoryIndexPages
	port.CleanupMemberReader
	api.StorageUsage
}

type indexedRepos interface {
	port.RepoStore
	indexReader
}

type indexedRepositories struct {
	repositories
	indexReader
}

type repositories struct {
	port.RepoStore
	shares Shares
	st     GateStore
	// patience is how long the Gets of one request wait for renewals, all
	// of them together.
	patience time.Duration
}

// renewalPatience covers a worker's poll and the emptying of a cache of some
// thousands of files. A longer renewal leaves the remote refused until it
// ends, which is better than an old file. It is one limit to a request, so a
// virtual repository over many such remotes waits no longer than one does.
const renewalPatience = 5 * time.Second

// Get is the stored configuration with Withheld decided.
func (r repositories) Get(ctx context.Context, key string) (repo.Config, error) {
	c, err := r.RepoStore.Get(ctx, key)
	if err != nil {
		return c, err //nolint:wrapcheck // the store's own answer
	}
	return r.decide(ctx, c, true)
}

// List is the stored configurations with Withheld decided in each. One whose
// repository is deleted while the others are decided is left out, as it is
// from a list taken a moment later.
func (r repositories) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	configs, err := r.RepoStore.List(ctx, f)
	if err != nil {
		return nil, err //nolint:wrapcheck // the store's own answer
	}
	out := configs[:0]
	for _, c := range configs {
		decided, err := r.decide(ctx, c, false)
		if errors.Is(err, kernel.ErrNotFound) {
			if _, gone := r.RepoStore.Get(ctx, c.Key); errors.Is(gone, kernel.ErrNotFound) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		out = append(out, decided)
	}
	return out, nil
}

// Create stores c without Withheld, which a store that keeps the value
// itself, as the in-memory one does, would otherwise return to the readers
// of the store beneath.
func (r repositories) Create(ctx context.Context, c repo.Config) error {
	c.Withheld = false
	return r.RepoStore.Create(ctx, c) //nolint:wrapcheck // the store's own answer
}

// Update stores c without Withheld, as Create does.
func (r repositories) Update(ctx context.Context, c repo.Config) error {
	c.Withheld = false
	return r.RepoStore.Update(ctx, c) //nolint:wrapcheck // the store's own answer
}

// decide sets c's Withheld: whether c is disconnected, or its cache still
// holds files of a former source, which the sharing of a repository under the
// same key must not give back (#1771). Such a cache is being emptied by then
// (item.KindCacheRenewal), and with wait set decide waits for the end of
// that, so that the read that meets it can go on to fetch the file anew. It
// waits only for a caller who may read in c once it is emptied: nobody else
// has anything to wait for, and could otherwise hold requests open.
//
// A request asks about one connection once: the answer is kept in its context
// (WithDecisions). Inside a transaction it is read again, because a
// transaction decides on what it holds locked, and kept nowhere, because it
// may be rolled back; it neither queues nor awaits a renewal, which could not
// run before the transaction ends.
func (r repositories) decide(ctx context.Context, c repo.Config, wait bool) (repo.Config, error) {
	c.Withheld = false
	if !item.HasCacheOrigin(c) {
		return c, nil
	}
	kept := decisionsOf(ctx)
	if r.st.InTx(ctx) {
		kept = nil
	}
	a, ok := kept.get(c)
	if !ok {
		var err error
		if a, err = r.ask(ctx, c); err == nil && a.owes != "" && !r.st.InTx(ctx) {
			err = item.QueueCacheRenewal(ctx, r.st.WorkQueue(), a.owes, c.Key, time.Now())
		}
		if err != nil {
			return repo.Config{}, fmt.Errorf("share of %s: %w", c.Key, err)
		}
		kept.put(c, a)
	}
	if wait && a.owes != "" && mayRead(ctx, c) {
		if left := kept.patience(r.patience); left > 0 {
			err := item.AwaitCacheRenewal(ctx, r.st.WorkQueue(), a.owes, c.Key, left)
			if err == nil {
				a, err = r.ask(ctx, c)
			}
			if err != nil {
				return repo.Config{}, fmt.Errorf("share of %s: %w", c.Key, err)
			}
			// One wait for a remote, whatever came of it.
			a.owes = ""
			kept.put(c, a)
		}
	}
	c.Withheld = a.withheld
	return c, nil
}

// mayRead reports whether the caller of ctx may read anything in c, which is
// not withheld here.
func mayRead(ctx context.Context, c repo.Config) bool {
	d, ok := accessapi.DeciderFrom(ctx)
	return ok && d.AllowsFolder(accessapi.ResourceArtifact, port.Target(c), "", accessapi.ActionRead)
}

// ask is the answer about c as the store has it now. A cache that is not of
// c's current source but holds nothing is not withheld: the first file it
// takes binds it (item.Service.Cache). A remote that has a URL now has no
// share, and its cache is its own once the work it owes has ended.
func (r repositories) ask(ctx context.Context, c repo.Config) (answer, error) {
	origin := ownSource
	if c.ProjectScoped() {
		var err error
		if origin, err = r.shares.Origin(ctx, c); err != nil || origin == "" {
			return answer{withheld: true}, err
		}
	}
	state, err := r.st.RemoteCache().PeekState(ctx, c.Key)
	if err != nil {
		return answer{}, fmt.Errorf("origin of the cache: %w", err)
	}
	owes := ""
	if !c.ProjectScoped() {
		owes, err = item.LeftCacheOwes(ctx, r.st, c.Key, state)
	} else if state.CacheOrigin != origin {
		var holds bool
		if holds, err = item.CacheHolds(ctx, r.st, c.Key); holds {
			owes = item.KindCacheRenewal
		}
	}
	return answer{withheld: owes != "", owes: owes, origin: origin}, err //nolint:wrapcheck // item names the operation
}

// ownSource is the origin of a remote that left its source, in an answer
// alone: nothing stores it.
const ownSource = "own"

// answer is what a request was told about a remote. owes is the kind of the
// work that will end the withholding, empty when none will; origin is what
// the remote reads now.
type answer struct {
	withheld     bool
	owes, origin string
}

// CacheOf names, for the key of a document built from what c gives, which
// cache of c it was built from, as the request of ctx was told: another once
// c reads another source, and another while c is withheld. It is empty for a
// repository whose cache has no origin to compare. ok is false when the
// request was told nothing about c, so that no key can name it. It reads
// nothing.
func CacheOf(ctx context.Context, c repo.Config) (name string, ok bool) {
	if !item.HasCacheOrigin(c) {
		return "", true
	}
	a, ok := decisionsOf(ctx).get(c)
	if !ok {
		return "", false
	}
	if a.withheld {
		return "withheld", true
	}
	return a.origin, true
}

// connection is all of a project-scoped remote's configuration that
// Shares.Origin reads, so that an edit of the remote is a new question.
type connection struct {
	key, project, upstream string
	packageType            repo.PackageType
	scoped                 bool
}

func connectionOf(c repo.Config) connection {
	return connection{key: c.Key, project: c.ProjectKey, upstream: c.UpstreamRepoKey, packageType: c.PackageType, scoped: c.ProjectScoped()}
}

type decisionsKey struct{}

// decisions are the answers one request has had, by connection. A nil one
// keeps none, and waits for nothing.
type decisions struct {
	mu      sync.Mutex
	answers map[connection]answer
	waits   *waits
}

// waits is when a request, with the in-process requests it makes, stops
// waiting for renewals: set by the first wait.
type waits struct {
	mu    sync.Mutex
	until time.Time
}

// WithDecisions returns ctx for one request, in which Repositories decides
// about each project-scoped remote once however many configurations the
// request reads, and waits for the renewal of their caches up to one limit.
// An answer lives as long as ctx, so it must never be the context of a
// process or of a loop. A request made in process for another, whose context
// has withWaitsOf's, has answers of its own and the other's limit.
func WithDecisions(ctx context.Context) context.Context {
	return withWaitsOf(ctx, ctx)
}

// withWaitsOf is ctx with no answers and the limit of outer's request.
func withWaitsOf(ctx, outer context.Context) context.Context {
	d := &decisions{waits: &waits{}}
	if o := decisionsOf(outer); o != nil {
		d.waits = o.waits
	}
	return context.WithValue(ctx, decisionsKey{}, d)
}

func decisionsOf(ctx context.Context) *decisions {
	d, _ := ctx.Value(decisionsKey{}).(*decisions)
	return d
}

// patience is what is left of the request's limit, which is limit from its
// first wait on.
func (d *decisions) patience(limit time.Duration) time.Duration {
	if d == nil {
		return 0
	}
	d.waits.mu.Lock()
	defer d.waits.mu.Unlock()
	if d.waits.until.IsZero() {
		d.waits.until = time.Now().Add(limit)
	}
	return time.Until(d.waits.until)
}

func (d *decisions) get(c repo.Config) (a answer, ok bool) {
	if d == nil {
		return answer{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	a, ok = d.answers[connectionOf(c)]
	return a, ok
}

func (d *decisions) put(c repo.Config, a answer) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.answers == nil {
		d.answers = map[connection]answer{}
	}
	d.answers[connectionOf(c)] = a
}
