package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// maxKey is outbox.ValidateEvent's bound on an entity key. A longer
// readable key is replaced by its digest rather than failing the write it
// describes.
const maxKey = 1024

// Metadata is the payload's version, at and the public actor: the
// principal ctx carries, else by, else the system, for a transition no
// request causes (an edge's status entry, a work item).
func Metadata(ctx context.Context, by string, at time.Time) releasesapi.EventMetadata {
	return releasesapi.EventMetadata{Version: releasesapi.EventVersion, At: at.UTC(), Actor: outbox.ActorFrom(ctx, by)}
}

// Bundle is b's name, version and project key.
func Bundle(b model.ReleaseBundle) releasesapi.EventBundle {
	return releasesapi.EventBundle{Name: b.Name, Version: b.Version, ProjectKey: b.ProjectKey}
}

// BundleKey is a version's event key, release_bundle:<name>:<version>.
func BundleKey(name, version string) string { return key("release_bundle:" + name + ":" + version) }

// TrackerKey is a tracker's event key, distribution:<tracker>, and with an
// edge one job's, distribution:<tracker>:<edge>.
func TrackerKey(tracker int64, edge string) string {
	k := "distribution:" + strconv.FormatInt(tracker, 10)
	if edge != "" {
		k += ":" + edge
	}
	return key(k)
}

func key(k string) string {
	if len(k) <= maxKey {
		return k
	}
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

// Emit stages topic's payload on s's module event stream, keyed by key, in
// the transaction ctx carries: it is appended just before that transaction
// commits and goes with it if it rolls back. Outside a transaction it
// fails, so a caller that forgot one fails its write rather than emitting
// early.
func Emit(ctx context.Context, s port.Store, topic, key string, at time.Time, payload any) error {
	origin, err := instance.EnsureID(ctx, s)
	if err != nil {
		return fmt.Errorf("resolve the release event origin: %w", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s: %w", topic, err)
	}
	event := outbox.Event{Origin: origin, Topic: topic, Key: key, At: at.UTC(), Payload: raw}
	if err := outbox.Stage(ctx, s.Events(), event); err != nil {
		return fmt.Errorf("stage %s: %w", topic, err)
	}
	return nil
}

// EmitBundle stages a release_bundle event of b.
func EmitBundle(ctx context.Context, s port.Store, topic string, b model.ReleaseBundle, at time.Time) error {
	return Emit(ctx, s, topic, BundleKey(b.Name, b.Version), at,
		releasesapi.BundleEvent{EventMetadata: Metadata(ctx, "", at), Bundle: Bundle(b)})
}
