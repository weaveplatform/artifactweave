package api

import (
	"context"
	"errors"
	"strings"
	"time"
)

// IdentityEntity is one type of entity that Access Federation carries
// (decision 0025). The values are the spec's lowercase entity names, with
// projects and environments as artifactweave's extension (DV-211).
type IdentityEntity string

// The federable entity types.
const (
	IdentityUsers       IdentityEntity = "users"
	IdentityGroups      IdentityEntity = "groups"
	IdentityPermissions IdentityEntity = "permissions"
	IdentityTokens      IdentityEntity = "tokens"
	IdentityProjects    IdentityEntity = "projects"
	// IdentityEnvironments are the global environments and the global
	// roles: each is one entity, keyed by EnvironmentKey or GlobalRoleKey.
	IdentityEnvironments IdentityEntity = "environments"
)

// IdentityEntities returns every federable type in the order a target
// applies them: each type names only entities of the types before it, so a
// snapshot applied in this order finds every reference present. Global
// roles name global environments, so within environments the environment
// keys sort before the role keys.
func IdentityEntities() []IdentityEntity {
	return []IdentityEntity{
		IdentityEnvironments, IdentityGroups, IdentityUsers, IdentityPermissions,
		IdentityProjects, IdentityTokens,
	}
}

// Valid reports whether e is one of IdentityEntities.
func (e IdentityEntity) Valid() bool {
	switch e {
	case IdentityUsers, IdentityGroups, IdentityPermissions, IdentityTokens,
		IdentityProjects, IdentityEnvironments:
		return true
	}
	return false
}

// The prefixes of the keys of IdentityEnvironments.
const (
	environmentKeyPrefix = "environment:"
	globalRoleKeyPrefix  = "role:"
)

// EnvironmentKey is the IdentityEnvironments key of the global environment
// name.
func EnvironmentKey(name string) string { return environmentKeyPrefix + name }

// GlobalRoleKey is the IdentityEnvironments key of the global role name.
func GlobalRoleKey(name string) string { return globalRoleKeyPrefix + name }

// ParseEnvironmentsKey splits an IdentityEnvironments key into whether it
// names a role, rather than an environment, and the name. ok is false for a
// key of neither form.
func ParseEnvironmentsKey(key string) (role bool, name string, ok bool) {
	if name, ok := strings.CutPrefix(key, globalRoleKeyPrefix); ok && name != "" {
		return true, name, true
	}
	if name, ok := strings.CutPrefix(key, environmentKeyPrefix); ok && name != "" {
		return false, name, true
	}
	return false, "", false
}

// IdentityOperation is what a change does to its entity.
type IdentityOperation string

// Identity operations. A change carries the entity's whole state, never a
// difference, so applying the latest upsert of an entity leaves it as the
// source holds it whatever changes came before.
const (
	IdentityUpsert IdentityOperation = "upsert"
	IdentityDelete IdentityOperation = "delete"
)

// IdentityChange is one federable entity as a committed write left it: its
// state for an upsert, nothing for a delete. Its fields and the payload
// types are the wire form AFED-03 streams, so they carry snake_case tags.
type IdentityChange struct {
	Entity    IdentityEntity    `json:"entity"`
	Key       string            `json:"key"`
	Operation IdentityOperation `json:"operation"`
	Payload   IdentityPayload   `json:"payload,omitzero"`
}

// IdentityPayload holds an upsert's state in the one field of its entity's
// type: User for users, Group for groups, Permission for permissions, Token
// for tokens, Project for projects, and Environment or Role for
// environments. A delete's payload is empty.
//
// No field can hold a plaintext password, a JWT, a private key or a sealed
// secret: a user travels with its stored password hash only, and a token as
// its record without its value (decision 0025, "secrets travel as stored").
type IdentityPayload struct {
	User        *FederatedUser        `json:"user,omitempty"`
	Group       *FederatedGroup       `json:"group,omitempty"`
	Permission  *FederatedPermission  `json:"permission,omitempty"`
	Token       *FederatedToken       `json:"token,omitempty"`
	Project     *FederatedProject     `json:"project,omitempty"`
	Environment *FederatedEnvironment `json:"environment,omitempty"`
	Role        *FederatedRole        `json:"role,omitempty"`
}

// FederatedRoleFlags are the platform role switches of a user or group.
type FederatedRoleFlags struct {
	WatchManager     bool `json:"watch_manager,omitempty"`
	PolicyViewer     bool `json:"policy_viewer,omitempty"`
	PolicyManager    bool `json:"policy_manager,omitempty"`
	ReportsManager   bool `json:"reports_manager,omitempty"`
	ResourcesManager bool `json:"resources_manager,omitempty"`
	ManageWebhook    bool `json:"manage_webhook,omitempty"`
	PlatformAuditor  bool `json:"platform_auditor,omitempty"`
}

