package onemodel

import (
	"context"
	"sync/atomic"
)

// maxReads is the most searches, counts and reads by id one request may
// make. The limit on selections does not bound them: each of a page's 100
// records resolves every evidenceConnection selected below it, so a few
// hundred selections could ask for ten thousand searches, each of which
// checks permissions record by record. It admits what a client has a use
// for, a full page with its total and with each subject's evidence and
// total: 202.
const maxReads = 250

type budgetKey struct{}

// withBudget gives the request behind ctx its reads. The schema is shared
// by every request, so the count is the context's and not a resolver's.
func withBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, budgetKey{}, new(atomic.Int32))
}

// spend takes one read from the request's budget, or refuses. Resolvers
// run in parallel.
func spend(ctx context.Context) error {
	if spent, ok := ctx.Value(budgetKey{}).(*atomic.Int32); ok && spent.Add(1) > maxReads {
		return invalid("the query needs more than %d reads of evidence; ask for less at once", maxReads)
	}
	return nil
}
