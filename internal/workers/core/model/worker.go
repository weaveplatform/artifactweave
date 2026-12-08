package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
)

// ErrInvalidWorker reports a worker definition or state the runtime refuses.
var ErrInvalidWorker = errors.New("invalid worker")

// WorkerAction is the hook a worker runs on, in JFrog's names
// (BEFORE_DOWNLOAD, AFTER_CREATE, GENERIC_EVENT and so on).
type WorkerAction string

// Before reports whether the action runs synchronously before the operation
// and can refuse it (decision 0026): the BEFORE_ actions and the ALT_ actions,
// which run before a remote's answer is used and return PROCEED, STOP or WARN
// as they do (research 17, Worker action table).
func (a WorkerAction) Before() bool {
	return strings.HasPrefix(string(a), "BEFORE_") || strings.HasPrefix(string(a), "ALT_")
}

// Worker limits from decision 0026, matching JFrog's defaults.
const (
	MaxWorkerSource     = 100000
	MaxWorkerStateItems = 10
	MaxWorkerStateKey   = 40
	MaxWorkerStateValue = 250
)

// WorkerFilter is a worker's filterCriteria.artifactFilterCriteria: the
// repositories and paths an artifact-event worker runs for. It keeps exactly
// what was sent, because the Terraform provider reads the definition back
// and plans a change for any difference: a switch sent as false stays false
// rather than becoming absent, and a list sent empty stays empty (non-nil)
// rather than becoming absent (nil).
type WorkerFilter struct {
	// Present records whether an artifactFilterCriteria object was sent at
	// all; the zero filter was not.
	Present         bool
	RepoKeys        []string
	IncludePatterns []string
	ExcludePatterns []string
	AnyLocal        *bool
	AnyRemote       *bool
	AnyFederated    *bool
}

// Matches reports whether an event on itemPath in repository repoKey of
// class c selects the worker. A switch that was not sent counts as false.
// includePatterns and excludePatterns are Ant patterns, as the
// specification states and repository patterns read them (baseline rule
// 6): "**" crosses folders, so "**/*.jar" matches a.jar and org/acme/a.jar.
func (f WorkerFilter) Matches(repoKey string, c repo.Class, itemPath string) bool {
	if !f.MatchesRepository(repoKey, c) {
		return false
	}
	return matchPatterns(f.IncludePatterns, f.ExcludePatterns, itemPath)
}

// MatchesRepository reports whether a change to repository repoKey of
// class c selects the worker: Matches without the path patterns, which a
// repository action has no path for [I] (HOOK-06).
func (f WorkerFilter) MatchesRepository(repoKey string, c repo.Class) bool {
	return slices.Contains(f.RepoKeys, repoKey) ||
		(isSet(f.AnyLocal) && c == repo.Local) ||
		(isSet(f.AnyRemote) && c == repo.Remote) ||
		(isSet(f.AnyFederated) && c == repo.Federated)
}

// AnyRepository reports whether one of the any* switches is true.
func (f WorkerFilter) AnyRepository() bool {
	return isSet(f.AnyLocal) || isSet(f.AnyRemote) || isSet(f.AnyFederated)
}

func isSet(b *bool) bool { return b != nil && *b }

// matchPatterns reports whether itemPath matches an include pattern, or
// there is none, and no exclude pattern. The patterns are compiled per
// call: a filter holds a handful, and an event checks one worker's once.
func matchPatterns(include, exclude []string, itemPath string) bool {
	match := func(p string) bool { return antpath.CompilePattern(p).Match(itemPath) }
	if len(include) > 0 && !slices.ContainsFunc(include, match) {
		return false
	}
	return !slices.ContainsFunc(exclude, match)
}

// Worker is a TypeScript hook run by the embedded runtime.
type Worker struct {
	Key string
	// Action is the action name as it was sent, an alias included
	// (catalogue.Canonical gives the action an alias stands for).
	Action      WorkerAction
	SourceCode  string
	Enabled     bool
	Description string
	Debug       bool
	Shared      bool
	ProjectKey  string
	Filter      WorkerFilter
	// Schedule is filterCriteria.schedule, nil when none was sent.
	Schedule *Schedule
	// Properties are the worker's properties, in clear text. The store
	// reads them back as nil when there are none.
	Properties map[string]string
	// ChainKey is the Chain the worker belonged to when it was read, empty
	// for none. The store fills it on every read and ignores it on writes:
	// membership changes only through the Chain operations. An execution
	// reads membership afresh rather than trusting a copy held in an index.
	ChainKey string
	// CreatedBy is the subject of the principal that created the worker:
	// the user whose permissions its platformToken will carry.
	CreatedBy string
	// Version is the v2 definition's version, nil when none was sent.
	Version     *WorkerVersion
	ProgramHash string
	// Failures counts the failures since FailureWindowStart. Backoff.Fail
	// keeps it, BlockedUntil, BackoffLevel and BackoffResetAt.
	Failures           int
	FailureWindowStart time.Time
	BlockedUntil       time.Time
	// BackoffLevel is the exponent of the last block, 2^level seconds;
	// zero before the first block.
	BackoffLevel int
	// BackoffResetAt is when the counting began: 24 hours later the
	// counters and the level start again.
	BackoffResetAt time.Time
	Created        time.Time
	Updated        time.Time
}

