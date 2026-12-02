package events_test

import (
	"context"
	"testing"

	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
)

// The bundle-write marker is set only by WithBundleWrite, and is apart from
// the federation marker: a marked write is still a local change.
func TestUnitBundleWriteMarker(t *testing.T) {
	ctx := context.Background()
	if artifactevents.IsBundleWrite(ctx) {
		t.Fatal("an unmarked context reads as a bundle write")
	}
	marked := artifactevents.WithBundleWrite(ctx)
	if !artifactevents.IsBundleWrite(marked) {
		t.Fatal("the marker was lost")
	}
	if artifactevents.IsRemote(marked) {
		t.Fatal("a bundle write reads as a federated application")
	}
	if artifactevents.IsBundleWrite(artifactevents.WithRemote(ctx)) {
		t.Fatal("a federated application reads as a bundle write")
	}
}