// FederatedUser is a user account with its group memberships. Login
// bookkeeping (the last login and the failed-login count) is the receiving
// instance's own and does not travel.
type FederatedUser struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
	// PasswordHash is the stored PHC string (decision 0005); empty for a
	// user without an internal password.
	PasswordHash             string             `json:"password_hash,omitempty"`
	Admin                    bool               `json:"admin"`
	ProfileUpdatable         bool               `json:"profile_updatable"`
	InternalPasswordDisabled bool               `json:"internal_password_disabled"`
	DisableUIAccess          bool               `json:"disable_ui_access"`
	Realm                    string             `json:"realm,omitempty"`
	Status                   string             `json:"status,omitempty"`
	MFA                      string             `json:"mfa,omitempty"` // never sent, ignored on receipt: MFA is instance-local (XR-24)
	Groups                   []string           `json:"groups,omitempty"`
	Roles                    FederatedRoleFlags `json:"roles,omitzero"`
	Created                  time.Time          `json:"created,omitzero"`
	PasswordChanged          time.Time          `json:"password_changed,omitzero"`
	PasswordExpired          bool               `json:"password_expired"`
	// SignInPending is the mark of a user SCIM created who has not signed
	// in on the sending instance (P22 owner decision 55). A receiver stores
	// it for a user it creates and never sets it on a user whose mark it
	// has cleared; each instance applies its own scim.sign_in_provider.
	SignInPending bool `json:"sign_in_pending,omitempty"`
	// ExternalID is the identifier a SCIM client gave the user, as a
	// group's is.
	ExternalID string `json:"external_id,omitempty"`
}

// FederatedGroup is a group without its members, which travel with each
// user, so that groups apply before the users that join them.
type FederatedGroup struct {
	Name            string             `json:"name"`
	Description     string             `json:"description,omitempty"`
	AutoJoin        bool               `json:"auto_join"`
	AdminPrivileges bool               `json:"admin_privileges"`
	Realm           string             `json:"realm,omitempty"`
	RealmAttributes string             `json:"realm_attributes,omitempty"`
	ExternalID      string             `json:"external_id,omitempty"`
	Roles           FederatedRoleFlags `json:"roles,omitzero"`
}

// FederatedPermission is a permission in the Access v2 shape (decision
// 0006): each resource's grants by principal, as Access action names, and
// its targets.
type FederatedPermission struct {
	Name        string                             `json:"name"`
	Description string                             `json:"description,omitempty"`
	Resources   map[ResourceType]FederatedResource `json:"resources"`
	Created     time.Time                          `json:"created,omitzero"`
	Updated     time.Time                          `json:"updated,omitzero"`
}

// FederatedResource is one section of a FederatedPermission.
type FederatedResource struct {
	Actions FederatedGrants            `json:"actions"`
	Targets map[string]FederatedTarget `json:"targets"`
}

// FederatedGrants map principal names to their actions.
type FederatedGrants struct {
	Users  map[string]Actions `json:"users,omitempty"`
	Groups map[string]Actions `json:"groups,omitempty"`
}

// FederatedTarget scopes a resource to paths of one target.
type FederatedTarget struct {
	Include []string `json:"include_patterns"`
	Exclude []string `json:"exclude_patterns"`
}

