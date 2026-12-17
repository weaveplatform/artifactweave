package cleanup_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitPolicyValidationRefusesInvalidInputWithoutPersistence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*model.CleanupPolicy)
	}{
		{"enabled create", func(p *model.CleanupPolicy) { p.Enabled = true }},
		{"key mismatch", func(p *model.CleanupPolicy) { p.Key = "other-key" }},
		{"wrong item type", func(p *model.CleanupPolicy) { p.ItemType = model.CleanupBuild }},
		{"long description", func(p *model.CleanupPolicy) { p.Description = strings.Repeat("é", 257) }},
		{"negative duration", func(p *model.CleanupPolicy) { p.DurationMinutes = -1 }},
		{"Unix cron", func(p *model.CleanupPolicy) { p.CronExp = "0 2 * * *" }},
		{"missing package types", func(p *model.CleanupPolicy) { p.Criteria.PackageTypes = nil }},
		{"unknown package type", func(p *model.CleanupPolicy) { p.Criteria.PackageTypes = []string{"invented"} }},
		{"missing repositories", func(p *model.CleanupPolicy) { p.Criteria.Repos = nil }},
		{"missing packages", func(p *model.CleanupPolicy) { p.Criteria.IncludedPackages = nil }},
		{"negative age", func(p *model.CleanupPolicy) { p.Criteria.LastDownloadedBeforeInDays = -1 }},
		{"empty entry", func(p *model.CleanupPolicy) { p.Criteria.Repos = []string{" "} }},
		{"wildcard exclusion", func(p *model.CleanupPolicy) { p.Criteria.ExcludedPackages = []string{"keep*"} }},
		{"stage mismatch", func(p *model.CleanupPolicy) { p.Criteria.IncludedStages = []string{"DEV"} }},
		{"missing stages", func(p *model.CleanupPolicy) { all := false; p.Criteria.IncludeAllStages = &all }},
		{"project widening", func(p *model.CleanupPolicy) { p.ProjectKey = "alpha"; p.Criteria.IncludeAllProjects = true }},
		{"foreign included project", func(p *model.CleanupPolicy) { p.ProjectKey = "alpha"; p.Criteria.IncludedProjects = []string{"beta"} }},
		{"unknown project", func(p *model.CleanupPolicy) { p.ProjectKey = "missing" }},
		{"unknown literal repository", func(p *model.CleanupPolicy) { p.Criteria.Repos = []string{"missing"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := world(t, "*")
			p := input("validate-policy", "")
			tc.edit(&p)
			_, err := s.Create(t.Context(), "validate-policy", p)
			if !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("invalid policy accepted or misclassified: %v", err)
			}
			_, err = db.Cleanup().Policy(t.Context(), "validate-policy")
			if !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("invalid policy persisted: %v", err)
			}
		})
	}
}

func TestUnitPolicyAvailabilityDoesNotRewriteStoredCriteria(t *testing.T) {
	s, db := world(t, "*")
	ctx := t.Context()
	p := input("availability-policy", "alpha")
	p.Criteria.Repos = []string{"alpha-npm", "alpha-*"}
	p.Criteria.ExcludedRepos = []string{"alpha-npm", "old-*"}
	_, err := s.Create(ctx, p.Key, p)
	must(t, err)
	must(t, db.Repos().Delete(ctx, "alpha-npm"))
	view, err := s.Get(ctx, p.Key, true)
	must(t, err)
	if !reflect.DeepEqual(view.Criteria.Repos, []string{"alpha-*"}) || !reflect.DeepEqual(view.Criteria.ExcludedRepos, []string{"old-*"}) {
		t.Fatalf("availability projection differs: %+v", view.Criteria)
	}
	stored, err := s.Get(ctx, p.Key, false)
	must(t, err)
	if !reflect.DeepEqual(stored.Criteria, p.Criteria) {
		t.Fatal("availability checking changed stored criteria")
	}
}

