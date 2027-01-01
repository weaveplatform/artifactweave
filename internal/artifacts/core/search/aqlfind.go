package search

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// AQLFind is the find path of an AQL items query, which POST
// /api/search/aql and release bundle queries (BundleQueries) share, so a
// bundle holds what its author's query would show them there: the
// repositories resolved as configured, the restricted fields refused for a
// non-administrator, the cap and scan factor applied, and the rows kept
// that the caller may read and their repository's patterns accept.
type AQLFind struct {
	// Store is what the query reads.
	Store Store
	// Principal is the caller. An administrator reads every row.
	Principal kernel.Principal
	// Authorizer evaluates Principal when the context carries no decider
	// for it (accessapi.DeciderFrom), as for a principal the middleware did
	// not see.
	Authorizer accessapi.Authorizer
	// MaxResults caps the rows of every query, its own limit included; zero
	// means no cap.
	MaxResults int
	// ScanFactor multiplies a non-administrator's limit, so that limit can
	// still be met once the rows they may not read are dropped. At most 1
	// reads no extra rows.
	ScanFactor int
	// Now is AQL's present, which $before and $last count back from.
	Now time.Time
	// Properties loads every property of each row, whatever the query
	// includes. The rows' rendering is the caller's, so only a caller that
	// renders none of them, such as a bundle query, sets it.
	Properties bool
}

// AQLFound is what Find returns: the rows, the repositories they were
// resolved against, by key, and whether the cap trimmed them.
type AQLFound struct {
	Hits    []aql.Hit
	Configs map[string]repo.Config
	Trimmed bool
}

// AQLFindError is a failure of the find that the caller cannot act on: Op
// names the step, "aql repositories", "aql search" or "aql permissions",
// which the HTTP adapter logs as the operation of its 500, so the labels
// stay as they are.
type AQLFindError struct {
	Op  string
	Err error
}

// The steps an AQLFindError names.
const (
	OpAQLRepositories = "aql repositories"
	OpAQLSearch       = "aql search"
	OpAQLPermissions  = "aql permissions"
)

func (e *AQLFindError) Error() string { return e.Op + ": " + e.Err.Error() }

func (e *AQLFindError) Unwrap() error { return e.Err }

// Scope resolves q's repository keys against the configured repositories
// and, for a non-administrator, refuses the restricted fields
// (aql.Query.CheckRestricted, whose error it returns as it is, because its
// text is the 400's). It returns the configurations by key, which Find
// takes.
func (f AQLFind) Scope(ctx context.Context, q *aql.Query) (map[string]repo.Config, error) {
	configs, err := RepoConfigs(ctx, f.Store)
	if err != nil {
		return nil, &AQLFindError{Op: OpAQLRepositories, Err: err}
	}
	q.Resolve(ctx, aql.AQLRepositories(configs))
	if !f.Principal.Admin {
		if err := q.CheckRestricted(); err != nil {
			return nil, err //nolint:wrapcheck // the restricted message is the client's answer
		}
	}
	return configs, nil
}

// Find runs q, which Scope resolved against configs, through the store
// under reads, the context that carries the query's timeout, and returns
// at most MaxResults rows, Trimmed when there were more. ctx is the
// caller's, which a missing decider is evaluated under. An items.find
// query's rows are then those the caller may read, by repository and path,
// that the repository's include and exclude patterns accept; an action's
// rows are left for the action, which checks its own rights on them.
func (f AQLFind) Find(
	ctx, reads context.Context,
	q *aql.Query,
	configs map[string]repo.Config,
) (AQLFound, error) {
	run, scaled := q.ForNesting(), false
	if f.Properties && !run.Properties() {
		wide := *run
		wide.Include = append(slices.Clone(run.Include), "property")
		run = &wide
	}
	if !f.Principal.Admin && f.ScanFactor > 1 && q.HasLimit {
		scan := *run
		scan.Limit = math.MaxInt
		if q.Limit <= math.MaxInt/f.ScanFactor {
			scan.Limit = q.Limit * f.ScanFactor
		}
		run, scaled = &scan, true
	}
	// One row past the cap tells a trimmed result from one that fits.
	o := aql.Options{Now: f.Now}
	if f.MaxResults > 0 {
		o.Max = f.MaxResults + 1
	}
	hits, err := f.Store.Items().Search(reads, run, o)
	if err != nil {
		return AQLFound{}, &AQLFindError{Op: OpAQLSearch, Err: err}
	}
	found := AQLFound{Configs: configs}
	if f.MaxResults > 0 && len(hits) > f.MaxResults {
		hits, found.Trimmed = hits[:f.MaxResults], true
	}
	if q.Action == aql.Find && !f.Principal.Admin {
		d, err := f.decider(ctx)
		if err != nil {
			return AQLFound{}, &AQLFindError{Op: OpAQLPermissions, Err: err}
		}
		hits = ReadableHits(d, configs, hits, 0)
		if scaled && len(hits) > q.Limit {
			hits = hits[:q.Limit]
		}
	}
	found.Hits = hits
	return found, nil
}

// decider is the caller's: the one ctx carries for Principal, or
// Authorizer's evaluation of Principal when it carries none.
func (f AQLFind) decider(ctx context.Context) (accessapi.Decider, error) {
	if d, ok := accessapi.DeciderFrom(ctx); ok {
		return d, nil
	}
	if f.Authorizer == nil {
		return nil, errNoAuthorizer
	}
	d, err := f.Authorizer.For(ctx, f.Principal)
	if err != nil {
		return nil, err //nolint:wrapcheck // For names the read that failed
	}
	return d, nil
}

var errNoAuthorizer = errors.New("no decider for the caller and no authorizer to evaluate one")

// ReadableHits keeps the hits d allows read on, and also every action in
// want when it names any, that their repository's include and exclude
// patterns accept. A hit of a repository configs does not hold is dropped.
// It filters hits in place.
func ReadableHits(
	d accessapi.Decider,
	configs map[string]repo.Config,
	hits []aql.Hit,
	want accessapi.Actions,
) []aql.Hit {
	patterns := map[string]repo.RepoPatterns{}
	out := hits[:0]
	for _, h := range hits {
		c, ok := configs[h.Item.RepoKey]
		if !ok {
			continue
		}
		pat, ok := patterns[c.Key]
		if !ok {
			pat = repo.PatternsOf(c)
			patterns[c.Key] = pat
		}
		target := port.Target(c)
		full := h.Item.FullPath()
		read := d.Allows
		if h.Item.Folder {
			read = d.AllowsFolder
		}
		if pat.Accepts(full, h.Item.Folder) &&
			read(accessapi.ResourceArtifact, target, full, accessapi.ActionRead) &&
			(want == 0 || d.Allows(accessapi.ResourceArtifact, target, full, want)) {
			out = append(out, h)
		}
	}
	return out
}
