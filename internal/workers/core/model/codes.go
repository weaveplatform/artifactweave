package model

// The error codes of a failed execution, the values of the spec's
// WorkerExecutionResult and WorkerExecutionHistoryEntry errorCode. The
// sandbox fails executions with them and the engine records them; they live
// in the model because core may not import the sandbox adapter.
const (
	CodeMemoryLimit      = "WORKER_MEMORY_LIMIT"
	CodeCPULimit         = "WORKER_CPU_LIMIT"
	CodeExecutionTimeout = "WORKER_EXECUTION_TIMEOUT"
	CodeQueueTimeout     = "WORKER_QUEUE_TIMEOUT"
	CodeKilled           = "WORKER_KILLED"
	CodeFloatingPromise  = "WORKER_FLOATING_PROMISE"
	CodeScriptError      = "WORKER_SCRIPT_ERROR"
	CodePayloadTooLarge  = "WORKER_PAYLOAD_TOO_LARGE"
)

// MsgPoolClosing is JFrog's answer to a task its worker pool refuses while
// closing (research 17, line 327); the pool pairs it with CodeKilled [I].
// The engine tells this killed execution from any other by it, because only
// this one is worth retrying: a later run meets a new pool.
const MsgPoolClosing = "Worker pool rejected the task as it is in closing state"

// codeMessages holds JFrog's fixed errorMessage of each code that has one,
// as api/src/worker/paths-workers.yaml quotes them. A script error carries
// the script's own message, and JFrog publishes no text for an oversized
// payload.
var codeMessages = map[string]string{
	CodeMemoryLimit:      "Worker used too much memory",
	CodeCPULimit:         "Worker used too much cpu time",
	CodeExecutionTimeout: "Worker execution timeout",
	CodeQueueTimeout:     "Worker waited for too long in the queue",
	CodeKilled:           "The worker has been killed unexpectedly",
	CodeFloatingPromise:  "Floating promises are not allowed. Make sure to await all promises",
}

// ErrorFor returns code with JFrog's fixed message for it, or an empty
// message for a code JFrog gives none (CodeScriptError, CodePayloadTooLarge
// and any unknown code), whose caller supplies its own. The helper, the
// pool and the engine's own failures take a code's message from here, so a
// code never carries another code's message.
func ErrorFor(code string) (string, string) {
	return code, codeMessages[code]
}