// Before #1770 a policy naming no condition matched every age, so it deleted
// every unprotected version. 7.x stores two-year ages instead [S].
func TestUnitPolicyWithoutConditionsGetsTwoYearAges(t *testing.T) {
	for _, tc := range []struct {
		name          string
		edit          func(*model.CleanupCriteria)
		days, created int
	}{
		{"no condition", func(*model.CleanupCriteria) {}, 730, 730},
		{"only excluded properties", func(c *model.CleanupCriteria) { c.ExcludedProperties = map[string][]string{"hold": {"true"}} }, 730, 730},
		{"keep count", func(c *model.CleanupCriteria) { c.KeepLastNVersions = 3 }, 0, 0},
		{"included property", func(c *model.CleanupCriteria) { c.IncludedProperties = map[string][]string{"clean": {"yes"}} }, 0, 0},
		{"month age", func(c *model.CleanupCriteria) { c.LastDownloadedBeforeInMonths = 1 }, 0, 0},
		{"day age", func(c *model.CleanupCriteria) { c.CreatedBeforeInDays = 5 }, 0, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := world(t, "*")
			p := input("default-policy", "")
			p.Criteria.CreatedBeforeInMonths, p.Criteria.IncludedProperties = 0, nil
			tc.edit(&p.Criteria)
			got, err := s.Create(t.Context(), p.Key, p)
			must(t, err)
			if got.Criteria.LastDownloadedBeforeInDays != tc.days || got.Criteria.CreatedBeforeInDays != tc.created {
				t.Fatalf("stored ages = %d/%d; want %d/%d", got.Criteria.CreatedBeforeInDays, got.Criteria.LastDownloadedBeforeInDays, tc.created, tc.days)
			}
			p.Criteria = got.Criteria
			p.Criteria.CreatedBeforeInDays, p.Criteria.LastDownloadedBeforeInDays = 0, 0
			tc.edit(&p.Criteria)
			updated, err := s.Update(t.Context(), p.Key, p)
			must(t, err)
			if updated.Criteria.LastDownloadedBeforeInDays != tc.days {
				t.Fatalf("replace did not default the ages: %+v", updated.Criteria)
			}
		})
	}
}

// TestUnitPolicyFolderPathsAreTrimmedAndLimited stores the trimmed,
// repeat-free lists (trimFolderPaths, 7.161.26) and refuses the patterns the
// docs rule out with 400 (#1770).
func TestUnitPolicyFolderPathsAreTrimmedAndLimited(t *testing.T) {
	s, _ := world(t, "*")
	p := input("folder-policy", "")
	p.Criteria.IncludedFolderPaths = []string{" releases/* ", "releases/*"}
	p.Criteria.ExcludedFolderPaths = []string{"*/snapshots "}
	got, err := s.Create(t.Context(), p.Key, p)
	must(t, err)
	if !slices.Equal(got.Criteria.IncludedFolderPaths, []string{"releases/*"}) ||
		!slices.Equal(got.Criteria.ExcludedFolderPaths, []string{"*/snapshots"}) {
		t.Fatalf("stored folder lists %q / %q", got.Criteria.IncludedFolderPaths, got.Criteria.ExcludedFolderPaths)
	}
	for name, edit := range map[string]func(*model.CleanupCriteria){
		"inner wildcard": func(c *model.CleanupCriteria) { c.IncludedFolderPaths = []string{"a/*/b"} },
		"in both lists": func(c *model.CleanupCriteria) {
			c.IncludedFolderPaths, c.ExcludedFolderPaths = []string{"a"}, []string{" a"}
		},
		"blank entry": func(c *model.CleanupCriteria) { c.ExcludedFolderPaths = []string{"  "} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := input("folder-refused", "")
			edit(&bad.Criteria)
			_, err := s.Create(t.Context(), bad.Key, bad)
			if !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("create: %v", err)
			}
		})
	}
}
