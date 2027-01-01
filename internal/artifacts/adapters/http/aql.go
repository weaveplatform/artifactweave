package artifactshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// AQLLimits bounds POST /api/search/aql (decision 0012).
type AQLLimits struct {
	// MaxResults caps the rows of every query, its own limit included; zero
	// means no cap.
	MaxResults int
	// ScanFactor multiplies a non-admin query's limit, so that limit can
	// still be met once rows the caller may not read are dropped. Below 1
	// is 1. A request's scan-factor header above 1 overrides it.
	ScanFactor int
	// Timeout cancels a query's database work after this long, and
	// StreamTimeout one sent with a stream: true header; zero means no
	// timeout. The answer is then 408.
	Timeout, StreamTimeout time.Duration
}

// aqlBodyLimit bounds the body read: aql.MaxLength characters of at most
// four bytes each. Parse enforces the character count itself.
const aqlBodyLimit = 4*aql.MaxLength + 1

// aqlTrimmed is the range.notification of a result the cap trimmed, word for
// word as Artifactory writes it (research 22 §1.2).
const aqlTrimmed = aql.TrimmedNotification

// searchAQL answers POST /api/search/aql. Every JFrog CLI file command
// resolves its file specs through it (research 09). Callers must be
// authenticated; repository keys resolve against the configured
// repositories (aql.Query.Resolve); non-admin queries must return repo, path
// and name, and their rows are limited to what the caller may read and the
// repository's include and exclude patterns accept. items.delete and
// properties.update run here too (aqlAction). The find itself is
// search.AQLFind, which release bundle queries share.
func (s ArtifactoryAPI) searchAQL(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.content()
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	if p, ok := kernel.FromContext(ctx); ok && p.Anonymous {
		// Artifactory refuses anonymous queries with 403, even with anonymous
		// access on (research 22 §1.3); with it off the request never gets
		// here, and the middleware's 401 asks for credentials.
		httpkit.WriteErr(
			w,
			r,
			apierror.New(http.StatusForbidden, "AQL queries need an authenticated user"),
		)
		return
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		httpkit.WriteErr(w, r, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, aqlBodyLimit))
	if err != nil {
		httpkit.WriteErr(w, r, httpkit.BadRequestf("reading the query: %v", err))
		return
	}
	// At debug level the queries clients send are kept: the acceptance
	// suite captures the JFrog CLI's from here as
	// internal/artifacts/core/aql fixtures.
	s.Log().
		DebugContext(ctx, "aql query", "request_id", httpkit.RequestIDFrom(ctx), "query", string(body))
	q, err := aql.Parse(string(body))
	if err != nil {
		httpkit.WriteErr(w, r, apierror.New(http.StatusBadRequest, search.AQLMessage(err)))
		return
	}
	if s.dispatchAlternateAQL(w, r, st, p, q) {
		return
	}
	if q.ReachesReleases() {
		if err := s.releasePathsAllowed(p, q); err != nil {
			httpkit.WriteErr(w, r, err)
			return
		}
	}
	f := search.AQLFind{
		Store: st, Principal: p, Authorizer: s.cfg.Access.Authorizer,
		MaxResults: s.cfg.AQL.MaxResults, ScanFactor: scanFactor(r, s.cfg.AQL.ScanFactor),
		Now: time.Now().UTC(),
	}
	configs, err := f.Scope(ctx, q)
	if err != nil {
		httpkit.WriteErr(w, r, s.findFailure(ctx, nil, 0, err))
		return
	}
	timeout := s.aqlTimeout(r)
	dbctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if timeout > 0 {
		var stop context.CancelFunc
		dbctx, stop = context.WithTimeout(dbctx, timeout)
		defer stop()
	}
	run, releases, err := s.bindReleases(dbctx, st, q, f.Now)
	if err != nil {
		httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql release search", err))
		return
	}
	found, err := f.Find(ctx, dbctx, run, configs)
	if err != nil {
		httpkit.WriteErr(w, r, s.findFailure(ctx, dbctx.Err(), timeout, err))
		return
	}
	hits := found.Hits
	if q.Action != aql.Find {
		if hits, err = s.aqlAction(ctx, st, p, q, configs, hits); err != nil {
			httpkit.WriteErr(w, r, s.ItemError(ctx, q.Action.String(), err))
			return
		}
	}
	if q.VirtualRepos() {
		virtualRepos(ctx, configs, hits)
	}
	var related aql.Related
	if q.Relates() {
		n, err := nesting(ctx, s.cfg.Access.Authorizer, p, configs, f.Now)
		if err == nil {
			n.Releases = releases
			related, err = q.Nest(dbctx, aql.AQLSource(st.Builds(), st.Items()), n, hits)
		}
		if err != nil {
			httpkit.WriteErr(w, r, s.aqlFailure(ctx, dbctx.Err(), timeout, "aql related rows", err))
			return
		}
	}
	res := q.Response(hits).WithRelated(related)
	if found.Trimmed {
		res.Notification = aqlTrimmed
	}
	writeAQL(w, r, res)
}

