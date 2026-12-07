package api

import (
	"context"
	"slices"
)

// Chain is the keys of the workers whose executions led to a request, the
// outermost first. A worker's platformHttp request carries the chain with
// the worker's own key last, so the engine (EXE-01) can refuse to run a
// worker already on it and bound the nesting at Limits.MaxCallDepth.
type Chain []string

// Contains reports whether key is on the chain.
func (c Chain) Contains(key string) bool { return slices.Contains(c, key) }

// chainKey is the context key of a request's Chain.
type chainKey struct{}

// WithChain returns ctx carrying c. The chain is copied, so a caller that
// appends to its own slice later does not change what ctx carries.
func WithChain(ctx context.Context, c Chain) context.Context {
	return context.WithValue(ctx, chainKey{}, slices.Clone(c))
}

// ChainFrom returns the chain ctx carries, nil for a request no worker
// made. The result is a copy.
func ChainFrom(ctx context.Context) Chain {
	c, _ := ctx.Value(chainKey{}).(Chain)
	return slices.Clone(c)
}
