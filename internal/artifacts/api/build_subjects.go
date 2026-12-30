package api

import "context"

// BuildSubjects finds the stored document of a build run, the file
// evidence about a build is attached to, for the evidence module.
type BuildSubjects interface {
	// BuildSubject finds a run's stored document among the runs the caller
	// in ctx may read (accessapi.DeciderFrom). project is the project key,
	// empty or "default" for the default project; number is the run's
	// number as published, never an alias. started is the request's
	// build_timestamp, digits only: up to ten are seconds and select the
	// most recently started run of that second, more are milliseconds.
	// Empty means the most recently started run of the number.
	//
	// kernel.ErrNotFound for no such run and for one the caller may not
	// read, which are the same answer; kernel.ErrInvalid for a started
	// that is not digits. A ctx without a decider is an error of its own,
	// never a miss.
	BuildSubject(ctx context.Context, project, name, number, started string) (EvidenceSubject, error)
	// BuildRepository is the key of the repository that holds the documents
	// of a project's builds, project being as in BuildSubject. It names the
	// repository whether or not it exists.
	BuildRepository(project string) string
}
