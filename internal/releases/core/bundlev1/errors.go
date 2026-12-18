package bundlev1

import (
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// invalidError is a refusal of the request as sent. Its text is the
// client's whole message, without kernel.ErrInvalid's own text, which the
// handlers would otherwise send after it; it still matches ErrInvalid and
// any cause it wraps.
type invalidError struct {
	msg   string
	cause error
}

func (e *invalidError) Error() string { return e.msg }

func (e *invalidError) Unwrap() []error {
	if e.cause == nil {
		return []error{kernel.ErrInvalid}
	}
	return []error{kernel.ErrInvalid, e.cause}
}

// ErrKept is the refusal to delete a version marked keep while bundle
// retention is enabled; Artifactory's route answers it with 400 and the
// Distribution routes with 403.
var ErrKept = errors.New("the release bundle version is marked keep and retention is enabled")

func invalidf(format string, a ...any) error {
	return &invalidError{msg: fmt.Sprintf(format, a...)}
}

// queryError names the query, the i-th of the spec, whose resolution
// failed. A refusal of its AQL stays a refusal whose text is the client's;
// any other failure keeps its own error, its typed status included.
func queryError(i int, err error) error {
	if errors.Is(err, kernel.ErrInvalid) {
		return &invalidError{msg: fmt.Sprintf("query %d: %s", i+1, err.Error()), cause: err}
	}
	return fmt.Errorf("query %d: %w", i+1, err)
}
