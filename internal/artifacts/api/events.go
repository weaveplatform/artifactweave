package api

import (
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Durable module topics are independent of vendor webhook envelopes.
const (
	ArtifactDeployed = "artifact.deployed"
	ArtifactDeleted  = "artifact.deleted"
	ArtifactMoved    = "artifact.moved"
	ArtifactCopied   = "artifact.copied"
	ArtifactCached   = "artifact.cached"
	PropertyAdded    = "property.added"
	PropertyDeleted  = "property.deleted"
	DockerPushed     = "docker.pushed"
	DockerDeleted    = "docker.deleted"
	DockerPromoted   = "docker.promoted"
	BuildUploaded    = "build.uploaded"
	BuildDeleted     = "build.deleted"
	BuildPromoted    = "build.promoted"
	// The repository topics (HOOK-06) record a committed create, update or
	// delete of a repository's configuration, whoever made it. They map to
	// no webhook domain, as JFrog has none for repositories; the workers'
	// AFTER_REPO_* actions consume them.
	RepositoryCreated = "repository.created"
	RepositoryUpdated = "repository.updated"
	RepositoryDeleted = "repository.deleted"
	// EvidenceFileChanged says that a file below EvidenceFolder was written
	// or removed by something other than the evidence module's own port: a
	// copy, move, delete, restore or purge of its subject, a repository's
	// deletion or a federated member's change. It stands in place of every
	// artifact.* and property.* event for such a file, so no webhook and no
	// worker, which subscribe to those, ever sees an evidence file. The
	// evidence module corrects its index from it.
	EvidenceFileChanged = "evidence_file.changed"
)

// EventMetadata is a committed outcome and sanitized actor. It intentionally
// contains neither a kernel.Principal nor user-provided configuration bodies.
type EventMetadata struct {
	Version int          `json:"version"`
	Outcome string       `json:"outcome"`
	Actor   outbox.Actor `json:"actor"`
}

// EventRepository is a descriptive snapshot, not an authorization grant or a
// repository-lifetime fence. No URL, password or sensitive header is present.
type EventRepository struct {
	Key         string           `json:"key"`
	ProjectKey  string           `json:"project_key,omitempty"`
	PackageType repo.PackageType `json:"package_type"`
}

// EventArtifact preserves the item identity and location even after deletion.
type EventArtifact struct {
	Repository EventRepository `json:"repository"`
	ID         int64           `json:"id"`
	Path       string          `json:"path"`
	Cached     bool            `json:"cached,omitempty"`
	Folder     bool            `json:"folder,omitempty"`
	// Variant identifies raw cache representations without copying source URLs.
	Variant string `json:"variant,omitempty"`
}

// ArtifactEvent records one affected item; Source is present for transfer.
type ArtifactEvent struct {
	EventMetadata
	Item   EventArtifact  `json:"item"`
	Source *EventArtifact `json:"source,omitempty"`
	Size   int64          `json:"size"`
	SHA256 string         `json:"sha256,omitempty"`
}

// PropertyEvent records one normalized key transition: the key's values
// after an addition or change, or before a deletion, as the webhook
// artifact_property payload's property_values states them (decision 0011).
// Values stops before the value that would take the values past
// MaxPropertyEventValues bytes, so the event stays within the outbox's
// payload bound. Size and SHA256 are the item's.
type PropertyEvent struct {
	EventMetadata
	Item     EventArtifact `json:"item"`
	Property string        `json:"property"`
	Values   []string      `json:"values,omitempty"`
	Size     int64         `json:"size,omitempty"`
	SHA256   string        `json:"sha256,omitempty"`
}

// MaxPropertyEventValues bounds the bytes of PropertyEvent.Values, a half
// of the outbox's MaxEventPayload, leaving the rest for the item's facts.
const MaxPropertyEventValues = outbox.MaxEventPayload / 2

// BoundPropertyValues returns the leading values whose bytes together stay
// within MaxPropertyEventValues.
func BoundPropertyValues(values []string) []string {
	total := 0
	for i, v := range values {
		total += len(v)
		if total > MaxPropertyEventValues {
			return values[:i]
		}
	}
	return values
}

// RepositoryEvent records one committed repository change: a descriptive
// snapshot with no configuration body, URL or credential. Changes, on an
// update only, names each changed field with its values, a credential's
// masked (MaskedValue): the one part of a configuration an event carries,
// because AFTER_REPO_UPDATE's changeAttributes cannot be rebuilt once the
// previous configuration is gone (decision 0011).
type RepositoryEvent struct {
	EventMetadata
	Repository   EventRepository       `json:"repository"`
	Class        repo.Class            `json:"class"`
	Environments []string              `json:"environments,omitempty"`
	Changes      []RepoChangeAttribute `json:"changes,omitempty"`
}

// EventImage is the logical image/tag affected by a registry operation.
// Manifest, Size, ImageType and Platforms describe the stored manifest
// file of the tag or digest folder, as the webhook docker payload's path,
// name, size, image_type and platforms state them; they are empty when the
// manifest file cannot be found.
type EventImage struct {
	Repository EventRepository `json:"repository"`
	Name       string          `json:"name"`
	Tag        string          `json:"tag,omitempty"`
	Digest     string          `json:"digest,omitempty"`
	Manifest   string          `json:"manifest,omitempty"`
	Size       int64           `json:"size,omitempty"`
	ImageType  string          `json:"image_type,omitempty"`
	Platforms  []EventPlatform `json:"platforms,omitempty"`
}

// EventPlatform is one platform an image manifest runs on.
type EventPlatform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

// DockerEvent is emitted once by the registry business operation, independently
// of its physical manifest/layer/history item mutations.
type DockerEvent struct {
	EventMetadata
	Image  EventImage  `json:"image"`
	Source *EventImage `json:"source,omitempty"`
	Copy   bool        `json:"copy,omitempty"`
}

// EventBuild preserves a run's immutable identity after its document is gone.
type EventBuild struct {
	ID         int64     `json:"id"`
	ProjectKey string    `json:"project_key,omitempty"`
	Name       string    `json:"name"`
	Number     string    `json:"number"`
	Started    time.Time `json:"started"`
}

// BuildEvent records a build publication, deletion or successful promotion.
type BuildEvent struct {
	EventMetadata
	Build  EventBuild       `json:"build"`
	Target *EventRepository `json:"target,omitempty"`
	Copy   bool             `json:"copy,omitempty"`
}

// EvidenceFileEvent says that an evidence file was written or removed.
// It does not say which: read the file.
type EvidenceFileEvent struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
}
