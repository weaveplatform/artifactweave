package project

import (
	"fmt"
	"strings"
)

// ErrInUse reports an environment that a repository or a role still names.
// It is an ErrInvalid too, which is what the project environment operations
// have always answered for it.
var ErrInUse = fmt.Errorf("in use: %w", ErrInvalid)

// InUseError refuses to delete a project environment something still names.
// It carries what names it, which the stage operations show and Error,
// the text of the project environment operations, does not.
type InUseError struct {
	// Environment is the environment's stored name.
	Environment string
	// Repository is the repository that names it, "" when a role does.
	Repository string
	// Role is the project role that names it, "" when a repository does.
	Role string
}

// Error is the reason in the Access API's v1 answer.
func (e *InUseError) Error() string {
	what := "repository"
	if e.Role != "" {
		what = "role"
	}
	return fmt.Sprintf("environment %q is assigned to a %s: %s", e.Environment, what, ErrInvalid)
}

// Unwrap makes the refusal an ErrInUse.
func (e *InUseError) Unwrap() error { return ErrInUse }

// LimitError refuses one more environment than a project may have.
type LimitError struct {
	// Scope is whose limit it is: project.
	Scope string
	// Limit is how many environments may exist.
	Limit int
}

// Error is the reason in the Access API's v1 answer.
func (e *LimitError) Error() string {
	return fmt.Sprintf("at most %d %s environments may exist: %s", e.Limit, e.Scope, ErrInvalid)
}

// Unwrap makes the refusal an ErrInvalid.
func (e *LimitError) Unwrap() error { return ErrInvalid }

// InLifecycleError refuses to rename or delete a project environment that a
// lifecycle promotes through.
type InLifecycleError struct {
	// Environment is the environment's stored name.
	Environment string
}

// Error is the Access API's v1 answer, which clients see as it is. It has
// the words of the global environments' refusal.
func (e *InLifecycleError) Error() string {
	return fmt.Sprintf("environment %q is used in a lifecycle: in use", e.Environment)
}

// Unwrap makes the refusal an ErrInUse.
func (e *InLifecycleError) Unwrap() error { return ErrInUse }

// HoldsRepositoriesError refuses to delete a project that repositories belong
// to.
type HoldsRepositoriesError struct {
	// Repositories are their keys, in the order the answer names them.
	Repositories []string
}

// Error is the Access API's answer, in the words captured on JFrog 7.184.0.
// What holds the project is called a resource there: "repo/" and the key.
func (e *HoldsRepositoriesError) Error() string {
	return "Project containing resources can't be removed: [repo/" + strings.Join(e.Repositories, ", repo/") + "]"
}

// Unwrap makes the refusal an ErrInvalid.
func (e *HoldsRepositoriesError) Unwrap() error { return ErrInvalid }
