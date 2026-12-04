package selection

import (
	"math"
	"testing"
	"time"
)

func TestUnitPackagePatternsMatchOpaqueNames(t *testing.T) {
	patterns := CompilePatterns([]string{"@org/*/lib?", "release[1].0"})
	for name, want := range map[string]bool{
		"@org/nested/path/lib2": true, "@org/nested/lib": false,
		"release[1].0": true, "Xrelease[1].0": false, "release1.0": false,
	} {
		if got := Matches(patterns, name); got != want {
			t.Errorf("match %q = %v; want %v", name, got, want)
		}
	}
}

func TestUnitPackageAgePreservesCutoffs(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 123, time.UTC)
	day := 24 * time.Hour
	for name, tc := range map[string]struct {
		at           time.Time
		days, months int
		want         bool
	}{
		"disabled":             {want: true},
		"missing_metadata":     {days: 1},
		"month_is_thirty_days": {at: now.Add(-30 * day), months: 1, want: true},
		"days_override_months": {at: now.Add(-day), days: 1, months: 30, want: true},
		"just_before":          {at: now.Add(-day - time.Nanosecond), days: 1, want: true},
		"just_after":           {at: now.Add(-day + time.Nanosecond), days: 1},
		"huge_age":             {at: now.Add(-30 * day), months: math.MaxInt},
	} {
		t.Run(name, func(t *testing.T) {
			if got := OldEnough(tc.at, now, tc.days, tc.months); got != tc.want {
				t.Fatalf("age selected = %v; want %v", got, tc.want)
			}
		})
	}
}
