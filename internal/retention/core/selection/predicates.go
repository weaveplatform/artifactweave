package selection

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
)

// DefaultAgeDays is the age 7.x gives a package policy that names no age,
// keep-count or included-property condition: DEFAULT_DAYS in
// PackageCleanupPolicySearchCriteriaDto and PackageRetentionPolicySearchCriteriaDto
// (7.161.26 [S]); "The default is 2 years" [D].
const DefaultAgeDays = 365 * 2

// CompilePatterns compiles package and version wildcards over opaque names.
func CompilePatterns(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		// Package names are opaque ecosystem names, including npm's slash.
		// These wildcards are not filesystem/Ant path conditions.
		quoted := regexp.QuoteMeta(pattern)
		quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
		quoted = strings.ReplaceAll(quoted, `\?`, `.`)
		out = append(out, regexp.MustCompile("^(?:"+quoted+")$"))
	}
	return out
}

// Matches reports whether any compiled pattern matches value.
func Matches(patterns []*regexp.Regexp, value string) bool {
	return slices.ContainsFunc(patterns, func(pattern *regexp.Regexp) bool { return pattern.MatchString(value) })
}

// OldEnough compares the timestamp with a cutoff measured in days or cleanup months.
func OldEnough(at, now time.Time, days, months int) bool {
	if days == 0 && months == 0 {
		return true
	}
	if at.IsZero() {
		return false
	}
	// Policy counts can exceed time.Duration's range. Comparing whole seconds
	// before the fractional boundary prevents an enormous age from wrapping
	// into a recent cutoff and selecting fresh content.
	required := big.NewInt(int64(days))
	if days == 0 {
		required.Mul(big.NewInt(int64(months)), big.NewInt(30))
	}
	required.Mul(required, big.NewInt(24*60*60))
	elapsed := new(big.Int).Sub(big.NewInt(now.Unix()), big.NewInt(at.Unix()))
	comparison := elapsed.Cmp(required)
	return comparison > 0 || comparison == 0 && now.Nanosecond() >= at.Nanosecond()
}
