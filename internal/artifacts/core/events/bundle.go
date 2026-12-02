package events

import "context"

type bundleWriteKey struct{}

// WithBundleWrite marks a write that release bundle signing or distribution
// places, through artifacts/api.BundleItems. Only that binding sets it, so no
// request header or client route can carry it. Unlike WithRemote it hides
// nothing: the write is an ordinary local change that the item feed, so
// federation, and events report. The releasebundles format admits only
// writes that carry it, and an edge's read-only rule (DIST-02) lets the
// same writes through.
func WithBundleWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, bundleWriteKey{}, true)
}

// IsBundleWrite reports whether ctx carries WithBundleWrite's marker.
func IsBundleWrite(ctx context.Context) bool {
	marked, _ := ctx.Value(bundleWriteKey{}).(bool)
	return marked
}
