package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// Selector reads hot metadata for the policy passed by an authorized caller.
type Selector struct {
	Tx           tx.Runner
	Items        artifactsapi.ArchiveItemReader
	PackageIndex artifactsapi.PackageIndex
}

// CandidateItem identifies an indexed file and its size at selection time.
type CandidateItem struct {
	ID         int64
	Repository string
	Path       string
	Size       int64
}

// Candidate groups all files of a package version, or one standalone file.
// Execution must recheck these descriptive identities before moving bytes.
type Candidate struct {
	Version *artifactsapi.IndexVersion
	Items   []CandidateItem
}

// Estimate reports the number of distinct files and their total size.
type Estimate struct {
	Count     int64
	TotalSize int64
}

// Preview evaluates a saved or unsaved policy without requiring cold storage.
func (s Selector) Preview(ctx context.Context, policy model.ArchivePolicy, at time.Time) (Estimate, error) {
	var out Estimate
	seen := make(map[int64]struct{})
	err := s.walk(ctx, policy, at, func(candidate Candidate) error {
		for _, item := range candidate.Items {
			if _, duplicate := seen[item.ID]; duplicate {
				continue
			}
			if item.Size < 0 || out.TotalSize > math.MaxInt64-item.Size {
				return fmt.Errorf("archive estimate size overflow: %w", kernel.ErrStore)
			}
			seen[item.ID] = struct{}{}
			out.Count++
			out.TotalSize += item.Size
		}
		return nil
	})
	if err != nil {
		return Estimate{}, err
	}
	return out, nil
}

// Select returns the selected candidate identities without changing metadata.
func (s Selector) Select(ctx context.Context, policy model.ArchivePolicy, at time.Time) ([]Candidate, error) {
	out := []Candidate{}
	err := s.walk(ctx, policy, at, func(candidate Candidate) error {
		out = append(out, candidate)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

//nolint:tagliatelle // Uses the legacy archive API's JSON field names.
type legacySelector struct {
	AQL           *string         `json:"aqlQuery"`
	Form          json.RawMessage `json:"searchCriteriaForm"`
	Packages      json.RawMessage `json:"packageSearchCriteriaForm"`
	PackagePolicy bool            `json:"packageRetention"`
}

func invalidSelection(message string) error { return fmt.Errorf("%s: %w", message, kernel.ErrInvalid) }

func decodeSelection[T any](raw []byte) (T, error) {
	var zero T
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		return zero, invalidSelection(err.Error())
	}
	if value == nil {
		return zero, invalidSelection("expected a JSON object")
	}
	return *value, nil
}

func (s Selector) walk(ctx context.Context, policy model.ArchivePolicy, at time.Time, emit func(Candidate) error) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	switch policy.Family {
	case model.ArchiveRetentionV1:
		return s.walkLegacy(ctx, policy, at, emit)
	case model.ArchiveSmartV2:
		packages, err := smartPackages(policy, at)
		if err != nil {
			return err
		}
		return s.walkPackages(ctx, packages, emit)
	default:
		return invalidSelection("unknown archive policy family")
	}
}

func (s Selector) walkLegacy(ctx context.Context, policy model.ArchivePolicy, at time.Time, emit func(Candidate) error) error {
	legacy, err := decodeSelection[legacySelector](policy.Criteria)
	if err != nil {
		return err
	}
	form := presentSelection(legacy.Form)
	packages := presentSelection(legacy.Packages)
	if legacy.PackagePolicy {
		if !packages || form || legacy.AQL != nil {
			return invalidSelection("package retention requires only packageSearchCriteriaForm")
		}
		rule, err := legacyPackages(policy.ProjectKey, legacy.Packages)
		if err != nil {
			return err
		}
		return s.walkPackages(ctx, rule, emit)
	}
	if packages || form == (legacy.AQL != nil) {
		return invalidSelection("artifact retention requires either aqlQuery or searchCriteriaForm")
	}
	if form {
		criteria, err := parseForm(legacy.Form)
		if err != nil {
			return err
		}
		query, err := writeFormQuery(criteria.terms)
		if err != nil {
			return err
		}
		return s.walkItems(ctx, itemSelection{
			query: query, project: policy.ProjectKey, at: at, pathMatches: criteria.matchPath,
		}, emit)
	}
	return s.walkItems(ctx, itemSelection{query: *legacy.AQL, project: policy.ProjectKey, at: at}, emit)
}

func presentSelection(raw json.RawMessage) bool { return len(raw) != 0 && string(raw) != "null" }

type itemSelection struct {
	query, project string
	at             time.Time
	pathMatches    func(string) bool
}

func (s Selector) walkItems(ctx context.Context, selection itemSelection, emit func(Candidate) error) error {
	if s.Tx == nil || s.Items == nil {
		return fmt.Errorf("archive item reader unavailable: %w", kernel.ErrStore)
	}
	if err := s.Tx.Tx(ctx, func(ctx context.Context) error {
		items, err := s.Items(ctx, artifactsapi.ArchiveItemQuery{
			AQL: selection.query, ProjectKey: selection.project, At: selection.at,
		})
		if err != nil {
			return fmt.Errorf("read archive item matches: %w", err)
		}
		for _, item := range items {
			if selection.pathMatches != nil && !selection.pathMatches(item.Parent) {
				continue
			}
			if err := emit(Candidate{Items: []CandidateItem{{
				ID: item.ID, Repository: item.Repository, Path: item.Path, Size: item.Size,
			}}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("select archive items: %w", err)
	}
	return nil
}
