package httpkit

import (
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// busyFault is an answer to a failure that a busy store caused. It reads and
// unwraps as the answer, so that code which classifies the answer, such as a
// virtual repository's walk, sees no difference.
type busyFault struct{ answer error }

func (e *busyFault) Error() string { return e.answer.Error() }

func (e *busyFault) Unwrap() error { return e.answer }

// MarkBusy returns answer, what a handler answers to the failure cause, and
// remembers on it that the store stayed busy for as long as it waits
// (kernel.ErrStoreBusy), so that BusyRead can answer a read with a 503. A
// handler that keeps an unexpected error as its answer passes it as both. The
// mark is needed because an answer no longer names its cause, and because only
// the routes that set it change their answer. A cause may itself be a marked
// answer: a virtual repository answers anew for what a member's read answered,
// and that answer names the busy store by its mark alone.
func MarkBusy(cause, answer error) error {
	if answer == nil || !errors.Is(cause, kernel.ErrStoreBusy) && !errors.As(cause, new(*busyFault)) {
		return answer
	}
	return &busyFault{answer}
}

// BusyRead returns what r answers for err. A GET or HEAD that failed because
// the store was busy (MarkBusy) has changed nothing that matters and can
// succeed a moment later, so it gets 503 with Retry-After, as admission and
// authorization do (decision 0043); err goes to the access log, which a typed
// answer does not reach on its own. Any other request keeps err: a write's
// answer says nothing about whether its effect was kept.
func BusyRead(r *http.Request, err error) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || !errors.As(err, new(*busyFault)) {
		return err
	}
	NoteCause(r.Context(), err)
	busy := apierror.New(http.StatusServiceUnavailable, "Storage is temporarily unavailable")
	busy.RetryAfterSeconds = 1
	return busy
}
