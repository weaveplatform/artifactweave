package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// BundleQuery resolves a release bundle query, an AQL items.find text, into
// the files it selects, as the caller in the context, through AQLFind: the
// same parser, restrictions, repositories and read filter as POST
// /api/search/aql, so a bundle holds only what its author can read there
// (decision 0023, "Bundles").
type BundleQuery struct {
	// Store is what the query reads. Files writes nothing, so it may run
	// inside a read the caller already holds.
	Store Store
	// Authorizer evaluates a caller whose context carries no decider.
	Authorizer accessapi.Authorizer
	// MaxResults is the AQL cap; zero means none. A query that selects
	// more rows fails rather than being trimmed.
	MaxResults int
	// ScanFactor is the configured non-administrator scan factor.
	ScanFactor int
	// Timeout bounds the query's reads; zero means none.
	Timeout time.Duration
}

// Files parses text and returns the files it selects that the caller may
// read, with every property, by repository and then path. Folders are
// dropped. The caller is ctx's principal; an anonymous or missing one is
// kernel.ErrForbidden. A query that is not a plain items.find, that does
// not parse, that a non-administrator may not run, or that selects more than
// MaxResults rows is an error wrapping kernel.ErrInvalid whose text is the
// client's message. A query the timeout cancels is an error wrapping
// context.DeadlineExceeded.
func (b BundleQuery) Files(ctx context.Context, text string) ([]aql.Hit, error) {
	files, _, err := b.find(ctx, text)
	return files, err
}

// find is Files with the repositories the query was resolved against, by
// key.
func (b BundleQuery) find(ctx context.Context, text string) ([]aql.Hit, map[string]repo.Config, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok || p.Anonymous {
		return nil, nil, fmt.Errorf("release bundle queries need an authenticated user: %w", kernel.ErrForbidden)
	}
	q, err := aql.Parse(text)
	if err != nil {
		return nil, nil, invalid(AQLMessage(err), err)
	}
	if err := bundleForm(q); err != nil {
		return nil, nil, err
	}
	f := AQLFind{
		Store: b.Store, Principal: p, Authorizer: b.Authorizer,
		MaxResults: b.MaxResults, ScanFactor: b.ScanFactor,
		Now: time.Now().UTC(), Properties: true,
	}
	configs, err := f.Scope(ctx, q)
	if err != nil {
		if errors.Is(err, aql.ErrRestricted) {
			return nil, nil, invalid(err.Error(), err)
		}
		return nil, nil, err
	}
	reads := ctx
	if b.Timeout > 0 {
		var cancel context.CancelFunc
		reads, cancel = context.WithTimeout(ctx, b.Timeout)
		defer cancel()
	}
	found, err := f.Find(ctx, reads, q, configs)
	if err != nil {
		// The store's error for a cancelled statement is the driver's, which
		// need not wrap the context's, so the deadline is read from reads.
		if b.Timeout > 0 && errors.Is(reads.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, nil, fmt.Errorf("the query exceeded its timeout of %s seconds: %w",
				strconv.FormatFloat(b.Timeout.Seconds(), 'f', -1, 64), context.DeadlineExceeded)
		}
		return nil, nil, err
	}
	if found.Trimmed {
		// A bundle must be exactly what its query selects, so the cap that
		// the endpoint answers with a trimmed range refuses here.
		return nil, nil, invalid(fmt.Sprintf("the query selects more than %d items", b.MaxResults), nil)
	}
	files := slices.DeleteFunc(found.Hits, func(h aql.Hit) bool { return h.Item.Folder })
	slices.SortFunc(files, func(x, y aql.Hit) int {
		return cmp.Or(
			cmp.Compare(x.Item.ReportedRepoKey(), y.Item.ReportedRepoKey()),
			cmp.Compare(x.Item.FullPath(), y.Item.FullPath()),
		)
	})
	return files, found.Configs, nil
}

// bundleForm refuses what a bundle query cannot be: another domain, an
// action, a transitive search of remote upstreams or an include of another
// domain's fields. Criteria that reach other domains only select items,
// which stays allowed, except criteria on the release domains: a bundle's
// query reads no release rows, so it keeps the parse error it had before
// items queries reached them, checked first as Parse checked it.
func bundleForm(q *aql.Query) error {
	switch {
	case q.ReachesReleases():
		err := q.ReleasePathError()
		return invalid(AQLMessage(err), err)
	case q.Domain != aql.DomainItems:
		return invalid(fmt.Sprintf("release bundle queries must be items.find queries, not %s.find", q.Domain), nil)
	case q.Action != aql.Find:
		return invalid(fmt.Sprintf("release bundle queries must be items.find queries, not %s", q.Action), nil)
	case q.Transitive:
		return invalid("release bundle queries cannot be transitive", nil)
	case q.Relates():
		return invalid("release bundle queries cannot include fields of other domains", nil)
	}
	return nil
}

// AQLMessage is the client-facing text of a parse error. The length
// error's text is Artifactory's own, naming the limit; the others carry
// the parser's position.
func AQLMessage(err error) string {
	if errors.Is(err, aql.ErrTooLong) {
		return aql.ErrTooLong.Error()
	}
	return err.Error()
}

// invalidQuery is a refused query: its text is the message alone, as the
// AQL endpoint's 400 shows it, and it wraps kernel.ErrInvalid and the cause.
type invalidQuery struct {
	msg   string
	cause error
}

func invalid(msg string, cause error) error { return &invalidQuery{msg: msg, cause: cause} }

func (e *invalidQuery) Error() string { return e.msg }

func (e *invalidQuery) Unwrap() []error {
	if e.cause == nil {
		return []error{kernel.ErrInvalid}
	}
	return []error{kernel.ErrInvalid, e.cause}
}
