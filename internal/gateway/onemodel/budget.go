package onemodel

import (
	"context"
	"fmt"
	"sync/atomic"
)

// maxReads is the most reads one request may make: searches, counts, reads
// by id or of many subjects at once, and those of a release bundle version,
// its files and its builds. The limit on selections does not bound them:
// each of a page's 100 records resolves every evidenceConnection selected
// below it, and each search checks permissions record by record. It admits
// what a client has a use for, a full page with its total and with each
// subject's evidence and total: 202.
//
// A search returns at most perRead records. So that a read means as much
// where the evidence of many files is read together, that read costs one for
// every started perRead records it returns, and the records a request's
// pages then answer from it cost one for every started perRead of them, all
// pages taken together. One request is answered 25,000 records at most.
//
// jf's query for a release bundle version is far below it. Of a version with
// 100 files that have one evidence each and five builds it costs 11: the
// version, its evidence, one group of files with hasEvidence, the evidence
// of the page's files, the 100 records answered from that, the builds and
// the evidence of each of the five. With the predicates it costs 12, one
// more for each 100 records about the files. Each further 100 records cost
// three, or four with the predicates, and each further 100 files without
// evidence one.
const maxReads = 250

// perRead is how many records one read stands for: a search's full page.
const perRead = maxFirst

// budget is what one request has used. Resolvers run in parallel.
type budget struct {
	reads atomic.Int64
	// answered are the records the request's pages took from what was read
	// together.
	answered atomic.Int64
	// loading has room for the one load of many files' evidence that may
	// run. What a load costs is known only when it has ended, so loads that
	// ran in parallel would each hold all their records before any of them
	// was counted; one after the other, each sees what the earlier ones
	// cost. It is a channel and not a sync.Mutex so that a waiter leaves
	// when its request ends.
	loading chan struct{}
}

type budgetKey struct{}

// withBudget gives the request behind ctx its reads. The schema is shared
// by every request, so the count is the context's and not a resolver's.
func withBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, budgetKey{}, &budget{loading: make(chan struct{}, 1)})
}

// spend takes one read from the request's budget, or refuses.
func spend(ctx context.Context) error { return spendReads(ctx, 1) }

func spendReads(ctx context.Context, n int64) error {
	if b, ok := ctx.Value(budgetKey{}).(*budget); ok && n > 0 && b.reads.Add(n) > maxReads {
		return overBudget()
	}
	return nil
}

// unspent refuses when no read is left, and takes none.
func unspent(ctx context.Context) error {
	if b, ok := ctx.Value(budgetKey{}).(*budget); ok && b.reads.Load() >= maxReads {
		return overBudget()
	}
	return nil
}

// loadAlone waits until no other load of the request runs, and returns what
// ends this one. The holder reads the store and waits for no resolver.
func loadAlone(ctx context.Context) (done func(), err error) {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return func() {}, nil
	}
	select {
	case b.loading <- struct{}{}:
		return func() { <-b.loading }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait to read evidence: %w", ctx.Err())
	}
}

// spendLoaded takes what a read of n records costs beyond the one read that
// was taken before it was made.
func spendLoaded(ctx context.Context, n int) error { return spendReads(ctx, started(int64(n))-1) }

// spendAnswered takes what n more records answered from those in hand cost.
func spendAnswered(ctx context.Context, n int) error {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return nil
	}
	now := b.answered.Add(int64(n))
	return spendReads(ctx, started(now)-started(now-int64(n)))
}

// started is how many reads n records stand for.
func started(n int64) int64 { return (n + perRead - 1) / perRead }

func overBudget() error {
	return invalid("the query needs more than %d reads of evidence; ask for less at once", maxReads)
}
