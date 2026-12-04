package api

import "time"

// ArchivedPackageQuery narrows discovery within the caller's authorized scope.
type ArchivedPackageQuery struct {
	PackageType  string
	Repositories []string
	Name         string
	Version      *string
	TimeFrom     *int64
	TimeTo       *int64
}

// ArchivedPackageVersion describes one archived copy of an ecosystem version.
type ArchivedPackageVersion struct {
	Namespace, Repository, PackageType, Name, Version string
	ArchiveTime                                       time.Time
	ExecutionID                                       int64
}
