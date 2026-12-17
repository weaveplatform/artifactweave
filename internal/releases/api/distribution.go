package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The entry types of a distribution stream, distribution:<tracker>:<edge>
// (decision 0023, "Transfer"). The source appends a manifest, one artifact
// per file and complete, or abort; a remote delete appends delete and
// complete (DIST-06). The edge answers with status. The strings are on the
// wire and in every instance's outbox, so they never change.
const (
	EntryManifest = "distribution.manifest"
	EntryArtifact = "distribution.artifact"
	EntryComplete = "distribution.complete"
	EntryAbort    = "distribution.abort"
	EntryStatus   = "distribution.status"
	EntryDelete   = "distribution.delete"
)

// PayloadVersion is the version each entry's payload states in "v". An
// instance refuses a payload of a version it does not know rather than
// guess at its fields, so the stream waits until it is upgraded.
const PayloadVersion = 1

// The status words an edge reports in StatusEntry.Status: Distribution's
// own, the only two at which jf ds rbd --sync stops polling (decision 0023,
// "Tracker status").
const (
	StatusCompleted = "Completed"
	StatusFailed    = "Failed"
)

// General errors an edge reports for a failed job. GeneralAborted is the
// text decision 0023 gives an aborted job; the others are artifactweave's
// [I], since no published example shows an edge's failure text.
const (
	GeneralAborted          = "Distribution aborted"
	GeneralSignature        = "Signature verification failed"
	GeneralManifestChecksum = "Manifest checksum mismatch"
	GeneralManifestMismatch = "Artifacts do not match the manifest"
	GeneralMissingRepo      = "Missing repository %s"
	GeneralPlacement        = "Failed to place the release bundle's artifacts"
	GeneralExists           = "Release bundle %s/%s already exists on this instance"
	GeneralRemoval          = "Failed to remove the release bundle's artifacts"
	GeneralNotReceived      = "Release bundle %s/%s was not received from a source"
	// GeneralLost is the general error of a job whose stream no longer
	// reaches its other end [I]: the source records it when it can no
	// longer deliver the job, and the edge when the stream has carried
	// nothing for the outbox retention window (#2136). No published 7.x
	// text covers either.
	GeneralLost = "Distribution stream lost"
	// GeneralCloned is the general error of a source job that was not
	// final when `artifactweave instance clone` prepared this instance
	// from a backup [I]: the clone keeps no stream to the job's edge, and
	// the original may still be delivering it. No 7.x text covers it.
	GeneralCloned = "Instance was cloned"
)

// ReceivedJob names one source's job on one stream on the edge
// (DistributionApplier.Jobs).
type ReceivedJob struct {
	Origin string
	Stream string
}

// Entry is one distribution stream entry: its type, its JSON payload, and
// the content an artifact entry carries, which travels by SHA-256 through
// the peer engine (decision 0021), so content the edge holds is not sent.
type Entry struct {
	Type       string
	Payload    []byte
	BlobSHA256 string
	BlobSize   int64
}

// Property is one property key and its values.
type Property struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// ReleaseNotes accompany a distributed version.
type ReleaseNotes struct {
	Syntax  string `json:"syntax,omitempty"`
	Content string `json:"content,omitempty"`
}

// ManifestEntry opens a job: the canonical manifest the signature covers
// (releases/core/signing.Canonical) with its detached, armoured OpenPGP
// signature and compact JWS, and what the edge records beside them.
// Manifest is the exact bytes, which JSON carries in base64 so no encoder
// can change them.
type ManifestEntry struct {
	V                             int           `json:"v"`
	TrackerID                     int64         `json:"tracker_id"`
	Name                          string        `json:"name"`
	Version                       string        `json:"version"`
	Manifest                      []byte        `json:"manifest"`
	Signature                     string        `json:"signature"`
	JWS                           string        `json:"jws,omitempty"`
	Description                   string        `json:"description,omitempty"`
	ReleaseNotes                  *ReleaseNotes `json:"release_notes,omitempty"`
	AutoCreateMissingRepositories bool          `json:"auto_create_missing_repositories"`
	// SourceArtifactoryID is the source instance's id (jfrt@<uuid>).
	SourceArtifactoryID string `json:"source_artifactory_id"`
}

// ArtifactEntry is one file of the job: where the edge places it, the
// package type a repository it creates for it takes, its properties and
// its checksums. The entry's content is the file's: Entry.BlobSHA256 and
// BlobSize are SHA256 and Size.
type ArtifactEntry struct {
	V           int        `json:"v"`
	Repository  string     `json:"repository"`
	Path        string     `json:"path"`
	PackageType string     `json:"package_type,omitempty"`
	Properties  []Property `json:"properties,omitempty"`
	SHA256      string     `json:"sha256"`
	SHA1        string     `json:"sha1,omitempty"`
	MD5         string     `json:"md5,omitempty"`
	Size        int64      `json:"size"`
}

