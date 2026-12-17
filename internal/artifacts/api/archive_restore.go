package api

import "context"

// ArchiveRestorePath is an explicit file path in the archive namespace.
type ArchiveRestorePath struct {
	Namespace, Repository, Path string
}

// ArchiveRestoreFile identifies an immutable archived file in a restore job.
// Path is its archived <repository>/<path>, the itemsToRestore form without
// the namespace; it only names the file in a failed unit's reason (#2297).
type ArchiveRestoreFile struct {
	ID   int64  `json:"id"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
	Path string `json:"path,omitempty"`
}

// ArchiveRestoreDestination pins the repository lifetime admitted for a unit.
type ArchiveRestoreDestination struct {
	Repository         string `json:"repository"`
	ProjectKey         string `json:"project_key,omitempty"`
	ProjectIncarnation string `json:"project_incarnation,omitempty"`
	Incarnation        string `json:"incarnation"`
	Prefix             string `json:"prefix,omitempty"`
	Rule               string `json:"rule"`
}

// ArchiveRestoreUnit is one artifact or one atomic package version.
type ArchiveRestoreUnit struct {
	Files        []ArchiveRestoreFile        `json:"files"`
	Destinations []ArchiveRestoreDestination `json:"destinations"`
	WholeVersion bool                        `json:"whole_version,omitempty"`
}

// ArchiveRestoreChecks refreshes the original caller for each boundary and
// commits durable progress in the same transaction as the restored unit.
type ArchiveRestoreChecks struct {
	Authorize func(context.Context) (context.Context, error)
	Record    func(context.Context, ArchiveRestoreDestination) error
}

// ArchiveRestorer stages verified bytes and publishes one immutable unit.
type ArchiveRestorer interface {
	RestoreArchiveUnit(context.Context, ArchiveRestoreUnit, ArchiveRestoreChecks) error
}

// ArchiveRestoreLocation is one requested repository and path prefix.
type ArchiveRestoreLocation struct {
	Repository, Prefix, Rule string
}

// ArchiveRestoreSelection identifies the already validated legacy paths, or
// the Smart Archiving manifest names of whole versions in Namespace within
// Scope, and the bound for their expansion.
type ArchiveRestoreSelection struct {
	Paths        []ArchiveRestorePath
	Manifests    []string
	Namespace    string
	Scope        ArchivedScope
	WholeVersion bool
	MaxFiles     int
}

// ArchiveRestorePlan specifies an original or explicit destination for the
// selected files. Admission binds the current repository lifetime.
type ArchiveRestorePlan struct {
	Selection ArchiveRestoreSelection
	Original  bool
	Target    ArchiveRestoreLocation
	Fallback  ArchiveRestoreLocation
}

// ArchiveRestore combines metadata-only planning and verified publication.
type ArchiveRestore interface {
	ArchiveRestorer
	PlanArchiveRestore(ctx context.Context, request ArchiveRestorePlan) ([]ArchiveRestoreUnit, error)
}
