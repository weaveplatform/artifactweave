package scim

import (
	"math"
	"net/http"
	"sort"
	"strings"

	filter "github.com/scim2/filter-parser/v2"
)

// Operation is one operation of a PATCH request (RFC 7644 section 3.5.2),
// as decoded JSON.
type Operation struct {
	Op, Path string
	Value    any
}

// Patch is a PATCH request checked against definitions and ready to apply.
type Patch struct {
	steps []step
}

const (
	verbAdd     = "add"
	verbReplace = "replace"
	verbRemove  = "remove"
)

// step is one change to one attribute. A pathless operation becomes one
// step for each key of its value; an operation on an ignored attribute
// becomes none.
type step struct {
	verb string
	attr Definition
	// sub is the sub-attribute the step targets, "" for the attribute or
	// its elements; subDef is its definition when it has one.
	sub    string
	subDef *Definition
	// where selects elements; nil selects the attribute itself.
	where node
	// seed is the element where describes, created when an add or a
	// replace matches none. It is nil for a filter that is not a
	// conjunction of equalities, which describes no single element.
	seed  map[string]any
	value any
	// listed: a remove that names its elements in value (Entra's form).
	listed bool
}

// ParsePatch checks ops against defs: the operation count, each op name,
// each path and each value. Nothing is applied yet, so a refusal here
// changes nothing.
func ParsePatch(ops []Operation, defs Definitions) (Patch, error) {
	if len(ops) > MaxPatchOperations {
		return Patch{}, Refuse(http.StatusRequestEntityTooLarge, "", "the request has more than 1000 operations")
	}
	b := builder{c: compiler{defs: defs, code: TypeInvalidPath, what: "path"}}
	for _, op := range ops {
		if err := b.operation(op); err != nil {
			return Patch{}, err
		}
	}
	return Patch{steps: b.steps}, nil
}

// Touches reports whether the patch changes attr. An operation on an
// ignored attribute touches nothing.
func (p Patch) Touches(attr string) bool {
	for i := range p.steps {
		if strings.EqualFold(p.steps[i].attr.Name, attr) {
			return true
		}
	}
	return false
}