// CompleteEntry ends a job: how many artifact entries it sent and the
// manifest's SHA-256 (signing.Digest), which the edge checks before it
// places anything.
type CompleteEntry struct {
	V              int    `json:"v"`
	ArtifactCount  int    `json:"artifact_count"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

// DeleteEntry opens a remote delete job (DIST-06): the edge removes the
// version it received as Name and Version, with its artifacts that no other
// received version lists, once the complete entry that follows arrives. A
// version the edge does not hold completes without change.
type DeleteEntry struct {
	V         int    `json:"v"`
	TrackerID int64  `json:"tracker_id"`
	Name      string `json:"name"`
	Version   string `json:"version"`
}

// AbortEntry abandons a job: the edge discards what it staged and records
// it Failed with GeneralAborted.
type AbortEntry struct {
	V int `json:"v"`
}

// StatusEntry is an edge's verdict on a job, in the field names and status
// words of a Distribution tracker's site (decision 0023, "Tracker status").
type StatusEntry struct {
	V                int      `json:"v"`
	Status           string   `json:"status"`
	GeneralError     string   `json:"general_error,omitempty"`
	FileErrors       []string `json:"file_errors,omitempty"`
	TotalFiles       int64    `json:"total_files"`
	TotalBytes       int64    `json:"total_bytes"`
	DistributedFiles int64    `json:"distributed_files"`
	DistributedBytes int64    `json:"distributed_bytes"`
}

// NewEntry encodes payload as an entry of type typ. An artifact entry
// carries its content: an *ArtifactEntry or ArtifactEntry payload sets the
// blob fields from its SHA256 and Size.
func NewEntry(typ string, payload any) (Entry, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return Entry{}, fmt.Errorf("encode %s entry: %w", typ, err)
	}
	e := Entry{Type: typ, Payload: b}
	switch a := payload.(type) {
	case ArtifactEntry:
		e.BlobSHA256, e.BlobSize = a.SHA256, a.Size
	case *ArtifactEntry:
		e.BlobSHA256, e.BlobSize = a.SHA256, a.Size
	}
	return e, nil
}

// Decode reads e's payload into v, which must point at the payload type of
// e.Type. A payload that is not JSON of that shape, or that states a
// version other than PayloadVersion, is an error wrapping kernel.ErrInvalid.
func Decode(e Entry, v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("%s entry: %w: %w", e.Type, kernel.ErrInvalid, err)
	}
	var head struct {
		V int `json:"v"`
	}
	// The payload parsed above, so its version reads too.
	_ = json.Unmarshal(e.Payload, &head)
	if head.V != PayloadVersion {
		return fmt.Errorf("%s entry: payload version %d is not %d: %w", e.Type, head.V, PayloadVersion, kernel.ErrInvalid)
	}
	return nil
}

// DistributionApplier applies a distribution stream's entries on the edge
// (releases owns their meaning; decision 0044). DIST-04's distfed kind
// calls it inside the peer engine's transaction, which records the
// applied position with the entry, as sync.Applier's methods run; every
// method joins the transaction ctx carries.
//
// Nothing an entry stages is visible until the job's complete entry and
// every artifact's content have arrived. The job then completes in a
// transaction of its own, outside the engine's: a placement that fails
// halfway must roll back while the failure is still recorded, which one
// transaction cannot do (no store has savepoints, and PostgreSQL refuses
// every statement after a failed one). The verdict is recorded, and
// appended to the stream through DistributionTransport.Append when the
// module is given one.
type DistributionApplier interface {
	// Apply stages, completes or aborts origin's job on stream; a delete
	// entry stages a remote delete, which completes as a received job
	// does. held says whether an artifact entry's content is in the blob store; content
	// that is not waits for Publish. An entry of a finished job changes
	// nothing, so a redelivered entry or complete never places twice. A
	// status entry, or a type this instance does not know, is skipped. A
	// payload Decode refuses is an error wrapping kernel.ErrInvalid.
	Apply(ctx context.Context, origin, stream string, e Entry, held bool) error
	// Publish marks the staged artifacts of stream waiting for the content
	// sha256 with the validated size as held, by any origin. Other sizes
	// stay waiting.
	Publish(ctx context.Context, stream, sha256 string, size int64) error
	// Pending lists the distinct sizes, ascending, of the staged artifacts
	// of stream still waiting for sha256; none once a finished or aborted
	// job dropped them.
	Pending(ctx context.Context, stream, sha256 string) ([]int64, error)
	// Outcome returns the status entry of origin's job on stream once it
	// finished, and false while it has not (or was discarded).
	Outcome(ctx context.Context, origin, stream string) (StatusEntry, bool, error)
	// Discard forgets origin's job on stream: what it staged, its content
	// references and its recorded outcome. The kind calls it once the
	// stream is gone, after which no entry of it arrives again.
	Discard(ctx context.Context, origin, stream string) error
	// Expire ends origin's unfinished job on stream as Failed with
	// GeneralLost: what it staged and its content references go, and its
	// status entry is appended as any outcome's is. The kind calls it once
	// the stream has carried nothing for the outbox retention window, by
	// which time the source has lost the job (#2136). A finished job is
	// left as it is.
	Expire(ctx context.Context, origin, stream string) error
	// Jobs lists every job this edge has staged or holds a receipt of, so
	// that the kind can discard those whose stream it no longer registers.
	Jobs(ctx context.Context) ([]ReceivedJob, error)
}

// The job priorities DistributionTransport.Open takes, lowest first: a
// higher job's stream is dispatched ahead of a lower one's (decision 0023,
// "Transfer"). A value outside them ranks as the nearest.
const (
	PriorityLow    = 0
	PriorityMedium = 1
	PriorityHigh   = 2
)

// DistributionTransport carries a source's jobs to edges: one stream per
// tracker and edge (decision 0023, "Transfer"). DIST-04 implements it over
// the peer engine; DIST-05's distribution uses it on the source, and an
// edge appends its status entries through it.
type DistributionTransport interface {
	// Open starts the stream of tracker's job for edge, dispatched in
	// priority order, and returns its name, in the caller's transaction.
	// kernel.ErrNotFound for an edge with no peer record,
	// kernel.ErrInvalid for a peer not paired for distribution or not
	// reporting the edge role, and kernel.ErrConflict for a stream this
	// instance has already used: tracker ids must not repeat.
	Open(ctx context.Context, tracker int64, edge string, priority int) (string, error)
	// Append adds e to stream in the caller's transaction, so the entry
	// commits with the change it reports. kernel.ErrNotFound for a stream
	// that is not open here, kernel.ErrConflict for one that is closed.
	Append(ctx context.Context, stream string, e Entry) error
	// Wake asks for stream's delivery now.
	Wake(ctx context.Context, stream string) error
	// Cancel ends the job: it appends an abort entry and closes stream.
	// Entries the edge has not acknowledged still go, the abort last, so
	// an edge offline meanwhile discards what it staged once it is back.
	// A closed stream is left as it is.
	Cancel(ctx context.Context, stream string) error
	// Progress returns how many of stream's entries were sent and how many
	// the edge acknowledged; 0 and 0 while the job is in queue.
	Progress(ctx context.Context, stream string) (sent, acked int64, err error)
	// Close marks stream final once its job is, so it may be pruned: it is
	// forgotten once the edge acknowledged every entry and they are pruned.
	Close(ctx context.Context, stream string) error
	// Diverged reports whether the source's stream has diverged from its
	// edge (REC-04): the edge holds an entry of it this instance never
	// sent, or this instance applied a status entry the edge does not
	// hold, as after a restore from backup. Such a stream is never
	// resynchronised and carries nothing more either way. False for a
	// stream this instance does not know.
	Diverged(ctx context.Context, stream string) (bool, error)
	// Abandon forgets the source's stream now, with every record of it,
	// and sends nothing: the end of a job whose stream diverged, which no
	// abort entry could reach. The edge's job is left to its own idle
	// bound. kernel.ErrNotFound for a stream this instance does not know,
	// kernel.ErrInvalid for an edge's.
	Abandon(ctx context.Context, stream string) error
}

// StatusSink receives an edge's status entries on the source: DIST-04's
// kind delivers each one the edge appended, and DIST-05's distribution
// records it on the job.
type StatusSink interface {
	Received(ctx context.Context, edge, stream string, s StatusEntry) error
}

// DistributionContent says, on the source, which content a running job
// still needs to send. DIST-04's kind asks it once the job's artifact
// entries are pruned from the stream: an edge acknowledges an entry whose
// content it failed to fetch, and fetches it again later (#2164). The
// source's StatusSink implements it.
type DistributionContent interface {
	// Carries reports whether the job on stream is a distribution still
	// running and one of its version's artifacts has the content sha256.
	Carries(ctx context.Context, stream, sha256 string) (bool, error)
}
