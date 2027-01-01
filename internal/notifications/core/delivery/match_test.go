package delivery_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

func TestUnitDeliveryMatches(t *testing.T) {
	art := delivery.Facts{
		Domain: model.DomainArtifact, EventType: "deployed", RepoKey: "libs-local", RepoClass: "local",
		Path: "org/app/1.0/app.jar", ProjectKey: "proj",
	}
	w := func(edit func(*model.WebhookSubscription)) model.WebhookSubscription {
		s := model.WebhookSubscription{
			Enabled: true, Domain: model.DomainArtifact, EventTypes: []string{"deployed"},
			Criteria: model.WebhookCriteria{AnyLocal: true},
		}
		edit(&s)
		return s
	}
	for name, c := range map[string]struct {
		w    model.WebhookSubscription
		f    delivery.Facts
		want bool
	}{
		"any local":        {w(func(*model.WebhookSubscription) {}), art, true},
		"disabled":         {w(func(s *model.WebhookSubscription) { s.Enabled = false }), art, false},
		"other event type": {w(func(s *model.WebhookSubscription) { s.EventTypes = []string{"deleted"} }), art, false},
		"other domain":     {w(func(s *model.WebhookSubscription) { s.Domain = model.DomainDocker }), art, false},
		"own project":      {w(func(s *model.WebhookSubscription) { s.ProjectKey = "proj" }), art, true},
		"other project":    {w(func(s *model.WebhookSubscription) { s.ProjectKey = "other" }), art, false},
		"remote only":      {w(func(s *model.WebhookSubscription) { s.Criteria = model.WebhookCriteria{AnyRemote: true} }), art, false},
		"named repo": {w(func(s *model.WebhookSubscription) {
			s.Criteria = model.WebhookCriteria{RepoKeys: []string{"libs-local"}}
		}), delivery.Facts{Domain: model.DomainArtifact, EventType: "deployed", RepoKey: "libs-local", Path: "a"}, true},
		"remote class": {
			w(func(s *model.WebhookSubscription) { s.Criteria = model.WebhookCriteria{AnyRemote: true} }),
			delivery.Facts{Domain: model.DomainArtifact, EventType: "deployed", RepoClass: "remote"},
			true,
		},
		"federated class": {
			w(func(s *model.WebhookSubscription) { s.Criteria = model.WebhookCriteria{AnyFederated: true} }),
			delivery.Facts{Domain: model.DomainArtifact, EventType: "deployed", RepoClass: "federated"},
			true,
		},
		"included":     {w(func(s *model.WebhookSubscription) { s.Criteria.IncludePatterns = []string{"org/**/*.jar"} }), art, true},
		"not included": {w(func(s *model.WebhookSubscription) { s.Criteria.IncludePatterns = []string{"com/**"} }), art, false},
		"excluded": {w(func(s *model.WebhookSubscription) {
			s.Criteria.IncludePatterns, s.Criteria.ExcludePatterns = []string{"**"}, []string{"**/1.0/**"}
		}), art, false},
		"any build": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainBuild, EventTypes: []string{"uploaded"},
				Criteria: model.WebhookCriteria{AnyBuild: true},
			},
			delivery.Facts{Domain: model.DomainBuild, EventType: "uploaded", BuildName: "app"},
			true,
		},
		"selected build": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainBuild, EventTypes: []string{"uploaded"},
				Criteria: model.WebhookCriteria{SelectedBuilds: []string{"other"}},
			},
			delivery.Facts{Domain: model.DomainBuild, EventType: "uploaded", BuildName: "app"},
			false,
		},
		"build pattern": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainBuild, EventTypes: []string{"uploaded"},
				Criteria: model.WebhookCriteria{AnyBuild: true, ExcludePatterns: []string{"ap*"}},
			},
			delivery.Facts{Domain: model.DomainBuild, EventType: "uploaded", BuildName: "app"},
			false,
		},
		"global sees projects": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainBuild, EventTypes: []string{"uploaded"},
				Criteria: model.WebhookCriteria{AnyBuild: true},
			},
			delivery.Facts{Domain: model.DomainBuild, EventType: "uploaded", BuildName: "app", ProjectKey: "proj"},
			true,
		},
		"bundle by name": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainDistribution, EventTypes: []string{"delete_failed"},
				Criteria: model.WebhookCriteria{RegisteredReleaseBundleNames: []string{"b"}},
			},
			delivery.Facts{Domain: model.DomainDistribution, EventType: "delete_failed", BundleName: "b"},
			true,
		},
		"other bundle": {
			model.WebhookSubscription{
				Enabled: true, Domain: model.DomainReleaseBundle, EventTypes: []string{"created"},
				Criteria: model.WebhookCriteria{RegisteredReleaseBundleNames: []string{"b"}},
			},
			delivery.Facts{Domain: model.DomainReleaseBundle, EventType: "created", BundleName: "c"},
			false,
		},
		"user": {
			model.WebhookSubscription{Enabled: true, Domain: model.DomainUser, EventTypes: []string{"locked"}},
			delivery.Facts{Domain: model.DomainUser, EventType: "locked"},
			true,
		},
		"no producer": {
			model.WebhookSubscription{Enabled: true, Domain: model.DomainCuration, EventTypes: []string{"x"}},
			delivery.Facts{Domain: model.DomainCuration, EventType: "x"},
			false,
		},
	} {
		if got := delivery.Matches(c.w, c.f); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// TestUnitMatchesReleaseBundleV2: a version's event is selected by any
// release bundle or by its name under its storing repository's key, and
// then narrowed by the patterns on the name.
func TestUnitMatchesReleaseBundleV2(t *testing.T) {
	named := func(key string, names ...string) model.WebhookCriteria {
		return model.WebhookCriteria{SelectedReleaseBundles: map[string][]string{key: names}}
	}
	const storing = "release-bundles-v2"
	for name, c := range map[string]struct {
		criteria model.WebhookCriteria
		project  string
		want     bool
	}{
		"no criteria":                  {model.WebhookCriteria{}, "", false},
		"any":                          {model.WebhookCriteria{AnyReleaseBundle: true}, "", true},
		"its name":                     {named(storing, "web", "app"), "", true},
		"another name":                 {named(storing, "web"), "", false},
		"another case":                 {named(storing, "App"), "", false},
		"its name in another":          {named("proj-"+storing, "app"), "", false},
		"its repository without names": {named(storing), "", false},
		// The form the specification described before: a name with versions.
		"its version under its name": {named("app", "1.0.0"), "", false},
		"the v1 names":               {model.WebhookCriteria{RegisteredReleaseBundleNames: []string{"app"}}, "", false},
		"included":                   {model.WebhookCriteria{AnyReleaseBundle: true, IncludePatterns: []string{"ap*"}}, "", true},
		"not included":               {model.WebhookCriteria{AnyReleaseBundle: true, IncludePatterns: []string{"web*"}}, "", false},
		"excluded":                   {model.WebhookCriteria{AnyReleaseBundle: true, ExcludePatterns: []string{"ap*"}}, "", false},
		"its name, excluded": {model.WebhookCriteria{
			SelectedReleaseBundles: map[string][]string{storing: {"app"}}, ExcludePatterns: []string{"app"},
		}, "", false},
		"patterns alone":  {model.WebhookCriteria{IncludePatterns: []string{"**"}}, "", false},
		"another project": {model.WebhookCriteria{AnyReleaseBundle: true}, "other", false},
		"its project":     {model.WebhookCriteria{AnyReleaseBundle: true}, "proj", true},
	} {
		w := model.WebhookSubscription{
			Enabled: true, Domain: model.DomainReleaseBundleV2, EventTypes: []string{"release_bundle_v2_completed"},
			Criteria: c.criteria, ProjectKey: c.project,
		}
		f := delivery.Facts{
			Domain: model.DomainReleaseBundleV2, EventType: "release_bundle_v2_completed", BundleRepository: storing, BundleName: "app",
			ProjectKey: "proj",
		}
		if got := delivery.Matches(w, f); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// TestUnitMatchesReleaseBundleV2Promotion: a promotion's event is selected
// by its stage alone, in the case it is written in.
func TestUnitMatchesReleaseBundleV2Promotion(t *testing.T) {
	for name, c := range map[string]struct {
		criteria model.WebhookCriteria
		project  string
		want     bool
	}{
		"no stage":            {model.WebhookCriteria{}, "", false},
		"an empty list":       {model.WebhookCriteria{SelectedEnvironments: []string{}}, "", false},
		"its stage":           {model.WebhookCriteria{SelectedEnvironments: []string{"PROD", "DEV"}}, "", true},
		"another stage":       {model.WebhookCriteria{SelectedEnvironments: []string{"PROD"}}, "", false},
		"another case":        {model.WebhookCriteria{SelectedEnvironments: []string{"dev"}}, "", false},
		"any release bundle":  {model.WebhookCriteria{AnyReleaseBundle: true}, "", false},
		"its stage, excluded": {model.WebhookCriteria{SelectedEnvironments: []string{"DEV"}, ExcludePatterns: []string{"**"}}, "", true},
		"another project":     {model.WebhookCriteria{SelectedEnvironments: []string{"DEV"}}, "other", false},
		"its project":         {model.WebhookCriteria{SelectedEnvironments: []string{"DEV"}}, "proj", true},
	} {
		w := model.WebhookSubscription{
			Enabled: true, Domain: model.DomainReleaseBundleV2Promotion, EventTypes: []string{"release_bundle_v2_promotion_started"},
			Criteria: c.criteria, ProjectKey: c.project,
		}
		f := delivery.Facts{
			Domain: model.DomainReleaseBundleV2Promotion, EventType: "release_bundle_v2_promotion_started",
			BundleRepository: "release-bundles-v2", BundleName: "app", Stage: "DEV", ProjectKey: "proj",
		}
		if got := delivery.Matches(w, f); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
