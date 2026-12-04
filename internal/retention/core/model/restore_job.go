package model

import (
	"fmt"
	"math"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// ArchiveRestoreJob is the private resumable plan of an archive execution.
type ArchiveRestoreJob struct {
	ExecutionID int64                       `json:"-"`
	Credential  kernel.CredentialReference  `json:"credential"`
	Units       []artapi.ArchiveRestoreUnit `json:"units"`
	NextUnit    int                         `json:"-"`
}

// RestoreTotals counts the unique selected artifacts after expansion.
func RestoreTotals(units []artapi.ArchiveRestoreUnit) (count, bytes int64, err error) {
	seen := make(map[int64]struct{})
	for _, unit := range units {
		if len(unit.Files) == 0 {
			return 0, 0, fmt.Errorf("empty archive restore unit: %w", ErrInvalidRestore)
		}
		for _, file := range unit.Files {
			if _, exists := seen[file.ID]; exists {
				return 0, 0, fmt.Errorf("archive file repeated in restore plan: %w", ErrInvalidRestore)
			}
			if count == MaxRestoreItems || file.Size < 0 || file.Size > math.MaxInt64-bytes {
				return 0, 0, fmt.Errorf("expanded archive restore exceeds its bounds: %w", ErrInvalidRestore)
			}
			seen[file.ID] = struct{}{}
			count++
			bytes += file.Size
		}
	}
	if count == 0 {
		return 0, 0, fmt.Errorf("archive restore needs at least one file: %w", ErrInvalidRestore)
	}
	return count, bytes, nil
}

// Validate checks a plan's persisted identities, which are never taken from a
// request's credentials or trusted in place of current authorization.
func (j ArchiveRestoreJob) Validate() error {
	if j.ExecutionID <= 0 || j.NextUnit < 0 || j.NextUnit > len(j.Units) {
		return fmt.Errorf("invalid archive restore cursor: %w", kernel.ErrInvalid)
	}
	if err := ValidateCleanupCredential(j.Credential); err != nil {
		return fmt.Errorf("invalid archive restore credential reference: %w", err)
	}
	if _, _, err := RestoreTotals(j.Units); err != nil {
		return fmt.Errorf("invalid archive restore plan: %w", err)
	}
	for _, unit := range j.Units {
		if len(unit.Destinations) == 0 || !unit.WholeVersion && len(unit.Files) != 1 {
			return fmt.Errorf("invalid archive restore unit: %w", kernel.ErrInvalid)
		}
		for _, file := range unit.Files {
			if file.ID <= 0 || blob.ValidateSHA256(file.SHA) != nil {
				return fmt.Errorf("invalid file reference in archive restore: %w", kernel.ErrInvalid)
			}
		}
		for _, target := range unit.Destinations {
			if target.Repository == "" || target.Incarnation == "" {
				return fmt.Errorf("invalid archive restore destination reference: %w", kernel.ErrInvalid)
			}
		}
	}
	return nil
}
