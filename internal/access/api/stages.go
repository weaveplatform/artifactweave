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

// Stages reads lifecycle stages for the other modules. Every call joins the
// transaction ctx carries.
type Stages interface {
	// Stage finds a stage visible to project: a global one, or the project's
	// own; kernel.ErrNotFound otherwise. Names compare without regard to case.
	Stage(ctx context.Context, project, name string) (Stage, error)
}
