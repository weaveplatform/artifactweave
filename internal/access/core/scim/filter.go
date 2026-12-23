package scim

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	filter "github.com/scim2/filter-parser/v2"
)

// Filter is a parsed list filter (RFC 7644 section 3.4.2.2). The zero value
// matches every resource.
type Filter struct {
	root node
	// eqAttr and eqValue are set when the whole filter is one
	// `<attr> eq "<value>"` on a defined string attribute.
	eqAttr, eqValue string
}

// ParseFilter parses src against defs. An empty filter matches everything.
// Every refusal is a 400 invalidFilter (research 45 SR-13, SR-20).
func ParseFilter(src string, defs Definitions) (Filter, error) {
	c := compiler{defs: defs, code: TypeInvalidFilter, what: "filter"}
	// The bounds come before the parser: it recurses on parentheses and on
	// not, and a hostile filter must not spend its time or its stack.
	if err := c.bounded(src); err != nil {
		return Filter{}, err
	}
	src = strings.TrimSpace(src)
	if src == "" {
		return Filter{}, nil
	}
	expr, err := guarded(func() (filter.Expression, error) { return filter.ParseFilter([]byte(src)) })
	if err != nil {
		return Filter{}, c.refuse("is malformed")
	}
	root, err := c.expr(expr, nil, 0)
	if err != nil {
		return Filter{}, err
	}
	f := Filter{root: root}
	if cmp, ok := root.(*comparison); ok && cmp.op == filter.EQ && cmp.sub == "" && cmp.lookup {
		f.eqAttr, f.eqValue = cmp.attr, cmp.raw
	}
	return f, nil
}

// Match reports whether r satisfies the filter.
func (f Filter) Match(r Resource) bool {
	return f.root == nil || f.root.match(r)
}

// Equality returns the value of a filter that is exactly one
// `<attr> eq "<value>"`, as the client wrote it. It lets a caller answer the
// lookup every provisioning client sends with one read instead of a scan.
func (f Filter) Equality(attr string) (value string, ok bool) {
	if f.eqAttr == "" || !strings.EqualFold(f.eqAttr, attr) {
		return "", false
	}
	return f.eqValue, true
}

// guarded runs one parser call and turns a panic into an error. The
// parser's own source has no panic, but its grammar library indexes the
// input, and a request must not be able to take the process down through a
// dependency. A stack overflow cannot be recovered: the length bound, checked
// first, is what prevents one.
func guarded[T any](parse func() (T, error)) (out T, err error) {
	defer func() {
		if recover() != nil {
			err = errMalformed
		}
	}()
	return parse()
}

var errMalformed = errors.New("scim: the parser panicked")

// compiler turns the parser's tree into nodes checked against definitions.
// code is the scimType of its refusals: invalidFilter for a list filter,
// invalidPath for a PATCH path.
type compiler struct {
	defs Definitions
	code string
	what string
}

func (c compiler) refuse(problem string) error {
	return Refuse(http.StatusBadRequest, c.code, "the "+c.what+" "+problem)
}

// bounded refuses a source over SR-20's length or bracket nesting. Brackets
// are counted in the source because the parser drops parentheses from its
// tree; the operators are counted as the tree is compiled.
func (c compiler) bounded(src string) error {
	if len(src) > MaxFilterLength {
		return c.refuse("is longer than 1024 bytes")
	}
	depth, quoted := 0, false
	for i := 0; i < len(src); i++ {
		switch b := src[i]; {
		case quoted && b == '\\':
			i++
		case b == '"':
			quoted = !quoted
		case quoted:
		case b == '(' || b == '[':
			if depth++; depth > MaxFilterNesting {
				return c.refuse("nests deeper than 16 levels")
			}
		case b == ')' || b == ']':
			depth--
		}
	}
	return nil
}

