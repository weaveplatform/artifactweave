package roles

import "fmt"

// InUseError refuses to delete an environment something still names. It
// carries what names it, because the stage operations word the refusal
// differently from the environment operations, which show Error.
type InUseError struct {
	// Environment is the environment's stored name.
	Environment string
	// Repository is the repository that names it, "" when a role does.
	Repository string
	// Role is the global or project role that names it, "" when a repository does.
	Role string
}

// Error is the Access API's v1 answer, which clients see as it is.
func (e *InUseError) Error() string {
	what, name := "repository", e.Repository
	if e.Role != "" {
		what, name = "role", e.Role
	}
	return fmt.Sprintf("environment %q is assigned to %s %s: %s", e.Environment, what, name, ErrInUse)
}

// Unwrap makes the refusal an ErrInUse.
func (e *InUseError) Unwrap() error { return ErrInUse }

// LimitError refuses one more global environment than the instance may have.
type LimitError struct {
	// Scope is whose limit it is: global.
	Scope string
	// Limit is how many environments may exist.
	Limit int
}

// Error is the Access API's v1 answer, which clients see as it is.
func (e *LimitError) Error() string {
	return fmt.Sprintf("at most %d %s environments may exist: %s", e.Limit, e.Scope, ErrInvalid)
}

// Unwrap makes the refusal an ErrInvalid.
func (e *LimitError) Unwrap() error { return ErrInvalid }

// InLifecycleError refuses to rename or delete an environment that a
// lifecycle promotes through.
type InLifecycleError struct {
	// Environment is the environment's stored name.
	Environment string
}

// Error is the Access API's v1 answer, which clients see as it is.
func (e *InLifecycleError) Error() string {
	return fmt.Sprintf("environment %q is used in a lifecycle: %s", e.Environment, ErrInUse)
}

// Unwrap makes the refusal an ErrInUse.
func (e *InLifecycleError) Unwrap() error { return ErrInUse }
