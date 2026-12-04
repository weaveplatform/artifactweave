package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestUnitColdMirrorRepairFence(t *testing.T) {
	ctx := t.Context()
	s := inmem.New()
	run := guardColdRepair(s.ColdBlobs(), s.Leases())
	sha := strings.Repeat("1", 64)
	calls := 0
	repair := func(context.Context) error { calls++; return nil }

	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "unpublished bytes defer repair", 0, calls)
	_ = storekit.Get[blob.Blob](t)(s.ColdBlobs().Ref(ctx, blob.Blob{
		Checksums: kernel.Checksums{SHA256: sha}, Size: 42, Created: time.Now(),
	}, 1))
	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "live cold bytes can repair", 1, calls)

	transfers := cold.Transfers{Leases: s.Leases()}
	storekit.Must(t, transfers.With(ctx, sha, func(ctx context.Context) error {
		return run(ctx, sha, repair)
	}))
	storekit.Same(t, "active transfer defers repair", 1, calls)

	row := storekit.Get[blob.Blob](t)(s.ColdBlobs().Unref(ctx, sha, 1))
	_ = storekit.Get[blob.Blob](t)(s.ColdBlobs().MarkDeleting(ctx, row, time.Now()))
	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "purge owns pending deletion", 1, calls)
}
