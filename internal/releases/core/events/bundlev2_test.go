package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// A v2 event is keyed by its version and carries both the payload's own
// version and the bundle's, who created it and what the change says of it;
// a promotion's carries its own creation time and its stage.
func TestUnitEmitReleaseBundleV2(t *testing.T) {
	s := relinmem.New(memtx.New())
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	k := model.VersionKey{Repository: "proj-release-bundles-v2", Name: "app", Version: "1.0.0"}
	v := model.Version{Key: k, ProjectKey: "proj", CreatedBy: "alice", Created: at.In(time.FixedZone("x", 3600))}
	p := model.Promotion{Key: k, CreatedBy: "bob", Created: at.Add(time.Minute), Stage: "DEV"}
	change := events.VersionChange{At: at, Created: at.Add(time.Second).In(time.FixedZone("x", 3600)), Draft: true, Message: "gone"}
	if err := events.EmitVersion(ctx, s, releasesapi.ReleaseBundleV2Started, v, change); !errors.Is(err, tx.ErrBeforeCommit) {
		t.Fatalf("outside a transaction = %v", err)
	}
	if err := s.Tx(ctx, func(ctx context.Context) error {
		if err := events.EmitVersion(ctx, s, releasesapi.ReleaseBundleV2Completed, v, change); err != nil {
			return err
		}
		return events.EmitPromotion(ctx, s, releasesapi.ReleaseBundleV2PromotionCompleted, p, "proj", "full", at.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	base := releasesapi.BundleV2Event{RepositoryKey: k.Repository, Name: "app", ReleaseVersion: "1.0.0", ProjectKey: "proj"}
	version, promotion := base, base
	version.EventMetadata = releasesapi.EventMetadata{Version: releasesapi.EventVersion, At: at, Actor: outbox.Actor{Name: "alice"}}
	version.Created, version.CreatedBy, version.Draft, version.Message = at.Add(time.Second), "alice", true, "gone"
	promotion.EventMetadata = releasesapi.EventMetadata{
		Version: releasesapi.EventVersion, At: at.Add(time.Hour), Actor: outbox.Actor{Name: "bob"},
	}
	promotion.Created, promotion.CreatedBy, promotion.Stage, promotion.Message = p.Created, "bob", "DEV", "full"
	got := relstoretest.ModuleEvents(t, s)
	if len(got) != 2 {
		t.Fatalf("events %+v", got)
	}
	for i, want := range []releasesapi.BundleV2Event{version, promotion} {
		var payload releasesapi.BundleV2Event
		if err := json.Unmarshal(got[i].Payload, &payload); err != nil || payload != want {
			t.Fatalf("payload %+v, %v, want %+v", payload, err, want)
		}
		if got[i].Key != "release_bundle_v2:proj-release-bundles-v2/app/1.0.0" || !got[i].At.Equal(want.At) {
			t.Fatalf("event %+v", got[i])
		}
	}
	if got[0].Topic != "release_bundle_v2.release_bundle_v2_completed" ||
		got[1].Topic != "release_bundle_v2_promotion.release_bundle_v2_promotion_completed" {
		t.Fatalf("topics %q and %q", got[0].Topic, got[1].Topic)
	}
	k.Name = strings.Repeat("n", 1100)
	if got := events.VersionKey(k); len(got) != 64 {
		t.Fatalf("long key %q", got)
	}
}

// A message of any length is cut between two characters so that the event
// stays within half of what the outbox takes, for a version and for a
// promotion, also when encoding makes the text longer.
func TestUnitEmitReleaseBundleV2LongMessage(t *testing.T) {
	const most = outbox.MaxEventPayload / 2
	at := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	k := model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1.0.0"}
	for name, unit := range map[string]string{"one byte": "a", "two bytes": "é", "four bytes": "😀", "escaped": "<"} {
		t.Run(name, func(t *testing.T) {
			s := relinmem.New(memtx.New())
			message := strings.Repeat(unit, 2*outbox.MaxEventPayload/len(unit))
			if err := s.Tx(t.Context(), func(ctx context.Context) error {
				if err := events.EmitVersion(ctx, s, releasesapi.ReleaseBundleV2Failed, model.Version{Key: k},
					events.VersionChange{At: at, Created: at, Message: message}); err != nil {
					return err
				}
				return events.EmitPromotion(ctx, s, releasesapi.ReleaseBundleV2PromotionFailed,
					model.Promotion{Key: k, Created: at, Stage: "DEV"}, "", message, at)
			}); err != nil {
				t.Fatal(err)
			}
			got := relstoretest.ModuleEvents(t, s)
			if len(got) != 2 {
				t.Fatalf("%d events, want 2", len(got))
			}
			for _, e := range got {
				var payload releasesapi.BundleV2Event
				if err := json.Unmarshal(e.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				// No character takes more than six bytes encoded.
				if n := len(e.Payload); n > most || n < most-6 {
					t.Errorf("%s: the payload is %d bytes, want at most %d and nearly that", e.Topic, n, most)
				}
				if n := len(payload.Message); n%len(unit) != 0 || payload.Message != message[:n] {
					t.Errorf("%s: the message of %d bytes is no beginning of the one given", e.Topic, n)
				}
			}
		})
	}
}
