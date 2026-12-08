package events

import "context"

type serverWriteKey struct{}

// WithServerWrite marks a write the server makes on its own behalf inside
// another operation: a build-info document a build publish stores, a
// replication's apply, a virtual registry's import of a member's layer,
// and the system deletions and moves HOOK-04 exempts (trash and cleanup
// removals, cache maintenance, a move's removal of its sources). The item
// gates (HOOK-03, HOOK-04) do not run for it: the operation that caused
// it has its own action (BEFORE_BUILD_INFO_SAVE, BEFORE_MOVE, or none),
// and these writes often run inside that operation's transaction, where
// no worker may run (baseline rule 13). Like the other markers it is set only by
// internal paths, and it hides nothing from the feed or the events.
func WithServerWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, serverWriteKey{}, true)
}

// IsServerWrite reports whether ctx carries WithServerWrite's marker.
func IsServerWrite(ctx context.Context) bool {
	marked, _ := ctx.Value(serverWriteKey{}).(bool)
	return marked
}