// Apply returns r with every operation applied, and leaves r itself as it
// was: the operations run on a deep copy, so one refused in the middle of a
// request changes nothing the caller holds.
func (p Patch) Apply(r Resource) (Resource, error) {
	// clone of a nil resource is an empty one, so out is never nil.
	out, _ := clone(map[string]any(r)).(map[string]any)
	for i := range p.steps {
		if err := p.steps[i].apply(out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type builder struct {
	c     compiler
	steps []step
}

func invalidValue(problem string) error {
	return Refuse(http.StatusBadRequest, TypeInvalidValue, problem)
}

func tooManyElements() error {
	return Refuse(http.StatusRequestEntityTooLarge, "", "a multi-valued attribute would hold more than 10000 elements")
}

func (b *builder) operation(op Operation) error {
	// Entra writes Add, Replace and Remove (research 45 SR-17).
	verb := strings.ToLower(op.Op)
	if verb != verbAdd && verb != verbReplace && verb != verbRemove {
		return Refuse(http.StatusBadRequest, TypeInvalidSyntax, "op "+echo(op.Op)+" is not add, remove or replace")
	}
	if strings.TrimSpace(op.Path) != "" {
		return b.step(verb, op.Path, op.Value, false)
	}
	object, ok := op.Value.(map[string]any)
	if !ok && verb == verbRemove {
		return Refuse(http.StatusBadRequest, TypeNoTarget, "a remove needs a path")
	}
	if !ok {
		return invalidValue("an operation without a path needs an object of attributes as its value")
	}
	// Sorted, so the same request is applied in the same order every time.
	keys := make([]string, 0, len(object))
	for k := range object {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		// A key is an attribute name or, as Entra sends, a path.
		if err := b.step(verb, k, object[k], true); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) step(verb, path string, value any, keyed bool) error {
	c := b.c
	if err := c.bounded(path); err != nil {
		return err
	}
	p, err := guarded(func() (filter.Path, error) { return filter.ParsePath([]byte(strings.TrimSpace(path))) })
	if err != nil {
		return c.refuse(echo(path) + " is malformed")
	}
	def, ignored, err := c.resolve(p.AttributePath)
	if err != nil {
		return err
	}
	if ignored {
		return nil
	}
	s := step{verb: verb, attr: def, sub: p.AttributePath.SubAttributeName()}
	if p.SubAttribute != nil {
		s.sub = *p.SubAttribute
	}
	if (s.sub != "" || p.ValueExpression != nil) && def.Type != KindComplex {
		return c.refuse("names a part of " + echo(def.Name) + ", which has none")
	}
	if p.ValueExpression != nil {
		if !def.MultiValued {
			return c.refuse("filters the values of " + echo(def.Name) + ", which has one")
		}
		if s.where, err = c.expr(p.ValueExpression, &def, 1); err != nil {
			return err
		}
		s.seed = seedOf(p.ValueExpression, def)
	}
	if typed, ok := find(def.Sub, s.sub); ok && s.sub != "" {
		s.sub, s.subDef = typed.Name, &typed
	}
	if def.ReadOnly || (s.subDef != nil && s.subDef.ReadOnly) {
		return Refuse(http.StatusBadRequest, TypeMutability, "attribute "+echo(def.Name)+" is read-only")
	}
	if err := s.take(value, keyed); err != nil {
		return err
	}
	b.steps = append(b.steps, s)
	return nil
}

// take checks and normalizes the operation's value for the step's target.
func (s *step) take(value any, keyed bool) error {
	whole := s.sub == "" && s.where == nil
	if s.verb == verbRemove {
		list, isList := value.([]any)
		s.listed = whole && s.attr.MultiValued && isList
		if keyed && !s.listed {
			// A pathless remove names something only through the elements
			// it lists; any other key names nothing to remove.
			return Refuse(http.StatusBadRequest, TypeNoTarget, "a remove needs a path")
		}
		if s.listed {
			return s.takeList(list)
		}
		return nil
	}
	switch {
	case s.sub != "":
		v, err := scalar(value, s.subDef, s.sub)
		s.value = v
		return err
	case s.where != nil:
		v, err := element(value, s.attr)
		s.value = v
		return err
	case s.attr.MultiValued:
		list, ok := value.([]any)
		if !ok {
			list = []any{value}
		}
		return s.takeList(list)
	case s.attr.Type == KindComplex:
		v, err := element(value, s.attr)
		s.value = v
		return err
	}
	v, err := scalar(value, &s.attr, s.attr.Name)
	s.value = v
	return err
}

func (s *step) takeList(list []any) error {
	if len(list) > MaxMembers {
		return tooManyElements()
	}
	out := make([]any, 0, len(list))
	for _, e := range list {
		var v any
		var err error
		switch {
		case s.attr.Type != KindComplex:
			v, err = scalar(e, &s.attr, s.attr.Name)
		case s.verb == verbRemove && !isObject(e):
			// A listed removal may name its elements by value alone.
			v, err = element(map[string]any{"value": e}, s.attr)
		default:
			v, err = element(e, s.attr)
		}
		if err != nil {
			return err
		}
		out = append(out, v)
	}
	s.value = out
	return nil
}

func isObject(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

// scalar checks one simple value against def, which is nil for a
// sub-attribute without a type.
func scalar(v any, def *Definition, name string) (any, error) {
	wrong := invalidValue("the value of " + echo(name) + " has the wrong type")
	if def == nil {
		switch v.(type) {
		case string, bool, float64, int, int64:
			return v, nil
		}
		return nil, wrong
	}
	switch def.Type {
	case KindBoolean:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		// Entra sends "True" and "False" without its compliance flag
		// (research 45 SR-17).
		if s, ok := v.(string); ok && strings.EqualFold(s, "true") {
			return true, nil
		} else if ok && strings.EqualFold(s, "false") {
			return false, nil
		}
	case KindInteger:
		// Within 2^53, where a float64 holds every integer; beyond it the
		// conversion to int64 is not defined.
		if f, ok := number(v); ok && math.Abs(f) <= 1<<53 && f == float64(int64(f)) {
			return f, nil
		}
	case KindComplex:
	default:
		if s, ok := v.(string); ok {
			return s, nil
		}
	}
	return nil, wrong
}

// element checks one value of a complex attribute. A read-only
// sub-attribute and a null are dropped: a client echoes what it read, such
// as a member's display or a null $ref, and neither is an error. A
// sub-attribute without a type is kept as it came.
func element(v any, def Definition) (map[string]any, error) {
	in, ok := v.(map[string]any)
	if !ok {
		return nil, invalidValue("the value of " + echo(def.Name) + " has the wrong type")
	}
	out := make(map[string]any, len(in))
	for k, e := range in {
		typed, ok := find(def.Sub, k)
		switch {
		case e == nil || (ok && typed.ReadOnly):
		case !ok:
			out[k] = clone(e)
		default:
			sv, err := scalar(e, &typed, k)
			if err != nil {
				return nil, err
			}
			out[typed.Name] = sv
		}
	}
	return out, nil
}

// seedOf returns the element a value filter describes: the sub-attributes
// it sets with eq, joined by and, and nil for any other filter.
func seedOf(e filter.Expression, def Definition) map[string]any {
	switch e := e.(type) {
	case *filter.AttributeExpression:
		if e.Operator != filter.EQ || e.CompareValue == nil {
			return nil
		}
		value := jsonValue(e.CompareValue)
		if text, isText := value.(string); isText {
			value, _ = unquote(text)
		}
		// A value of the wrong type for a typed sub-attribute describes no
		// element: element then returns none.
		out, _ := element(map[string]any{e.AttributePath.AttributeName: value}, def)
		return out
	case *filter.LogicalExpression:
		left, right := seedOf(e.Left, def), seedOf(e.Right, def)
		if e.Operator != filter.AND || left == nil || right == nil {
			return nil
		}
		for k, v := range right {
			left[k] = v
		}
		return left
	}
	return nil
}

// jsonValue gives a parsed comparison value the type decoded JSON has.
func jsonValue(v any) any {
	if f, ok := number(v); ok {
		return f
	}
	return v
}

func (s *step) apply(r map[string]any) error {
	key, current, _ := field(r, s.attr.Name)
	if key != "" && key != s.attr.Name {
		delete(r, key)
	}
	next, err := s.change(current)
	if err != nil {
		return err
	}
	if list, ok := next.([]any); ok && len(list) == 0 {
		// An attribute without a value is unassigned (RFC 7643 section 2.5).
		delete(r, s.attr.Name)
		return nil
	}
	r[s.attr.Name] = next
	return nil
}

// change returns the attribute's new value. An empty list means none: apply
// removes the attribute.
func (s *step) change(current any) (any, error) {
	whole := s.sub == "" && s.where == nil
	switch {
	case whole && s.verb == verbRemove && !s.listed:
		return []any{}, nil
	case whole && !s.attr.MultiValued:
		return clone(s.value), nil
	case whole:
		return s.list(each(current))
	case !s.attr.MultiValued:
		// A sub-attribute of a single complex value.
		m, _ := current.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		s.set(m)
		if len(m) == 0 {
			return []any{}, nil
		}
		return m, nil
	}
	return s.inElements(each(current))
}

// list applies a step to a whole multi-valued attribute.
func (s *step) list(current []any) (any, error) {
	values, _ := s.value.([]any)
	switch s.verb {
	case verbReplace:
		return s.merge(nil, values)
	case verbAdd:
		return s.merge(current, values)
	}
	gone := map[any]bool{}
	for _, v := range values {
		if id, ok := s.identity(v); ok {
			gone[id] = true
		}
	}
	kept := make([]any, 0, len(current))
	for _, e := range current {
		if id, ok := s.identity(e); !ok || !gone[id] {
			kept = append(kept, e)
		}
	}
	return kept, nil
}

// merge appends to current the values it does not hold yet. The bound is
// checked on the count before anything is appended.
func (s *step) merge(current, values []any) (any, error) {
	seen := make(map[any]bool, len(current))
	for _, e := range current {
		if id, ok := s.identity(e); ok {
			seen[id] = true
		}
	}
	fresh := make([]any, 0, len(values))
	for _, v := range values {
		id, ok := s.identity(v)
		if ok && seen[id] {
			continue
		}
		if ok {
			seen[id] = true
		}
		fresh = append(fresh, clone(v))
	}
	if len(current)+len(fresh) > MaxMembers {
		return nil, tooManyElements()
	}
	return append(current[:len(current):len(current)], fresh...), nil
}

// identity is what makes two elements the same one: the value
// sub-attribute of a complex element, or a simple value itself, folded
// unless its definition compares exactly.
func (s *step) identity(e any) (any, bool) {
	exact := s.attr.CaseExact
	if m, ok := e.(map[string]any); ok {
		_, e, _ = field(m, "value")
		if typed, ok := find(s.attr.Sub, "value"); ok {
			exact = typed.CaseExact
		}
	}
	switch v := e.(type) {
	case string:
		return fold(v, exact), true
	case bool, float64:
		return v, true
	}
	return nil, false
}

// inElements applies a step that targets elements, or a sub-attribute of
// them.
func (s *step) inElements(current []any) (any, error) {
	out := make([]any, 0, len(current)+1)
	matched := false
	for _, e := range current {
		m, ok := e.(map[string]any)
		if !ok || (s.where != nil && !s.where.match(m)) {
			out = append(out, e)
			continue
		}
		matched = true
		if s.verb == verbRemove && s.sub == "" {
			continue
		}
		s.set(m)
		out = append(out, m)
	}
	if matched || s.verb == verbRemove {
		// A remove that matches nothing changes nothing and is not an
		// error: a client repeats one after a timeout (research 45 SR-19).
		return out, nil
	}
	if s.where != nil && s.seed == nil {
		return nil, Refuse(http.StatusBadRequest, TypeNoTarget, "the path's filter matches no value")
	}
	if len(out)+1 > MaxMembers {
		return nil, tooManyElements()
	}
	// No element matches: create the one the filter describes. Entra's
	// default mapping writes emails[type eq "work"].value to a server that
	// returns emails without a type, and would otherwise never succeed
	// (research 45 SR-17).
	// Without a filter there is no seed, and the copy of none is empty.
	created, _ := clone(s.seed).(map[string]any)
	s.set(created)
	return append(out, created), nil
}

// set writes the step's value into one element: its sub-attribute, or for
// a step without one every member of the value object.
func (s *step) set(m map[string]any) {
	put := func(name string, v any) {
		if key, _, ok := field(m, name); ok {
			delete(m, key)
		}
		if v != nil {
			m[name] = clone(v)
		}
	}
	if s.sub != "" {
		if s.verb == verbRemove {
			put(s.sub, nil)
			return
		}
		put(s.sub, s.value)
		return
	}
	object, _ := s.value.(map[string]any)
	for k, v := range object {
		put(k, v)
	}
}
