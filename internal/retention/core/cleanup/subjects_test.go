package cleanup

import (
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitSelects(t *testing.T) {
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	bundle := func(mutate func(*model.CleanupSubject)) model.CleanupSubject {
		s := model.CleanupSubject{
			ItemType: model.CleanupReleaseBundle, Repository: "release-bundles-v2", Name: "app-web", Version: "1.0",
			Created: at.AddDate(0, 0, -40), Revision: "r1",
		}
		if mutate != nil {
			mutate(&s)
		}
		return s
	}
	policy := func(mutate func(*model.CleanupCriteria)) model.CleanupPolicy {
		p := model.CleanupPolicy{ItemType: model.CleanupReleaseBundle}
		p.Criteria.Bundles = []model.CleanupTarget{{Name: "app-*"}}
		p.Criteria.CreatedBeforeInDays = 30
		if mutate != nil {
			mutate(&p.Criteria)
		}
		return p
	}
	for _, tc := range []struct {
		name    string
		policy  model.CleanupPolicy
		subject model.CleanupSubject
		want    Reason
	}{
		{"name and age", policy(nil), bundle(nil), ReasonSelected},
		{"exact name", policy(func(c *model.CleanupCriteria) { c.Bundles = []model.CleanupTarget{{Name: "app-web"}} }), bundle(nil), ReasonSelected},
		{"name not included", policy(nil), bundle(func(s *model.CleanupSubject) { s.Name = "web-app" }), ReasonNameNotIncluded},
		{"no targets", policy(func(c *model.CleanupCriteria) { c.Bundles = nil }), bundle(nil), ReasonNameNotIncluded},
		{"other project's name", policy(nil), bundle(func(s *model.CleanupSubject) { s.ProjectKey = "alpha" }), ReasonNameNotIncluded},
		{
			"project's own name", policy(func(c *model.CleanupCriteria) {
				c.Bundles = []model.CleanupTarget{{Name: "app-*", ProjectKey: "alpha"}}
			}),
			bundle(func(s *model.CleanupSubject) { s.ProjectKey = "alpha" }), ReasonSelected,
		},
		{
			"builds name a build", policy(func(c *model.CleanupCriteria) { c.Builds, c.Bundles = c.Bundles, nil }),
			bundle(func(s *model.CleanupSubject) { s.ItemType = model.CleanupBuild }), ReasonSelected,
		},
		{"bundles never name a build", policy(nil), bundle(func(s *model.CleanupSubject) { s.ItemType = model.CleanupBuild }), ReasonNameNotIncluded},
		{"too young in days", policy(nil), bundle(func(s *model.CleanupSubject) { s.Created = at.AddDate(0, 0, -29) }), ReasonCreated},
		{"exactly old enough", policy(nil), bundle(func(s *model.CleanupSubject) { s.Created = at.AddDate(0, 0, -30) }), ReasonSelected},
		{
			"months are thirty days", policy(func(c *model.CleanupCriteria) { c.CreatedBeforeInDays, c.CreatedBeforeInMonths = 0, 2 }),
			bundle(func(s *model.CleanupSubject) { s.Created = at.AddDate(0, 0, -59) }), ReasonCreated,
		},
		{
			"months old enough", policy(func(c *model.CleanupCriteria) { c.CreatedBeforeInDays, c.CreatedBeforeInMonths = 0, 2 }),
			bundle(func(s *model.CleanupSubject) { s.Created = at.AddDate(0, 0, -60) }), ReasonSelected,
		},
		{"days win over months", policy(func(c *model.CleanupCriteria) { c.CreatedBeforeInMonths = 12 }), bundle(nil), ReasonSelected},
		{
			"no age selects any", policy(func(c *model.CleanupCriteria) { c.CreatedBeforeInDays = 0 }),
			bundle(func(s *model.CleanupSubject) { s.Created = at }), ReasonSelected,
		},
		{"unknown creation is never old", policy(nil), bundle(func(s *model.CleanupSubject) { s.Created = time.Time{} }), ReasonCreated},
		{
			"excluded stage", policy(func(c *model.CleanupCriteria) { c.ExcludePromotedEnvironments = []string{"PROD"} }),
			bundle(func(s *model.CleanupSubject) { s.Stages = []string{"QA", "PROD"} }), ReasonStageExcluded,
		},
		{
			"stage names ignore case", policy(func(c *model.CleanupCriteria) { c.ExcludePromotedEnvironments = []string{"prod"} }),
			bundle(func(s *model.CleanupSubject) { s.Stages = []string{"Prod"} }), ReasonStageExcluded,
		},
		{
			"other stage", policy(func(c *model.CleanupCriteria) { c.ExcludePromotedEnvironments = []string{"PROD"} }),
			bundle(func(s *model.CleanupSubject) { s.Stages = []string{"QA"} }), ReasonSelected,
		},
		{
			"every stage", policy(func(c *model.CleanupCriteria) { c.ExcludePromotedEnvironments = []string{everyStage} }),
			bundle(func(s *model.CleanupSubject) { s.Stages = []string{"QA"} }), ReasonStageExcluded,
		},
		{
			"every stage spares unpromoted", policy(func(c *model.CleanupCriteria) { c.ExcludePromotedEnvironments = []string{everyStage} }),
			bundle(nil), ReasonSelected,
		},
		{
			"exclude all promoted", policy(func(c *model.CleanupCriteria) { c.ExcludeAllPromotedEnvironments = true }),
			bundle(func(s *model.CleanupSubject) { s.Stages = []string{"DEV"} }), ReasonStageExcluded,
		},
		{"exclude all spares unpromoted", policy(func(c *model.CleanupCriteria) { c.ExcludeAllPromotedEnvironments = true }), bundle(nil), ReasonSelected},
		{
			"build in a bundle", policy(func(c *model.CleanupCriteria) {
				c.Builds, c.Bundles, c.ExcludeBuildsWithReleaseBundles = c.Bundles, nil, true
			}),
			bundle(func(s *model.CleanupSubject) { s.ItemType, s.InBundle = model.CleanupBuild, true }), ReasonInBundle,
		},
		{
			"build outside a bundle", policy(func(c *model.CleanupCriteria) {
				c.Builds, c.Bundles, c.ExcludeBuildsWithReleaseBundles = c.Bundles, nil, true
			}),
			bundle(func(s *model.CleanupSubject) { s.ItemType = model.CleanupBuild }), ReasonSelected,
		},
		{
			"bundle membership ignored unless asked", policy(func(c *model.CleanupCriteria) { c.Builds, c.Bundles = c.Bundles, nil }),
			bundle(func(s *model.CleanupSubject) { s.ItemType, s.InBundle = model.CleanupBuild, true }), ReasonSelected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, reason := Selects(tc.policy, tc.subject, at)
			if reason != tc.want || selected != (tc.want == ReasonSelected) {
				t.Fatalf("Selects = %t, %s; want %s", selected, reason, tc.want)
			}
		})
	}
}

func TestUnitSubjectRefusalIsConflict(t *testing.T) {
	var err error = &SubjectRefusal{Reason: "distributed_to_edges"}
	if !errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrNotFound) || err.Error() != "cleanup subject refused: distributed_to_edges" {
		t.Fatal("a subject refusal is not a conflict naming its reason", err)
	}
	var refusal *SubjectRefusal
	if !errors.As(err, &refusal) || refusal.Reason != "distributed_to_edges" {
		t.Fatal("a subject refusal lost its reason")
	}
}

func TestUnitScheduleKindOf(t *testing.T) {
	for itemType, want := range map[model.CleanupItemType]string{
		"": ScheduleKind, model.CleanupPackage: ScheduleKind, model.CleanupBuild: "cleanup:build", model.CleanupReleaseBundle: "cleanup:releaseBundle",
	} {
		if got := ScheduleKindOf(itemType); got != want {
			t.Errorf("ScheduleKindOf(%q) = %q; want %q", itemType, got, want)
		}
	}
	if subjectType(model.CleanupPackage) || !subjectType(model.CleanupBuild) || !subjectType(model.CleanupReleaseBundle) {
		t.Error("subjectType")
	}
}
