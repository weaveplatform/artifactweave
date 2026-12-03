package distribution

import (
	"context"
	"errors"
	"testing"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The edge's events: received once a distribution is placed, however its
// entries are redelivered; then a remote delete's delete_started when its
// delete entry is staged, once, and delete_completed. Each names the
// version, the tracker and the source, and holds no secret material.
func TestUnitReceiveEventsCycle(t *testing.T) {
	g := newRig(t, "libs")
	j := newJob(art("libs", "a.bin", "a"))
	g.send(t, j)
	wantTopics(t, g.r.Store)
	g.run(t, false)
	g.send(t, j) // a finished job's redelivered entries change nothing
	g.run(t, false)
	events := wantTopics(t, g.r.Store, releasesapi.ArtifactoryBundleReceived)
	received := payload[releasesapi.ArtifactoryBundleEvent](t, events[0])
	if events[0].Key != "distribution:7:"+origin || received.TrackerID != 7 || received.Source != origin ||
		received.Bundle != (releasesapi.EventBundle{Name: "app", Version: "1.0"}) || received.Error != "" || !received.Actor.System {
		t.Fatalf("received %+v: %+v", events[0], received)
	}

	del := entry(t, releasesapi.EntryDelete, releasesapi.DeleteEntry{V: releasesapi.PayloadVersion, TrackerID: 8, Name: "app", Version: "1.0"})
	if err := g.r.Apply(t.Context(), origin, "distribution:8:jfrt@edge", del, true); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Apply(t.Context(), origin, "distribution:8:jfrt@edge", del, true); err != nil {
		t.Fatal(err)
	}
	complete := entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: releasesapi.PayloadVersion})
	if err := g.r.Apply(t.Context(), origin, "distribution:8:jfrt@edge", complete, true); err != nil {
		t.Fatal(err)
	}
	g.run(t, false)
	events = wantTopics(t, g.r.Store, releasesapi.ArtifactoryBundleReceived,
		releasesapi.ArtifactoryBundleDeleteStarted, releasesapi.ArtifactoryBundleDeleteCompleted)
	for _, e := range events[1:] {
		if p := payload[releasesapi.ArtifactoryBundleEvent](t, e); p.TrackerID != 8 || p.Bundle.Name != "app" || p.Error != "" {
			t.Fatalf("%s %+v", e.Topic, p)
		}
	}
	noSecrets(t, events, sign("trusted", j.manifest()), "h.p.s")
}

// A tampered manifest, an abort and a refused delete: the failed
// distribution has no edge event, the delete's delete_failed names the
// general error, and a completion whose write fails stages nothing.
func TestUnitReceiveEventsFailures(t *testing.T) {
	t.Run("tampered", func(t *testing.T) {
		g := newRig(t, "libs")
		j := newJob(art("libs", "a.bin", "a"))
		m := j.manifest()
		m[len(m)-2] ^= 1
		g.apply(t, j.manifestEntry(t, m), true)
		g.apply(t, entry(t, releasesapi.EntryArtifact, j.arts[0]), true)
		g.apply(t, j.completeEntry(t), true)
		g.run(t, false)
		g.wantFailed(t, j, releasesapi.GeneralSignature)
		wantTopics(t, g.r.Store)
	})
	t.Run("aborted", func(t *testing.T) {
		g := newRig(t, "libs")
		j := newJob(art("libs", "a.bin", "a"))
		g.apply(t, j.manifestEntry(t, j.manifest()), true)
		g.apply(t, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: releasesapi.PayloadVersion}), true)
		wantTopics(t, g.r.Store)
	})
	t.Run("delete refused", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleSource, "libs/a.bin")
		g.sendDelete(t, "app", "1.0")
		g.run(t, false)
		events := wantTopics(t, g.r.Store, releasesapi.ArtifactoryBundleDeleteStarted, releasesapi.ArtifactoryBundleDeleteFailed)
		if p := payload[releasesapi.ArtifactoryBundleEvent](t, events[1]); p.Error != "Release bundle app/1.0 was not received from a source" {
			t.Fatalf("delete_failed %+v", p)
		}
	})
	t.Run("delete aborted", func(t *testing.T) {
		g := newRig(t, "libs")
		g.hold(t, "app", "1.0", model.BundleReceived, "libs/a.bin")
		g.apply(t, entry(t, releasesapi.EntryDelete, releasesapi.DeleteEntry{
			V: releasesapi.PayloadVersion, TrackerID: 7, Name: "app", Version: "1.0",
		}), true)
		g.apply(t, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: releasesapi.PayloadVersion}), true)
		events := wantTopics(t, g.r.Store, releasesapi.ArtifactoryBundleDeleteStarted, releasesapi.ArtifactoryBundleDeleteFailed)
		if p := payload[releasesapi.ArtifactoryBundleEvent](t, events[1]); p.Error != releasesapi.GeneralAborted {
			t.Fatalf("delete_failed %+v", p)
		}
	})
	t.Run("rolled back", func(t *testing.T) {
		g := newRig(t, "libs")
		j := newJob(art("libs", "a.bin", "a"))
		g.send(t, j)
		g.r.Transport = appendFails{}
		items := g.work.take(t)
		for _, it := range items {
			if err := g.r.Run(t.Context(), it); err == nil {
				t.Fatal("a completion whose status was not appended committed")
			}
		}
		wantTopics(t, g.r.Store)
	})
}

// appendFails is a transport whose appends fail.
type appendFails struct {
	releasesapi.DistributionTransport
}

func (appendFails) Append(context.Context, string, releasesapi.Entry) error {
	return errors.New("append failed")
}
