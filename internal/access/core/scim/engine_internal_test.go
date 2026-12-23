package scim

import (
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestUnitSCIMParserGuard: a panic inside the parser becomes an error, which
// the callers answer as a malformed filter or path, instead of taking the
// process down.
func TestUnitSCIMParserGuard(t *testing.T) {
	_, err := guarded(func() (int, error) {
		var empty []byte
		return int(empty[1]), nil
	})
	if !errors.Is(err, errMalformed) {
		t.Fatalf("a panicking parse returned %v", err)
	}
	got, err := guarded(func() (int, error) { return 7, nil })
	if got != 7 || err != nil {
		t.Fatalf("a parse that returns: %d, %v", got, err)
	}
}

// TestUnitSCIMCompilerRefusesNoExpression: the compiler refuses a tree the
// parser's grammar does not produce, here no expression at all, instead of
// evaluating it.
func TestUnitSCIMCompilerRefusesNoExpression(t *testing.T) {
	c := compiler{code: TypeInvalidFilter, what: "filter"}
	_, err := c.expr(nil, nil, 0)
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Code != TypeInvalidFilter {
		t.Errorf("no expression: %v, want 400 invalidFilter", err)
	}
}

// TestUnitSCIMValueHelpers: the comparisons and identities over values a
// resource does not hold today (numbers decoded as Go integers, booleans and
// numbers as element values, an operator outside the ten) give the plain
// answer instead of a wrong match.
func TestUnitSCIMValueHelpers(t *testing.T) {
	for _, v := range []any{3.0, 3, int64(3)} {
		if f, ok := number(v); !ok || f != 3 {
			t.Errorf("number(%T) = %v, %v", v, f, ok)
		}
	}
	if _, ok := number("3"); ok {
		t.Error("a string is a number")
	}
	if ordering("like", 0) || (&comparison{}).test("eq", "x") {
		t.Error("an unknown operator or a comparison without a value matches")
	}
	if present(nil) || !present(1.0) || present("") || present(map[string]any{}) {
		t.Error("present")
	}
	if _, ok := unquote(`a\qb`); ok {
		t.Error("a bad escape was decoded")
	}
	s := step{attr: Definition{Name: "tags", MultiValued: true}}
	for _, v := range []any{true, 2.0} {
		if id, ok := s.identity(v); !ok || id != v {
			t.Errorf("identity(%v) = %v, %v", v, id, ok)
		}
	}
	if _, ok := s.identity(map[string]any{"display": "x"}); ok {
		t.Error("an element without a value has an identity")
	}
	if _, err := scalar("x", &Definition{Name: "c", Type: KindComplex}, "c"); err == nil {
		t.Error("a scalar was accepted for a complex definition")
	}
}
