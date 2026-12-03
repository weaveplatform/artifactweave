package model

import (
	"path"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// BundleState is a release bundle version's lifecycle state (decision 0023).
type BundleState string

// Bundle states. OPEN and SIGNED are Distribution's documented values
// (research 17); STORED records that the signed version was also written to its
// storing repository, which Distribution reports through storing_repository
// rather than a state of its own.
const (
	BundleOpen   BundleState = "OPEN"
	BundleSigned BundleState = "SIGNED"
	BundleStored BundleState = "STORED"
)

// Editable reports whether the bundle can still be changed; signing freezes it.
func (s BundleState) Editable() bool { return s == BundleOpen }

// BundleOrigin says whether this instance created the bundle or received it.
type BundleOrigin string

// Bundle origins.
const (
	BundleSource   BundleOrigin = "source"
	BundleReceived BundleOrigin = "received"
)

// PropertyValues is one key and its values in a bundle spec or artifact.
type PropertyValues struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// PathMapping rewrites a source path to a target path; Output may refer to
// capture groups of Input.
type PathMapping struct {
	Input  string `json:"input"`
	Output string `json:"output"`
}

// BundleQuery selects artifacts for a bundle by AQL.
type BundleQuery struct {
	Name                 string           `json:"name,omitempty"`
	AQL                  string           `json:"aql"`
	Mappings             []PathMapping    `json:"mappings,omitempty"`
	AddedProps           []PropertyValues `json:"added_props,omitempty"`
	ExcludePropsPatterns []string         `json:"exclude_props_patterns,omitempty"`
}

// BundleSpec is the creation spec, kept as a document so the bundle records
// how it was built. ExcludePropsPatterns apply to every query's artifacts,
// on top of each query's own.
type BundleSpec struct {
	Queries              []BundleQuery `json:"queries"`
	ExcludePropsPatterns []string      `json:"exclude_props_patterns,omitempty"`
}

// ReleaseNotes accompany a bundle version.
type ReleaseNotes struct {
	Syntax  string `json:"syntax,omitempty"`
	Content string `json:"content,omitempty"`
}

// ReleaseBundle is one version of a release bundle v1.
type ReleaseBundle struct {
	Name              string
	Version           string
	Description       string
	Notes             ReleaseNotes
	StoringRepository string
	State             BundleState
	Spec              BundleSpec
	ProjectKey        string
	Origin            BundleOrigin
	Created           time.Time
	CreatedBy         string
	SignedAt          time.Time
	SigningKeyAlias   string
	Signature         []byte
	// ManifestSHA256 and ManifestJWS are the signed manifest's digest and
	// its compact JWS, empty until the version is signed or received.
	ManifestSHA256 string
	ManifestJWS    string
	// DistributedBy is the user who last distributed the version.
	DistributedBy string
	Archived      bool
	// SourceArtifactoryID is the deprecated spec field, kept as sent; the
	// queries always run on this instance.
	SourceArtifactoryID string
}

// BundleArtifact is one frozen entry of a bundle's artifact list.
type BundleArtifact struct {
	BundleName    string
	BundleVersion string
	SourcePath    string
	TargetPath    string
	Checksums     kernel.Checksums
	Size          int64
	Props         []PropertyValues
}

// DistributionTarget is an edge: a peer paired for distribution, with the
// location rules select on.
type DistributionTarget struct {
	PeerInstanceID string
	SiteName       string
	CityName       string
	CountryCode    string
}

// DistributionPriority is a distribution's or a rule's priority, the wire's
// DistributionPriorityLevel: high work is dispatched before medium and
// medium before low.
type DistributionPriority string

// Distribution priorities.
const (
	PriorityLow    DistributionPriority = "low"
	PriorityMedium DistributionPriority = "medium"
	PriorityHigh   DistributionPriority = "high"
)

// Valid reports whether p is one of the three levels or unset.
func (p DistributionPriority) Valid() bool {
	switch p {
	case "", PriorityLow, PriorityMedium, PriorityHigh:
		return true
	}
	return false
}

// Or returns p, or base when p is unset, and PriorityMedium, the wire's
// default, when both are.
func (p DistributionPriority) Or(base DistributionPriority) DistributionPriority {
	switch {
	case p != "":
		return p
	case base != "":
		return base
	}
	return PriorityMedium
}

// Level ranks p from 0 (low) to 2 (high), the numbers releases/api's
// PriorityLow to PriorityHigh give the transport; unset is medium.
func (p DistributionPriority) Level() int {
	switch p {
	case PriorityLow:
		return 0
	case PriorityHigh:
		return 2
	}
	return 1
}

// PriorityOfLevel is Level's inverse; a level outside 0 to 2 is the nearest.
func PriorityOfLevel(level int) DistributionPriority {
	switch {
	case level <= 0:
		return PriorityLow
	case level >= 2:
		return PriorityHigh
	}
	return PriorityMedium
}

// AnyValue is the rule value that matches every edge.
const AnyValue = "*"

// DistributionRule selects targets. Its fields combine with AND, and an
// omitted field or AnyValue matches every edge, as the spec's
// DistributionRule allows for each of them. SiteName also takes '*'
// wildcards as JFrog's rules do. Priority, when set, overrides the
// request's base priority for the targets the rule selects, and a later
// matching rule's overrides an earlier one's (TargetPriority).
type DistributionRule struct {
	SiteName     string               `json:"site_name,omitempty"`
	CityName     string               `json:"city_name,omitempty"`
	CountryCodes []string             `json:"country_codes,omitempty"`
	Priority     DistributionPriority `json:"priority,omitempty"`
}

// Matches reports whether t satisfies the rule.
func (r DistributionRule) Matches(t DistributionTarget) bool {
	if r.SiteName != "" && r.SiteName != AnyValue {
		ok, err := path.Match(r.SiteName, t.SiteName)
		if err != nil || !ok {
			return false
		}
	}
	if r.CityName != "" && r.CityName != AnyValue && !strings.EqualFold(r.CityName, t.CityName) {
		return false
	}
	if len(r.CountryCodes) > 0 && !slices.ContainsFunc(r.CountryCodes, func(c string) bool {
		return c == AnyValue || strings.EqualFold(c, t.CountryCode)
	}) {
		return false
	}
	return true
}

// SelectTargets returns the targets any rule matches, in target order.
func SelectTargets(rules []DistributionRule, targets []DistributionTarget) []DistributionTarget {
	var out []DistributionTarget
	for _, t := range targets {
		if slices.ContainsFunc(rules, func(r DistributionRule) bool { return r.Matches(t) }) {
			out = append(out, t)
		}
	}
	return out
}

// TargetPriority is the priority t is sent with: that of the last rule
// that matches t and sets one, else base, else PriorityMedium. The last
// wins because the one rule JFrog states anywhere is "Later matching rules
// override earlier ones", on the DistributionRule schema that the v1
// requests share with v2; that v1 follows it is [I] (decision 0023, #2157).
func TargetPriority(rules []DistributionRule, base DistributionPriority, t DistributionTarget) DistributionPriority {
	for _, r := range slices.Backward(rules) {
		if r.Priority != "" && r.Matches(t) {
			return r.Priority
		}
	}
	return base.Or(PriorityMedium)
}

// TrackerKind is what a distribution tracker does.
type TrackerKind string

// Tracker kinds.
const (
	TrackerDistribute TrackerKind = "distribute"
	TrackerDelete     TrackerKind = "delete"
)

// OnSuccess is what a remote delete does with the source's version once
// every edge it selected has removed it (decision 0023, "Distribution").
type OnSuccess string

// Remote delete outcomes for the source's version. OnSuccessKeep, the
// wire's default, leaves it; OnSuccessDelete deletes it through the
// version delete path once every job completed.
const (
	OnSuccessKeep   OnSuccess = "keep"
	OnSuccessDelete OnSuccess = "delete"
)

// JobStatus is the state of a tracker or of one per-target job. The strings
// are Distribution's display values as jfrog-client-go and the archived REST
// examples show them (research 17). JobAborted is artifactweave's internal
// state for a job an abort stopped; DistributionJob.Wire sends it as
// JobFailed, so it never reaches a client (decision 0023, "Tracker status").
type JobStatus string

// Job statuses.
const (
	JobNotDistributed JobStatus = "Not distributed"
	JobInQueue        JobStatus = "In queue"
	JobInProgress     JobStatus = "In progress"
	JobCompleted      JobStatus = "Completed"
	JobFailed         JobStatus = "Failed"
	JobAborted        JobStatus = "Aborted"
)

// GeneralAborted is the general error an aborted job is sent with
// (decision 0023, "Tracker status"), the text of releases/api's
// GeneralAborted, which an edge reports for the same job.
const GeneralAborted = "Distribution aborted"

// Final reports whether s is an outcome nothing later changes.
func (s JobStatus) Final() bool {
	return s == JobCompleted || s == JobFailed || s == JobAborted
}

// DistributionTracker is one distribute or delete request with its
// selection rules. ID is the int64 id on the wire, which the source draws
// at random rather than counts: an edge names a job's stream
// distribution:<tracker>:<edge> whichever source sent it, and refuses a
// stream another source holds, so two sources counting from 1 would block
// each other. FriendlyID is the tracker's short sequential number among its
// version's trackers, for people.
type DistributionTracker struct {
	ID                            int64
	FriendlyID                    int64
	BundleName                    string
	BundleVersion                 string
	Kind                          TrackerKind
	DryRun                        bool
	AutoCreateMissingRepositories bool
	Rules                         []DistributionRule
	// Priority is the request's base priority.
	Priority DistributionPriority
	Status   JobStatus
	Created  time.Time
	// CreatedBy is the user who started the distribution, which the reads
	// send as distributed_by.
	CreatedBy string
	// Finished is when the last of its jobs became final; zero until then.
	Finished time.Time
	// OnSuccess is a delete tracker's choice for the source's version;
	// empty on a distribute tracker.
	OnSuccess OnSuccess
}

// DistributionJob is one tracker's work for one target, carried on its own
// peer stream.
type DistributionJob struct {
	TrackerID      int64
	PeerInstanceID string
	// SiteName is the target's site name when the job was created, the
	// name the tracker reads give the edge.
	SiteName string
	// Stream is the job's distribution stream, empty until it is opened.
	Stream           string
	Status           JobStatus
	Priority         DistributionPriority
	Started          time.Time
	Finished         time.Time
	GeneralError     string
	TotalFiles       int64
	TotalBytes       int64
	DistributedFiles int64
	DistributedBytes int64
	FileErrors       []string
	FilesInProgress  []string
}

// Wire is the job's status and general error as a client reads them: an
// aborted job is Failed with GeneralAborted [I], so no word other than
// Distribution's five reaches the wire.
func (j DistributionJob) Wire() (JobStatus, string) {
	if j.Status == JobAborted {
		return JobFailed, GeneralAborted
	}
	return j.Status, j.GeneralError
}

// TrackerStatus summarises job statuses as decision 0023 fixes it: Failed if
// any job failed or was aborted; otherwise In progress if any is in
// progress; otherwise In queue if any is queued; otherwise Completed when
// every job completed. A tracker without jobs, or with a job not yet
// distributed and none further on, is Not distributed.
func TrackerStatus(jobs []DistributionJob) JobStatus {
	if len(jobs) == 0 {
		return JobNotDistributed
	}
	var progress, queued, pending bool
	for _, j := range jobs {
		switch j.Status {
		case JobFailed, JobAborted:
			return JobFailed
		case JobInProgress:
			progress = true
		case JobInQueue:
			queued = true
		case JobCompleted:
		default:
			pending = true
		}
	}
	switch {
	case progress:
		return JobInProgress
	case queued:
		return JobInQueue
	case pending:
		return JobNotDistributed
	}
	return JobCompleted
}

// ExportStatus is where a version's export stands: Distribution's export
// status words (research 17 §5), not the distribution job's.
type ExportStatus string

// Export statuses. NOT_EXPORTED is what a version with no export record
// reads; a record holds one of the other three.
const (
	ExportNotExported ExportStatus = "NOT_EXPORTED"
	ExportInProgress  ExportStatus = "IN_PROGRESS"
	ExportCompleted   ExportStatus = "COMPLETED"
	ExportFailed      ExportStatus = "FAILED"
)

// Valid reports whether s is a status an export record holds.
func (s ExportStatus) Valid() bool {
	switch s {
	case ExportInProgress, ExportCompleted, ExportFailed:
		return true
	}
	return false
}

// BundleExport is an exported bundle archive: its export's status and,
// once COMPLETED, the archive's SHA-256.
type BundleExport struct {
	BundleName    string
	BundleVersion string
	Status        ExportStatus
	ArchiveSHA256 string
	Created       time.Time
}
