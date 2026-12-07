package model

import (
	"encoding/json"
	"time"
)

// RunInput is one execution as a caller hands it to the sandbox.
type RunInput struct {
	// ExecutionID names the execution in the helper's frames and in the
	// history EXE-01 records.
	ExecutionID string
	// Data is the JSON the worker's default export receives; the sandbox
	// refuses it over the payload limit before any helper is used.
	Data json.RawMessage
	// BaseURL is context.baseUrl: runctx.Runtime.BaseURL, the base_url the
	// execution's ContextServices calls platformHttp against.
	BaseURL    string
	Action     string
	Debug      bool
	Properties map[string]string
	State      map[string]string
	// QueueDeadline, when set, ends the wait for a free helper before the
	// sandbox's own queue timeout would: the engine's wait for the worker's
	// single-flight slot has used part of that timeout already.
	QueueDeadline time.Time
}

// RunOutput is one execution's outcome. A failed execution is a RunOutput
// with ErrorCode set (a WORKER_* code and JFrog's message for it), never a
// Go error.
type RunOutput struct {
	Value        json.RawMessage
	Logs         []LogEntry
	ErrorCode    string
	ErrorMessage string
	// CPU and PeakHeap are what the helper measured; both are zero for an
	// execution that never reached a helper or whose helper was killed.
	CPU      time.Duration
	PeakHeap int64
	// StagedState is the worker state the script left; EXE-01 saves it only
	// when the execution succeeded.
	StagedState map[string]string
	// Queued is the wait for a free helper and Ran the time on it. Queued
	// does not count against the execution timeout [I].
	Queued time.Duration
	Ran    time.Duration
}

// LogEntry is one console call of an execution. Its JSON form is what an
// execution record's Logs holds, as a JSON array.
type LogEntry struct {
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
}
