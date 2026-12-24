package api

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SCIM is the SCIM 2.0 provisioning contract (research 45): who may call
// it, the discovery documents, the user operations and the group
// operations. It serves no web console and needs none.
type SCIM interface {
	SCIMUsers
	SCIMGroups
	// Authorize admits ctx's caller for want on the identities area: an
	// administrator, or a token whose system scope covers it. It answers
	// kernel.ErrUnauthenticated without an authenticated caller and
	// kernel.ErrForbidden for any other; every SCIM handler calls it before
	// it discloses anything.
	Authorize(ctx context.Context, want kernel.ScopeActions) error
	// ServiceProviderConfig returns what the endpoint supports.
	ServiceProviderConfig() SCIMServiceProviderConfig
	// ResourceTypes returns the resource types served, User and Group.
	ResourceTypes() []SCIMResourceType
	// Schemas returns the schema definitions of the resource types.
	Schemas() []SCIMSchema
	// Schema returns the definition whose URN is id, and false for any other
	// id.
	Schema(id string) (SCIMSchema, bool)
}

// SCIMAuthenticationScheme is one way a SCIM client may authenticate.
type SCIMAuthenticationScheme struct {
	Type, Name, Description, SpecURI string
	Primary                          bool
}

// SCIMServiceProviderConfig is the endpoint's capabilities (RFC 7643 section
// 5).
type SCIMServiceProviderConfig struct {
	Patch, Bulk, Filter, ChangePassword, Sort, ETag bool
	// MaxResults is the most resources one list answers.
	MaxResults                            int
	BulkMaxOperations, BulkMaxPayloadSize int
	Schemes                               []SCIMAuthenticationScheme
}

// SCIMResourceType is one kind of resource the endpoint serves (RFC 7643
// section 6). ID is also its name.
type SCIMResourceType struct {
	ID, Endpoint, Description, Schema string
}

// SCIMAttribute is one attribute of a schema definition (RFC 7643 section 7).
type SCIMAttribute struct {
	Name, Type, Description          string
	MultiValued, Required, CaseExact bool
	Mutability, Returned, Uniqueness string
	Sub                              []SCIMAttribute
}

// SCIMSchema is one schema definition.
type SCIMSchema struct {
	ID, Name, Description string
	Attributes            []SCIMAttribute
}
