package scim

import (
	"context"
	"strconv"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
)

const (
	schemaGroup = "urn:ietf:params:scim:schemas:core:2.0:Group"
	groupsPath  = "/access/api/v1/scim/v2/Groups"
)

func groupNotFound(name string) string {
	// The name is the caller's own path segment, decoded; quoting it keeps
	// a control character out of the body.
	return "no group is named " + strconv.Quote(name)
}

// GetScimGroups lists groups (GET /access/api/v1/scim/v2/Groups).
func (a *ProvisioningAPI) GetScimGroups(
	ctx context.Context,
	req accessgen.GetScimGroupsRequestObject,
) (accessgen.GetScimGroupsResponseObject, error) {
	const op = "list SCIM groups"
	s, err := a.admitted(ctx, op, kernel.ScopeRead)
	if err != nil {
		return nil, err
	}
	q := accessapi.SCIMListRequest{
		StartIndex: req.Params.StartIndex, Count: req.Params.Count, Excluded: excluded(req.Params.ExcludedAttributes),
	}
	if req.Params.Filter != nil {
		q.Filter = *req.Params.Filter
	}
	list, err := s.Groups(ctx, q)
	if err != nil {
		return nil, a.fail(ctx, op, "", err)
	}
	var out accessgen.GetScimGroups200ApplicationScimPlusJSONResponse
	out.Body.Schemas = &[]string{schemaListResponse}
	out.Body.TotalResults, out.Body.StartIndex, out.Body.ItemsPerPage = &list.TotalResults, &list.StartIndex, &list.ItemsPerPage
	groups := allocList(&out.Body.Resources, len(list.Groups))
	for i := range list.Groups {
		groups[i] = groupWire(list.Groups[i])
	}
	out.Headers.Link = nextLink(ctx, groupsPath, list.StartIndex, list.ItemsPerPage, list.TotalResults)
	return out, nil
}

// CreateScimGroup creates a group (POST /access/api/v1/scim/v2/Groups).
func (a *ProvisioningAPI) CreateScimGroup(
	ctx context.Context,
	req accessgen.CreateScimGroupRequestObject,
) (accessgen.CreateScimGroupResponseObject, error) {
	const op = "create a SCIM group"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	g, err := s.CreateGroup(ctx, groupContract(req.Body))
	if err != nil {
		return nil, a.fail(ctx, op, "", err)
	}
	return accessgen.CreateScimGroup201ApplicationScimPlusJSONResponse(groupWire(g)), nil
}

// GetScimGroupByName reads one group (GET
// /access/api/v1/scim/v2/Groups/{groupName}). The name arrives decoded and
// may hold spaces.
func (a *ProvisioningAPI) GetScimGroupByName(
	ctx context.Context,
	req accessgen.GetScimGroupByNameRequestObject,
) (accessgen.GetScimGroupByNameResponseObject, error) {
	const op = "read a SCIM group"
	s, err := a.admitted(ctx, op, kernel.ScopeRead)
	if err != nil {
		return nil, err
	}
	g, err := s.Group(ctx, req.GroupName, excluded(req.Params.ExcludedAttributes))
	if err != nil {
		return nil, a.fail(ctx, op, groupNotFound(req.GroupName), err)
	}
	return accessgen.GetScimGroupByName200ApplicationScimPlusJSONResponse(groupWire(g)), nil
}

// UpdateScimGroup replaces a group (PUT
// /access/api/v1/scim/v2/Groups/{groupName}).
func (a *ProvisioningAPI) UpdateScimGroup(
	ctx context.Context,
	req accessgen.UpdateScimGroupRequestObject,
) (accessgen.UpdateScimGroupResponseObject, error) {
	const op = "replace a SCIM group"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	g, err := s.ReplaceGroup(ctx, req.GroupName, groupContract(req.Body))
	if err != nil {
		return nil, a.fail(ctx, op, groupNotFound(req.GroupName), err)
	}
	return accessgen.UpdateScimGroup200ApplicationScimPlusJSONResponse(groupWire(g)), nil
}

// PatchScimGroup patches a group (PATCH
// /access/api/v1/scim/v2/Groups/{groupName}). Every success answers 204
// without a body (research 45 SR-15): a provisioning client patches one
// member at a time, and the group it would get back holds every member.
func (a *ProvisioningAPI) PatchScimGroup(
	ctx context.Context,
	req accessgen.PatchScimGroupRequestObject,
) (accessgen.PatchScimGroupResponseObject, error) {
	const op = "patch a SCIM group"
	s, err := a.admitted(ctx, op, kernel.ScopeWrite)
	if err != nil {
		return nil, err
	}
	if err := s.PatchGroup(ctx, req.GroupName, patchOps(req.Body)); err != nil {
		return nil, a.fail(ctx, op, groupNotFound(req.GroupName), err)
	}
	return accessgen.PatchScimGroup204Response{}, nil
}

// DeleteScimGroup deletes a group (DELETE
// /access/api/v1/scim/v2/Groups/{groupName}).
func (a *ProvisioningAPI) DeleteScimGroup(
	ctx context.Context,
	req accessgen.DeleteScimGroupRequestObject,
) (accessgen.DeleteScimGroupResponseObject, error) {
	const op = "delete a SCIM group"
	s, err := a.admitted(ctx, op, kernel.ScopeDelete)
	if err != nil {
		return nil, err
	}
	if err := s.DeleteGroup(ctx, req.GroupName); err != nil {
		return nil, a.fail(ctx, op, groupNotFound(req.GroupName), err)
	}
	return accessgen.DeleteScimGroup204Response{}, nil
}

// groupContract is a request body as the contract's group. Only the members
// SCIM stores are copied: a body's other properties stop here, so none of
// them can set a field the contract does not have.
func groupContract(body *accessgen.ScimGroup) accessapi.SCIMGroup {
	if body == nil {
		return accessapi.SCIMGroup{}
	}
	g := accessapi.SCIMGroup{ID: body.Id, DisplayName: body.DisplayName, Description: body.Description, ExternalID: body.ExternalId}
	if body.Members != nil {
		members := make([]accessapi.SCIMMember, 0, len(*body.Members))
		for _, m := range *body.Members {
			var member accessapi.SCIMMember
			if m.Value != nil {
				member.Value = *m.Value
			}
			members = append(members, member)
		}
		g.Members = &members
	}
	return g
}

// groupWire is a group as the response carries it.
func groupWire(g accessapi.SCIMGroup) accessgen.ScimGroup {
	out := accessgen.ScimGroup{
		Schemas: &[]string{schemaGroup}, Id: g.ID, DisplayName: g.DisplayName, Description: g.Description, ExternalId: g.ExternalID,
	}
	alloc(&out.Meta).ResourceType = ptr("Group")
	if g.Members != nil {
		members := allocList(&out.Members, len(*g.Members))
		for i, m := range *g.Members {
			members[i].Value, members[i].Display = ptr(m.Value), ptr(m.Display)
		}
	}
	return out
}
