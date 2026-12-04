package artifactshttp

import (
	"context"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// aqlReleasesRestricted is the 403 for a caller other than an
// administrator: bundle administration is an administrator's in P15, and
// the release domains list every bundle version this instance holds.
const aqlReleasesRestricted = "AQL release domains need an administrator"

// searchReleasesAQL answers a releases or release_artifacts query (decision
// 0012, decision 0023 "Storing repository and search") over the versions
// the releases module's reader holds. Without the reader the domain is
// refused as before the release domains were served. Only an administrator
// may query them; the items release_artifact.item reaches render as the
// nesting of the other domains renders them for the caller. The result cap
// and the timeout work as for builds.
func (s ArtifactoryAPI) searchReleasesAQL(
	w http.ResponseWriter,
	r *http.Request,
	st Store,
	p kernel.Principal,
	q *aql.Query,
) {
	ctx := r.Context()
	if s.cfg.Releases == nil {
		httpkit.WriteErr(w, r, apierror.New(http.StatusBadRequest,
			search.AQLMessage(aql.UnsupportedDomain(q.Domain.String()))))
		return
	}
	if !p.Admin {
		httpkit.WriteErr(w, r, apierror.New(http.StatusForbidden, aqlReleasesRestricted))
		return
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
	c, err := q.LoadReleases(dbctx, s.cfg.Releases, st.Items())
	if err != nil {
		httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql release search", err))
		return
	}
	hits := aql.SelectReleases(q, o, c)
	trimmed := limit > 0 && len(hits) > limit
	if trimmed {
		hits = hits[:limit]
	}
	var related aql.Related
	if q.Relates() {
		related, err = s.nestReleases(dbctx, st, p, q, o.Now, c, hits)
		if err != nil {
			httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql related rows", err))
			return
		}
	}
	res := q.ReleaseResponse(hits).WithRelated(related)
	if trimmed {
		res.Notification = aqlTrimmed
	}
	writeAQL(w, r, res)
}

// nestReleases folds in the rows q's include names, as p may see them
// (nesting): the items a release artifact holds keep the item read filter.
func (s ArtifactoryAPI) nestReleases(
	ctx context.Context,
	st Store,
	p kernel.Principal,
	q *aql.Query,
	now time.Time,
	c *aql.Corpus,
	hits []aql.ReleaseHit,
) (aql.Related, error) {
	configs, err := search.RepoConfigs(ctx, st)
	if err != nil {
		return aql.Related{}, err //nolint:wrapcheck // the store's error, which aqlFailure names
	}
	n, err := nesting(ctx, s.cfg.Access.Authorizer, p, configs, now)
	if err != nil {
		return aql.Related{}, err
	}
	return q.NestReleases(ctx, c, n, hits) //nolint:wrapcheck // aqlFailure names it
}

// releasePathsAllowed refuses an items, builds or build.promotions query
// that names a release domain (aql.Query.ReachesReleases) as the release
// domains are refused: with the text it had before its paths reached them
// when there is no reader, and with the release domains' 403 for a caller
// other than an administrator.
func (s ArtifactoryAPI) releasePathsAllowed(p kernel.Principal, q *aql.Query) error {
	switch {
	case s.cfg.Releases == nil:
		return apierror.New(http.StatusBadRequest, search.AQLMessage(q.ReleasePathError()))
	case !p.Admin:
		return apierror.New(http.StatusForbidden, aqlReleasesRestricted)
	}
	return nil
}

// bindReleases is q ready for the store's search: when q names a release
// domain, the corpus of release rows it reaches is read and q's criteria
// on them bound (aql.Query.BindReleases); the corpus is returned for the
// nesting. A query that names none is returned as it is.
func (s ArtifactoryAPI) bindReleases(
	ctx context.Context,
	st Store,
	q *aql.Query,
	now time.Time,
) (*aql.Query, *aql.Corpus, error) {
	if !q.ReachesReleases() {
		return q, nil, nil
	}
	c, err := q.LoadReleases(ctx, s.cfg.Releases, st.Items())
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // aqlFailure names it
	}
	bound, err := q.BindReleases(c, now)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // an ErrInvalid, which aqlFailure answers 400
	}
	return bound, c, nil
}
