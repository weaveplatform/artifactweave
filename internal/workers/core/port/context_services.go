package port

import (
	"context"
	"encoding/json"
)

// ContextServices answers the context calls one worker execution makes
// through its helper: service and method name the context member, args
// and the result are JSON. The pool calls it for every Call frame; the
// engine builds one per execution.
type ContextServices interface {
	Call(ctx context.Context, service, method string, args json.RawMessage) (json.RawMessage, error)
}
