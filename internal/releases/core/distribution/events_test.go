package distribution

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func wantTopics(t *testing.T, s port.Store, want ...string) []outbox.Event {
	t.Helper()
	got := relstoretest.ModuleEvents(t, s)
	topics := make([]string, 0, len(got))
	for _, e := range got {
		topics = append(topics, e.Topic)
	}
	if !slices.Equal(topics, want) {
		t.Fatalf("events %v, want %v", topics, want)
	}
	return got
}

func payload[T any](t *testing.T, e outbox.Event) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.Payload, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// noSecrets fails when a payload holds the version's signature, JWS or
// manifest, or armour of any key.
func noSecrets(t *testing.T, events []outbox.Event, secrets ...string) {
	t.Helper()
	for _, e := range events {
		for _, s := range append(secrets, "PGP", "manifest", "passphrase") {
			if strings.Contains(string(e.Payload), s) {
				t.Fatalf("%s payload holds %q: %s", e.Topic, s, e.Payload)
			}
		}
	}
}

// The source's events of a distribute-then-delete cycle, in order: the
// tracker's distribute_started, the edge's destination received and the
// tracker's distribute_completed; then the delete tracker's delete_started
// with each job's destination delete_started, the edge's
// delete_completed, the tracker's delete_completed and, with on_success
// delete, the version's release_bundle deleted. A dry run and a
// redelivered status stage nothing, and no payload holds secret material.
func TestUnitDistributionEventsCycle(t *testing.T) {
	ctx := t.Context()
	g := newDistRig(t)
	b := g.version(t, "app", "1", model.BundleSigned)
	rules := []model.DistributionRule{{SiteName: "edge-lisbon"}}
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: rules, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	wantTopics(t, g.store)

	g.d.Rand = ids(5)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: rules}); err != nil {
		t.Fatal(err)
	}
	done := releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}
	for range 2 { // the second is a redelivery
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:5:jfrt@lisbon", done))
	}
	if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	versions := bundlev1.Service{Store: g.store}
	g.d.RemoveSource = func(ctx context.Context, name, version string) error {
		return versions.Delete(ctx, name, version, false)
	}
	g.d.Rand = ids(9)
	if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{OnSuccess: model.OnSuccessDelete}); err != nil {
		t.Fatal(err)
	}
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", done))
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", done))
	events := wantTopics(t, g.store,
		releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived, releasesapi.DistributionDistributeCompleted,
		releasesapi.DistributionDeleteStarted, releasesapi.DestinationDeleteStarted, releasesapi.DestinationDeleteCompleted,
		releasesapi.DistributionDeleteCompleted, releasesapi.ReleaseBundleDeleted)
	noSecrets(t, events, string(b.Signature), b.ManifestJWS)

	started := payload[releasesapi.DistributionEvent](t, events[0])
	if events[0].Key != "distribution:5" || started.TrackerID != 5 || started.Kind != releasesapi.TrackerDistribute ||
		started.Status != string(model.JobInQueue) || started.Actor.Name != "admin" ||
		started.Bundle != (releasesapi.EventBundle{Name: "app", Version: "1"}) ||
		!slices.Equal(started.Sites, []releasesapi.EventSite{{ServiceID: "jfrt@lisbon", Name: "edge-lisbon"}}) {
		t.Fatalf("started %+v: %+v", events[0], started)
	}
	received := payload[releasesapi.DestinationEvent](t, events[1])
	if events[1].Key != "distribution:5:jfrt@lisbon" || received.TrackerID != 5 || !received.Actor.System ||
		received.Edge != (releasesapi.EventSite{ServiceID: "jfrt@lisbon", Name: "edge-lisbon"}) || received.Error != "" {
		t.Fatalf("received %+v: %+v", events[1], received)
	}
	if c := payload[releasesapi.DistributionEvent](t, events[2]); c.Status != string(model.JobCompleted) || c.TrackerID != 5 {
		t.Fatalf("completed %+v", c)
	}
	if d := payload[releasesapi.DistributionEvent](t, events[3]); d.Kind != releasesapi.TrackerDelete || d.TrackerID != 9 {
		t.Fatalf("delete started %+v", d)
	}
}

