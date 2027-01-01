package events

import (
	"context"
	"time"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// VersionKey is the event key of a release bundle v2 version and of its
// promotions, release_bundle_v2:<repository>/<name>/<version>. The storing
// repository is in it because two projects may hold one name and version.
func VersionKey(k model.VersionKey) string { return key("release_bundle_v2:" + k.String()) }

// EmitVersion stages a release_bundle_v2 event of v, which happened at at.
// Work of the queue is reported as the version's creator's.
func EmitVersion(ctx context.Context, s port.Store, topic string, v model.Version, at time.Time) error {
	return Emit(ctx, s, topic, VersionKey(v.Key), at, releasesapi.BundleV2Event{
		EventMetadata: Metadata(ctx, v.CreatedBy, at), RepositoryKey: v.Key.Repository, Name: v.Key.Name,
		ReleaseVersion: v.Key.Version, ProjectKey: v.ProjectKey, Created: v.Created.UTC(),
	})
}

// EmitPromotion stages a release_bundle_v2_promotion event of p, a
// promotion of a version of project, which happened at at. Work of the
// queue is reported as the promotion's creator's.
func EmitPromotion(ctx context.Context, s port.Store, topic string, p model.Promotion, project string, at time.Time) error {
	return Emit(ctx, s, topic, VersionKey(p.Key), at, releasesapi.BundleV2Event{
		EventMetadata: Metadata(ctx, p.CreatedBy, at), RepositoryKey: p.Key.Repository, Name: p.Key.Name,
		ReleaseVersion: p.Key.Version, ProjectKey: project, Created: p.Created.UTC(), Stage: p.Stage,
	})
}
