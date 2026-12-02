package port

import (
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

func TestUnitRetentionQueriesNormalize(t *testing.T) {
	a, err := AuditQuery{}.Normalize()
	if err != nil || a != (AuditQuery{Limit: kernel.DefaultLimit, OrderBy: AuditByCreated, Direction: Descending}) {
		t.Errorf("AuditQuery defaults = %+v, %v", a, err)
	}
	c, err := CandidateQuery{Limit: kernel.MaxLimit + 1}.Normalize()
	if err != nil || c.Limit != kernel.MaxLimit || c.OrderBy != CandidatesByTime || c.Direction != Ascending ||
		c.Pattern != "*" {
		t.Errorf("CandidateQuery defaults = %+v, %v", c, err)
	}
	for _, q := range []AuditQuery{{Offset: -1}, {OrderBy: "size"}, {Direction: "up"}} {
		if _, err := q.Normalize(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("Normalize(%+v) = %v", q, err)
		}
	}
	for _, q := range []CandidateQuery{{Offset: -1}, {OrderBy: "size"}, {Direction: "up"}} {
		if _, err := q.Normalize(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("Normalize(%+v) = %v", q, err)
		}
	}
}

func TestUnitRetentionMatchPattern(t *testing.T) {
	for _, c := range []struct {
		pattern, name, version string
		want                   bool
	}{
		{"*", "app", "1.0", true},
		{"", "app", "1.0", false},
		{"APP", "app", "1.0", true},
		{"app", "App-Server", "1.0", false},
		{"app*", "App-Server", "1.0", true},
		{"*server", "App-Server", "1.0", true},
		{"a*-*r", "App-Server", "1.0", true},
		{"a*x*r", "App-Server", "1.0", false},
		{"1.*", "app", "1.0", true},
		{"*.0", "app", "1.0", true},
		{"a*a", "a", "1", false},
		{"**", "x", "y", true},
		// Only ASCII letters fold, as LOWER does under the "C" collation.
		{"É", "é", "1", false},
	} {
		if got := MatchPattern(c.pattern, c.name, c.version); got != c.want {
			t.Errorf("MatchPattern(%q, %q, %q) = %v", c.pattern, c.name, c.version, got)
		}
	}
}

// Ties on time rank by version, every version takes a rank, kept ones
// too, and a zero limit turns a rule off.
func TestUnitRetentionSelectCandidates(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	history := []model.RetentionCandidate{
		{BundleName: "a", BundleVersion: "2", Created: at},
		{BundleName: "a", BundleVersion: "1", Created: at},
		{BundleName: "a", BundleVersion: "0", Created: at.Add(-time.Hour), Keep: true},
		{BundleName: "b", BundleVersion: "1", Created: at.Add(-48 * time.Hour)},
	}
	names := func(q CandidateQuery) []string {
		t.Helper()
		page, total, err := SelectCandidates(history, q)
		if err != nil || total != len(page) {
			t.Fatalf("SelectCandidates(%+v) = %v, %d, %v", q, page, total, err)
		}
		var out []string
		for _, c := range page {
			out = append(out, c.BundleName+"/"+c.BundleVersion)
		}
		return out
	}
	same := func(what string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", what, got, want)
			}
		}
	}
	same("newest 1", names(CandidateQuery{KeepNewest: 1}), "a/2")
	same("newest 1 with kept", names(CandidateQuery{KeepNewest: 1, IncludeKeep: true}), "a/0", "a/2")
	same("newest 2 with kept", names(CandidateQuery{KeepNewest: 2, IncludeKeep: true}), "a/0")
	same("older than a day", names(CandidateQuery{Before: at.Add(-24 * time.Hour)}), "b/1")
	same("both off", names(CandidateQuery{IncludeKeep: true}))
	same("union, kept first", names(CandidateQuery{
		KeepNewest: 1, Before: at.Add(-24 * time.Hour), IncludeKeep: true, OrderBy: CandidatesByKeep, Direction: Descending,
	}), "a/0", "a/2", "b/1")
	if _, _, err := SelectCandidates(history, CandidateQuery{KeepNewest: 1, Offset: -1}); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a negative offset: %v", err)
	}
}
