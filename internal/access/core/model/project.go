package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// ErrInvalidProjectKey reports a project key outside the documented pattern.
var ErrInvalidProjectKey = errors.New("invalid project key")

var projectKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// ValidateProjectKey checks the documented key rule: 2 to 32 characters,
// lower-case letters, digits and hyphens, starting with a letter. The key
// prefixes repository keys, so it is immutable once created.
func ValidateProjectKey(key string) error {
	if !projectKeyPattern.MatchString(key) {
		return fmt.Errorf("%w: %q", ErrInvalidProjectKey, key)
	}
	return nil
}

// ProjectRepoKey is the key a repository created inside a project gets.
func ProjectRepoKey(projectKey, name string) string {
	prefix := projectKey + "-"
	if strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

// AdminPrivileges are the project admin switches, stored as one document.
type AdminPrivileges struct {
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

// Project groups repositories, members and roles under a key.
type Project struct {
	Key               string
	DisplayName       string
	Description       string
	AdminPrivileges   AdminPrivileges
	StorageQuotaBytes int64 // -1 or 0 means unlimited, as the provider sends
	SoftLimit         bool
	QuotaEmail        bool
}

// RoleType distinguishes built-in from administrator-defined roles.
type RoleType string

// Role types.
const (
	RoleAdmin        RoleType = "ADMIN"
	RolePredefined   RoleType = "PREDEFINED"
	RoleCustom       RoleType = "CUSTOM"
	RoleCustomGlobal RoleType = "CUSTOM_GLOBAL"
)

// Role is a named set of actions over environments. ProjectKey is empty for
// global roles.
type Role struct {
	ProjectKey   string
	Name         string
	Type         RoleType
	Description  string
	Environments []string
	Actions      []string
}

// Editable reports whether administrators may change every field of the
// role, name and description included. A PREDEFINED global role's actions and
// environments can still be changed (roles.Service.UpdateRole); an ADMIN
// role's cannot.
func (r Role) Editable() bool { return r.Type == RoleCustom || r.Type == RoleCustomGlobal }

// Environment is a deployment stage repositories are assigned to, and the
// lifecycle stage of the same name (P24 ruling R8). ProjectKey is empty for
// global environments. DEV and PROD are never stored (accessapi.BuiltinEnvironments).
type Environment struct {
	ProjectKey string
	Name       string
	// Category is what the stage is for. An empty one is stored as promote,
	// so a writer that knows names alone, such as identity federation, stores
	// what JFrog gives a stage created without a category.
	Category accessapi.StageCategory
	// Created and Modified are the stage's times, stored to the millisecond.
	// Zero is an unknown time: the row is older than the columns, or its
	// writer knew the name alone.
	Created, Modified time.Time
}

// Stored returns e as every store keeps it: with a category, and with times
// in UTC to the millisecond.
func (e Environment) Stored() Environment {
	if e.Category == "" {
		e.Category = accessapi.StagePromote
	}
	e.Created, e.Modified = stageTime(e.Created), stageTime(e.Modified)
	return e
}

// Changed returns e modified at now, and at least one millisecond after its
// last change: a client compares the modified times of two answers to tell
// whether a stage changed, and two writes can share a millisecond.
func (e Environment) Changed(now time.Time) Environment {
	next := stageTime(now)
	if !e.Modified.IsZero() && !next.After(e.Modified) {
		next = stageTime(e.Modified).Add(time.Millisecond)
	}
	e.Modified = next
	return e
}

func stageTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Millisecond)
}

// PrincipalType distinguishes users from groups in memberships and grants.
type PrincipalType string

// Principal types.
const (
	PrincipalUser  PrincipalType = "user"
	PrincipalGroup PrincipalType = "group"
)

// ProjectMember is a user or group's roles in one project.
type ProjectMember struct {
	ProjectKey string
	Type       PrincipalType
	Name       string
	Roles      []string
}

// RepositoryAssignment records which project owns a repository and with
// whom it is shared. ShareMode is the repository-wide sharing mode every
// current share was made with, empty while there is none; SharedReadOnly
// stays the direct read-only flag the status API reports. SharedAt holds when
// each target in SharedWith was shared and SharedWithAllAt when the
// all-project share was made; a later share or save keeps them.
type RepositoryAssignment struct {
	RepoKey         string
	ProjectKey      string
	Environments    []string
	SharedWith      []string
	SharedWithAll   bool
	SharedReadOnly  bool
	ShareMode       string
	SharedAt        map[string]time.Time
	SharedWithAllAt time.Time
	Updated         time.Time
}

// ShareTimes returns a's share times as every store keeps them: one for each
// current target and for a current all-project share, a missing one taken
// from Updated and a zero one left out, and none for a share a no longer has.
func (a RepositoryAssignment) ShareTimes() (targets map[string]time.Time, all time.Time) {
	for _, k := range a.SharedWith {
		at := a.SharedAt[k]
		if at.IsZero() {
			at = a.Updated
		}
		if at.IsZero() {
			continue
		}
		if targets == nil {
			targets = map[string]time.Time{}
		}
		targets[k] = at
	}
	if a.SharedWithAll {
		all = a.SharedWithAllAt
		if all.IsZero() {
			all = a.Updated
		}
	}
	return targets, all
}
