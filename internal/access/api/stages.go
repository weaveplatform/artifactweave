package api

import (
	"context"
	"time"
)

// StageCategory says what a lifecycle stage is for.
type StageCategory string

// The stage categories the wire knows. StageCode is recognised and refused,
// as JFrog 7.x refuses it (research 47).
const (
	// StagePromote is a step a version is promoted through before release.
	StagePromote StageCategory = "promote"
	// StageRelease is the category of the release stage, PROD alone.
	StageRelease StageCategory = "release"
	// StageNone is a stage that no lifecycle promotes through.
	StageNone StageCategory = "none"
	// StageCode is JFrog's category for source code gates; no stage has it.
	StageCode StageCategory = "code"
)

// Stage is a lifecycle stage. It is the environment of the same name that
// repositories and roles are assigned to: one record with two views.
type Stage struct {
	// Name is the stage's name as it is stored.
	Name string
	// ProjectKey is the project that owns the stage, "" for a global one.
	ProjectKey string
	// Category is what the stage is for.
	Category StageCategory
	// Created is when the stage was created, to the millisecond. DEV, PROD and
	// a stage whose time was never recorded have the time the installation was
	// seeded.
	Created time.Time
	// Modified is when the stage last changed, under the rules of Created.
	Modified time.Time
}

// Lifecycle is the stages a version passes through before release. Its order
// is shown and not enforced (P24 ruling R2).
type Lifecycle struct {
	// ProjectKey is the project whose lifecycle it is, "" for the global one.
	ProjectKey string
	// ReleaseStage is the stage a version is released at, always PROD.
	ReleaseStage string
	// PromoteStages are the names of the promote stages in order. It can be
	// empty.
	PromoteStages []string
}

// Stages reads lifecycle stages for the other modules. Every call joins the
// transaction ctx carries.
type Stages interface {
	// Stage finds a stage visible to project: a global one, or the project's
	// own; kernel.ErrNotFound otherwise. Names compare without regard to case.
	Stage(ctx context.Context, project, name string) (Stage, error)
	// Lifecycle returns the lifecycle of project, "" for the global one;
	// kernel.ErrNotFound for an unknown project.
	Lifecycle(ctx context.Context, project string) (Lifecycle, error)
	// InLifecycle reports whether name is a promote stage or the release stage
	// of project's lifecycle, "" for the global one; kernel.ErrNotFound for an
	// unknown project. Names compare without regard to case, and a name that is
	// no stage at all is in no lifecycle.
	InLifecycle(ctx context.Context, project, name string) (bool, error)
}
