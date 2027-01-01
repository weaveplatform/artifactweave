package model

import "time"

// The names release bundles v2 are stored under (research 47, "What a
// version is", "Snapshot and storing repository" and "Signing").
const (
	// ManifestName is the file that holds a version's signed statement, a
	// DSSE envelope, in the version's folder.
	ManifestName = "release-bundle.json.evd"
	// DraftName is the file a draft holds in the place of ManifestName: its
	// statement and files as unsigned JSON, rewritten by each update and
	// removed when the draft is finalized and signed.
	DraftName = "release-bundle.json.draft"
	// DefaultRepository is the storing repository of a version that belongs
	// to no project; a project's is "<project>-release-bundles-v2".
	DefaultRepository = "release-bundles-v2"
	// DefaultKeyName is the key pair that signs a version when the request
	// names none.
	DefaultKeyName = "default-lifecycle-key"
)

// VersionKey identifies one release bundle v2 version: its storing
// repository, name and version. Names and versions compare exactly.
type VersionKey struct{ Repository, Name, Version string }

// Folder is the version's folder in its storing repository.
func (k VersionKey) Folder() string { return k.Name + "/" + k.Version }

// ManifestPath is the path of the version's signed statement in its
// storing repository, the path its permissions are judged on.
func (k VersionKey) ManifestPath() string { return k.Folder() + "/" + ManifestName }

// DraftPath is the path of the unsigned document of a draft in its storing
// repository.
func (k VersionKey) DraftPath() string { return k.Folder() + "/" + DraftName }

func (k VersionKey) String() string { return k.Repository + "/" + k.Folder() }

// VersionStatus is where a version is in its life.
type VersionStatus string

// The version statuses. A failed create leaves a FAILED version, which
// holds its key until it is deleted.
const (
	VersionStarted   VersionStatus = "STARTED"
	VersionCompleted VersionStatus = "COMPLETED"
	VersionFailed    VersionStatus = "FAILED"
	VersionDraft     VersionStatus = "DRAFT"
	VersionDeleting  VersionStatus = "DELETING"
)

// ReleaseStatus says whether a version has reached its lifecycle's release
// stage.
type ReleaseStatus string

// The release statuses.
const (
	PreRelease ReleaseStatus = "PRE_RELEASE"
	Released   ReleaseStatus = "RELEASED"
)

// Version is one release bundle v2 version. Its times have millisecond
// precision, the precision of the wire: a promotion's creation time is part
// of its address.
type Version struct {
	Key VersionKey
	// ProjectKey is empty for a version of no project, which the wire
	// shows as "default".
	ProjectKey string
	Origin     BundleOrigin
	Status     VersionStatus
	Messages   []string
	Tag        string
	KeyName    string
	// ManifestSHA256 is empty until the version is signed.
	ManifestSHA256 string
	ServiceID      string
	CreatedBy      string
	Created        time.Time
	Updated        time.Time
	ArtifactCount  int
	// CurrentStage, CurrentPromotion and ReleaseStatus describe the
	// version's latest promotion. The lifecycle service writes them with the
	// promotion; no store derives them. CurrentStage is empty and
	// CurrentPromotion zero for a version never promoted.
	CurrentStage     string
	CurrentPromotion time.Time
	ReleaseStatus    ReleaseStatus
}

// Draft reports whether the version can still take sources.
func (v Version) Draft() bool { return v.Status == VersionDraft }

// Property is one key of a file's or a promotion's properties with its
// values.
type Property struct {
	Key    string
	Values []string
}

// VersionFile is one file of a version: a subject of its statement.
type VersionFile struct {
	PackageType      string
	Path             string
	SourceRepository string
	SHA256           string
	Size             int64
	PackageName      string
	PackageVersion   string
	// Role is the subject's artifactRole, "STANDALONE" as captured.
	Role      string
	SourceIDs []int
	// Position is the subject's place in the statement, the order a
	// version's files are listed in.
	Position   int
	Properties []Property
	// SourceCreated is when the file was created at its path in
	// SourceRepository, to the millisecond: what chooses between it and a
	// file a draft update adds at the same package type and path. Zero for
	// a file taken from another release bundle, which has no such time and
	// so loses to a repository's file.
	SourceCreated time.Time
}

// SubjectURI is the file's uri in the statement.
func (f VersionFile) SubjectURI() string { return "artifacts/" + f.PackageType + "/" + f.Path }

// StoredPath is where the version k keeps its copy of the file in the
// storing repository.
func (f VersionFile) StoredPath(k VersionKey) string { return k.Folder() + "/" + f.SubjectURI() }

// PromotionStatus is where a promotion is in its life.
type PromotionStatus string

// The promotion statuses. PromotionMoved is a completed promotion whose
// files a later promotion of its version moved away: it lists no file and
// is not the version's stage, until a rollback of that move puts the files
// back and the status is PromotionCompleted again.
const (
	PromotionStarted   PromotionStatus = "STARTED"
	PromotionCompleted PromotionStatus = "COMPLETED"
	PromotionFailed    PromotionStatus = "FAILED"
	PromotionMoved     PromotionStatus = "MOVED"
)

