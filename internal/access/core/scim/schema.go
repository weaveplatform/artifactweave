package scim

// Attribute characteristics of RFC 7643 section 7, as the schema documents
// spell them.
const (
	AttributeString  = "string"
	AttributeBoolean = "boolean"
	AttributeComplex = "complex"

	MutabilityReadOnly  = "readOnly"
	MutabilityReadWrite = "readWrite"
	MutabilityImmutable = "immutable"

	ReturnedAlways  = "always"
	ReturnedDefault = "default"

	UniquenessNone   = "none"
	UniquenessServer = "server"
)

// Attribute is one attribute of a schema definition.
type Attribute struct {
	Name, Type, Description          string
	MultiValued, Required, CaseExact bool
	Mutability, Returned, Uniqueness string
	Sub                              []Attribute
}

// Schema is one schema definition.
type Schema struct {
	ID, Name, Description string
	Attributes            []Attribute
}

// Schemas returns the two schema definitions in the order the list answers
// them. They hold the attributes the server stores (SR-06, SR-14) and not
// the ones it accepts and ignores, so a client that reads them maps only
// what will round-trip. The common attributes id, meta and schemas are not
// listed, as RFC 7643 section 8.7.1 does not list them.
func Schemas() []Schema {
	return []Schema{userSchema(), groupSchema()}
}

// SchemaByID returns the definition whose URN is id, matched exactly: a
// client reads the URN from the list or from a resource type.
func SchemaByID(id string) (Schema, bool) {
	for _, s := range Schemas() {
		if s.ID == id {
			return s, true
		}
	}
	return Schema{}, false
}

func userSchema() Schema {
	return Schema{
		ID: SchemaUser, Name: "User", Description: "User Account",
		Attributes: []Attribute{
			{
				// immutable: a user cannot be renamed (SR-05).
				Name: "userName", Type: AttributeString, Description: "Unique name of the user, compared without regard to case.",
				Required: true, Mutability: MutabilityImmutable, Returned: ReturnedAlways, Uniqueness: UniquenessServer,
			},
			simple("active", AttributeBoolean, "Whether the user is enabled."),
			exact("externalId", "Identifier the provisioning client gives the user."),
			{
				Name: "emails", Type: AttributeComplex, Description: "Email addresses of the user; one is stored.",
				MultiValued: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
				Sub: []Attribute{
					{
						Name: "value", Type: AttributeString, Description: "The email address.",
						Required: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
					},
					simple("primary", AttributeBoolean, "Whether this is the primary address."),
				},
			},
			{
				Name: "groups", Type: AttributeComplex, Description: "Groups the user belongs to.",
				MultiValued: true, Mutability: MutabilityReadOnly, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
				Sub: []Attribute{{
					// caseExact: a group name is matched exactly.
					Name: "value", Type: AttributeString, Description: "Name of the group.",
					CaseExact: true, Mutability: MutabilityReadOnly, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
				}},
			},
		},
	}
}

func groupSchema() Schema {
	return Schema{
		ID: SchemaGroup, Name: "Group", Description: "Group",
		Attributes: []Attribute{
			{
				// immutable: a group cannot be renamed (SR-05).
				Name: "displayName", Type: AttributeString, Description: "Unique name of the group, compared exactly.",
				Required: true, CaseExact: true, Mutability: MutabilityImmutable, Returned: ReturnedAlways,
				Uniqueness: UniquenessServer,
			},
			exact("description", "Description of the group."),
			exact("externalId", "Identifier the provisioning client gives the group."),
			{
				Name: "members", Type: AttributeComplex, Description: "Members of the group.",
				MultiValued: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
				Sub: []Attribute{
					{
						Name: "value", Type: AttributeString, Description: "User name of the member, compared without regard to case.",
						Required: true, Mutability: MutabilityImmutable, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
					},
					{
						Name: "display", Type: AttributeString, Description: "Display name of the member, equal to its user name.",
						Mutability: MutabilityReadOnly, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
					},
				},
			},
		},
	}
}

// exact is a simple string attribute compared with regard to case.
func exact(name, description string) Attribute {
	a := simple(name, AttributeString, description)
	a.CaseExact = true
	return a
}

// simple is an optional, single-valued, read-write attribute returned by
// default: the characteristics RFC 7643 section 2.2 gives an attribute that
// declares none.
func simple(name, typ, description string) Attribute {
	return Attribute{
		Name: name, Type: typ, Description: description,
		Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone,
	}
}
