package sandbox

// The error codes of a failed execution, the values of the spec's
// WorkerExecutionResult and WorkerExecutionHistoryEntry errorCode.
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

// messages holds JFrog's fixed errorMessage of each code that has one, as
// api/src/worker/paths-workers.yaml quotes them. A script error carries the
// script's own message, and JFrog publishes no text for an oversized payload.
var messages = map[string]string{
	CodeMemoryLimit:      "Worker used too much memory",
	CodeCPULimit:         "Worker used too much cpu time",
	CodeExecutionTimeout: "Worker execution timeout",
	CodeQueueTimeout:     "Worker waited for too long in the queue",
	CodeKilled:           "The worker has been killed unexpectedly",
	CodeFloatingPromise:  "Floating promises are not allowed. Make sure to await all promises",
}

// ErrorFor returns code with JFrog's fixed message for it, or an empty
// message for a code JFrog gives none (CodeScriptError, CodePayloadTooLarge
// and any unknown code), whose caller supplies its own. The helper and the
// pool take a code's message from here, and the engine records the pair the
// pool returns, so a code never carries another code's message.
func ErrorFor(code string) (string, string) {
	return code, messages[code]
}