// Schedule is a SCHEDULED_EVENT worker's filterCriteria.schedule: a
// five-field cron expression (ValidateCron) and the IANA timezone it is read
// in.
type Schedule struct {
	Cron     string
	Timezone string
}

// DefaultTimezone is the timezone of a schedule sent without one: it is
// stored and returned, as the Terraform provider defaults it [J].
const DefaultTimezone = "UTC"

// WorkerVersion is the version a v2 definition carries, from `jf worker
// deploy`'s version flags. An execution reports it as executedVersion.
type WorkerVersion struct {
	Number      string
	CommitSha   string
	Description string
}

// The version field limits, in characters, which the options document
// reports as edition.maxVersion*Chars: the pinned client's
// testdata/options.json [J].
const (
	MaxVersionNumber      = 64
	MaxVersionCommitSha   = 128
	MaxVersionDescription = 256
)

// Blocked reports whether repeated failures have suspended the worker.
func (w Worker) Blocked(now time.Time) bool { return now.Before(w.BlockedUntil) }

// ValidateWorkerSource applies the size limit checked on save: 1 to limit
// characters, where limit is MaxWorkerSource unless configured. It counts
// characters, not bytes, as JFrog's limit does; a byte count would refuse a
// 100,000-character source written with multi-byte characters. The error
// matches both ErrInvalidWorker and ErrCompile, because a Compiler refuses an
// oversized source on save with the same answer as any other compile error.
func ValidateWorkerSource(src string, limit int) error {
	if src == "" || utf8.RuneCountInString(src) > limit {
		return fmt.Errorf("%w: %w", ErrInvalidWorker, CompileErrors{{
			Message: fmt.Sprintf("source must be 1 to %d characters", limit),
		}})
	}
	return nil
}

// ValidateWorkerState applies the per-worker state limits; an execution
// whose state breaks them fails and its state is not saved.
func ValidateWorkerState(state map[string]string) error {
	if len(state) > MaxWorkerStateItems {
		return fmt.Errorf(
			"%w: %d state items exceeds %d",
			ErrInvalidWorker,
			len(state),
			MaxWorkerStateItems,
		)
	}
	for k, v := range state {
		if k == "" || utf8.RuneCountInString(k) > MaxWorkerStateKey {
			return fmt.Errorf("%w: state key %q", ErrInvalidWorker, k)
		}
		if utf8.RuneCountInString(v) > MaxWorkerStateValue {
			return fmt.Errorf("%w: state value of %q is too long", ErrInvalidWorker, k)
		}
	}
	return nil
}

// WorkerTrigger is what started an execution.
type WorkerTrigger string

// Worker triggers.
const (
	TriggerEvent WorkerTrigger = "event"
	TriggerHTTP  WorkerTrigger = "http"
	TriggerTest  WorkerTrigger = "test"
	TriggerRerun WorkerTrigger = "rerun"
	// TriggerScheduled is a SCHEDULED_EVENT worker run by its cron
	// schedule (EXE-03).
	TriggerScheduled WorkerTrigger = "scheduled"
)

// The executionStatus of a run, as JFrog's execute response documents its
// enum [D] (executehttptriggeredworker.md: STATUS_UNSPECIFIED, STATUS_FAIL,
// STATUS_SUCCESS). The history entry and the test result use the same
// values.
const (
	StatusSuccess = "STATUS_SUCCESS"
	StatusFailure = "STATUS_FAIL"
)

// WorkerExecution is one recorded run of a worker: the spec's
// WorkerExecutionHistoryEntry with the run's payload, result and logs.
type WorkerExecution struct {
	// ID is the execution's id. The engine gives it the TraceID, so a
	// rerun's historyEntryId resolves by either.
	ID        string
	WorkerKey string
	Action    WorkerAction
	Trigger   WorkerTrigger
	// Status is StatusSuccess or StatusFailure.
	Status   string
	Started  time.Time
	Ended    time.Time
	Duration time.Duration
	Payload  []byte
	// Result is the script's value as JSON; a truncated one is a JSON
	// string holding the start of that text.
	Result []byte
	// Logs is a JSON array of LogEntry.
	Logs []byte
	// Error is the errorMessage; ErrorCode is the WORKER_* code of a
	// failed run.
	Error     string
	ErrorCode string
	// TraceID is the 128-bit hex id the engine gives the execution.
	TraceID string
	// TriggeredBy is the principal or token subject whose operation ran the
	// worker, or "scheduler".
	TriggeredBy string
	// TestRun marks a recorded test run.
	TestRun bool
	// ExecutedVersion is the worker's Version.Number when the run began.
	ExecutedVersion string
	// ProjectKey is the worker's project, empty at platform level.
	ProjectKey string
	// Truncated marks an entry cut to the history's entry size: its logs
	// first, then its result.
	Truncated bool
}
