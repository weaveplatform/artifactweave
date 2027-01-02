package onemodel

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The members of extensions, captured on JFrog 7.184.0: every refusal there
// has the one code, whatever was wrong, and names the one service.
const (
	serviceName = "jfevd"
	codeRefused = "DOWNSTREAM_SERVICE_ERROR"
)

// internalError is what a client reads of a fault of the server.
const internalError = "internal error"

// refusal is a resolver's error that the client is meant to read. Any
// other error is a fault: finish hides its text.
type refusal struct{ message string }

func (r *refusal) Error() string { return r.message }

// Extensions gives the response error its extensions; the library copies
// them.
func (r *refusal) Extensions() map[string]any {
	return map[string]any{"serviceName": serviceName, "code": codeRefused}
}

func invalid(format string, a ...any) error {
	return &refusal{message: fmt.Sprintf(format, a...)}
}

// refused turns the reader's errors that the caller caused into refusals
// and returns any other as it is.
func refused(err error) error {
	switch {
	case errors.Is(err, kernel.ErrInvalidCursor):
		return invalid("after is not a cursor of this list")
	case errors.Is(err, evidenceapi.ErrSubjectNotFound):
		return invalid("subject not found")
	case errors.Is(err, evidenceapi.ErrTooManyRecords):
		return overBudget()
	case errors.Is(err, kernel.ErrForbidden):
		return invalid("access denied")
	}
	return err
}

// panicHandler turns a resolver's panic into a fault.
type panicHandler struct{}

// MakePanicError keeps the panic and its stack as the cause finish reports.
func (panicHandler) MakePanicError(_ context.Context, value any) *gqlerrors.QueryError {
	return &gqlerrors.QueryError{
		Message:       internalError,
		ResolverError: fmt.Errorf("panic: %v\n%s", value, debug.Stack()), //nolint:err113 // a panic has no sentinel
	}
}

// finish makes the library's errors the ones 7.x sends, and returns the
// causes of the faults among them, each once: a page's records fail
// together, for one cause.
func finish(resp *graphql.Response, query, operation string) error {
	var (
		causes []error
		seen   = map[string]bool{}
		doc    *document
	)
	for _, e := range resp.Errors {
		if e.Rule == "FieldsOnCorrectTypeRule" {
			// 7.x sends the message without the library's suggestion.
			e.Message, _, _ = strings.Cut(e.Message, " Did you mean")
		}
		if e.ResolverError == nil {
			continue
		}
		var known *refusal
		if !errors.As(e.ResolverError, &known) {
			e.Message = internalError
			e.Extensions = map[string]any{"serviceName": serviceName}
			if text := e.ResolverError.Error(); !seen[text] {
				seen[text] = true
				causes = append(causes, e.ResolverError)
			}
		}
		// The library gives a resolver's error its path and no location,
		// which 7.x sends too.
		if doc == nil {
			doc = parseDocument(query)
		}
		if loc, ok := doc.locate(operation, e.Path); ok {
			e.Locations = []gqlerrors.Location{loc}
		}
	}
	return errors.Join(causes...)
}
