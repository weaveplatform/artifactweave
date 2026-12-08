package api

import "github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"

// The property before-actions (HOOK-05). Each returns its own
// BEFORE_PROPERTY_CREATE_* or BEFORE_PROPERTY_DELETE_* family, which the
// gate reads, so the property APIs only name the action.
const (
	// ActionBeforePropertyCreate runs once per item and key a property
	// edit sets, whether the key is new or its values are replaced.
	ActionBeforePropertyCreate = "BEFORE_PROPERTY_CREATE"
	// ActionBeforePropertyDelete runs once per item and key a property
	// edit removes, for a key the item holds.
	ActionBeforePropertyDelete = "BEFORE_PROPERTY_DELETE"
)

// PropertyPayload is BEFORE_PROPERTY_DELETE's input (the catalogue's
// BeforePropertyDeleteRequest): the item and the key removed. It carries
// no values, as the catalogue's type declares none.
//
//nolint:tagliatelle // the names of JFrog's worker payloads (the catalogue's samples)
type PropertyPayload struct {
	Metadata    UploadMetadata  `json:"metadata"`
	UserContext GateUserContext `json:"userContext"`
	ItemInfo    GateItemInfo    `json:"itemInfo"`
	// Name is the property's key.
	Name string `json:"name"`
	// Class is the class of the repository that holds the item, for the
	// gate's filter; workers never see it.
	Class repo.Class `json:"-"`
}

// GateClass returns the class of the repository that holds the item.
func (p PropertyPayload) GateClass() repo.Class { return p.Class }

// PropertyCreatePayload is BEFORE_PROPERTY_CREATE's input (the catalogue's
// BeforePropertyCreateRequest): PropertyPayload and the values the edit
// sets.
type PropertyCreatePayload struct {
	PropertyPayload

	Values []string `json:"values"`
}
