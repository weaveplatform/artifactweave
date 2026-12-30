package onemodel

import (
	"strings"
	"testing"

	gqlerrors "github.com/graph-gophers/graphql-go/errors"
)

// TestUnitLocate: the field at a response path is found where the query
// wrote it, by its alias, through fragments, directives and arguments, and
// past everything GraphQL ignores; a path the query does not hold has no
// place.
func TestUnitLocate(t *testing.T) {
	path := func(names ...any) []any { return names }
	for _, c := range []struct {
		name, query, operation string
		path                   []any
		mark                   string // where the field starts; empty for no place
	}{
		{"a field", `{ a { b } }`, "", path("a", "b"), "b }"},
		{"a field of a list's entry", `{ a { b } }`, "", path("a", 3, "b"), "b }"},
		{"an alias", "{\n  a {\n    c: b, d: b\n  }\n}", "", path("a", "d"), "d: b"},
		{"after arguments", `query Q($x: T = { y: [1] }) { a(z: { y: ")" }, w: "}") { b } }`, "Q", path("a", "b"), "b }"},
		{"after a directive", `{ x @include(if: true) @skip(if: false) a @d { b } }`, "", path("a", "b"), "b }"},
		{"after a comment", "{ # } a { b\n a { b } }", "", path("a", "b"), "b } }"},
		{"after a block string", `{ x(y: """ } "a" \""" { """) a { b } }`, "", path("a", "b"), "b }"},
		{"in an inline fragment", `{ ... on T @d { x } ... { a { b } } }`, "", path("a", "b"), "b }"},
		{"in a fragment", `{ a { ...F @d } } fragment F on T { b }`, "", path("a", "b"), "b }"},
		{"in the operation named", `query A { a { b } } query B { a { x b } }`, "B", path("a", "b"), "b } }"},
		{"in the second field of the name", `{ a { x } a { b } }`, "", path("a", "b"), "b }"},
		{"no such field", `{ a { b } }`, "", path("a", "c"), ""},
		{"no such operation", `query A { a } query B { a }`, "", path("a"), ""},
		{"no path", `{ a }`, "", nil, ""},
		{"an empty query", ``, "", path("a"), ""},
		{"a query that breaks off", `{ a(x: """ { b`, "", path("b"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseDocument(c.query).locate(c.operation, c.path)
			if c.mark == "" {
				if ok {
					t.Errorf("found at %v, want no place", got)
				}
				return
			}
			before := c.query[:strings.LastIndex(c.query, c.mark)]
			want := gqlerrors.Location{
				Line:   strings.Count(before, "\n") + 1,
				Column: len(before) - (strings.LastIndex(before, "\n") + 1) + 1,
			}
			if !ok || got != want {
				t.Errorf("found at %v, %t; want %v", got, ok, want)
			}
		})
	}
}
