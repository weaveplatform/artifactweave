package model

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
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

// WorkerFilter restricts an artifact-event worker to repositories and paths.
type WorkerFilter struct {
	RepoKeys        []string `json:"repo_keys,omitempty"`
	IncludePatterns []string `json:"include_patterns,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	AnyLocal        bool     `json:"any_local,omitempty"`
	AnyRemote       bool     `json:"any_remote,omitempty"`
	AnyFederated    bool     `json:"any_federated,omitempty"`
}

// Matches reports whether an event on itemPath in repository repoKey of
// class c selects the worker.
func (f WorkerFilter) Matches(repoKey string, c repo.Class, itemPath string) bool {
	repoOK := slices.Contains(f.RepoKeys, repoKey) ||
		(f.AnyLocal && c == repo.Local) ||
		(f.AnyRemote && c == repo.Remote) ||
		(f.AnyFederated && c == repo.Federated)
	if !repoOK {
		return false
	}
	return matchPatterns(f.IncludePatterns, f.ExcludePatterns, itemPath)
}

// matchPatterns is what the federation model's PatternFilter.Matches does
// for an access federation target: name passes when it matches an include
// glob (path.Match), or there is none, and no exclude glob. The workers
// model keeps its own copy because a module imports another only through
// that module's api (decision 0044, dependency rule 6), and the federation
// api does not carry PatternFilter. A change to the matching rule changes
// both, and TestUnitWorkerFilterGlobsMatchFederations (internal/app) fails
// until it does.
func matchPatterns(include, exclude []string, name string) bool {
	match := func(p string) bool { ok, err := path.Match(p, name); return err == nil && ok }
	if len(include) > 0 && !slices.ContainsFunc(include, match) {
		return false
	}
	return !slices.ContainsFunc(exclude, match)
}

// Worker is a TypeScript hook run by the embedded runtime.
type Worker struct {
	Key          string
	Action       WorkerAction
	SourceCode   string
	Enabled      bool
	Description  string
	Debug        bool
	Shared       bool
	ProjectKey   string
	Filter       WorkerFilter
	ProgramHash  string
	Failures     int
	BlockedUntil time.Time
	Created      time.Time
	Updated      time.Time
}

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
)

// WorkerExecution is one recorded run of a worker.
type WorkerExecution struct {
	ID        string
	WorkerKey string
	Action    WorkerAction
	Trigger   WorkerTrigger
	Status    string
	Started   time.Time
	Duration  time.Duration
	Payload   []byte
	Result    []byte
	Logs      []byte
	Error     string
}