// aqlTimeout is how long a query's database work may run, zero for no
// limit: the configured timeout, or the streamed one for a stream: true
// request, as Artifactory's artifactory.aql.query.timeout.seconds and
// artifactory.aql.streamed.query.timeout do (aql-performance). Its
// deadline cancels the statement in the database through the context. It
// covers the reads only: an action's deletes and updates, once started,
// run to the end rather than stop half done.
func (s ArtifactoryAPI) aqlTimeout(r *http.Request) time.Duration {
	if stream, _ := strconv.ParseBool(r.Header.Get("stream")); stream {
		return s.cfg.AQL.StreamTimeout
	}
	return s.cfg.AQL.Timeout
}

// aqlFailure is the answer to a query that failed while it read: 408 when
// its timeout cancelled it, which deadline, the reads' context's error,
// says, 400 for an include that reaches too many related rows, and
// otherwise the internal error op names. A client that went away has
// cancelled ctx, the request's context, which tells it from the timeout.
func (s ArtifactoryAPI) aqlFailure(
	ctx context.Context,
	deadline error,
	timeout time.Duration,
	op string,
	err error,
) error {
	switch {
	case timeout > 0 && errors.Is(deadline, context.DeadlineExceeded) && ctx.Err() == nil:
		return apierror.New(http.StatusRequestTimeout, fmt.Sprintf(
			"The AQL query exceeded its timeout of %s seconds and was cancelled",
			strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)))
	case errors.Is(err, aql.ErrInvalid):
		return apierror.New(http.StatusBadRequest, err.Error())
	}
	return s.InternalError(ctx, op, err)
}

// findFailure is the answer to a find that failed (search.AQLFind): 400
// with the restriction's text for a field a non-admin may not use, the
// search's failure as aqlFailure answers it, and otherwise the internal
// error its step names.
func (s ArtifactoryAPI) findFailure(
	ctx context.Context,
	deadline error,
	timeout time.Duration,
	err error,
) error {
	if errors.Is(err, aql.ErrRestricted) {
		return apierror.New(http.StatusBadRequest, err.Error())
	}
	op := search.OpAQLSearch
	if fe := (*search.AQLFindError)(nil); errors.As(err, &fe) {
		op, err = fe.Op, fe.Err
	}
	if op == search.OpAQLSearch {
		return s.aqlFailure(ctx, deadline, timeout, op, err)
	}
	return s.InternalError(ctx, op, err)
}

// nesting is how the rows of related domains render for p: everything for
// an administrator but the items of a Withheld repository, which the decider
// lets no one read, and for anyone else the items they may read that their
// repository's patterns accept and the runs they may read, as the found
// rows are filtered.
func nesting(
	ctx context.Context,
	az accessapi.Authorizer,
	p kernel.Principal,
	configs map[string]repo.Config,
	now time.Time,
) (aql.Nesting, error) {
	n := aql.Nesting{Now: now}
	if p.Admin {
		withheld := map[string]bool{}
		for key, c := range configs {
			if c.Withheld {
				withheld[key] = true
			}
		}
		if len(withheld) > 0 {
			n.ItemVisible = func(it model.Item) bool { return !withheld[it.RepoKey] }
		}
		return n, nil
	}
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, az, p, d)
	if err != nil {
		return n, err
	}
	n.ItemVisible = func(it model.Item) bool {
		return len(readableRows(acc, configs, []aql.Hit{{Item: it}}, 0)) == 1
	}
	n.RunVisible = func(b model.Build) bool { return readsRun(acc, b) }
	return n, nil
}

