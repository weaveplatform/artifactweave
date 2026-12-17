package cleanup

import (
	"regexp"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/selection"
)

// versionFacts is the bounded index projection used after repository/project
// admission. Protected comes from the requested keep-count cutoff under the
// package index's comparator and tie order in the same read. Inclusion filters
// must never change that protection decision.
type versionFacts struct {
	Package, Version        string
	Protected               bool
	Created, LastDownloaded time.Time
	LeadProperties          map[string][]string
	// LeadFolder is the repository-relative folder holding the lead file.
	LeadFolder string
}

type versionCriteria struct {
	criteria                             model.CleanupCriteria
	now                                  time.Time
	packages, versions, excludedVersions []*regexp.Regexp
	folders                              selection.Folders
}

func newVersionCriteria(c model.CleanupCriteria, now time.Time) versionCriteria {
	c = kernel.Clone(c)
	return versionCriteria{
		criteria: c, now: now,
		packages:         selection.CompilePatterns(c.IncludedPackages),
		versions:         selection.CompilePatterns(c.IncludedPackageVersions),
		excludedVersions: selection.CompilePatterns(c.ExcludedPackageVersions),
		folders:          selection.NewFolders(c.IncludedFolderPaths, c.ExcludedFolderPaths),
	}
}

func (c versionCriteria) eligible(v versionFacts) bool {
	return c.reason(v) == ReasonSelected
}

func (c versionCriteria) identityReason(v versionFacts) Reason {
	if v.Protected {
		return ReasonProtected
	}
	if slices.Contains(c.criteria.ExcludedPackages, v.Package) {
		return ReasonPackageExcluded
	}
	if !selection.Matches(c.packages, v.Package) {
		return ReasonPackageNotIncluded
	}
	if selection.Matches(c.excludedVersions, v.Version) {
		return ReasonVersionExcluded
	}
	if len(c.versions) > 0 && !selection.Matches(c.versions, v.Version) {
		return ReasonVersionNotIncluded
	}
	return ReasonSelected
}

func (c versionCriteria) reason(v versionFacts) Reason {
	if reason := c.identityReason(v); reason != ReasonSelected {
		return reason
	}
	for key, excluded := range c.criteria.ExcludedProperties {
		if slices.ContainsFunc(v.LeadProperties[key], func(value string) bool { return slices.Contains(excluded, value) }) {
			return ReasonPropertyExcluded
		}
	}
	for key, included := range c.criteria.IncludedProperties {
		if !slices.ContainsFunc(v.LeadProperties[key], func(value string) bool { return slices.Contains(included, value) }) {
			return ReasonPropertyNotIncluded
		}
	}
	// Path rules narrow the scope admitted above; an exclusion always wins.
	if c.folders.Excluded(v.LeadFolder) {
		return ReasonPathExcluded
	}
	if !c.folders.Included(v.LeadFolder) {
		return ReasonPathNotIncluded
	}
	if !selection.OldEnough(v.Created, c.now, c.criteria.CreatedBeforeInDays, c.criteria.CreatedBeforeInMonths) {
		return ReasonCreated
	}
	downloaded := v.LastDownloaded
	if downloaded.IsZero() {
		downloaded = v.Created
	}
	if !selection.OldEnough(downloaded, c.now, c.criteria.LastDownloadedBeforeInDays, c.criteria.LastDownloadedBeforeInMonths) {
		return ReasonDownloaded
	}
	return ReasonSelected
}
