package accesstest

import (
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel/wire"
)

// PermissionToV1 projects a permission for a bundled-schema contract test.
func PermissionToV1(p Permission) (wire.PermissionTargetV1, error) {
	view, err := model.PermissionToV1(p)
	if err != nil {
		return view, fmt.Errorf("project legacy permission: %w", err)
	}
	return view, nil
}

// PermissionFromV1 parses the legacy permission projection.
func PermissionFromV1(p wire.PermissionTargetV1) (Permission, error) {
	record, err := model.PermissionFromV1(p)
	if err != nil {
		return record, fmt.Errorf("parse legacy permission: %w", err)
	}
	return record, nil
}

// PermissionToV2 projects a permission for the v2 Artifactory API.
func PermissionToV2(p Permission) (wire.PermissionTargetV2, error) {
	view, err := model.PermissionToV2(p)
	if err != nil {
		return view, fmt.Errorf("project v2 permission: %w", err)
	}
	return view, nil
}

// PermissionFromV2 parses the v2 Artifactory permission projection.
func PermissionFromV2(p wire.PermissionTargetV2) (Permission, error) {
	record, err := model.PermissionFromV2(p)
	if err != nil {
		return record, fmt.Errorf("parse v2 permission: %w", err)
	}
	return record, nil
}

// PermissionToAccess projects a permission for the Access API.
func PermissionToAccess(p Permission) wire.AccessPermission { return model.PermissionToAccess(p) }

// PermissionFromAccess parses the Access permission projection.
func PermissionFromAccess(p wire.AccessPermission) (Permission, error) {
	record, err := model.PermissionFromAccess(p)
	if err != nil {
		return record, fmt.Errorf("parse Access permission: %w", err)
	}
	return record, nil
}

// UserToLegacy projects a user for the legacy Artifactory API.
func UserToLegacy(u User) wire.LegacyUser { return model.UserToLegacy(u) }

// UserFromLegacy parses the legacy Artifactory user projection.
func UserFromLegacy(u wire.LegacyUser) (User, error) {
	record, err := model.UserFromLegacy(u)
	if err != nil {
		return record, fmt.Errorf("parse legacy user: %w", err)
	}
	return record, nil
}

// UserToAccess projects a user for the Access API.
func UserToAccess(u User, effectiveAdmin bool) wire.AccessUser {
	return model.UserToAccess(u, effectiveAdmin)
}

// UserFromAccess parses the Access user projection.
func UserFromAccess(u wire.AccessUser) (User, error) {
	record, err := model.UserFromAccess(u)
	if err != nil {
		return record, fmt.Errorf("parse Access user: %w", err)
	}
	return record, nil
}

// GroupToLegacy projects a group for the legacy Artifactory API.
func GroupToLegacy(g Group) wire.LegacyGroup { return model.GroupToLegacy(g) }

// GroupFromLegacy parses the legacy Artifactory group projection.
func GroupFromLegacy(g wire.LegacyGroup) Group { return model.GroupFromLegacy(g) }

// GroupToAccess projects a group for the Access API.
func GroupToAccess(g Group) wire.AccessGroup { return model.GroupToAccess(g) }

// GroupFromAccess parses the Access group projection.
func GroupFromAccess(g wire.AccessGroup) Group { return model.GroupFromAccess(g) }
