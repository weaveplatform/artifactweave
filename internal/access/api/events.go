package api

import (
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// UserLocked is the durable account lock transition, independent of a vendor envelope.
const UserLocked = "user.locked"

// UserLockedEvent contains only public identity and a sanitized actor.
// Passwords, hashes, API keys and token identifiers are never event facts.
// Account is the locked user's public profile as the webhook user payload
// states it; nil when the user could not be read.
type UserLockedEvent struct {
	Version int          `json:"version"`
	Outcome string       `json:"outcome"`
	Actor   outbox.Actor `json:"actor"`
	User    string       `json:"user"`
	Account *EventUser   `json:"account,omitempty"`
}

// EventUser is a user's public profile at the moment of an event.
type EventUser struct {
	Admin                    bool      `json:"admin"`
	DisableUIAccess          bool      `json:"disable_ui_access"`
	Email                    string    `json:"email"`
	Groups                   []string  `json:"groups"`
	InternalPasswordDisabled bool      `json:"internal_password_disabled"`
	LastLoggedIn             time.Time `json:"last_logged_in,omitzero"`
	ProfileUpdatable         bool      `json:"profile_updatable"`
	Realm                    string    `json:"realm"`
	Status                   string    `json:"status"`
}

// The durable transitions of a user's active state and existence (research
// 45, "Events and federation"). They are staged by access/core/lifecycle in
// the transaction of the write, whatever wrote it, and are not webhook
// event types (P22 ruling R12).
const (
	UserDeactivated = "user.deactivated"
	UserReactivated = "user.reactivated"
	UserDeleted     = "user.deleted"
)

// UserLifecycleEvent is the payload of the three topics above: the user
// name and a sanitized actor, and nothing else of the user. No email, group
// list, token identifier or secret is an event fact.
type UserLifecycleEvent struct {
	Version int          `json:"version"`
	Outcome string       `json:"outcome"`
	Actor   outbox.Actor `json:"actor"`
	User    string       `json:"user"`
	// AppliedFrom is the instance whose change this write applied, empty
	// for a write that started here (P22 ruling R26). Each instance stages
	// its own event, so a consumer that forwards events must forward only
	// those with it empty, or two instances would pass one change back and
	// forth.
	AppliedFrom string `json:"applied_from,omitempty"`
}

// GroupChanged is staged for every write that creates, changes or deletes
// a group or adds or removes a member, whatever wrote it, the seed of a new
// installation excepted (research 45, "Events and federation"; P22 owner
// decision 51, P22 ruling R25). Like the user topics above it is staged by
// access/core/lifecycle and is not a webhook event type.
const GroupChanged = "group.changed"

// The values of GroupChangedEvent.Change.
const (
	GroupChangeCreated = "created"
	GroupChangeUpdated = "updated"
	GroupChangeDeleted = "deleted"
	// GroupChangeMembers is a change of members alone.
	GroupChangeMembers = "members"
)

// GroupChangedEvent is the payload of GroupChanged: one group's net change
// in one transaction. It names users and nothing else of them.
type GroupChangedEvent struct {
	Version int          `json:"version"`
	Outcome string       `json:"outcome"`
	Actor   outbox.Actor `json:"actor"`
	Group   string       `json:"group"`
	Change  string       `json:"change"`
	// Added and Removed are folded user names, sorted. They are complete
	// unless Truncated is set: then each holds its first names in order,
	// and a consumer that needs every name reads the group.
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// AddedCount and RemovedCount are the true counts, truncated or not.
	AddedCount   int  `json:"added_count"`
	RemovedCount int  `json:"removed_count"`
	Truncated    bool `json:"truncated,omitempty"`
	// AppliedFrom is as UserLifecycleEvent's.
	AppliedFrom string `json:"applied_from,omitempty"`
}