// FederatedToken is an access token's record. The token itself is never
// stored, so it cannot travel; the digests let the target revoke by value
// and resolve a reference token, and the target verifies the JWT with the
// source's public token key (AFED-02). A token's bindings to its projects'
// lifetimes are each instance's own and are made again on the target.
type FederatedToken struct {
	ID              string    `json:"id"`
	Subject         string    `json:"subject"`
	Scope           string    `json:"scope,omitempty"`
	Audience        string    `json:"audience,omitempty"`
	Description     string    `json:"description,omitempty"`
	ProjectKey      string    `json:"project_key,omitempty"`
	IssuedAt        time.Time `json:"issued_at,omitzero"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	Refreshable     bool      `json:"refreshable"`
	Revocable       bool      `json:"revocable"`
	AccessDigest    []byte    `json:"access_digest,omitempty"`
	RefreshDigest   []byte    `json:"refresh_digest,omitempty"`
	ReferenceDigest []byte    `json:"reference_digest,omitempty"`
	Identity        string    `json:"identity,omitempty"`
}

// FederatedProjectPrivileges are a project's admin switches.
type FederatedProjectPrivileges struct {
	ManageMembers           bool `json:"manage_members,omitempty"`
	ManageResources         bool `json:"manage_resources,omitempty"`
	IndexResources          bool `json:"index_resources,omitempty"`
	ManageRemoteRepository  bool `json:"manage_remote_repository,omitempty"`
	CreateRemoteRepository  bool `json:"create_remote_repository,omitempty"`
	DeleteRemoteRepository  bool `json:"delete_remote_repository,omitempty"`
	CreateLocalRepository   bool `json:"create_local_repository,omitempty"`
	DeleteLocalRepository   bool `json:"delete_local_repository,omitempty"`
	CreateVirtualRepository bool `json:"create_virtual_repository,omitempty"`
	DeleteVirtualRepository bool `json:"delete_virtual_repository,omitempty"`
}

// FederatedProject is a project with its roles, environments and members.
// Repository assignments and storage, its quota included, stay with the
// instance whose repositories they describe (decision 0025).
type FederatedProject struct {
	Key             string                     `json:"key"`
	DisplayName     string                     `json:"display_name,omitempty"`
	Description     string                     `json:"description,omitempty"`
	AdminPrivileges FederatedProjectPrivileges `json:"admin_privileges,omitzero"`
	Roles           []FederatedRole            `json:"roles,omitempty"`
	Environments    []string                   `json:"environments,omitempty"`
	Members         []FederatedMember          `json:"members,omitempty"`
}

// FederatedRole is a project's or a global role.
type FederatedRole struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Description  string   `json:"description,omitempty"`
	Environments []string `json:"environments,omitempty"`
	Actions      []string `json:"actions,omitempty"`
}

// FederatedMember is a user's or group's roles in a project; Type is
// "user" or "group".
type FederatedMember struct {
	Type  string   `json:"type"`
	Name  string   `json:"name"`
	Roles []string `json:"roles,omitempty"`
}

// FederatedEnvironment is a global environment.
type FederatedEnvironment struct {
	Name string `json:"name"`
}

// IdentityFeed hears of each change to a federable entity: a create, an
// update or a delete of a user, group, permission, token, project or global
// role or environment, and a user's lock and unlock. The composite store
// holds it (SetIdentityFeed) and calls it inside the change's transaction,
// once per changed entity just before the transaction's work ends, so what
// it records commits or rolls back with the change, and a failure rolls the
// change back. It is not told of login bookkeeping (a recorded login or
// failed password that locks nothing, a token's last use), of repository
// assignments or project storage, or of what IdentityApplier applies:
// reporting that would send a change back to where it came from. Without a
// feed bound, writes behave as they did before it existed.
type IdentityFeed interface {
	IdentityChanged(ctx context.Context, c IdentityChange) error
}

// IdentityApply asks IdentityApplier.Apply to apply one change from Origin,
// the peer that sent it.
type IdentityApply struct {
	Origin string
	Change IdentityChange
	// Override replaces an entity of the same key that this instance
	// created itself or took from another origin (force_override); without
	// it such an entity is kept and Apply answers ErrIdentityConflict.
	Override bool
}

// IdentityReconcile asks IdentityApplier.Reconcile to remove the entities
// of Entity that came from Origin and that its authoritative snapshot, the
// keys of Keep, no longer holds.
type IdentityReconcile struct {
	Origin string
	Entity IdentityEntity
	Keep   []string
}

// IdentityApplier applies another instance's identity changes with that
// instance as the authority, and lists this instance's own for a snapshot.
// Each call joins the transaction ctx carries, and nothing it writes is
// reported to the IdentityFeed, so changes never echo between instances.
type IdentityApplier interface {
	// Apply makes the entity what the change says and marks it as Origin's.
	// An upsert that names an entity not yet here (a user's group, a
	// permission's or project's principal, a role's environment, a token's
	// user or project) answers ErrIdentityPending and writes nothing, so
	// the caller holds the change and applies it again later. An upsert
	// equal to the entity already here succeeds without marking it. A
	// delete of an entity that is not Origin's, without Override, is kept
	// and is not an error.
	Apply(ctx context.Context, a IdentityApply) error
	// Snapshot lists up to limit of this instance's entities of one type as
	// upserts, after cursor ("" for the first), and the cursor of the next
	// page ("" after the last). The cursor is opaque and the order is the
	// store's for the type; limit zero or less means kernel.DefaultLimit. A
	// page can hold fewer than limit and still have a next one, since
	// entities that are not federable are left out.
	Snapshot(
		ctx context.Context, entity IdentityEntity, cursor string, limit int,
	) ([]IdentityChange, string, error)
	// Reconcile removes the entities r names and returns their keys, in
	// key order. Entities this instance created itself are never removed.
	Reconcile(ctx context.Context, r IdentityReconcile) ([]string, error)
	// Keys lists, in byte order, the keys of the entities of type entity
	// that are marked as origin's: what a full broadcast from origin may
	// remove when its snapshot no longer holds them.
	Keys(ctx context.Context, origin string, entity IdentityEntity) ([]string, error)
}

// IdentityApplier refusals. Apply wraps them with kernel.ErrConflict and
// kernel.ErrNotFound, so a caller that tests only the kernel sentinels
// still classifies them.
var (
	// ErrIdentityConflict: an entity of the key exists here and is not the
	// origin's, and the change did not ask to override it.
	ErrIdentityConflict = errors.New("identity entity of that key is not the origin's")
	// ErrIdentityPending: the change names an entity this instance does
	// not hold yet.
	ErrIdentityPending = errors.New("identity change names an entity not yet applied")
)
