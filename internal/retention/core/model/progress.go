package model

import (
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	federationapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// CleanupPhase is private durable traversal state, not a public run status.
type CleanupPhase string

// Cleanup phases track bounded traversal separately from public run status.
const (
	CleanupRepositories CleanupPhase = "repositories"
	CleanupPackages     CleanupPhase = "packages"
	CleanupVersions     CleanupPhase = "versions"
	CleanupCandidates   CleanupPhase = "candidates"
	CleanupRemoving     CleanupPhase = "removing"
	CleanupSkipping     CleanupPhase = "skipping"
	CleanupFailing      CleanupPhase = "failing"
	CleanupFinished     CleanupPhase = "finished"
)

// CleanupProgress contains bounded traversal references and continuations.
// Parent continuations are saved before child removal can delete an index row.
// Revision fences a stale worker independently of the queue's lease generation.
type CleanupProgress struct {
	RunID, Revision                                        int64 `json:"-"`
	Phase                                                  CleanupPhase
	Repository                                             artifactsapi.IndexRepository
	Package                                                artifactsapi.IndexPackage
	Version                                                artifactsapi.IndexVersion
	RepositoryAfter, PackageAfter, VersionAfter, FileAfter string
	RepositoryDone, PackageDone, VersionDone               bool
	Reason                                                 string
	HadErrors                                              bool
	Federation                                             *federationapi.CleanupEvidence
	CleanupIntentID                                        string
	// Subjects counts the entries a release bundle or build run has listed so
	// far; the next listed subject takes the following position.
	Subjects int64
}

// ValidateCleanupProgressAdvance rejects a stale continuation or terminal
// resurrection. The owning executor supplies the current lease fence too.
func ValidateCleanupProgressAdvance(old, next CleanupProgress) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if old.RunID != next.RunID || old.Revision < 1 || next.Revision != old.Revision+1 ||
		old.Phase == CleanupFinished || old.HadErrors && !next.HadErrors {
		return fmt.Errorf("stale cleanup progress: %w", kernel.ErrConflict)
	}
	return nil
}

// Validate checks persisted identity, references and bounded continuations.
func (p CleanupProgress) Validate() error {
	if p.RunID <= 0 || p.Revision <= 0 || p.Subjects < 0 {
		return fmt.Errorf("invalid cleanup progress identity: %w", kernel.ErrInvalid)
	}
	for _, value := range []string{p.RepositoryAfter, p.PackageAfter, p.VersionAfter, p.FileAfter, p.Reason} {
		if len(value) > 8192 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid cleanup progress continuation: %w", kernel.ErrInvalid)
		}
	}
	if p.CleanupIntentID != "" && (len(p.CleanupIntentID) < 16 || len(p.CleanupIntentID) > 128 || strings.ContainsRune(p.CleanupIntentID, 0)) {
		return fmt.Errorf("invalid cleanup operation reference: %w", kernel.ErrInvalid)
	}
	if p.Federation != nil {
		if err := p.Federation.Validate(); err != nil {
			return fmt.Errorf("invalid cleanup continuation evidence: %w", err)
		}
		if p.Federation.Scope.Repository != p.Version.Package.Repository.Key {
			return fmt.Errorf("cleanup evidence changed repository: %w", kernel.ErrInvalid)
		}
		for _, pin := range p.Federation.Pins {
			if pin.Package != p.Version.Package.Name || pin.Version != p.Version.Version || pin.Member == p.Federation.Scope.Self && pin.ID != p.Version.ID {
				return fmt.Errorf("cleanup evidence changed version: %w", kernel.ErrInvalid)
			}
		}
	}
	switch p.Phase {
	case CleanupRepositories, CleanupFailing, CleanupFinished:
	case CleanupPackages:
		if p.Repository.Key == "" {
			return fmt.Errorf("cleanup progress has no repository: %w", kernel.ErrInvalid)
		}
	case CleanupVersions:
		if p.Package.ID <= 0 {
			return fmt.Errorf("cleanup progress has no package: %w", kernel.ErrInvalid)
		}
	case CleanupRemoving:
		// A release bundle or build run removes its listed subjects without a
		// package version; Validate sees only the progress, so the count decides.
		if p.Version.ID <= 0 && p.Subjects <= 0 {
			return fmt.Errorf("cleanup progress has no version: %w", kernel.ErrInvalid)
		}
	case CleanupCandidates, CleanupSkipping:
		if p.Version.ID <= 0 {
			return fmt.Errorf("cleanup progress has no version: %w", kernel.ErrInvalid)
		}
	default:
		return fmt.Errorf("invalid cleanup progress phase: %w", kernel.ErrInvalid)
	}
	return nil
}

type (
	// CleanupEntryKind distinguishes indexed file intents from version decisions.
	CleanupEntryKind string
	// CleanupEntryState records selection, refusal or an acknowledged effect.
	CleanupEntryState string
)

// Cleanup entry kinds and states are private reporting and recovery facts.
const (
	CleanupItemEntry    CleanupEntryKind  = "item"
	CleanupVersionEntry CleanupEntryKind  = "version"
	CleanupSubjectEntry CleanupEntryKind  = "subject"
	CleanupPending      CleanupEntryState = "pending"
	CleanupSelected     CleanupEntryState = "selected"
	CleanupDeleted      CleanupEntryState = "deleted"
	CleanupSkipped      CleanupEntryState = "skipped"
	CleanupEntryFailed  CleanupEntryState = "failed"
)

