package scim

import "github.com/weaveplatform/artifactweave/internal/kernel"

// The page a list answers (research 45 SR-13, P22 ruling R4). They are the
// kernel's page values, so a SCIM list is bounded as every other list is.
// MaxCount is also the filter.maxResults the service provider configuration
// advertises: the advertised and the enforced maximum are one number.
const (
	DefaultCount = kernel.DefaultLimit
	MaxCount     = kernel.MaxLimit
)

// Schema URNs of RFC 7643 and RFC 7644 that the discovery documents and the
// resources carry.
const (
	SchemaUser  = "urn:ietf:params:scim:schemas:core:2.0:User"
	SchemaGroup = "urn:ietf:params:scim:schemas:core:2.0:Group"
)

// AuthenticationScheme is one way a client may authenticate.
type AuthenticationScheme struct {
	Type, Name, Description, SpecURI string
	Primary                          bool
}

// Capabilities is what the endpoint supports (research 45 SR-16, P22 ruling
// R2). 7.x publishes none of these values, so they are this server's own.
type Capabilities struct {
	Patch, Bulk, Filter, ChangePassword, Sort, ETag bool
	// MaxResults is the most resources one list answers.
	MaxResults int
	// BulkMaxOperations and BulkMaxPayloadSize are 0: RFC 7643 section 5
	// requires both members even when bulk is unsupported.
	BulkMaxOperations, BulkMaxPayloadSize int
	Schemes                               []AuthenticationScheme
}

// ServiceProviderConfig returns the endpoint's capabilities.
func ServiceProviderConfig() Capabilities {
	return Capabilities{
		Patch: true, Filter: true, MaxResults: MaxCount,
		Schemes: []AuthenticationScheme{{
			Type:        "oauthbearertoken",
			Name:        "OAuth Bearer Token",
			Description: "Authentication scheme using the OAuth Bearer Token Standard",
			SpecURI:     "https://www.rfc-editor.org/info/rfc6750",
			Primary:     true,
		}},
	}
}

// ResourceType is one kind of resource the endpoint serves.
type ResourceType struct {
	// ID is also the name: RFC 7643 section 6 lets the two be equal.
	ID, Endpoint, Description, Schema string
}

// ResourceTypes returns the two resource types, User and Group. Neither
// lists a schema extension: the enterprise user extension is accepted and
// ignored (SR-06), which is not support.
func ResourceTypes() []ResourceType {
	return []ResourceType{
		{ID: "User", Endpoint: "/Users", Description: "User Account", Schema: SchemaUser},
		{ID: "Group", Endpoint: "/Groups", Description: "Group", Schema: SchemaGroup},
	}
}
