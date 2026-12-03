package events_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The keys are readable up to the outbox's bound and a digest past it.
func TestUnitKeys(t *testing.T) {
	if got := events.BundleKey("app", "1.0"); got != "release_bundle:app:1.0" {
		t.Fatalf("bundle key %q", got)
	}
	if got := events.TrackerKey(42, ""); got != "distribution:42" {
		t.Fatalf("tracker key %q", got)
	}
	if got := events.TrackerKey(42, "jfrt@edge"); got != "distribution:42:jfrt@edge" {
		t.Fatalf("job key %q", got)
	}
	long := events.BundleKey(strings.Repeat("n", 1100), "1")
	if len(long) != 64 || long == events.BundleKey(strings.Repeat("n", 1101), "1") {
		t.Fatalf("long key %q", long)
	}
}

// The actor is the principal in ctx, else the name given, else the
// system; at is kept in UTC.
func TestUnitMetadata(t *testing.T) {
	at := time.Date(2026, 12, 3, 11, 0, 0, 0, time.FixedZone("x", 3600))
	ctx := t.Context()
	if m := events.Metadata(ctx, "", at); !m.Actor.System || m.Version != releasesapi.EventVersion || m.At.Location() != time.UTC {
		t.Fatalf("system %+v", m)
	}
	if m := events.Metadata(ctx, "alice", at); m.Actor != (outbox.Actor{Name: "alice"}) {
		t.Fatalf("named %+v", m)
	}
	user := kernel.WithPrincipal(ctx, kernel.Principal{Name: "bob"})
	if m := events.Metadata(user, "alice", at); m.Actor != (outbox.Actor{Name: "bob"}) {
		t.Fatalf("principal %+v", m)
	}
}

// Emit refuses outside a transaction and stages nothing; inside one the
// event commits with it.
func TestUnitEmit(t *testing.T) {
	s := relinmem.New(memtx.New())
	ctx := context.Background()
	b := model.ReleaseBundle{Name: "app", Version: "1"}
	at := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	if err := events.EmitBundle(ctx, s, releasesapi.ReleaseBundleSigned, b, at); !errors.Is(err, tx.ErrBeforeCommit) {
		t.Fatalf("outside a transaction = %v", err)
	}
	if err := events.Emit(ctx, s, releasesapi.ReleaseBundleSigned, "k", at, func() {}); err == nil {
		t.Fatal("an unencodable payload was staged")
	}
	if err := s.Tx(ctx, func(ctx context.Context) error {
		return events.EmitBundle(ctx, s, releasesapi.ReleaseBundleSigned, b, at)
	}); err != nil {
		t.Fatal(err)
	}
	if got := relstoretest.Topics(t, s); len(got) != 1 || got[0] != releasesapi.ReleaseBundleSigned {
		t.Fatalf("events %v", got)
	}
}
