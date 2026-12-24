package scim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// contract is a SCIM contract whose Authorize answers err and records what
// it was asked for.
type contract struct {
	err    error
	wanted []kernel.ScopeActions
	users  userCalls
	groups groupCalls
}

func (c *contract) Authorize(_ context.Context, want kernel.ScopeActions) error {
	c.wanted = append(c.wanted, want)
	return c.err
}

func (*contract) ServiceProviderConfig() accessapi.SCIMServiceProviderConfig {
	return accessapi.SCIMServiceProviderConfig{
		Patch: true, MaxResults: 7,
		Schemes: []accessapi.SCIMAuthenticationScheme{{Type: "oauthbearertoken", Name: "n", Primary: true}},
	}
}

func (*contract) ResourceTypes() []accessapi.SCIMResourceType {
	return []accessapi.SCIMResourceType{{ID: "User", Endpoint: "/Users", Schema: "urn:u"}}
}

func (*contract) Schemas() []accessapi.SCIMSchema {
	return []accessapi.SCIMSchema{{ID: "urn:u", Name: "User", Attributes: []accessapi.SCIMAttribute{
		{Name: "userName", Type: "string"},
		{Name: "emails", Type: "complex", Sub: []accessapi.SCIMAttribute{{Name: "value", Type: "string"}}},
	}}}
}

func (c *contract) Schema(id string) (accessapi.SCIMSchema, bool) {
	if id != "urn:u" {
		return accessapi.SCIMSchema{}, false
	}
	return c.Schemas()[0], true
}

// calls runs each discovery operation and returns its error, by name.
func calls(a *ProvisioningAPI) map[string]error {
	ctx := context.Background()
	out := map[string]error{}
	_, out["ServiceProviderConfig"] = a.GetScimServiceProviderConfig(ctx, accessgen.GetScimServiceProviderConfigRequestObject{})
	_, out["ResourceTypes"] = a.GetScimResourceTypes(ctx, accessgen.GetScimResourceTypesRequestObject{})
	_, out["Schemas"] = a.GetScimSchemas(ctx, accessgen.GetScimSchemasRequestObject{})
	_, out["SchemaById"] = a.GetScimSchemaById(ctx, accessgen.GetScimSchemaByIdRequestObject{SchemaId: "urn:u"})
	return out
}

// TestUnitSCIMDiscoveryAuthorizesFirst: every discovery read asks for the
// read action before it answers (research 45 SR-02, P22 ruling R16), and a
// refusal is the answer: nothing of the documents is returned with it.
func TestUnitSCIMDiscoveryAuthorizesFirst(t *testing.T) {
	c := &contract{}
	for name, err := range calls(New(Deps{API: accessapi.API{SCIM: c}})) {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(c.wanted) != 4 {
		t.Fatalf("Authorize was asked %d times for four operations", len(c.wanted))
	}
	for _, want := range c.wanted {
		if want != kernel.ScopeRead {
			t.Errorf("Authorize was asked for %v, want read", want)
		}
	}
	for _, refusal := range []error{kernel.ErrUnauthenticated, kernel.ErrForbidden, kernel.ErrAPIRestricted} {
		for name, err := range calls(New(Deps{API: accessapi.API{SCIM: &contract{err: refusal}}})) {
			if !errors.Is(err, refusal) {
				t.Errorf("%s refused with %v: %v, want the refusal itself", name, refusal, err)
			}
		}
	}
}

// TestUnitSCIMUnbound: a router built without the contract answers the
// operations as unimplemented instead of dereferencing nothing.
func TestUnitSCIMUnbound(t *testing.T) {
	for name, err := range calls(New(Deps{})) {
		if !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s: %v, want ErrNotImplemented", name, err)
		}
	}
}

