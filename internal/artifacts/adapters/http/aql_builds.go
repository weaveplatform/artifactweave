package artifactshttp

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// aqlPromotionsRestricted is the 400 for a promotions query by a non-admin
// caller whose token has no build scope. Only the builds domain was captured
// answering a reader without one on 7.184.0, so promotions keep the
// documented rule [I] (research 22 §1.3).
const aqlPromotionsRestricted = "non-admin queries may use only the items and builds domains; " +
	"build.promotions needs a token scoped build:<repository>/<path>:r"

// searchBuildsAQL answers a builds or build.promotions query (decision
// 0012). Administrators see every run. Anyone else's builds query must
// include name, number and repo, and its rows are the runs the build
// permission lets the caller read on the run's document path, as the Builds
// API checks it: with a password or an ordinary token too, as captured on
// JFrog 7.184.0. A token's build scope narrows them, and a token scoped to
// artifacts alone reads none. A build.promotions query needs a build scope
// and finds nothing, whatever they may read, as 7.184.0 answers it: the
// promotions of a run come with the run. The limit, scan factor and result cap work as for items. A
// query whose build paths reach release rows is an administrator's, as an
// items query's is (releasePathsAllowed), and runs with its release
// criteria bound (bindReleases).
func (s ArtifactoryAPI) searchBuildsAQL(
	w http.ResponseWriter,
	r *http.Request,
	st Store,
	p kernel.Principal,
	q *aql.Query,
) {
	ctx := r.Context()
	if q.ReachesReleases() {
		if err := s.releasePathsAllowed(p, q); err != nil {
			httpkit.WriteErr(w, r, err)
			return
		}
	}
	run := q
	if !p.Admin {
		if q.Domain == aql.DomainPromotions && !buildScoped(p.Scope) {
			httpkit.WriteErr(w, r, apierror.New(http.StatusBadRequest, aqlPromotionsRestricted))
			return
		}
		if err := q.CheckRestricted(); err != nil {
			httpkit.WriteErr(w, r, apierror.New(http.StatusBadRequest, err.Error()))
			return
		}
		if q.Domain == aql.DomainPromotions {
			writeAQL(w, r, q.BuildResponse(nil))
			return
		}
		if f := scanFactor(r, s.cfg.AQL.ScanFactor); f > 1 && q.HasLimit {
			scan := *q
			scan.Limit = math.MaxInt
			if q.Limit <= math.MaxInt/f {
				scan.Limit = q.Limit * f
			}
			run = &scan
		}
	}
	// One row past the cap tells a trimmed result from one that fits.
	limit := s.cfg.AQL.MaxResults
	o := aql.Options{Now: time.Now().UTC()}
	if limit > 0 {
		o.Max = limit + 1
	}
	timeout := s.aqlTimeout(r)
	dbctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if timeout > 0 {
		var stop context.CancelFunc
		dbctx, stop = context.WithTimeout(dbctx, timeout)
		defer stop()
	}
	// Only an administrator reaches here with release criteria, so a bound
	// copy never replaces the non-admin scan copy the window below tells
	// apart from q.
	run, releases, err := s.bindReleases(dbctx, st, run, o.Now)
	if err != nil {
		httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql release search", err))
		return
	}
	hits, err := st.Builds().Search(dbctx, run, o)
	if err != nil {
		httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql build search", err))
		return
	}
	trimmed := limit > 0 && len(hits) > limit
	if trimmed {
		hits = hits[:limit]
	}
	if !p.Admin {
		d, _ := accessapi.DeciderFrom(ctx)
		acc, err := itemkit.AccessFor(ctx, s.cfg.Access.Authorizer, p, d)
		if err != nil {
			httpkit.WriteErr(w, r, s.InternalError(ctx, "aql permissions", err))
			return
		}
		hits = slices.DeleteFunc(hits, func(h aql.BuildHit) bool { return !readsRun(acc, h.Build) })
		if run != q && len(hits) > q.Limit {
			hits = hits[:q.Limit]
		}
	}
	var related aql.Related
	if q.Relates() {
		related, err = s.nestBuilds(dbctx, st, p, q, o.Now, releases, hits)
		if err != nil {
			httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql related rows", err))
			return
		}
	}
	res := q.BuildResponse(hits).WithRelated(related)
	if trimmed {
		res.Notification = aqlTrimmed
	}
	writeAQL(w, r, res)
}

// nestBuilds finds the rows of the related domains q's include names, as
// p may see them (nesting). The configured repositories are read only
// then, for the items such an include reaches.
func (s ArtifactoryAPI) nestBuilds(
	ctx context.Context,
	st Store,
	p kernel.Principal,
	q *aql.Query,
	now time.Time,
	releases *aql.Corpus,
	hits []aql.BuildHit,
) (aql.Related, error) {
	configs, err := search.RepoConfigs(ctx, st)
	if err != nil {
		return aql.Related{}, err
	}
	n, err := nesting(ctx, s.cfg.Access.Authorizer, p, configs, now)
	if err != nil {
		return aql.Related{}, err
	}
	n.Releases = releases
	related, err := q.NestBuilds(ctx, aql.AQLSource(st.Builds(), st.Items()), n, hits)
	if err != nil {
		return related, fmt.Errorf("nest related rows: %w", err)
	}
	return related, nil
}

// buildScoped reports whether the token's scope grants reading builds.
func buildScoped(sc kernel.Scope) bool {
	return slices.ContainsFunc(sc.Entries, func(e kernel.ScopeEntry) bool {
		return e.Kind == kernel.ScopeBuild && e.Actions.Covers(kernel.ScopeRead)
	})
}

// readsRun reports whether a may read run b: the build resource on the
// build-info repository, at the run's document path.
func readsRun(a itemkit.Access, b model.Build) bool {
	repoKey, path := b.DocumentItem()
	return a.Decider.Allows(
		accessapi.ResourceBuild,
		accessapi.Repo{Key: repoKey, Class: string(repo.Local)},
		path,
		accessapi.ActionRead,
	)
}
