package retention

import (
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// invalidError is a refusal of the request as sent. Its text is the
// client's whole message, without kernel.ErrInvalid's own text, which the
// handlers would otherwise send after it; it still matches ErrInvalid.
type invalidError struct{ msg string }

func (e *invalidError) Error() string { return e.msg }

func (e *invalidError) Unwrap() error { return kernel.ErrInvalid }

func invalidf(format string, a ...any) error {
	return &invalidError{msg: fmt.Sprintf(format, a...)}
}
