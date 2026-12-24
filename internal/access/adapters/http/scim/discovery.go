package scim

import (
	"context"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The message schema URNs of RFC 7643 and RFC 7644 the discovery documents
// carry.
const (
	schemaListResponse          = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	schemaServiceProviderConfig = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	schemaResourceType          = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	schemaSchema                = "urn:ietf:params:scim:schemas:core:2.0:Schema"
)

// reader admits the caller to a discovery read and returns the contract.
// 7.x documents system:identities:r on all four reads (research 45 SR-02,
// P22 ruling R16), although RFC 7644 section 4 would let them go
// unauthenticated.
func (a *ProvisioningAPI) reader(ctx context.Context) (accessapi.SCIM, error) {
	s := a.deps.API.SCIM
	if s == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := s.Authorize(ctx, kernel.ScopeRead); err != nil {
		return nil, a.fail(ctx, "authorize SCIM discovery", "", err)
	}
	return s, nil
}

// GetScimServiceProviderConfig returns what the endpoint supports (GET
// /access/api/v1/scim/v2/ServiceProviderConfig).
func (a *ProvisioningAPI) GetScimServiceProviderConfig(
	ctx context.Context,
	_ accessgen.GetScimServiceProviderConfigRequestObject,
) (accessgen.GetScimServiceProviderConfigResponseObject, error) {
	s, err := a.reader(ctx)
	if err != nil {
		return nil, err
	}
	c := s.ServiceProviderConfig()
	var out accessgen.ScimServiceProviderConfig
	out.Schemas = &[]string{schemaServiceProviderConfig}
	alloc(&out.Patch).Supported = &c.Patch
	bulk := alloc(&out.Bulk)
	bulk.Supported, bulk.MaxOperations, bulk.MaxPayloadSize = &c.Bulk, &c.BulkMaxOperations, &c.BulkMaxPayloadSize
	filter := alloc(&out.Filter)
	filter.Supported, filter.MaxResults = &c.Filter, &c.MaxResults
	alloc(&out.ChangePassword).Supported = &c.ChangePassword
	alloc(&out.Sort).Supported = &c.Sort
	alloc(&out.Etag).Supported = &c.ETag
	schemes := allocList(&out.AuthenticationSchemes, len(c.Schemes))
	for i := range c.Schemes {
		in := &c.Schemes[i]
		schemes[i].Type, schemes[i].Name, schemes[i].Description = &in.Type, &in.Name, &in.Description
		schemes[i].SpecUri, schemes[i].Primary = &in.SpecURI, &in.Primary
	}
	alloc(&out.Meta).ResourceType = ptr("ServiceProviderConfig")
	return accessgen.GetScimServiceProviderConfig200ApplicationScimPlusJSONResponse(out), nil
}

// GetScimResourceTypes lists the resource types (GET
// /access/api/v1/scim/v2/ResourceTypes).
func (a *ProvisioningAPI) GetScimResourceTypes(
	ctx context.Context,
	_ accessgen.GetScimResourceTypesRequestObject,
) (accessgen.GetScimResourceTypesResponseObject, error) {
	s, err := a.reader(ctx)
	if err != nil {
		return nil, err
	}
	types := s.ResourceTypes()
	resources := make([]accessgen.ScimResourceType, len(types))
	for i := range types {
		t := &types[i]
		r := &resources[i]
		r.Schemas = &[]string{schemaResourceType}
		r.Id, r.Name, r.Endpoint, r.Description, r.Schema = &t.ID, &t.ID, &t.Endpoint, &t.Description, &t.Schema
		alloc(&r.Meta).ResourceType = ptr("ResourceType")
	}
	n := len(resources)
	return accessgen.GetScimResourceTypes200ApplicationScimPlusJSONResponse{
		Schemas: &[]string{schemaListResponse}, TotalResults: &n, StartIndex: ptr(1), ItemsPerPage: &n,
		Resources: &resources,
	}, nil
}

// GetScimSchemas lists the schema definitions (GET
// /access/api/v1/scim/v2/Schemas).
func (a *ProvisioningAPI) GetScimSchemas(
	ctx context.Context,
	_ accessgen.GetScimSchemasRequestObject,
) (accessgen.GetScimSchemasResponseObject, error) {
	s, err := a.reader(ctx)
	if err != nil {
		return nil, err
	}
	schemas := s.Schemas()
	resources := make([]accessgen.ScimSchema, len(schemas))
	for i, sc := range schemas {
		resources[i] = schemaWire(sc)
	}
	n := len(resources)
	return accessgen.GetScimSchemas200JSONResponse{
		Schemas: &[]string{schemaListResponse}, TotalResults: &n, StartIndex: ptr(1), ItemsPerPage: &n,
		Resources: &resources,
	}, nil
}

// GetScimSchemaById returns one schema definition (GET
// /access/api/v1/scim/v2/Schemas/{schemaId}). The id arrives percent-decoded
// and is a URN, so it holds colons.
func (a *ProvisioningAPI) GetScimSchemaById(
	ctx context.Context,
	req accessgen.GetScimSchemaByIdRequestObject,
) (accessgen.GetScimSchemaByIdResponseObject, error) {
	s, err := a.reader(ctx)
	if err != nil {
		return nil, err
	}
	sc, ok := s.Schema(req.SchemaId)
	if !ok {
		return nil, a.fail(ctx, "get SCIM schema", "no such schema", fmt.Errorf("schema: %w", kernel.ErrNotFound))
	}
	return accessgen.GetScimSchemaById200JSONResponse(schemaWire(sc)), nil
}

func schemaWire(s accessapi.SCIMSchema) accessgen.ScimSchema {
	out := accessgen.ScimSchema{
		Schemas: &[]string{schemaSchema}, Id: &s.ID, Name: &s.Name, Description: &s.Description,
		Attributes: attributesWire(s.Attributes),
	}
	alloc(&out.Meta).ResourceType = ptr("Schema")
	return out
}

// attributesWire maps the attribute tree. A simple attribute has no
// subAttributes member: RFC 7643 section 7 defines it for complex ones only.
func attributesWire(in []accessapi.SCIMAttribute) *[]accessgen.ScimSchemaAttribute {
	if len(in) == 0 {
		return nil
	}
	out := make([]accessgen.ScimSchemaAttribute, len(in))
	for i := range in {
		at := &in[i]
		out[i] = accessgen.ScimSchemaAttribute{
			Name: &at.Name, Type: &at.Type, Description: &at.Description,
			MultiValued: &at.MultiValued, Required: &at.Required, CaseExact: &at.CaseExact,
			Mutability: &at.Mutability, Returned: &at.Returned, Uniqueness: &at.Uniqueness,
			SubAttributes: attributesWire(at.Sub),
		}
	}
	return &out
}

func ptr[T any](v T) *T { return &v }

// alloc sets *p to a new T and returns it. The generated types nest
// anonymous structs, which a caller cannot name; inferring T fills them
// without repeating their definitions.
func alloc[T any](p **T) *T {
	*p = new(T)
	return *p
}

// allocList sets *p to a new slice of n elements and returns it, for the
// generated lists of anonymous structs.
func allocList[T any](p **[]T, n int) []T {
	s := make([]T, n)
	*p = &s
	return s
}