// expr compiles e. element is nil for a filter over the resource, and the
// complex attribute whose elements e is evaluated on inside a value path.
func (c compiler) expr(e filter.Expression, element *Definition, depth int) (node, error) {
	if depth > MaxFilterNesting {
		return nil, c.refuse("nests deeper than 16 levels")
	}
	switch e := e.(type) {
	case *filter.AttributeExpression:
		if element != nil {
			return c.inElement(e, *element)
		}
		return c.attribute(e)
	case *filter.LogicalExpression:
		left, err := c.expr(e.Left, element, depth+1)
		if err != nil {
			return nil, err
		}
		right, err := c.expr(e.Right, element, depth+1)
		if err != nil {
			return nil, err
		}
		return &logical{and: e.Operator == filter.AND, left: left, right: right}, nil
	case *filter.NotExpression:
		inner, err := c.expr(e.Expression, element, depth+1)
		if err != nil {
			return nil, err
		}
		return &negation{inner: inner}, nil
	case *filter.ValuePath:
		if element == nil {
			return c.valuePath(e, depth)
		}
	}
	// A value path inside a value path, or no expression at all. The pinned
	// parser's grammar gives neither; a later one that did is refused here
	// instead of being evaluated.
	return nil, c.refuse("is malformed")
}

// resolve finds the top-level attribute p names. ignored is true for a name
// or a schema URN that defs accepts and ignores.
func (c compiler) resolve(p filter.AttributePath) (def Definition, ignored bool, err error) {
	if uri := p.URI(); uri != "" && !strings.EqualFold(uri, c.defs.Schema) {
		// The parser reads the last segment of a bare URN as an attribute
		// name, so the two are joined again before asking.
		if c.defs.Ignores(uri + ":" + p.AttributeName) {
			return Definition{}, true, nil
		}
		return Definition{}, false, c.refuse("names an unknown schema " + echo(uri))
	}
	if def, ok := c.defs.Find(p.AttributeName); ok {
		return def, false, nil
	}
	if c.defs.Ignores(p.AttributeName) {
		return Definition{}, true, nil
	}
	return Definition{}, false, c.refuse("names an unknown attribute " + echo(p.AttributeName))
}

func (c compiler) attribute(e *filter.AttributeExpression) (node, error) {
	def, ignored, err := c.resolve(e.AttributePath)
	if err != nil {
		return nil, err
	}
	if ignored {
		return never{}, nil
	}
	sub := e.AttributePath.SubAttributeName()
	if sub == "" {
		return c.comparison(def.Name, "", &def, e)
	}
	if def.Type != KindComplex {
		return nil, c.refuse("names a sub-attribute of " + echo(def.Name) + ", which has none")
	}
	if typed, ok := find(def.Sub, sub); ok {
		return c.comparison(def.Name, typed.Name, &typed, e)
	}
	return c.comparison(def.Name, sub, nil, e)
}

// inElement compiles a comparison inside a value path, where a name is a
// sub-attribute of the element.
func (c compiler) inElement(e *filter.AttributeExpression, element Definition) (node, error) {
	if e.AttributePath.URI() != "" || e.AttributePath.SubAttributeName() != "" {
		return nil, c.refuse("names more than a sub-attribute inside a value path")
	}
	if typed, ok := find(element.Sub, e.AttributePath.AttributeName); ok {
		return c.comparison(typed.Name, "", &typed, e)
	}
	return c.comparison(e.AttributePath.AttributeName, "", nil, e)
}

func (c compiler) valuePath(e *filter.ValuePath, depth int) (node, error) {
	def, ignored, err := c.resolve(e.AttributePath)
	if err != nil {
		return nil, err
	}
	if ignored {
		return never{}, nil
	}
	if def.Type != KindComplex || e.AttributePath.SubAttributeName() != "" {
		return nil, c.refuse("filters the values of " + echo(def.Name) + ", which has no sub-attributes")
	}
	inner, err := c.expr(e.ValueFilter, &def, depth+1)
	if err != nil {
		return nil, err
	}
	return &elements{attr: def.Name, inner: inner}, nil
}

// comparison checks the operator and the value against def and builds the
// node. def is nil for a sub-attribute without a type, which compares as the
// JSON value the client wrote.
func (c compiler) comparison(attr, sub string, def *Definition, e *filter.AttributeExpression) (node, error) {
	n := &comparison{attr: attr, sub: sub, op: e.Operator}
	if def != nil {
		n.exact = def.CaseExact
	}
	if e.Operator == filter.PR {
		return n, nil
	}
	kind, typed := KindString, def != nil
	if typed {
		kind = def.Type
	}
	ordered := e.Operator == filter.GT || e.Operator == filter.GE || e.Operator == filter.LT || e.Operator == filter.LE
	textual := e.Operator == filter.CO || e.Operator == filter.SW || e.Operator == filter.EW
	switch v := e.CompareValue.(type) {
	case string:
		text, ok := unquote(v)
		if !ok || (typed && (kind == KindBoolean || kind == KindInteger || kind == KindComplex)) {
			break
		}
		n.raw, n.want, n.lookup = text, fold(text, n.exact), typed
		return n, nil
	case bool:
		if (typed && kind != KindBoolean) || ordered || textual {
			break
		}
		n.want = v
		return n, nil
	case int, float64:
		if (typed && kind != KindInteger) || textual {
			break
		}
		n.want, _ = number(v)
		return n, nil
	}
	return nil, c.refuse("compares " + echo(attr) + " with an operator or a value its type does not admit")
}

