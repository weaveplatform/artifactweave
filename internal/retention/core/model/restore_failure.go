package model

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// MaxRestoreFailureReason bounds a failed restore unit's reason in bytes. It
// matches the cleanup entry reason bound, so a worker's message cannot grow a
// restore history row without limit.
const MaxRestoreFailureReason = 256

// ArchiveRestoreFailure is why one unit of a restore plan failed. Unit is
// the unit's position in the plan, as ArchiveRestoreJob.NextUnit counts.
type ArchiveRestoreFailure struct {
	Unit   int
	Reason string
}

// Validate checks the unit position and that the reason is already bounded.
func (f ArchiveRestoreFailure) Validate() error {
	if f.Unit < 0 || f.Reason == "" || BoundRestoreFailureReason(f.Reason) != f.Reason {
		return fmt.Errorf("invalid archive restore failure: %w", kernel.ErrInvalid)
	}
	return nil
}

// BoundRestoreFailureReason makes text safe to keep as a failure reason: one
// line of valid UTF-8 without control characters, cut at a rune boundary to
// MaxRestoreFailureReason bytes. A worker writes the text, so it is treated
// as untrusted text that an admin's client will display.
func BoundRestoreFailureReason(text string) string {
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, "�"), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	for len(text) > MaxRestoreFailureReason {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	return strings.TrimSpace(text)
}