// TestUnitSCIMDiscoveryDocuments: the documents carry the contract's values
// under the RFC's schema URNs; a simple attribute has no subAttributes
// member and a complex one has its own.
func TestUnitSCIMDiscoveryDocuments(t *testing.T) {
	a := New(Deps{API: accessapi.API{SCIM: &contract{}}})
	ctx := context.Background()

	res, err := a.GetScimServiceProviderConfig(ctx, accessgen.GetScimServiceProviderConfigRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	spc := accessgen.ScimServiceProviderConfig(res.(accessgen.GetScimServiceProviderConfig200ApplicationScimPlusJSONResponse)) //nolint:forcetypeassert // the one success type
	if !*spc.Patch.Supported || *spc.Bulk.Supported || *spc.Filter.MaxResults != 7 || (*spc.Schemas)[0] != schemaServiceProviderConfig ||
		len(*spc.AuthenticationSchemes) != 1 || *(*spc.AuthenticationSchemes)[0].Type != "oauthbearertoken" ||
		!*(*spc.AuthenticationSchemes)[0].Primary || *spc.Meta.ResourceType != "ServiceProviderConfig" {
		t.Errorf("service provider configuration: %+v", spc)
	}

	rts, err := a.GetScimResourceTypes(ctx, accessgen.GetScimResourceTypesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	list := rts.(accessgen.GetScimResourceTypes200ApplicationScimPlusJSONResponse) //nolint:forcetypeassert // the one success type
	rt := (*list.Resources)[0]
	if *list.TotalResults != 1 || *list.ItemsPerPage != 1 || *list.StartIndex != 1 || (*list.Schemas)[0] != schemaListResponse ||
		*rt.Id != "User" || *rt.Name != "User" || *rt.Endpoint != "/Users" || *rt.Schema != "urn:u" ||
		(*rt.Schemas)[0] != schemaResourceType || *rt.Meta.ResourceType != "ResourceType" {
		t.Errorf("resource types: %+v", list)
	}

	all, err := a.GetScimSchemas(ctx, accessgen.GetScimSchemasRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	schemas := all.(accessgen.GetScimSchemas200JSONResponse) //nolint:forcetypeassert // the one success type
	one, err := a.GetScimSchemaById(ctx, accessgen.GetScimSchemaByIdRequestObject{SchemaId: "urn:u"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []accessgen.ScimSchema{(*schemas.Resources)[0], accessgen.ScimSchema(one.(accessgen.GetScimSchemaById200JSONResponse))} { //nolint:forcetypeassert // the one success type
		attrs := *s.Attributes
		if *s.Id != "urn:u" || *s.Name != "User" || (*s.Schemas)[0] != schemaSchema || *s.Meta.ResourceType != "Schema" ||
			len(attrs) != 2 || attrs[0].SubAttributes != nil ||
			attrs[1].SubAttributes == nil || *(*attrs[1].SubAttributes)[0].Name != "value" {
			t.Errorf("schema: %+v", s)
		}
	}
	if *schemas.TotalResults != 1 || *schemas.ItemsPerPage != 1 || *schemas.StartIndex != 1 {
		t.Errorf("schema list counts: %+v", schemas)
	}
}

// TestUnitSCIMErrors: an unknown schema id is a 404 that names only the
// request, an *apierror.Error keeps its status and code, and any other error
// is logged with the request's id and answered as a 500 that names nothing
// internal.
func TestUnitSCIMErrors(t *testing.T) {
	var logs bytes.Buffer
	a := New(Deps{API: accessapi.API{SCIM: &contract{}}, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	ctx := context.Background()

	_, err := a.GetScimSchemaById(ctx, accessgen.GetScimSchemaByIdRequestObject{SchemaId: "urn:example:none"})
	var ae *apierror.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusNotFound || ae.Message != "no such schema" {
		t.Errorf("unknown schema: %v, want 404 no such schema", err)
	}

	typed := &apierror.Error{Status: http.StatusBadRequest, Code: "invalidFilter", Message: "bad"}
	if got := a.fail(ctx, "op", "", fmt.Errorf("wrapped: %w", typed)); !errors.As(got, &ae) || ae != typed {
		t.Errorf("a typed error: %v, want itself", got)
	}

	got := a.fail(ctx, "list SCIM users", "", errors.New("pq: relation users is on fire"))
	if !errors.As(got, &ae) || ae.Status != http.StatusInternalServerError || ae.Message != "internal error" {
		t.Errorf("an internal error: %v, want a 500 internal error", got)
	}
	if out := logs.String(); !strings.Contains(out, "list SCIM users") || !strings.Contains(out, "on fire") ||
		!strings.Contains(out, "request_id=") {
		t.Errorf("the log lacks the operation, the cause or the request id: %s", out)
	}

	// Without a logger the default one takes the line; the answer is the same.
	if got := New(Deps{}).fail(ctx, "op", "", errors.New("x")); !errors.As(got, &ae) || ae.Status != http.StatusInternalServerError {
		t.Errorf("without a logger: %v", got)
	}
}