// unquote decodes a string the parser returned. The parser hands it over as
// it stood between the quotes, escapes included; read as the JSON string it
// is, the escapes are undone.
func unquote(s string) (string, bool) {
	var text string
	err := json.Unmarshal([]byte(`"`+s+`"`), &text)
	return text, err == nil
}

// node is one compiled expression, evaluated on a resource or on one
// element of a multi-valued attribute.
type node interface {
	match(m map[string]any) bool
}

// never is a comparison on an ignored attribute: nothing is stored for it,
// so it is false for every resource, pr included (research 45 SR-13).
type never struct{}

func (never) match(map[string]any) bool { return false }

type logical struct {
	and         bool
	left, right node
}

func (n *logical) match(m map[string]any) bool {
	if n.and {
		return n.left.match(m) && n.right.match(m)
	}
	return n.left.match(m) || n.right.match(m)
}

type negation struct{ inner node }

func (n *negation) match(m map[string]any) bool { return !n.inner.match(m) }

// elements is a value path: true when any element of the attribute
// satisfies the inner filter.
type elements struct {
	attr  string
	inner node
}

func (n *elements) match(m map[string]any) bool {
	_, v, _ := field(m, n.attr)
	for _, e := range each(v) {
		if em, ok := e.(map[string]any); ok && n.inner.match(em) {
			return true
		}
	}
	return false
}

type comparison struct {
	attr, sub string
	op        filter.CompareOperator
	// want is the folded string, the bool or the float64 compared with; raw
	// is a string as the client wrote it.
	want  any
	raw   string
	exact bool
	// lookup: a string comparison on a defined attribute, which Equality
	// may report.
	lookup bool
}

func (n *comparison) match(m map[string]any) bool {
	_, v, _ := field(m, n.attr)
	values := each(v)
	if n.sub != "" {
		values = values[:0:0]
		for _, e := range each(v) {
			if em, ok := e.(map[string]any); ok {
				if _, sv, ok := field(em, n.sub); ok {
					values = append(values, each(sv)...)
				}
			}
		}
	}
	switch n.op {
	case filter.PR:
		return anyOf(values, present)
	case filter.NE:
		// ne is the negation of eq, so it holds for a resource without the
		// attribute, and for a list only when no element is equal.
		return !anyOf(values, func(v any) bool { return n.test(filter.EQ, v) })
	}
	return anyOf(values, func(v any) bool { return n.test(n.op, v) })
}

func (n *comparison) test(op filter.CompareOperator, got any) bool {
	switch want := n.want.(type) {
	case string:
		s, ok := got.(string)
		return ok && compareText(op, fold(s, n.exact), want)
	case bool:
		b, ok := got.(bool)
		return ok && op == filter.EQ && b == want
	case float64:
		f, ok := number(got)
		return ok && ordering(op, compareFloat(f, want))
	}
	return false
}

func compareText(op filter.CompareOperator, got, want string) bool {
	switch op {
	case filter.CO:
		return strings.Contains(got, want)
	case filter.SW:
		return strings.HasPrefix(got, want)
	case filter.EW:
		return strings.HasSuffix(got, want)
	}
	return ordering(op, strings.Compare(got, want))
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func ordering(op filter.CompareOperator, c int) bool {
	switch op {
	case filter.EQ:
		return c == 0
	case filter.GT:
		return c > 0
	case filter.GE:
		return c >= 0
	case filter.LT:
		return c < 0
	case filter.LE:
		return c <= 0
	}
	return false
}

// each returns the values of v: the elements of a list, v itself otherwise,
// and nothing for an absent or null value.
func each(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	}
	return []any{v}
}

func anyOf(values []any, ok func(any) bool) bool {
	for _, v := range values {
		if ok(v) {
			return true
		}
	}
	return false
}

// present is pr for one value: there, and not empty.
func present(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case map[string]any:
		return len(v) > 0
	}
	return true
}
