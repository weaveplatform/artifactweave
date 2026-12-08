package catalogue

import (
	"slices"
	"strings"
	"sync"
)

// Application is the service that raises an action, as ActionMetadata's
// action.application names it.
type Application string

// The applications research 17's action table names.
const (
	Artifactory Application = "artifactory"
	Access      Application = "access"
	Runtime     Application = "runtime"
	Worker      Application = "worker"
)

// FilterType is the filterCriteria member an action takes.
type FilterType string

// The filter types of ActionMetadata.filterType; FilterNone is an action that
// takes no filter.
const (
	FilterNone     FilterType = ""
	FilterRepo     FilterType = "FILTER_REPO"
	FilterSchedule FilterType = "SCHEDULE"
)

// Result is what a worker for an action returns.
type Result int

// The result kinds of research 17's action table.
const (
	// ResultStatus is a before-action's {status, message}: the status is
	// one of the action's three Statuses.
	ResultStatus Result = iota + 1
	// ResultMessage is an after-action's or SCHEDULED_EVENT's {message}.
	ResultMessage
	// ResultFree is GENERIC_EVENT's value, whatever the worker returns.
	ResultFree
)

// Action is one catalogue entry: what GET /worker/api/v2/actions describes.
type Action struct {
	Name        string
	Application Application
	Description string
	// Async is true for an action that runs after its operation committed
	// and cannot change it.
	Async bool
	// FilterType and MandatoryFilter say which filterCriteria member the
	// action takes and whether it must be given.
	FilterType      FilterType
	MandatoryFilter bool
	// SupportProjects is true when a project administrator may save a
	// worker for the action.
	SupportProjects bool
	// RequestType names the input type TypesDefinitions declares.
	RequestType string
	// ExecutionRequestType is what ActionMetadata reports of RequestType:
	// the same name, except for the worker application's actions, for
	// which the client's captures report none.
	ExecutionRequestType string
	Result               Result
	// StatusFamily prefixes a ResultStatus action's status names:
	// DOWNLOAD gives DOWNLOAD_PROCEED, DOWNLOAD_STOP and DOWNLOAD_WARN;
	// empty gives the bare PROCEED, STOP and WARN.
	StatusFamily string
	// Extras are the members of the response besides status and message
	// that the action defines (modifiedRepoPath, requestHeaders,
	// executionStatus), in declaration order; the engine keeps only these
	// from what a worker returns.
	Extras []string
	// SamplePayload, SampleCode and TypesDefinitions are artifactweave's own
	// text, written from research 17's payload and return types.
	SamplePayload    string
	SampleCode       string
	TypesDefinitions string
	// WikiURL is empty: artifactweave has no page per action [I].
	WikiURL string
}

// Statuses returns the status names of a ResultStatus action in their
// numeric order, PROCEED = 1, STOP = 2 and WARN = 3, and nil for any other
// action. A worker may return either the number or the name.
func (a Action) Statuses() []string {
	if a.Result != ResultStatus {
		return nil
	}
	out := make([]string, 0, len(verdicts))
	for _, v := range verdicts {
		out = append(out, statusName(a.StatusFamily, v))
	}
	return out
}

// verdicts are the status suffixes in numeric order.
var verdicts = []string{"PROCEED", "STOP", "WARN"}

func statusName(family, verdict string) string {
	if family == "" {
		return verdict
	}
	return family + "_" + verdict
}

// aliases are the four names the published reference lists but no sample or
// capture uses (research 17, Action catalogue). They are accepted on save and
// stored as the action each one most plausibly names [I]; they are never
// listed.
var aliases = map[string]string{
	"AFTER_SAVE":                          "AFTER_CREATE",
	"BEFORE_UPLOAD_REQUEST":               "BEFORE_UPLOAD",
	"BEFORE_REMOTE_INFO_REQUEST":          "BEFORE_REMOTE_INFO",
	"AFTER_WORKLOAD_STATE_CHANGE_REQUEST": "AFTER_WORKLOAD_STATE_CHANGE",
}

// built is the catalogue, built once from the table in actions.go.
var built = sync.OnceValues(func() ([]Action, map[string]int) {
	actions := make([]Action, 0, len(table))
	for _, e := range table {
		actions = append(actions, e.action())
	}
	slices.SortFunc(actions, func(a, b Action) int { return strings.Compare(a.Name, b.Name) })
	index := make(map[string]int, len(actions))
	for i, a := range actions {
		index[a.Name] = i
	}
	return actions, index
})

// All returns the 43 canonical actions sorted by name, in a new slice.
func All() []Action {
	actions, _ := built()
	return slices.Clone(actions)
}

// Names returns the canonical action names, sorted.
func Names() []string {
	actions, _ := built()
	out := make([]string, len(actions))
	for i, a := range actions {
		out[i] = a.Name
	}
	return out
}

// Canonical returns the canonical name of name, which is name itself for a
// listed action and the action an alias stands for otherwise, and false for
// a name the catalogue does not know. Names are case-sensitive, as the
// client compares them.
func Canonical(name string) (string, bool) {
	if target, ok := aliases[name]; ok {
		return target, true
	}
	_, index := built()
	if _, ok := index[name]; !ok {
		return "", false
	}
	return name, true
}

// Spellings returns the names a worker of the canonical action name may be
// stored under, sorted: name and the aliases that stand for it. A save
// keeps an alias as sent (API-03), so a trigger lists each spelling.
func Spellings(name string) []string {
	out := []string{name}
	for alias, target := range aliases {
		if target == name {
			out = append(out, alias)
		}
	}
	slices.Sort(out)
	return out
}

// RepositoryScoped reports whether the canonical action name concerns a
// whole repository rather than an item in one: the six BEFORE_REPO_* and
// AFTER_REPO_* actions (HOOK-06). Their filter's repoKeys and any*
// switches select the changed repository, and its include and exclude
// patterns, which address paths, do not apply [I].
func RepositoryScoped(name string) bool {
	return strings.HasPrefix(name, "BEFORE_REPO_") || strings.HasPrefix(name, "AFTER_REPO_")
}

// BuildScoped reports whether the canonical action name concerns a
// build-info run rather than an item: BEFORE_BUILD_INFO_SAVE and
// AFTER_BUILD_INFO_SAVE (HOOK-07). Both run for every published build.
// AFTER_BUILD_INFO_SAVE refuses a filter at save; BEFORE_BUILD_INFO_SAVE
// accepts the optional FILTER_REPO every artifactory action offers, and it
// is ignored [I]: a run is in no repository a filter could name but its
// project's build-info repository.
func BuildScoped(name string) bool {
	return name == "BEFORE_BUILD_INFO_SAVE" || name == "AFTER_BUILD_INFO_SAVE"
}

// Lookup returns the action name names, through its alias when it is one.
func Lookup(name string) (Action, bool) {
	canonical, ok := Canonical(name)
	if !ok {
		return Action{}, false
	}
	actions, index := built()
	return actions[index[canonical]], true
}