// A tracker's final event: distribute_failed when an edge fails it, with
// no destination event for the failed edge; distribute_aborted when an
// abort ends it, its status Failed; delete_failed for a remote delete an
// edge fails or an abort ends, with the edge's destination delete_failed.
func TestUnitDistributionEventsFinal(t *testing.T) {
	ctx := t.Context()
	both := []model.DistributionRule{{CountryCodes: []string{"*"}}}
	t.Run("failed", func(t *testing.T) {
		g := newDistRig(t, 5)
		g.version(t, "app", "1", model.BundleSigned)
		if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: both}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:5:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		must(t, g.d.Received(ctx, "jfrt@paris", "distribution:5:jfrt@paris", releasesapi.StatusEntry{
			V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralSignature,
		}))
		events := wantTopics(t, g.store, releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived,
			releasesapi.DistributionDistributeFailed)
		if f := payload[releasesapi.DistributionEvent](t, events[2]); f.Status != string(model.JobFailed) || len(f.Sites) != 2 {
			t.Fatalf("failed %+v", f)
		}
	})
	t.Run("aborted", func(t *testing.T) {
		g := newDistRig(t, 5)
		g.version(t, "app", "1", model.BundleSigned)
		if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: both}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:5:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		if _, err := g.d.Abort(ctx, admin, "app", "1"); err != nil {
			t.Fatal(err)
		}
		// The aborted edge's later report changes nothing.
		must(t, g.d.Received(ctx, "jfrt@paris", "distribution:5:jfrt@paris", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusFailed}))
		events := wantTopics(t, g.store, releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived,
			releasesapi.DistributionDistributeAborted)
		if a := payload[releasesapi.DistributionEvent](t, events[2]); a.Status != string(model.JobFailed) || a.Actor.Name != "admin" {
			t.Fatalf("aborted %+v", a)
		}
	})
	t.Run("delete failed and aborted", func(t *testing.T) {
		g := newDistRig(t)
		distributed(t, g)
		g.d.Rand = ids(9, 11)
		if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{Rules: both}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", releasesapi.StatusEntry{
			V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralRemoval,
		}))
		if _, err := g.d.Abort(ctx, admin, "app", "1"); err != nil {
			t.Fatal(err)
		}
		events := wantTopics(t, g.store,
			releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived, releasesapi.DistributionDistributeCompleted,
			releasesapi.DistributionDeleteStarted, releasesapi.DestinationDeleteStarted, releasesapi.DestinationDeleteStarted,
			releasesapi.DestinationDeleteFailed, releasesapi.DestinationDeleteFailed, releasesapi.DistributionDeleteFailed)
		lisbon, paris := payload[releasesapi.DestinationEvent](t, events[6]), payload[releasesapi.DestinationEvent](t, events[7])
		if lisbon.Edge.ServiceID != "jfrt@lisbon" || lisbon.Error != releasesapi.GeneralRemoval ||
			paris.Edge.ServiceID != "jfrt@paris" || paris.Error != model.GeneralAborted {
			t.Fatalf("delete failed %+v and %+v", lisbon, paris)
		}
	})
}

// A write that fails stages nothing: a distribution whose stream cannot be
// opened, and a status whose stream cannot be closed, roll back with
// their events.
func TestUnitDistributionEventsRollBack(t *testing.T) {
	ctx := t.Context()
	g := newDistRig(t, 5, 6)
	g.version(t, "app", "1", model.BundleSigned)
	rules := []model.DistributionRule{{SiteName: "edge-lisbon"}}
	g.tr.openErr = errors.New("transport down")
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: rules}); err == nil {
		t.Fatal("a distribution whose stream did not open committed")
	}
	wantTopics(t, g.store)
	g.tr.openErr = nil
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: rules}); err != nil {
		t.Fatal(err)
	}
	closing := &failingClose{recTransport: g.tr, err: kernel.ErrStore}
	g.d.Transport = closing
	done := releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}
	if err := g.d.Received(ctx, "jfrt@lisbon", "distribution:6:jfrt@lisbon", done); err == nil {
		t.Fatal("a status whose stream did not close committed")
	}
	wantTopics(t, g.store, releasesapi.DistributionDistributeStarted)
	closing.err = nil
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:6:jfrt@lisbon", done))
	wantTopics(t, g.store, releasesapi.DistributionDistributeStarted, releasesapi.DestinationReceived,
		releasesapi.DistributionDistributeCompleted)
}

type failingClose struct {
	*recTransport
	err error
}

func (f *failingClose) Close(ctx context.Context, stream string) error {
	if f.err != nil {
		return f.err
	}
	return f.recTransport.Close(ctx, stream)
}
