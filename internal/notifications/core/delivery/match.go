package delivery

import (
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// Matches reports whether the subscription w wants the event f: enabled,
// of f's domain and event type, in f's project scope, and selected by its
// criteria. A project subscription sees only its project's events; a
// global one sees every project's, as the event types page states for
// builds [D] and artifactweave applies to every domain [I].
func Matches(w model.WebhookSubscription, f Facts) bool {
	if !w.Enabled || w.Domain != f.Domain || !slices.Contains(w.EventTypes, f.EventType) {
		return false
	}
	if w.ProjectKey != "" && w.ProjectKey != f.ProjectKey {
		return false
	}
	c := w.Criteria
	switch f.Domain {
	case model.DomainArtifact, model.DomainArtifactProperty, model.DomainDocker:
		return repositorySelected(c, f) && patternsSelect(c, f.Path)
	case model.DomainBuild:
		return (c.AnyBuild || slices.Contains(c.SelectedBuilds, f.BuildName)) && patternsSelect(c, f.BuildName)
	case model.DomainReleaseBundle, model.DomainDistribution, model.DomainArtifactoryReleaseBundle, model.DomainDestination:
		return c.AnyReleaseBundle || slices.Contains(c.RegisteredReleaseBundleNames, f.BundleName)
	case model.DomainReleaseBundleV2:
		// A repository listed without names selects none of its bundles, and
		// the patterns apply to the name as they do to a build's [I].
		return (c.AnyReleaseBundle || slices.Contains(c.SelectedReleaseBundles[f.BundleRepository], f.BundleName)) &&
			patternsSelect(c, f.BundleName)
	case model.DomainReleaseBundleV2Promotion:
		// Without a stage nothing is selected [I].
		return slices.Contains(c.SelectedEnvironments, f.Stage)
	case model.DomainUser:
		// The user domain has no criteria [D].
		return true
	default:
		return false
	}
}

// repositorySelected applies anyLocal, anyRemote, anyFederated and
// repoKeys, any one of which selects the repository [D].
func repositorySelected(c model.WebhookCriteria, f Facts) bool {
	switch {
	case slices.Contains(c.RepoKeys, f.RepoKey):
		return true
	case f.RepoClass == "local":
		return c.AnyLocal
	case f.RepoClass == "remote":
		return c.AnyRemote
	case f.RepoClass == "federated":
		return c.AnyFederated
	default:
		return false
	}
}

// patternsSelect applies the Ant include and exclude patterns: no include
// pattern includes everything, and an exclusion wins [D].
func patternsSelect(c model.WebhookCriteria, value string) bool {
	for _, p := range c.ExcludePatterns {
		if antpath.CompilePattern(p).Match(value) {
			return false
		}
	}
	if len(c.IncludePatterns) == 0 {
		return true
	}
	for _, p := range c.IncludePatterns {
		if antpath.CompilePattern(p).Match(value) {
			return true
		}
	}
	return false
}