// Live reports whether a promotion in this status holds the files it lists:
// one that completed, and one still placing them.
func (s PromotionStatus) Live() bool { return s == PromotionCompleted || s == PromotionStarted }

// The operations of a promotion: copy leaves the files of the version's
// previous promotion where they are, move removes them.
const (
	PromotionCopy = "copy"
	PromotionMove = "move"
)

// The overwrite strategies of a promotion, for a target path that holds
// other content: OverwriteDisabled and OverwriteLatest refuse, OverwriteAll
// replaces it.
const (
	OverwriteDisabled = "disabled"
	OverwriteLatest   = "latest"
	OverwriteAll      = "all"
)

// OverwrittenByProperty is the property a file gets when a promotion with
// OverwriteAll replaces other content at its path; its value names the
// version promoted, "<project key or default>/<name>:<version>".
const OverwrittenByProperty = "promotion.overwrittenBy"

// Promotion is one promotion of a version to a stage. Key and Created
// identify it; Created has millisecond precision.
type Promotion struct {
	Key     VersionKey
	Created time.Time
	Stage   string
	// SourceStage is the stage of the version's previous promotion, empty
	// for its first.
	SourceStage          string
	Status               PromotionStatus
	Messages             []string
	Operation            string
	IncludedRepositories []string
	ExcludedRepositories []string
	Properties           []Property
	KeyName              string
	ServiceID            string
	CreatedBy            string
	// OverwriteStrategy, IncludedPaths and ExcludedPaths are the request's,
	// kept because the work that places the files plans them again.
	OverwriteStrategy            string
	IncludedPaths, ExcludedPaths []string
	// FinalizedDraft says the request made a draft final: the work then
	// copies the version's files before it places any.
	FinalizedDraft bool
}

// PromotedFile is one file at a promotion's target.
type PromotedFile struct {
	Repository  string
	Path        string
	SHA256      string
	PackageType string
	// Placed is false when the target already held the same content:
	// deleting the promotion leaves such a file, and the promotion protects
	// it all the same while it stands.
	Placed bool
	// MovedBy is the creation time of the promotion whose move took the
	// file from this one, zero when none did. A file that was moved is not
	// listed and not protected; a rollback of that move puts it back.
	MovedBy time.Time
	// Overwritten says a later promotion replaced the content at the path.
	// The file stays listed with the SHA-256 this promotion placed, and no
	// longer belongs to it: it is not protected for this promotion, and
	// deleting the promotion leaves it.
	Overwritten bool
}

// Holds reports whether the promotion that lists f still holds the file:
// no move took it and no later promotion replaced it.
func (f PromotedFile) Holds() bool { return f.MovedBy.IsZero() && !f.Overwritten }

// PromotionFile is one promotion with the file it lists at a path.
type PromotionFile struct {
	Promotion Promotion
	File      PromotedFile
}

// DeletedVersion is a deleted version as it was, kept so that it can be
// restored.
type DeletedVersion struct {
	Version   Version
	Files     []VersionFile
	DeletedBy string
	DeletedAt time.Time
	// ManifestProperties are the properties the version's signed statement
	// carried in the storing repository, which no other record holds.
	ManifestProperties []Property
	// Held is the SHA-256 of every hold taken on the version's content, one
	// entry for each hold, so content two files share is listed twice.
	// Whoever removes the entry releases each.
	Held []string
}

// VersionGroup is one bundle name of a storing repository with a summary of
// its versions, in any status. Its latest version is the one created last,
// and among versions created in the same millisecond the one whose version
// sorts last.
type VersionGroup struct {
	Name string
	// LatestVersion, Created, Draft and ServiceID are the latest version's.
	LatestVersion string
	Created       time.Time
	Draft         bool
	ServiceID     string
	// Versions is how many versions the name has.
	Versions int
}

// Permissions are what a caller may do with a version beyond reading it.
type Permissions struct{ Create, Promote, Distribute, Delete, Annotate bool }

// Millis returns t as the stores keep a release bundle v2 time: in UTC,
// truncated to the millisecond. The zero time stays zero.
func Millis(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Millisecond)
}

// Normal returns v as every store keeps and returns it: with its times as
// Millis gives them.
func (v Version) Normal() Version {
	v.Created, v.Updated = Millis(v.Created), Millis(v.Updated)
	v.CurrentPromotion = Millis(v.CurrentPromotion)
	return v
}

// Normal returns p as every store keeps and returns it: with its creation
// time as Millis gives it.
func (p Promotion) Normal() Promotion {
	p.Created = Millis(p.Created)
	return p
}

// Normal returns d as every store keeps and returns it: with its own time,
// its version's and its files' as Millis gives them.
func (d DeletedVersion) Normal() DeletedVersion {
	d.Version, d.DeletedAt = d.Version.Normal(), Millis(d.DeletedAt)
	files := make([]VersionFile, len(d.Files))
	for i, f := range d.Files {
		f.SourceCreated = Millis(f.SourceCreated)
		files[i] = f
	}
	if d.Files != nil {
		d.Files = files
	}
	return d
}
