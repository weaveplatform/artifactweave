package storetest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// testRetentionConfig: the singleton starts off with every limit zero, and
// a put replaces it whole.
func testRetentionConfig(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	storekit.Same(t, "the seeded configuration", model.BundleRetentionConfig{},
		storekit.Get[model.BundleRetentionConfig](t)(bs.RetentionConfig(ctx)))
	c := model.BundleRetentionConfig{
		Automatic: true, VersionsToKeepPerReleaseBundle: 3, MaxDaysToKeep: 30,
		CronPattern: "0 0 2 * * ?", MaxDeletionsPerBackgroundRun: 50, Enabled: true,
	}
	storekit.Must(t, bs.PutRetentionConfig(ctx, c))
	storekit.Same(t, "RetentionConfig", c, storekit.Get[model.BundleRetentionConfig](t)(bs.RetentionConfig(ctx)))
	c = model.BundleRetentionConfig{CronPattern: "0 0 3 * * ?"}
	storekit.Must(t, bs.PutRetentionConfig(ctx, c))
	storekit.Same(t, "RetentionConfig replaced", c, storekit.Get[model.BundleRetentionConfig](t)(bs.RetentionConfig(ctx)))
}

// testAuditPage: every order sorts by its field, then time, then insertion,
// all in the query's direction, bytewise, and pages with the total.
func testAuditPage(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	audits := []model.BundleRetentionAudit{
		{BundleName: "app", BundleVersion: "1.0", Operation: model.BundleKeep, Created: storekit.At(1), CreatedBy: "alice"},
		{BundleName: "lib", BundleVersion: "2", Operation: model.BundleDelete, Created: storekit.At(3), CreatedBy: "_system_"},
		{BundleName: "app", BundleVersion: "0.9", Operation: model.BundleUnkeep, Created: storekit.At(2), CreatedBy: "bob"},
		// An upper-case name sorts before a lower-case one, bytewise.
		{BundleName: "Zed", BundleVersion: "1.0", Operation: model.BundleKeep, Created: storekit.At(1), CreatedBy: "alice"},
		{BundleName: "app", BundleVersion: "1.0", Operation: model.BundleDelete, Created: storekit.At(1), CreatedBy: "bob"},
	}
	for _, a := range audits {
		storekit.Must(t, bs.AddAudit(ctx, a))
	}
	pick := func(i ...int) []model.BundleRetentionAudit {
		out := make([]model.BundleRetentionAudit, len(i))
		for j, k := range i {
			out[j] = audits[k]
		}
		return out
	}
	for order, ascending := range map[port.AuditOrder][]int{
		port.AuditByCreated:       {0, 3, 4, 2, 1},
		port.AuditByBundleName:    {3, 0, 4, 2, 1},
		port.AuditByBundleVersion: {2, 0, 3, 4, 1},
		port.AuditByOperation:     {4, 1, 0, 3, 2},
		port.AuditByCreatedBy:     {1, 0, 3, 4, 2},
	} {
		want := pick(ascending...)
		page, total, err := bs.AuditPage(ctx, port.AuditQuery{OrderBy: order, Direction: port.Ascending})
		storekit.Must(t, err)
		storekit.Same(t, string(order)+" asc", want, page)
		if total != len(audits) {
			t.Fatalf("%s total = %d", order, total)
		}
		slices.Reverse(want)
		page, _, err = bs.AuditPage(ctx, port.AuditQuery{OrderBy: order, Direction: port.Descending})
		storekit.Must(t, err)
		storekit.Same(t, string(order)+" desc", want, page)
	}
	page, total, err := bs.AuditPage(ctx, port.AuditQuery{Offset: 1, Limit: 2})
	storekit.Must(t, err)
	storekit.Same(t, "the second page of two, newest first", pick(2, 4), page)
	if total != len(audits) {
		t.Fatalf("paged total = %d", total)
	}
	if page, total, err = bs.AuditPage(ctx, port.AuditQuery{Offset: 9}); err != nil || len(page) != 0 || total != 5 {
		t.Fatalf("past the end = %v, %d, %v", page, total, err)
	}
	for _, q := range []port.AuditQuery{{Offset: -1}, {OrderBy: "size"}, {Direction: "up"}} {
		_, _, err := bs.AuditPage(ctx, q)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
}

// candidateHistory stores bundles whose versions differ in age, tie on
// time, lack a time, and are marked keep, and returns them as
// port.SelectCandidates takes them.
func candidateHistory(t *testing.T, s port.Store) []model.RetentionCandidate {
	t.Helper()
	ctx := context.Background()
	history := []model.RetentionCandidate{
		{BundleName: "app", BundleVersion: "v1", Created: storekit.At(10)},
		{BundleName: "app", BundleVersion: "v2", Created: storekit.At(20), Keep: true},
		{BundleName: "app", BundleVersion: "v3", Created: storekit.At(30)},
		{BundleName: "app", BundleVersion: "v4", Created: storekit.At(40)},
		{BundleName: "app", BundleVersion: "v5", Created: storekit.At(50)},
		// Two versions of one instant rank by version.
		{BundleName: "Lib", BundleVersion: "1.0", Created: storekit.At(5)},
		{BundleName: "Lib", BundleVersion: "2.0", Created: storekit.At(5)},
		{BundleName: "Lib", BundleVersion: "3.0", Created: storekit.At(60)},
		{BundleName: "web", BundleVersion: "a", Created: storekit.At(1)},
		// A version without a time ranks and sorts as the oldest.
		{BundleName: "undated", BundleVersion: "0"},
	}
	for _, c := range history {
		b := fxBundle(c.BundleName, c.BundleVersion)
		b.Created = c.Created
		storekit.Must(t, s.Bundles().Create(ctx, b, nil))
		if c.Keep {
			storekit.Must(t, s.Bundles().SetKeep(ctx, c.BundleName, c.BundleVersion, true))
		}
	}
	return history
}

// testRetentionCandidates: each rule, their union, keep marks, the
// pattern, every order and paging, each as port.SelectCandidates gives it
// and as spelt out.
func testRetentionCandidates(t *testing.T, s port.Store) {
	ctx := context.Background()
	history := candidateHistory(t, s)
	ref := func(name, version string) model.RetentionCandidate {
		for _, c := range history {
			if c.BundleName == name && c.BundleVersion == version {
				return c
			}
		}
		t.Fatalf("no %s/%s", name, version)
		return model.RetentionCandidate{}
	}
	before := storekit.At(25)
	cases := []struct {
		name  string
		q     port.CandidateQuery
		want  []model.RetentionCandidate
		total int
	}{
		{
			"newest 2 kept",
			port.CandidateQuery{KeepNewest: 2},
			[]model.RetentionCandidate{ref("Lib", "2.0"), ref("app", "v1"), ref("app", "v3")},
			3,
		},
		{
			"newest 2 kept, kept listed",
			port.CandidateQuery{KeepNewest: 2, IncludeKeep: true},
			[]model.RetentionCandidate{ref("Lib", "2.0"), ref("app", "v1"), ref("app", "v2"), ref("app", "v3")},
			4,
		},
		{
			"older than a time",
			port.CandidateQuery{Before: before},
			[]model.RetentionCandidate{
				ref("undated", "0"), ref("web", "a"), ref("Lib", "1.0"), ref("Lib", "2.0"), ref("app", "v1"),
			},
			5,
		},
		{
			"the union",
			port.CandidateQuery{KeepNewest: 2, Before: before},
			[]model.RetentionCandidate{
				ref("undated", "0"), ref("web", "a"), ref("Lib", "1.0"), ref("Lib", "2.0"),
				ref("app", "v1"), ref("app", "v3"),
			},
			6,
		},
		{
			"the union, newest first",
			port.CandidateQuery{KeepNewest: 2, Before: before, Direction: port.Descending},
			[]model.RetentionCandidate{
				ref("app", "v3"), ref("app", "v1"), ref("Lib", "2.0"), ref("Lib", "1.0"),
				ref("web", "a"), ref("undated", "0"),
			},
			6,
		},
		{
			"by name",
			port.CandidateQuery{KeepNewest: 2, Before: before, OrderBy: port.CandidatesByBundleName},
			[]model.RetentionCandidate{
				ref("Lib", "1.0"), ref("Lib", "2.0"), ref("app", "v1"), ref("app", "v3"),
				ref("undated", "0"), ref("web", "a"),
			},
			6,
		},
		{
			"by version",
			port.CandidateQuery{KeepNewest: 2, Before: before, OrderBy: port.CandidatesByBundleVersion},
			[]model.RetentionCandidate{
				ref("undated", "0"), ref("Lib", "1.0"), ref("Lib", "2.0"), ref("web", "a"),
				ref("app", "v1"), ref("app", "v3"),
			},
			6,
		},
		{
			"by keep",
			port.CandidateQuery{KeepNewest: 1, IncludeKeep: true, OrderBy: port.CandidatesByKeep},
			[]model.RetentionCandidate{
				ref("Lib", "1.0"), ref("Lib", "2.0"), ref("app", "v1"), ref("app", "v3"),
				ref("app", "v4"), ref("app", "v2"),
			},
			6,
		},
		{
			"a page",
			port.CandidateQuery{KeepNewest: 2, Before: before, Offset: 2, Limit: 2},
			[]model.RetentionCandidate{ref("Lib", "1.0"), ref("Lib", "2.0")},
			6,
		},
		{"past the end", port.CandidateQuery{KeepNewest: 2, Offset: 9}, nil, 3},
		{
			"a name pattern ignores case",
			port.CandidateQuery{Before: before, Pattern: "LIB*"},
			[]model.RetentionCandidate{ref("Lib", "1.0"), ref("Lib", "2.0")},
			2,
		},
		{
			"a version pattern",
			port.CandidateQuery{Before: before, Pattern: "2.*"},
			[]model.RetentionCandidate{ref("Lib", "2.0")},
			1,
		},
		{
			"a pattern matches whole",
			port.CandidateQuery{Before: before, Pattern: "a"},
			[]model.RetentionCandidate{ref("web", "a")},
			1,
		},
		{"LIKE's wildcards are literal", port.CandidateQuery{Before: before, Pattern: "%"}, nil, 0},
		{"an underscore is literal", port.CandidateQuery{Before: before, Pattern: "_*"}, nil, 0},
		{"both rules off", port.CandidateQuery{IncludeKeep: true}, nil, 0},
	}
	for _, c := range cases {
		page, total, err := s.Bundles().Candidates(ctx, c.q)
		storekit.Must(t, err)
		storekit.Same(t, c.name, c.want, page)
		if total != c.total {
			t.Fatalf("%s: total %d, want %d", c.name, total, c.total)
		}
		ref, refTotal, err := port.SelectCandidates(history, c.q)
		storekit.Must(t, err)
		storekit.Same(t, c.name+" as SelectCandidates gives it", ref, page)
		if refTotal != total {
			t.Fatalf("%s: SelectCandidates total %d", c.name, refTotal)
		}
	}
	for _, q := range []port.CandidateQuery{
		{KeepNewest: 1, Offset: -1}, {KeepNewest: 1, OrderBy: "size"}, {KeepNewest: 1, Direction: "up"},
	} {
		_, _, err := s.Bundles().Candidates(ctx, q)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
	// A deleted version leaves the candidates with its keep mark.
	storekit.Must(t, s.Bundles().Delete(ctx, "app", "v2"))
	page, _, err := s.Bundles().Candidates(ctx, port.CandidateQuery{Before: time.Now(), IncludeKeep: true, Pattern: "v2"})
	storekit.Must(t, err)
	if len(page) != 0 {
		t.Fatalf("a deleted version is still a candidate: %v", page)
	}
}
