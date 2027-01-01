package events

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// VersionKey is the event key of a release bundle v2 version and of its
// promotions, release_bundle_v2:<repository>/<name>/<version>. The storing
// repository is in it because two projects may hold one name and version.
func VersionKey(k model.VersionKey) string { return key("release_bundle_v2:" + k.String()) }

// VersionChange is what an event of a version says beside the version's
// record: when it happened, the creation time it reports, whether the
// version was a draft, and why it failed. Message may be of any length: the
// event carries what fits (boundMessage).
type VersionChange struct {
	At, Created time.Time
	Draft       bool
	Message     string
}

// EmitVersion stages a release_bundle_v2 event of v. Work of the queue is
// reported as the version's creator's.
func EmitVersion(ctx context.Context, s port.Store, topic string, v model.Version, c VersionChange) error {
	return Emit(ctx, s, topic, VersionKey(v.Key), c.At, boundMessage(releasesapi.BundleV2Event{
		EventMetadata: Metadata(ctx, v.CreatedBy, c.At), RepositoryKey: v.Key.Repository, Name: v.Key.Name,
		ReleaseVersion: v.Key.Version, ProjectKey: v.ProjectKey, Created: c.Created.UTC(), CreatedBy: v.CreatedBy,
		Draft: c.Draft, Message: c.Message,
	}))
}

// EmitPromotion stages a release_bundle_v2_promotion event of p, a
// promotion of a version of project, which happened at at; message is why
// it failed, cut as EmitVersion's is. Work of the queue is reported as the
// promotion's creator's.
func EmitPromotion(
	ctx context.Context, s port.Store, topic string, p model.Promotion, project, message string, at time.Time,
) error {
	return Emit(ctx, s, topic, VersionKey(p.Key), at, boundMessage(releasesapi.BundleV2Event{
		EventMetadata: Metadata(ctx, p.CreatedBy, at), RepositoryKey: p.Key.Repository, Name: p.Key.Name,
		ReleaseVersion: p.Key.Version, ProjectKey: project, Created: p.Created.UTC(), CreatedBy: p.CreatedBy,
		Stage: p.Stage, Message: message,
	}))
}

// maxBundleV2Payload is the encoded size an event is kept under. The outbox
// takes twice as much, but a webhook sends the message again and refuses a
// payload over delivery.MaxPayloadBytes (50 KiB), which the event would
// then never be delivered in.
const maxBundleV2Payload = outbox.MaxEventPayload / 2

// boundMessage cuts e's message, between two characters, to what leaves the
// event within maxBundleV2Payload. A create that reports every failing
// source has a message of any length, and an event the outbox refuses would
// roll back the record of the failure. The encoded size is what counts: a
// quote or an angle bracket takes up to six bytes there.
func boundMessage(e releasesapi.BundleV2Event) releasesapi.BundleV2Event {
	if fits(e) {
		return e
	}
	full := e.Message
	cut := func(n int) releasesapi.BundleV2Event {
		e.Message = strings.ToValidUTF8(full[:n], "")
		return e
	}
	// The size grows with n, and the whole message does not fit, so the
	// search is over the lengths short of it.
	n := sort.Search(len(full), func(n int) bool { return !fits(cut(n)) })
	return cut(max(0, n-1))
}

func fits(e releasesapi.BundleV2Event) bool {
	raw, err := json.Marshal(e)
	return err == nil && len(raw) <= maxBundleV2Payload
}
