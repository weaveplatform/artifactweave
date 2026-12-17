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
