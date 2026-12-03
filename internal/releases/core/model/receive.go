package model

import (
	"cmp"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ImportStatus is where a received or imported release bundle version
// stands (research 17 §5): an edge's distribution job, and RB-07's import,
// which behaves like one.
type ImportStatus string

// Import statuses. The four values are research 17's enum; NOT_EXPORTED most
// likely means no import has started, and a distribution job records only
// its end, FAILED or COMPLETED.
const (
	ImportInProgress  ImportStatus = "IN_PROGRESS"
	ImportNotExported ImportStatus = "NOT_EXPORTED"
	ImportFailed      ImportStatus = "FAILED"
	ImportCompleted   ImportStatus = "COMPLETED"
)

// Valid reports whether s is one of the four statuses.
func (s ImportStatus) Valid() bool {
	switch s {
	case ImportInProgress, ImportNotExported, ImportFailed, ImportCompleted:
		return true
	}
	return false
}

// StagedBundle is what an edge holds of one source's job on one stream
// before the job completes: the manifest entry's fields, and the complete
// entry's once it arrived. Entries can arrive again, and an artifact or
// complete entry ahead of a redelivered manifest, so every field may be
// filled in any order; Manifest is empty until the manifest entry arrived.
type StagedBundle struct {
	Origin    string
	Stream    string
	TrackerID int64
	Name      string
	Version   string
	// Manifest is the canonical manifest the signature covers, byte for
	// byte as the source sent it.
	Manifest            []byte
	Signature           []byte
	ManifestJWS         string
	Description         string
	Notes               ReleaseNotes
	AutoCreate          bool
	SourceArtifactoryID string
	// Remove marks a remote delete job (DIST-06): its delete entry named
	// Name and Version, and it carries no manifest or artifacts.
	Remove bool
	// Completed is set by the complete entry, with its artifact count and
	// manifest SHA-256.
	Completed      bool
	ArtifactCount  int
	ManifestSHA256 string
	Updated        time.Time
}

// StagedArtifact is one artifact entry an edge staged: where the file goes,
// the package type of a repository created for it, its properties and
// content. Held records that the content is in the blob store and
// referenced for the job (artifacts/api.BundleItems.Hold).
type StagedArtifact struct {
	Origin      string
	Stream      string
	Repository  string
	Path        string
	PackageType string
	Props       []PropertyValues
	Checksums   kernel.Checksums
	Size        int64
	Held        bool
}

// ReceivedJob names one source's job on one stream on the edge: one that
// is staged, has a receipt, or both.
type ReceivedJob struct {
	Origin string
	Stream string
}

// CompareReceivedJobs orders jobs by stream, then origin, byte-wise.
func CompareReceivedJobs(a, b ReceivedJob) int {
	return cmp.Or(strings.Compare(a.Stream, b.Stream), strings.Compare(a.Origin, b.Origin))
}

// BundleReceipt is the outcome of one source's job on one stream on the
// edge, kept after the staging is cleared so a replayed entry answers with
// the same status. The status entry's fields are kept as their own
// columns.
type BundleReceipt struct {
	Origin           string
	Stream           string
	Status           ImportStatus
	TrackerID        int64
	BundleName       string
	BundleVersion    string
	GeneralError     string
	FileErrors       []string
	TotalFiles       int64
	TotalBytes       int64
	DistributedFiles int64
	DistributedBytes int64
	Finished         time.Time
}