// CleanupEntry keeps one selected item, one explained version decision or one
// listed release bundle or build subject. Snapshot and Subject are immutable,
// except Subject.Kept, which the removal sets. Removed records the normal item
// service's actual effect, including a companion not previously enumerated as
// a candidate. Revision and a unique (run,kind,entity) key prevent duplicate
// acknowledgements. A subject entry's EntityID and VersionID are both its
// position among the run's listed subjects: a subject has no numeric identity.
type CleanupEntry struct {
	RunID, EntityID, VersionID, Revision int64            `json:"-"`
	Kind                                 CleanupEntryKind `json:"-"`
	State                                CleanupEntryState
	Snapshot                             artifactsapi.IndexFile
	Removed                              *artifactsapi.RemovedItem
	Subject                              *CleanupSubject
	Reason                               string
}

// Validate checks that an outcome has an indexed intent or an actual effect.
func (e CleanupEntry) Validate() error {
	if e.RunID <= 0 || e.EntityID <= 0 || e.VersionID <= 0 || e.Revision <= 0 ||
		len(e.Reason) > 256 || !utf8.ValidString(e.Reason) || strings.ContainsRune(e.Reason, 0) {
		return fmt.Errorf("invalid cleanup entry identity: %w", kernel.ErrInvalid)
	}
	if e.Kind == CleanupSubjectEntry {
		return e.validateSubject()
	}
	if e.Kind != CleanupItemEntry && e.Kind != CleanupVersionEntry || e.Subject != nil {
		return fmt.Errorf("invalid cleanup entry kind: %w", kernel.ErrInvalid)
	}
	switch e.State {
	case CleanupPending, CleanupSelected, CleanupSkipped, CleanupEntryFailed:
		if e.Removed != nil {
			return fmt.Errorf("uncommitted cleanup entry has an effect: %w", kernel.ErrInvalid)
		}
	case CleanupDeleted:
		if e.Kind != CleanupItemEntry || e.Removed == nil || e.Removed.ID != e.EntityID || e.Removed.Size < 0 {
			return fmt.Errorf("cleanup acknowledgement has no matching effect: %w", kernel.ErrInvalid)
		}
	default:
		return fmt.Errorf("invalid cleanup entry state: %w", kernel.ErrInvalid)
	}
	if e.Kind == CleanupItemEntry && (e.State == CleanupPending || e.State == CleanupSelected) && (e.Snapshot.ID != e.EntityID || e.Snapshot.Version.ID != e.VersionID) {
		return fmt.Errorf("cleanup intent has no indexed snapshot: %w", kernel.ErrInvalid)
	}
	return nil
}

// A subject entry has no indexed file and no item effect, in any state: its
// removal is acknowledged by its state, and its bytes are Subject.Bytes.
func (e CleanupEntry) validateSubject() error {
	s := e.Subject
	if s == nil || e.EntityID != e.VersionID || e.Removed != nil || e.Snapshot.ID != 0 || e.Snapshot.Version.ID != 0 || e.Snapshot.Path != "" {
		return fmt.Errorf("cleanup subject entry has no subject: %w", kernel.ErrInvalid)
	}
	if s.ItemType != CleanupBuild && s.ItemType != CleanupReleaseBundle || s.Repository == "" || s.Name == "" || s.Version == "" || s.Files < 0 || s.Bytes < 0 {
		return fmt.Errorf("cleanup subject is incomplete: %w", kernel.ErrInvalid)
	}
	switch e.State {
	case CleanupPending, CleanupSelected, CleanupDeleted, CleanupSkipped, CleanupEntryFailed:
	default:
		return fmt.Errorf("invalid cleanup entry state: %w", kernel.ErrInvalid)
	}
	return nil
}

// SameCleanupIntent ignores mutable outcome/revision while retaining every
// original indexed fact. Re-enumeration may find an already acknowledged row.
func SameCleanupIntent(a, b CleanupEntry) bool {
	return a.RunID == b.RunID && a.Kind == b.Kind && a.EntityID == b.EntityID && a.VersionID == b.VersionID &&
		reflect.DeepEqual(a.Snapshot, b.Snapshot) && sameCleanupSubject(a.Subject, b.Subject)
}

// ValidateCleanupEntryAdvance fences stale acknowledgements and intent changes.
// Once settled, an item may still be deleted, because removing another item can
// take it as a companion. A subject is only ever removed from pending, so a
// refused or dry-run subject recorded as deleted would report a removal that
// never happened.
func ValidateCleanupEntryAdvance(old, next CleanupEntry) error {
	if err := next.Validate(); err != nil {
		return err
	}
	stale := !SameCleanupIntent(old, next) || next.Revision != old.Revision+1 || old.State == CleanupDeleted
	if old.State != CleanupPending && (old.State != CleanupSelected || next.State != CleanupSkipped) {
		stale = stale || old.Kind == CleanupSubjectEntry || old.Kind == CleanupItemEntry && next.State != CleanupDeleted
	}
	if stale {
		return fmt.Errorf("stale cleanup entry: %w", kernel.ErrConflict)
	}
	return nil
}
