package archive

import (
	"context"
	"fmt"
	"slices"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// Revalidate checks a candidate's identity and mutable selection predicates
// within the mover's publication transaction. AQL positional windows are
// exhausted by initial selection, before this run removes any rows.
func (s Selector) Revalidate(ctx context.Context, p model.ArchivePolicy, at time.Time, c Candidate) error {
	if c.Version != nil {
		return s.revalidateVersion(ctx, p, at, *c.Version)
	}
	if p.Family != model.ArchiveRetentionV1 || len(c.Items) != 1 {
		return fmt.Errorf("invalid standalone archive unit: %w", kernel.ErrStore)
	}
	legacy, err := decodeSelection[legacySelector](p.Criteria)
	if err != nil {
		return err
	}
	q, err := legacyItemsSelection(p, at, legacy)
	if err != nil {
		return err
	}
	want := c.Items[0]
	q.probe = &artifactsapi.ArchiveItem{Repository: want.Repository, Path: want.Path}
	var matches bool
	if err := s.walkItems(ctx, q, func(found Candidate) error {
		got := found.Items[0]
		matches = sameArchiveFile(want, got)
		return nil
	}); err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("archive item selection changed: %w", kernel.ErrConflict)
	}
	return nil
}

func (s Selector) revalidateVersion(
	ctx context.Context,
	p model.ArchivePolicy,
	at time.Time,
	want artifactsapi.IndexVersion,
) error {
	if s.PackageIndex == nil {
		return fmt.Errorf("archive package index unavailable: %w", kernel.ErrStore)
	}
	rule, err := versionRule(p, at)
	if err != nil {
		return err
	}
	current, err := s.PackageIndex.Version(ctx, want, rule.keep)
	if err != nil {
		return fmt.Errorf("verify archive version: %w", err)
	}
	// The mutation and lead revisions include file selection facts. Keep-last
	// protection also depends on other versions and is checked independently.
	if !sameArchiveVersion(want, current) || rule.protectNewest && current.Protected {
		return fmt.Errorf("archive version selection changed: %w", kernel.ErrConflict)
	}
	return nil
}

// refreshPackage accepts a new metadata revision only while the same version
// and full set of files still qualify. Format hooks can change a surviving
// version's derived metadata when an earlier unit archives.
func (s Selector) refreshPackage(ctx context.Context, p model.ArchivePolicy, at time.Time, frozen Candidate) (Candidate, error) {
	if s.PackageIndex == nil {
		return Candidate{}, fmt.Errorf("archive package index unavailable: %w", kernel.ErrStore)
	}
	rule, err := versionRule(p, at)
	if err != nil {
		return Candidate{}, err
	}
	current, err := s.PackageIndex.Version(ctx, *frozen.Version, rule.keep)
	if err != nil {
		return Candidate{}, fmt.Errorf("read current archive package: %w", err)
	}
	if current.ID != frozen.Version.ID || current.Package.ID != frozen.Version.Package.ID ||
		current.Version != frozen.Version.Version || rule.protectNewest && current.Protected {
		return Candidate{}, fmt.Errorf("archive version is no longer eligible: %w", kernel.ErrConflict)
	}
	var next Candidate
	if err := s.walkVersionFiles(ctx, current, rule, func(c Candidate) error { next = c; return nil }); err != nil {
		return Candidate{}, err
	}
	if next.Version == nil || !slices.EqualFunc(frozen.Items, next.Items, sameArchiveFile) {
		return Candidate{}, fmt.Errorf("archive version files or eligibility changed: %w", kernel.ErrConflict)
	}
	return next, nil
}

func sameArchiveFile(want, got CandidateItem) bool {
	return got.ID == want.ID && got.Repository == want.Repository && got.Path == want.Path &&
		got.Size == want.Size && got.SHA256 == want.SHA256 && got.Updated.Equal(want.Updated)
}

func versionRule(p model.ArchivePolicy, at time.Time) (packageRule, error) {
	switch p.Family {
	case model.ArchiveSmartV2:
		return smartPackages(p, at)
	case model.ArchiveRetentionV1:
		legacy, err := decodeSelection[legacySelector](p.Criteria)
		if err != nil {
			return packageRule{}, err
		}
		return legacyPackages(p.ProjectKey, legacy.Packages)
	default:
		return packageRule{}, invalidSelection("unknown archive policy family")
	}
}
