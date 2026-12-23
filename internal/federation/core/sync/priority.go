package sync

import "context"

// ComposePriority is the engine's dispatch order over each kind's own
// (KindOf): a stream of a kind without one ranks 0. Nil when no kind has
// one, as the engine then gives every stream the same.
func ComposePriority(byKind map[string]func(context.Context, string) int) func(context.Context, string) int {
	if len(byKind) == 0 {
		return nil
	}
	return func(ctx context.Context, stream string) int {
		if p := byKind[KindOf(stream)]; p != nil {
			return p(ctx, stream)
		}
		return 0
	}
}
