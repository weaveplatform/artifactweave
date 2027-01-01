package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// domains are the topic prefixes of the releases module's events.
var domains = []string{
	"release_bundle.", "distribution.", "artifactory_release_bundle.", "destination.",
	"release_bundle_v2.", "release_bundle_v2_promotion.",
}

// errRolledBack is the business failure that rolls the Events case's
// second write back.
var errRolledBack = errors.New("rolled back")

// eventsConsumer is the consumer ModuleEvents reads as. Registering it only
// records a position; nothing here acknowledges or prunes.
const eventsConsumer = "releases-storetest"

// ModuleEvents returns, in stream order, the releases module's events that
// s's module event stream holds: those of its webhook domains.
func ModuleEvents(t *testing.T, s port.Store) []outbox.Event {
	t.Helper()
	ctx := context.Background()
	origin, err := instance.EnsureID(ctx, s)
	storekit.Must(t, err)
	_, err = s.Events().RegisterConsumer(ctx, origin, eventsConsumer)
	storekit.Must(t, err)
	page, _, err := s.Events().Next(ctx, origin, eventsConsumer, kernel.MaxLimit)
	storekit.Must(t, err)
	if len(page) == kernel.MaxLimit {
		// Next does not advance, so a fuller stream would read incomplete.
		t.Fatalf("%d module events or more", kernel.MaxLimit)
	}
	var out []outbox.Event
	for _, e := range page {
		for _, d := range domains {
			if strings.HasPrefix(e.Topic, d) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// Topics is ModuleEvents' topics, in order.
func Topics(t *testing.T, s port.Store) []string {
	t.Helper()
	all := ModuleEvents(t, s)
	out := make([]string, 0, len(all))
	for _, e := range all {
		out = append(out, e.Topic)
	}
	return out
}

func runEvents(t *testing.T, newStore Factory) {
	t.Run("Events", func(t *testing.T) { testEvents(t, newStore(t)) })
}

// testEvents: an event staged in a write's transaction commits with it,
// with its key, time and payload; one staged in a transaction that rolls
// back goes with it; and one staged outside a transaction is refused.
func testEvents(t *testing.T, s port.Store) {
	ctx := context.Background()
	at := storekit.At(1)
	b := model.ReleaseBundle{
		Name: "app", Version: "1", State: model.BundleOpen, Origin: model.BundleSource, ProjectKey: "proj", Created: at,
	}
	created := func(ctx context.Context, b model.ReleaseBundle) error {
		if err := s.Bundles().Create(ctx, b, nil); err != nil {
			return err //nolint:wrapcheck // the test reports it
		}
		return events.EmitBundle(ctx, s, releasesapi.ReleaseBundleCreated, b, b.Created) //nolint:wrapcheck // as above
	}
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error { return created(ctx, b) }))
	rollback := errRolledBack
	other := b
	other.Version = "2"
	if err := s.Tx(ctx, func(ctx context.Context) error {
		if err := created(ctx, other); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("rolled back write = %v", err)
	}
	if err := events.EmitBundle(ctx, s, releasesapi.ReleaseBundleDeleted, b, at); err == nil {
		t.Fatal("an event staged outside a transaction")
	}

	got := ModuleEvents(t, s)
	if len(got) != 1 {
		t.Fatalf("events %+v, want app/1's created alone", got)
	}
	e := got[0]
	// The stream keeps microseconds, as every stored time does.
	if e.Topic != releasesapi.ReleaseBundleCreated || e.Key != "release_bundle:app:1" ||
		!e.At.Equal(at.Truncate(time.Microsecond)) {
		t.Fatalf("event %+v", e)
	}
	var p releasesapi.BundleEvent
	storekit.Must(t, json.Unmarshal(e.Payload, &p))
	want := releasesapi.EventBundle{Name: "app", Version: "1", ProjectKey: "proj"}
	if p.Bundle != want || p.Version != releasesapi.EventVersion || !p.At.Equal(at) || !p.Actor.System {
		t.Fatalf("payload %+v", p)
	}
	if _, err := s.Bundles().Get(ctx, "app", "2"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the rolled back version: %v", err)
	}
}
