package model

import "time"

// MaintenanceAction is a Distribution maintenance action (DIST-07), the
// wire's actionType.
type MaintenanceAction string

// The two maintenance actions Distribution documents.
const (
	// UnlockStuck fails the stuck distributions' jobs so they can be
	// retried or cleaned up.
	UnlockStuck MaintenanceAction = "UNLOCK_STUCK"
	// StopAll ends every job and tracker that is not final.
	StopAll MaintenanceAction = "STOP_ALL"
)

// Valid reports whether a is one of the two actions.
func (a MaintenanceAction) Valid() bool { return a == UnlockStuck || a == StopAll }

// MaintenanceToken is an issued maintenance token: the SHA-256 of the
// token, never the token itself, the one action it runs, and when it
// expires. Redeeming it removes it, so it runs once.
type MaintenanceToken struct {
	Hash    string
	Action  MaintenanceAction
	Expires time.Time
}
