package sandbox

import "github.com/weaveplatform/artifactweave/internal/workers/core/model"

// The error codes of a failed execution, the values of the spec's
// WorkerExecutionResult and WorkerExecutionHistoryEntry errorCode. They are
// the model's, which the engine records, under the names the helper and
// the pool use.
const (
	CodeMemoryLimit      = model.CodeMemoryLimit
	CodeCPULimit         = model.CodeCPULimit
	CodeExecutionTimeout = model.CodeExecutionTimeout
	CodeQueueTimeout     = model.CodeQueueTimeout
	CodeKilled           = model.CodeKilled
	CodeFloatingPromise  = model.CodeFloatingPromise
	CodeScriptError      = model.CodeScriptError
	CodePayloadTooLarge  = model.CodePayloadTooLarge
)

// ErrorFor returns code with JFrog's fixed message for it, or an empty
// message for a code JFrog gives none (CodeScriptError, CodePayloadTooLarge
// and any unknown code), whose caller supplies its own: model.ErrorFor. The
// helper and the pool take a code's message from here, and the engine
// records the pair the pool returns, so a code never carries another code's
// message.
func ErrorFor(code string) (string, string) {
	return model.ErrorFor(code)
}
