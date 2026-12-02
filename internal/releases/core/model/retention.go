package model

import "time"

// BundleRetentionConfig is the release bundle v1 retention singleton
// (decision 0023, "Artifactory side"). The tags are the configuration
// operations' wire names. Enabled is read and written only by the enable
// operations, whose field is "enable", so it never travels with the rest.
type BundleRetentionConfig struct {
	Automatic                      bool   `json:"automatic"`
	VersionsToKeepPerReleaseBundle int    `json:"num_of_versions_to_keep_per_release_bundle"`
	MaxDaysToKeep                  int    `json:"max_days_to_keep"`
	CronPattern                    string `json:"cron_pattern,omitempty"`
	MaxDeletionsPerBackgroundRun   int    `json:"max_deletions_per_background_run"`
	Enabled                        bool   `json:"-"`
}

// RetentionRule is one of retention's two rules, as the report names it.
type RetentionRule string

// Retention rules. A rule whose limit is zero is off and selects nothing.
const (
	// RuleMaxVersions selects every version older than the newest
	// VersionsToKeepPerReleaseBundle of its bundle name.
	RuleMaxVersions RetentionRule = "MAX_VERSIONS_PER_RELEASE_BUNDLE"
	// RuleMaxDays selects every version older than MaxDaysToKeep days.
	RuleMaxDays RetentionRule = "MAX_DAYS_TO_KEEP"
)

// Valid reports whether r is one of the two rules.
func (r RetentionRule) Valid() bool { return r == RuleMaxVersions || r == RuleMaxDays }

// RetentionCandidate is a bundle version as retention weighs it: its time,
// which is its Created (the receive time for a received version), and
// whether it is marked keep.
type RetentionCandidate struct {
	BundleName    string
	BundleVersion string
	Created       time.Time
	Keep          bool
}

// BundleOperation is a retention audit operation.
type BundleOperation string

// Bundle retention operations.
const (
	BundleDelete BundleOperation = "DELETE"
	BundleKeep   BundleOperation = "KEEP"
	BundleUnkeep BundleOperation = "UNKEEP"
)

// BundleRetentionAudit records a keep mark change or a retention deletion.
type BundleRetentionAudit struct {
	BundleName    string
	BundleVersion string
	Operation     BundleOperation
	Created       time.Time
	CreatedBy     string
}
