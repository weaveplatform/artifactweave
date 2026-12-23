package scim

import "slices"

// DefinitionsOf returns the engine's attribute definitions for the schema s.
// ignored names the attributes and the other schema URNs that a client may
// send for this resource and that are accepted and ignored.
func DefinitionsOf(s Schema, ignored []string) Definitions {
	return Definitions{Schema: s.ID, Ignored: slices.Clone(ignored), Attributes: definitions(s.Attributes)}
}

func definitions(attrs []Attribute) []Definition {
	if len(attrs) == 0 {
		return nil
	}
	out := make([]Definition, 0, len(attrs))
	for _, a := range attrs {
		out = append(out, Definition{
			Name: a.Name, Type: kindOf(a.Type), MultiValued: a.MultiValued, CaseExact: a.CaseExact,
			// An immutable attribute stays writable to the engine: a client
			// sends its current value back, and the caller compares it.
			ReadOnly: a.Mutability == MutabilityReadOnly,
			Sub:      definitions(a.Sub),
		})
	}
	return out
}

// kindOf maps a schema document's type name (RFC 7643 section 7) to the
// engine's kind. A type the engine does not tell apart compares as a string.
func kindOf(schemaType string) Kind {
	switch schemaType {
	case AttributeBoolean:
		return KindBoolean
	case AttributeComplex:
		return KindComplex
	case "integer":
		return KindInteger
	case "dateTime":
		return KindDateTime
	case "reference":
		return KindReference
	}
	return KindString
}
