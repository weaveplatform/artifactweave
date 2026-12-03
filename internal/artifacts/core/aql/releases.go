package aql

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// The releases and release_artifacts domains (aql-entities-fields-reference,
// "Release Domain Fields") are read from the releases module through a
// releasesapi.BundleReader and evaluated here, over a Corpus, as
// SelectBuilds evaluates builds: a release bundle's rows live in the
// releases module's tables, which the item store's SQL may not join, and an
// instance holds few enough versions that reading them all is cheap.
// LoadReleases reads what a query needs, SelectReleases filters, sorts and
// windows it, and NestReleases folds in the rows its include names.

// releaseItemBatch is how many release artifact paths one item search
// looks up, so a query that reaches the items of a large bundle makes a few
// searches rather than one per artifact or one too large for a statement.
const releaseItemBatch = 200

// releaseRec is one version a release query reads, with its artifacts
// when the query reaches them.
type releaseRec struct {
	releasesapi.ReleaseRow
	artifacts []releasesapi.ReleaseArtifactRow
}

// artifactRows are the rows of rec's artifacts.
func (rec *releaseRec) artifactRows() []*row {
	out := make([]*row, len(rec.artifacts))
	for i := range rec.artifacts {
		out[i] = &row{rel: relReleaseArtifact, release: rec, art: i}
	}
	return out
}

func releaseText(rec *releaseRec, f string) string {
	switch f {
	case "name":
		return rec.Name
	case "version":
		return rec.Version
	case "status":
		return rec.Status
	case "signature":
		return rec.Signature
	case "type":
		return rec.Type
	case "storing_repo":
		return rec.StoringRepo
	}
	return rec.SourceServiceID
}

// itemAt is the <repo>/<path> a release artifact names it by. A cached
// item is no release artifact's: release artifacts are in local and
// releasebundles repositories.
func itemAt(it model.Item) (string, bool) {
	if it.Cached || it.IsRoot() {
		return "", false
	}
	return it.RepoKey + "/" + it.FullPath(), true
}

// ReleaseHit is one row a releases or release_artifacts query found.
type ReleaseHit struct{ r *row }

// Name is the name of the release bundle version the hit is, or belongs to.
func (h ReleaseHit) Name() string { return h.r.release.Name }

// Version is the version the hit is, or belongs to.
func (h ReleaseHit) Version() string { return h.r.release.Version }

// Path is a release artifact hit's path, "" for a version.
func (h ReleaseHit) Path() string {
	if h.r.rel != relReleaseArtifact {
		return ""
	}
	return h.r.release.artifacts[h.r.art].Path
}

// reachesRel reports whether q's criteria or include reach domain r.
func (q *Query) reachesRel(r rel) bool {
	primary := q.Domain.rel()
	// Parse gathers the criteria that name paths into a Joined, which
	// newPlan does not enter: eval plans it on its own.
	var crit And
	if root, ok := q.Criteria.(And); ok {
		for _, n := range root {
			if j, ok := n.(*Joined); ok {
				crit = append(crit, j.Criteria...)
			}
		}
	}
	p := newPlan(primary, crit, includeTree(primary, q.related).paths()...)
	return slices.ContainsFunc(p.nodes, func(n planNode) bool { return n.rel == r })
}

// LoadReleases reads the corpus a releases or release_artifacts query runs
// over, or that an items query reaching them binds (BindReleases): every version rd holds, read in windows of kernel.MaxLimit; each
// version's artifacts when the query finds them or reaches them; and the
// items at their paths, through items, when the query reaches those, with
// their properties and statistics as Nest loads a related item's. A version
// deleted between its listing and the read of its artifacts is left out.
// The result cap applies to the rows SelectReleases returns, not to what
// is read: capping the read would filter a truncated corpus.
func (q *Query) LoadReleases(ctx context.Context, rd releasesapi.BundleReader, items ItemSearch) (*Corpus, error) {
	needArtifacts := q.Domain == DomainReleaseArtifacts || q.reachesRel(relReleaseArtifact)
	c := &Corpus{}
	for after := ""; ; {
		page, next, err := rd.Releases(ctx, after, kernel.MaxLimit)
		if err != nil {
			return nil, fmt.Errorf("aql: read release bundles: %w", err)
		}
		for _, r := range page {
			rec := &releaseRec{ReleaseRow: r}
			if needArtifacts {
				arts, err := rd.ReleaseArtifacts(ctx, r.Name, r.Version)
				switch {
				case errors.Is(err, kernel.ErrNotFound):
					continue
				case err != nil:
					return nil, fmt.Errorf("aql: read release bundle %s/%s artifacts: %w", r.Name, r.Version, err)
				}
				rec.artifacts = arts
			}
			c.releases = append(c.releases, rec)
		}
		if next == "" {
			break
		}
		after = next
	}
	// An items query has its items already; only a release query reads
	// the items its rows reach.
	if q.Domain.Releases() && q.reachesRel(relItem) {
		hits, err := releaseItems(ctx, items, c.releases)
		if err != nil {
			return nil, err
		}
		c.Items = hits
	}
	return c, nil
}