// scanFactor is the request's scan-factor header when it is an integer above
// 1, which is when Artifactory honours it, and otherwise the configured one.
func scanFactor(r *http.Request, configured int) int {
	if n, err := strconv.Atoi(r.Header.Get("scan-factor")); err == nil && n > 1 {
		return n
	}
	return configured
}

// writeAQL writes the response indented, as Artifactory does, or minified
// for ?compact=true. A stream: true header changes only the timeout
// (aqlDeadline): Artifactory's streaming changes how it reads the
// database, not what it answers.
func writeAQL(w http.ResponseWriter, r *http.Request, res aql.Response) {
	writeAQLBytes(w, renderAQL(r, res))
}

func renderAQL(r *http.Request, res aql.Response) []byte {
	// The response renders valid JSON by hand, so neither step can fail.
	b, _ := json.Marshal(res)
	if compact, _ := strconv.ParseBool(r.URL.Query().Get("compact")); !compact {
		var out bytes.Buffer
		_ = json.Indent(&out, b, "", "  ")
		b = out.Bytes()
	}
	return b
}

func writeAQLBytes(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// readable keeps the rows p may read, by repository and path, that the
// repository's include and exclude patterns accept. The filter runs after
// offset and limit, so a page can come back short unless the scan factor
// reads ahead.
func readable(
	ctx context.Context,
	az accessapi.Authorizer,
	p kernel.Principal,
	configs map[string]repo.Config,
	hits []aql.Hit,
) ([]aql.Hit, error) {
	d, _ := accessapi.DeciderFrom(ctx)
	acc, err := itemkit.AccessFor(ctx, az, p, d)
	if err != nil {
		return nil, err
	}
	return readableRows(acc, configs, hits, 0), nil
}

// readableRows keeps the hits a may read, and also act on with want when it
// names any, that their repository's include and exclude patterns accept
// (search.ReadableHits, which the find path applies too).
func readableRows(
	a itemkit.Access,
	configs map[string]repo.Config,
	hits []aql.Hit,
	want accessapi.Actions,
) []aql.Hit {
	return search.ReadableHits(a.Decider, configs, hits, want)
}

// virtualRepos fills each hit with the virtual repositories, sorted, whose
// members include its repository, directly or through nested virtual
// repositories (virtual.Walk). A cached item counts under its remote, which
// is the key a virtual repository lists.
func virtualRepos(ctx context.Context, configs map[string]repo.Config, hits []aql.Hit) {
	in := map[string][]string{}
	for _, c := range configs {
		if c.Class != repo.Virtual {
			continue
		}
		reached := map[string]bool{}
		// virtual.Configs fails no read, and the visit fails nothing.
		_ = virtual.Walk(
			ctx,
			virtual.Configs(configs),
			c,
			func(_ []repo.Config, m repo.Config) error {
				if m.Class != repo.Virtual && !reached[m.Key] {
					reached[m.Key] = true
					in[m.Key] = append(in[m.Key], c.Key)
				}
				return nil
			},
		)
	}
	for _, keys := range in {
		slices.Sort(keys)
	}
	for n := range hits {
		hits[n].VirtualRepos = in[hits[n].Item.RepoKey]
	}
}

func (s ArtifactoryAPI) dispatchAlternateAQL(
	w http.ResponseWriter,
	r *http.Request,
	st Store,
	p kernel.Principal,
	q *aql.Query,
) bool {
	if q.Transitive {
		if q.ReachesReleases() {
			// A remote's upstream holds no release row of this instance's,
			// so a transitive query keeps the refusal it had.
			httpkit.WriteErr(w, r, apierror.New(http.StatusBadRequest, search.AQLMessage(q.ReleasePathError())))
			return true
		}
		s.searchTransitiveAQL(w, r, st, p, q)
		return true
	}
	switch {
	case q.Domain.Releases():
		s.searchReleasesAQL(w, r, st, p, q)
		return true
	case q.Domain != aql.DomainItems:
		s.searchBuildsAQL(w, r, st, p, q)
		return true
	}
	return false
}
