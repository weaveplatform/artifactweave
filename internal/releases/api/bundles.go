package api

import (
	"context"
	"time"
)

// BundleReader reads the release bundle v1 versions Artifactory's side of
// this instance holds, for the AQL releases and release_artifacts domains
// (decision 0012, decision 0023 "Storing repository and search"). Those are
// the versions the Artifactory bundle view lists: the signed and stored
// source versions and the received ones. An OPEN source version exists only
// on Distribution's side, as on JFrog's, so no method returns it.
type BundleReader interface {
	// Releases returns up to limit versions after the cursor after, ""
	// for the first, and the cursor of the next window, "" when none
	// follows. A limit of zero or less reads the store's default window.
	Releases(ctx context.Context, after string, limit int) ([]ReleaseRow, string, error)
	// ReleaseArtifacts returns a version's artifacts ordered by path;
	// kernel.ErrNotFound when the reader holds no such version.
	ReleaseArtifacts(ctx context.Context, name, version string) ([]ReleaseArtifactRow, error)
}

// ReleaseRow is one version as the AQL release domain reads it
// (aql-entities-fields-reference, "Release Domain Fields").
type ReleaseRow struct {
	Name    string
	Version string
	// Status is the version's status in the Artifactory bundle view:
	// COMPLETE, IN_PROGRESS or FAILED, which is what Artifactory's AQL
	// reads from its artifact_bundles table.
	Status    string
	Created   time.Time
	Signature string
	// Type is SOURCE for a version this instance signed and TARGET for one
	// it received, Artifactory's BundleType.
	Type string
	// StoringRepo is the repository the signed source version is stored
	// in, and empty for a received one.
	StoringRepo string
	// Keep is 1 when retention keeps the version and 0 otherwise.
	Keep int64
	// SourceServiceID is the source instance's id (jfrt@<uuid>) of a
	// received version, and empty for a source one.
	SourceServiceID string
}

// ReleaseArtifactRow is one artifact of a version as the AQL release
// artifact domain reads it.
type ReleaseArtifactRow struct {
	// Path is the <repo>/<path> where this instance holds the artifact for
	// the version: its stored copy, <storing repo>/<name>/<version>/<target
	// path>, for a source version, and its target path, where distribution
	// placed it, for a received one.
	Path   string
	SHA256 string
}
