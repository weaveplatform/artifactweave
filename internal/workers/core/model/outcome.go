package model

import "encoding/json"

// Decision is what a before-action worker decided: its status, as the
// numeric enum JFrog's types give it (PROCEED = 1, STOP = 2, WARN = 3).
// The zero Decision is none, as an extra the script left out.
type Decision int

// The decisions, in the numeric order of research 17's status enum.
const (
	Proceed Decision = iota + 1
	Stop
	Warn
)

// String returns the bare status name, "" for none.
func (d Decision) String() string {
	switch d {
	case Proceed:
		return "PROCEED"
	case Stop:
		return "STOP"
	case Warn:
		return "WARN"
	}
	return ""
}

// Outcome is one engine run as its trigger applies it: the worker's
// normalised answer, or why it gave none.
type Outcome struct {
	// Decision is the before-action's status. It is Proceed for every other
	// action, for a worker that was not run, and for one that failed: a
	// failed before-action never refuses the operation (baseline rule 8).
	Decision Decision
	// Message is the script's message: a STOP's refusal text.
	Message string
	// ModifiedRepoPath, RequestHeaders and ExecutionStatus are the extras
	// of the actions whose response type defines them, as the script
	// returned them; nil or zero otherwise.
	ModifiedRepoPath json.RawMessage
	RequestHeaders   json.RawMessage
	ExecutionStatus  Decision
	// Data is GENERIC_EVENT's value, unchanged.
	Data json.RawMessage
	// TraceID names the execution; empty when the worker was not run.
	TraceID string
	// ErrorCode and ErrorMessage are set when the execution failed.
	ErrorCode    string
	ErrorMessage string
	// Ran reports whether the engine admitted the execution; false for a
	// worker skipped by its filter, the call chain or its depth, which
	// costs nothing and is not recorded.
	Ran bool
}

// Failed reports whether the execution failed.
func (o Outcome) Failed() bool { return o.ErrorCode != "" }
