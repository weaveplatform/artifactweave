package openapi31

import (
	"errors"
	"fmt"
)

// Options selects the optional rules of Convert.
type Options struct {
	// Unwrap applies W1: an allOf holding one bare $ref becomes that $ref
	// with the wrapper's siblings beside it.
	Unwrap bool
}

// Edits counts how many times each rule fired.
type Edits struct {
	N1 int `json:"n1"`
	N2 int `json:"n2"`
	N3 int `json:"n3"`
	N4 int `json:"n4"`
	W1 int `json:"w1"`
}

// Total is the number of edits of every rule.
func (e Edits) Total() int { return e.N1 + e.N2 + e.N3 + e.N4 + e.W1 }

// RefusalError reports a construct Convert has no rule for, or a layout it
// cannot rewrite, by the line and key of the source fragment.
type RefusalError struct {
	Line   int
	Key    string
	Reason string
}

func (e *RefusalError) Error() string {
	return fmt.Sprintf("openapi31: line %d: %s: %s", e.Line, e.Key, e.Reason)
}

var errNotImplemented = errors.New("openapi31: Convert is not implemented")

// Convert rewrites one YAML fragment of an OpenAPI 3.0.3 description to
// OpenAPI 3.1.0 and reports how many times each rule fired. It returns an
// error and no output for a construct it has no rule for. Lines it does not
// edit keep their bytes.
func Convert(_ []byte, _ Options) ([]byte, Edits, error) {
	return nil, Edits{}, errNotImplemented
}
