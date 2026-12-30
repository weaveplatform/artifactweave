package onemodel

import (
	"strings"
	"text/scanner"

	gqlerrors "github.com/graph-gophers/graphql-go/errors"
)

// document is the selections of a query, enough of it to say where the
// field at a response path was written. The library knows the place but
// keeps it, with its parser, internal.
type document struct {
	operations map[string][]selection
	fragments  map[string][]selection
}

// selection is a field, by its response name; a spread of a named
// fragment; or, with neither name, an inline fragment.
type selection struct {
	field, spread string
	loc           gqlerrors.Location
	children      []selection
}

// parseDocument reads a query that the library has parsed and validated,
// so it checks nothing: what it does not follow only costs an error its
// location. The library bounds the nesting it recurses into.
func parseDocument(query string) *document {
	p := &parser{}
	p.sc.Init(strings.NewReader(query))
	p.sc.Mode = scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanStrings
	p.sc.Error = func(*scanner.Scanner, string) {}
	p.next()
	d := &document{operations: map[string][]selection{}, fragments: map[string][]selection{}}
	for p.tok != scanner.EOF {
		if p.tok == '{' {
			d.operations[""] = p.selections()
			continue
		}
		into, name := d.operations, ""
		if p.word() == "fragment" {
			into = d.fragments
		}
		if p.tok == scanner.Ident {
			name = p.word()
		}
		p.skipTo('{')
		into[name] = p.selections()
	}
	return d
}

// locate returns the place of the field at path in the operation named, or
// in the only one. Positions in lists are not fields and are passed over.
func (d *document) locate(operation string, path []any) (gqlerrors.Location, bool) {
	var names []string
	for _, p := range path {
		if name, ok := p.(string); ok {
			names = append(names, name)
		}
	}
	if operation != "" || len(d.operations) != 1 {
		return d.find(d.operations[operation], names)
	}
	for _, sels := range d.operations {
		return d.find(sels, names)
	}
	return gqlerrors.Location{}, false
}

func (d *document) find(sels []selection, names []string) (gqlerrors.Location, bool) {
	if len(names) == 0 {
		return gqlerrors.Location{}, false
	}
	for _, s := range sels {
		var (
			loc   gqlerrors.Location
			found bool
		)
		switch {
		case s.field == "":
			inner := s.children
			if s.spread != "" {
				inner = d.fragments[s.spread]
			}
			loc, found = d.find(inner, names)
		case s.field != names[0]:
		case len(names) == 1:
			return s.loc, true
		default:
			loc, found = d.find(s.children, names[1:])
		}
		if found {
			return loc, true
		}
	}
	return gqlerrors.Location{}, false
}

type parser struct {
	sc  scanner.Scanner
	tok rune
}

// next reads a token, passing over commas and comments, which GraphQL
// ignores, and joining a block string, which the scanner reads as an empty
// string and what follows it.
func (p *parser) next() {
	for p.tok = p.sc.Scan(); p.tok == ',' || p.tok == '#'; p.tok = p.sc.Scan() {
		if p.tok == '#' {
			for c := p.sc.Peek(); c != '\n' && c != '\r' && c != scanner.EOF; c = p.sc.Peek() {
				p.sc.Next()
			}
		}
	}
	if p.tok == scanner.String && p.sc.TokenText() == `""` && p.sc.Peek() == '"' {
		p.sc.Next()
		var last [4]rune
		for c := p.sc.Next(); c != scanner.EOF; c = p.sc.Next() {
			last = [4]rune{last[1], last[2], last[3], c}
			if last[1] == '"' && last[2] == '"' && last[3] == '"' && last[0] != '\\' {
				return
			}
		}
	}
}

// word returns the current token's text and moves past it.
func (p *parser) word() string {
	text := p.sc.TokenText()
	p.next()
	return text
}

// skipTo moves to the next token t that is not inside parentheses, which
// hold a field's arguments and an operation's variables.
func (p *parser) skipTo(t rune) {
	for depth := 0; p.tok != scanner.EOF && (depth > 0 || p.tok != t); p.next() {
		switch p.tok {
		case '(':
			depth++
		case ')':
			depth--
		}
	}
}

// skipArguments moves past the arguments and directives that may follow a
// field, a spread or an inline fragment's type.
func (p *parser) skipArguments() {
	for p.tok == '(' || p.tok == '@' {
		if p.tok == '@' {
			p.next()
			p.next()
			continue
		}
		p.next()
		p.skipTo(')')
		p.next()
	}
}

// selections reads a selection set from its brace to past its end.
func (p *parser) selections() []selection {
	var out []selection
	p.next()
	for p.tok != '}' && p.tok != scanner.EOF {
		s := selection{loc: gqlerrors.Location{Line: p.sc.Line, Column: p.sc.Column}}
		if p.tok == '.' {
			p.next()
			p.next()
			p.next()
			if p.tok == scanner.Ident {
				if s.spread = p.word(); s.spread == "on" {
					s.spread = ""
					p.next()
				}
			}
		} else {
			s.field = p.word()
			if p.tok == ':' {
				p.next()
				p.next()
			}
		}
		p.skipArguments()
		if p.tok == '{' {
			s.children = p.selections()
		}
		out = append(out, s)
	}
	p.next()
	return out
}
