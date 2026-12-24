package scim

import "strings"

// Resource is a SCIM resource as decoded JSON: string, bool, float64, []any
// and map[string]any values under attribute names.
type Resource map[string]any

// Kind is the type of an attribute's value.
type Kind int

// The kinds of RFC 7643 section 2.3 that the engine tells apart. A dateTime
// and a reference compare as strings.
const (
	KindString Kind = iota
	KindBoolean
	KindInteger
	KindDateTime
	KindComplex
	KindReference
)

// Definition says how the engine treats one attribute.
type Definition struct {
	Name string
	Type Kind
	// MultiValued: the value is a list.
	MultiValued bool
	// CaseExact: string values compare with regard to case. Without it they
	// fold, as user names do.
	CaseExact bool
	// ReadOnly: a PATCH may not target it.
	ReadOnly bool
	// Sub are the sub-attributes of a complex attribute that have a type.
	// An element may carry others, such as the type of an email or the $ref
	// of a member, which clients send and filter on; those are kept and
	// compared as the JSON values they are.
	Sub []Definition
}

// Definitions are the attributes of one resource type. A name a client
// sends has one of three answers: defined (in Attributes), ignored (in
// Ignored: accepted, never stored and matching nothing), or unknown, which
// is refused.
type Definitions struct {
	// Schema is the resource's schema URN, which may prefix an attribute.
	Schema string
	// Ignored holds attribute names, and other schema URNs, that a client
	// may send.
	Ignored    []string
	Attributes []Definition
}

// Find returns the top-level attribute called name, without regard to case
// (RFC 7643 section 2.1).
func (d Definitions) Find(name string) (Definition, bool) {
	return find(d.Attributes, name)
}

// Ignores reports whether name is an ignored attribute, an ignored schema
// URN, or an attribute under one, without regard to case.
func (d Definitions) Ignores(name string) bool {
	for _, entry := range d.Ignored {
		if strings.EqualFold(name, entry) {
			return true
		}
		under := len(name) > len(entry) && name[len(entry)] == ':' && strings.EqualFold(name[:len(entry)], entry)
		if under && strings.HasPrefix(strings.ToLower(entry), "urn:") {
			return true
		}
	}
	return false
}

func find(defs []Definition, name string) (Definition, bool) {
	for _, def := range defs {
		if strings.EqualFold(def.Name, name) {
			return def, true
		}
	}
	return Definition{}, false
}

// field returns the member of m called name, without regard to case, and
// the key it is stored under. An exact key wins, so a resource written with
// canonical names is read without a scan.
func field(m map[string]any, name string) (key string, value any, ok bool) {
	if v, ok := m[name]; ok {
		return name, v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return k, v, true
		}
	}
	return "", nil, false
}

// clone copies a decoded JSON value deeply. Apply works on a copy so that a
// refused operation leaves the caller's resource as it was; a shallow copy
// would share the nested lists and maps a later operation changes.
func clone(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = clone(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = clone(e)
		}
		return out
	default:
		return v
	}
}

// fold is the form strings compare in: lower case unless exact.
func fold(s string, exact bool) string {
	if exact {
		return s
	}
	return strings.ToLower(s)
}

// number reads a JSON number, however it was decoded.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
