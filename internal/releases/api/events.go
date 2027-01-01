package api

import (
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Durable module topics of the four webhook domains release bundles v1 and
// Distribution own (research 07, "Webhooks"; decision 0023, "Events"). Each
// is <domain>.<event type>, the domain and event type a webhook subscription
// names, so P19a's delivery maps a topic to its subscriptions without a
// table. They are in every instance's module event stream, so they never
// change.
//
// release_bundle and distribution are the source's: a version's lifecycle
// and a tracker's start and end. destination is the source's view of one
// edge's job; artifactory_release_bundle the edge's own record of what it
// received or removed. Research 07 lists the event types without saying
// which side emits them, so that split, read from the domain names, is [I].
const (
	ReleaseBundleCreated = "release_bundle.created"
	ReleaseBundleSigned  = "release_bundle.signed"
	ReleaseBundleDeleted = "release_bundle.deleted"

	DistributionDistributeStarted   = "distribution.distribute_started"
	DistributionDistributeCompleted = "distribution.distribute_completed"
	DistributionDistributeAborted   = "distribution.distribute_aborted"
	DistributionDistributeFailed    = "distribution.distribute_failed"
	DistributionDeleteStarted       = "distribution.delete_started"
	DistributionDeleteCompleted     = "distribution.delete_completed"
	DistributionDeleteFailed        = "distribution.delete_failed"

	ArtifactoryBundleReceived        = "artifactory_release_bundle.received"
	ArtifactoryBundleDeleteStarted   = "artifactory_release_bundle.delete_started"
	ArtifactoryBundleDeleteCompleted = "artifactory_release_bundle.delete_completed"
	ArtifactoryBundleDeleteFailed    = "artifactory_release_bundle.delete_failed"

	DestinationReceived        = "destination.received"
	DestinationDeleteStarted   = "destination.delete_started"
	DestinationDeleteCompleted = "destination.delete_completed"
	DestinationDeleteFailed    = "destination.delete_failed"
)

// The topics of the two webhook domains of release bundles v2 (research
// 47, "Webhooks"). The event types repeat their domain: the names are
// JFrog's.
const (
	ReleaseBundleV2Started   = "release_bundle_v2.release_bundle_v2_started"
	ReleaseBundleV2Completed = "release_bundle_v2.release_bundle_v2_completed"
	ReleaseBundleV2Failed    = "release_bundle_v2.release_bundle_v2_failed"

	ReleaseBundleV2PromotionStarted   = "release_bundle_v2_promotion.release_bundle_v2_promotion_started"
	ReleaseBundleV2PromotionCompleted = "release_bundle_v2_promotion.release_bundle_v2_promotion_completed"
	ReleaseBundleV2PromotionFailed    = "release_bundle_v2_promotion.release_bundle_v2_promotion_failed"
)

// EventVersion is the version every payload states in Metadata.Version. A
// consumer refuses a version it does not know rather than guess at fields.
const EventVersion = 1

// EventMetadata is when a transition committed and who caused it: the
// public user name only, as artifacts/api.EventMetadata keeps it. A
// distribution's later transitions, which an edge's status entry or a
// work item cause, are the system's.
type EventMetadata struct {
	Version int          `json:"version"`
	At      time.Time    `json:"at"`
	Actor   outbox.Actor `json:"actor"`
}

// EventBundle names a release bundle v1 version: what a webhook
// subscription's criteria (anyReleaseBundle, registeredReleaseBundlesNames)
// match. ProjectKey is empty for a version without a project, and for one
// an edge received, whose source sends none.
type EventBundle struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	ProjectKey string `json:"project_key,omitempty"`
}

// EventSite is one edge: its Distribution service id (the peer's instance
// id) and its site name.
type EventSite struct {
	ServiceID string `json:"service_id"`
	Name      string `json:"name,omitempty"`
}

// BundleEvent is a release_bundle event: a version created, signed or
// deleted on the source. It never carries the signature, the manifest or
// a passphrase.
type BundleEvent struct {
	EventMetadata
	Bundle EventBundle `json:"bundle"`
}

// The tracker kinds DistributionEvent.Kind states.
const (
	TrackerDistribute = "distribute"
	TrackerDelete     = "delete"
)

// DistributionEvent is a distribution event: a tracker started, once, or
// ended, once, when its last job became final. Status is the tracker's as
// its reads send it: In queue when it starts, then Completed or Failed; a
// tracker an abort ended reads Failed and its event is
// distribute_aborted. Sites are the edges its jobs went to.
type DistributionEvent struct {
	EventMetadata
	Bundle    EventBundle `json:"bundle"`
	TrackerID int64       `json:"tracker_id"`
	Kind      string      `json:"kind"`
	Status    string      `json:"status"`
	Sites     []EventSite `json:"sites"`
}

// DestinationEvent is a destination event, the source's view of one edge's
// job: the edge received the version, or a delete job started or ended
// there. Error is a failed job's general error.
type DestinationEvent struct {
	EventMetadata
	Bundle    EventBundle `json:"bundle"`
	TrackerID int64       `json:"tracker_id"`
	Edge      EventSite   `json:"edge"`
	Error     string      `json:"error,omitempty"`
}

// ArtifactoryBundleEvent is an artifactory_release_bundle event, the edge's
// own record: a version placed from a distribution, or a remote delete
// staged, completed or failed. Source is the sending instance's service
// id, TrackerID its tracker, and Error a failed delete's general error.
type ArtifactoryBundleEvent struct {
	EventMetadata
	Bundle    EventBundle `json:"bundle"`
	TrackerID int64       `json:"tracker_id"`
	Source    string      `json:"source"`
	Error     string      `json:"error,omitempty"`
}

// BundleV2Event reports the creation of a release bundle v2 version, or one
// of its promotions. Created is the version's creation time, the time it
// was made final for one that was a draft, or the promotion's, which is
// part of its address; Stage is the stage promoted to, and empty in a
// version's event. CreatedBy is who created the version or the promotion,
// also where Actor is the system. Message says why a failed one failed: it
// leaves the server, so it holds only what a client may be answered, never
// a fault's own text. ReleaseVersion is the version's name: Version is the
// payload's, as in every event.
type BundleV2Event struct {
	EventMetadata
	RepositoryKey  string    `json:"repository_key"`
	Name           string    `json:"name"`
	ReleaseVersion string    `json:"release_version"`
	ProjectKey     string    `json:"project_key,omitempty"`
	Created        time.Time `json:"created"`
	CreatedBy      string    `json:"created_by,omitempty"`
	Draft          bool      `json:"draft,omitempty"`
	Stage          string    `json:"stage,omitempty"`
	Message        string    `json:"message,omitempty"`
}
