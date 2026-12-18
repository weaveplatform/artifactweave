package api

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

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
	// ManifestName is the Smart Archiving manifest reference a package
	// restore takes for this copy.
	ManifestName string
}

// ArchivedPackageQueryError is a package archive search refused by validation;
// Message is the whole text clients see.
type ArchivedPackageQueryError struct{ Message string }

func (e *ArchivedPackageQueryError) Error() string { return e.Message }

// Unwrap classifies the refusal as invalid input.
func (e *ArchivedPackageQueryError) Unwrap() error { return kernel.ErrInvalid }

// ArchivedScope selects archived copies by the project their repository had
// when they were archived: an exact key and lifetime, or, when both are empty,
// global repositories and unclassified legacy copies. The caller authorizes
// the scope before it reaches the artifacts module.
type ArchivedScope struct {
	ProjectKey, Incarnation string
}

// ArchivedPackageSearch finds archived package versions within scope, newest
// archive first, without reading cold content.
type ArchivedPackageSearch func(context.Context, ArchivedScope, ArchivedPackageQuery) ([]ArchivedPackageVersion, error)
