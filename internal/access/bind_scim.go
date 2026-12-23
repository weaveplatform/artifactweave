package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.SCIM = scimBinding{}

// scimBinding binds the SCIM contract to access/core/scim. Every method is a
// conversion and one call: the rules are the core's (owner decision 39).
type scimBinding struct {
	st   Store
	auth accessapi.Authenticator
	az   accessapi.Authorizer
}

func (b scimBinding) authority() scim.Authority {
	return scim.Authority{Auth: b.auth, Authorizer: b.az}
}

func (b scimBinding) Authorize(ctx context.Context, want kernel.ScopeActions) error {
	return b.authority().Check(ctx, want) //nolint:wrapcheck // the core's errors are the contract's
}

func (scimBinding) ServiceProviderConfig() accessapi.SCIMServiceProviderConfig {
	c := scim.ServiceProviderConfig()
	out := accessapi.SCIMServiceProviderConfig{
		Patch: c.Patch, Bulk: c.Bulk, Filter: c.Filter, ChangePassword: c.ChangePassword, Sort: c.Sort, ETag: c.ETag,
		MaxResults: c.MaxResults, BulkMaxOperations: c.BulkMaxOperations, BulkMaxPayloadSize: c.BulkMaxPayloadSize,
	}
	for _, s := range c.Schemes {
		out.Schemes = append(out.Schemes, accessapi.SCIMAuthenticationScheme(s))
	}
	return out
}

func (scimBinding) ResourceTypes() []accessapi.SCIMResourceType {
	types := scim.ResourceTypes()
	out := make([]accessapi.SCIMResourceType, 0, len(types))
	for _, t := range types {
		out = append(out, accessapi.SCIMResourceType(t))
	}
	return out
}

func (scimBinding) Schemas() []accessapi.SCIMSchema {
	schemas := scim.Schemas()
	out := make([]accessapi.SCIMSchema, 0, len(schemas))
	for _, s := range schemas {
		out = append(out, scimSchema(s))
	}
	return out
}

func (scimBinding) Schema(id string) (accessapi.SCIMSchema, bool) {
	s, ok := scim.SchemaByID(id)
	return scimSchema(s), ok
}

func scimSchema(s scim.Schema) accessapi.SCIMSchema {
	return accessapi.SCIMSchema{ID: s.ID, Name: s.Name, Description: s.Description, Attributes: scimAttributes(s.Attributes)}
}

func scimAttributes(in []scim.Attribute) []accessapi.SCIMAttribute {
	out := make([]accessapi.SCIMAttribute, 0, len(in))
	for _, a := range in {
		out = append(out, accessapi.SCIMAttribute{
			Name: a.Name, Type: a.Type, Description: a.Description,
			MultiValued: a.MultiValued, Required: a.Required, CaseExact: a.CaseExact,
			Mutability: a.Mutability, Returned: a.Returned, Uniqueness: a.Uniqueness,
			Sub: scimAttributes(a.Sub),
		})
	}
	return out
}