// releaseItems searches the items at the release artifacts' paths, in
// batches, by ID.
func releaseItems(ctx context.Context, items ItemSearch, recs []*releaseRec) ([]Hit, error) {
	seen := map[string]bool{}
	var want Or
	var out []Hit
	flush := func() error {
		if len(want) == 0 {
			return nil
		}
		hits, err := items.Search(ctx, &Query{Criteria: want, Include: []string{"property", "stat"}}, Options{})
		if err != nil {
			return fmt.Errorf("aql: find release artifacts' items: %w", err)
		}
		out, want = append(out, hits...), nil
		return nil
	}
	for _, rec := range recs {
		for _, a := range rec.artifacts {
			if seen[a.Path] {
				continue
			}
			seen[a.Path] = true
			repoKey, rest, _ := strings.Cut(a.Path, "/")
			parent, name, _, err := kernel.SplitItemPath(rest)
			if err != nil || repoKey == "" {
				// No item can be at a path that names none.
				continue
			}
			want = append(want, And{
				&FieldCriterion{Field: FieldRepo, Op: OpEq, Text: repoKey},
				&FieldCriterion{Field: FieldPath, Op: OpEq, Text: parent},
				&FieldCriterion{Field: FieldName, Op: OpEq, Text: name},
			})
			if len(want) == releaseItemBatch {
				if err := flush(); err != nil {
					return nil, err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Hit) int { return cmp.Compare(a.Item.ID, b.Item.ID) })
	return slices.CompactFunc(out, func(a, b Hit) bool { return a.Item.ID == b.Item.ID }), nil
}

// SelectReleases runs a releases or release_artifacts query over c, as
// SelectBuilds runs a builds query: filter, sort, then offset and limit.
// Without a sort, and within equal sort keys, versions order by created,
// name and version, and a version's artifacts by path, as rows carry no id
// to order by.
func SelectReleases(q *Query, o Options, c *Corpus) []ReleaseHit {
	e := env{c: c, now: o.now()}
	var out []ReleaseHit
	for _, rec := range c.releases {
		found := []*row{{rel: relRelease, release: rec}}
		if q.Domain == DomainReleaseArtifacts {
			found = rec.artifactRows()
		}
		for _, r := range found {
			e.self = r
			if q.Criteria == nil || e.eval(q.Criteria) {
				out = append(out, ReleaseHit{r: r})
			}
		}
	}
	slices.SortFunc(out, func(a, b ReleaseHit) int {
		if c := q.compareSorted(a.r, b.r); c != 0 {
			return c
		}
		ra, rb := a.r.release, b.r.release
		return cmp.Or(
			ra.Created.Compare(rb.Created), strings.Compare(ra.Name, rb.Name),
			strings.Compare(ra.Version, rb.Version), cmp.Compare(a.r.art, b.r.art),
		)
	})
	return window(q, o, out)
}

// NestReleases is Nest for the hits of a releases or release_artifacts
// query, over the corpus LoadReleases read for it, which already holds
// every row the include reaches.
func (q *Query) NestReleases(ctx context.Context, c *Corpus, opt Nesting, hits []ReleaseHit) (Related, error) {
	if !q.Relates() {
		return Related{}, nil
	}
	x := q.nester(ctx, c, opt)
	x.c = c
	found := make([]*row, len(hits))
	for i, h := range hits {
		found[i] = h.r
	}
	holders, err := x.run(found)
	return Related{holders: holders}, err
}

// ReleaseResponse builds the body for hits, which SelectReleases returned
// for a releases or release_artifacts query.
func (q *Query) ReleaseResponse(hits []ReleaseHit) Response {
	fields := q.Fields()
	rows := make([]Row, len(hits))
	for i, h := range hits {
		rows[i] = Row{fields: fields, found: h.r}
	}
	return Response{
		Rows: rows, Start: q.Offset, Total: len(rows), Limit: q.Limit, HasLimit: q.HasLimit,
	}
}
