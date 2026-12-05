package model

import (
	"fmt"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ArchiveCandidateItem is the immutable selection snapshot of one file. An
// item ID can survive a deploy, so each selected file also keeps its digest
// and update time.
type ArchiveCandidateItem struct {
	ID         int64     `json:"id"`
	Repository string    `json:"repository"`
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	SHA256     string    `json:"sha256,omitempty"`
	Updated    time.Time `json:"updated,omitzero"`
}

// ArchiveCandidate groups all files of a selected package version, or a
// standalone file. A version snapshot includes its mutation revision.
type ArchiveCandidate struct {
	Version *artifactsapi.IndexVersion `json:"version,omitempty"`
	Items   []ArchiveCandidateItem     `json:"items"`
}

// ArchiveRunSnapshot retains admission facts privately. It confers no
// permission. The worker refreshes the original credential before effects.
type ArchiveRunSnapshot struct {
	Policy             ArchivePolicy              `json:"policy"`
	Caller             kernel.CredentialReference `json:"caller"`
	ProjectIncarnation string                     `json:"project_incarnation,omitempty"`
	SelectedAt         time.Time                  `json:"selected_at"`
}

// ArchiveScheduleOwner retains the verified credential and scope of an enabled
// schedule. Revision identifies its current position in the shared scheduler.
type ArchiveScheduleOwner struct {
	Revision           string                     `json:"revision"`
	PolicyGeneration   string                     `json:"policy_generation"`
	ProjectIncarnation string                     `json:"project_incarnation,omitempty"`
	Caller             kernel.CredentialReference `json:"caller"`
}

// ValidateArchiveCredential keeps only credentials that access can recheck
// without original secrets or an inherited administrative grant.
func ValidateArchiveCredential(ref kernel.CredentialReference) error {
	if ref.Name == "" || ref.Anonymous || ref.Registry != nil || (!ref.Password && ref.TokenID == "") {
		return fmt.Errorf("archive requires a verified credential reference: %w", kernel.ErrBadCredentials)
	}
	return nil
}

// ArchiveRunState is the durable execution cursor. NextUnit is the
// one-based ordinal to work on; stop intent and terminal explanation are
// distinct from the public execution state.
type ArchiveRunState struct {
	RunID      int64
	Occurrence string
	Snapshot   ArchiveRunSnapshot
	Selected   bool
	UnitCount  int64
	NextUnit   int64
	Stop       bool
	Reason     ArchiveRunReason
}

// ArchiveRunReason names why execution ended before all selected work.
type ArchiveRunReason string

// Reasons for early termination.
const (
	ArchiveStopped          ArchiveRunReason = "stop_requested"
	ArchiveDurationExceeded ArchiveRunReason = "duration_limit"
	ArchiveColdUnavailable  ArchiveRunReason = "cold_storage_unavailable"
	ArchiveAuthorityEnded   ArchiveRunReason = "authority_revoked"
	ArchivePolicyChanged    ArchiveRunReason = "policy_changed"
	ArchiveExecutionError   ArchiveRunReason = "execution_failed"
)

// ArchiveUnitState is the retained result of one selected unit.
type ArchiveUnitState string

// Archive unit states.
const (
	ArchiveUnitPending ArchiveUnitState = "pending"
	ArchiveUnitMoved   ArchiveUnitState = "archived"
	ArchiveUnitDryRun  ArchiveUnitState = "dry_run"
	ArchiveUnitSkipped ArchiveUnitState = "skipped"
	ArchiveUnitFailed  ArchiveUnitState = "failed"
)

// ArchiveRunUnit is a selected candidate and its durable outcome. Reports
// can read these rows after the policy or archived bytes are removed.
type ArchiveRunUnit struct {
	RunID     int64
	Ordinal   int64
	Candidate ArchiveCandidate
	State     ArchiveUnitState
	Reason    string
}

// ValidateAdmission checks the identity and initial cursor of durable work.
func (p ArchiveRunState) ValidateAdmission() error {
	if p.RunID <= 0 || p.NextUnit != 1 || p.Selected || p.UnitCount != 0 || p.Stop ||
		p.Snapshot.Policy.Key == "" || p.Snapshot.Policy.Generation == "" || p.Snapshot.SelectedAt.IsZero() {
		return fmt.Errorf("invalid archive admission: %w", kernel.ErrInvalid)
	}
	return nil
}

// ValidateSelection checks a new, pending unit has a candidate identity.
func (u ArchiveRunUnit) ValidateSelection() error {
	if u.RunID <= 0 || u.Ordinal <= 0 || len(u.Candidate.Items) == 0 ||
		u.State != ArchiveUnitPending || u.Reason != "" {
		return fmt.Errorf("invalid archive candidate unit: %w", kernel.ErrInvalid)
	}
	return nil
}

// ValidateSettlement checks the terminal state for one selected unit.
func (u ArchiveRunUnit) ValidateSettlement() error {
	switch u.State {
	case ArchiveUnitMoved, ArchiveUnitDryRun, ArchiveUnitSkipped, ArchiveUnitFailed:
		if u.RunID > 0 && u.Ordinal > 0 {
			return nil
		}
	}
	return fmt.Errorf("invalid archive unit settlement: %w", kernel.ErrInvalid)
}
