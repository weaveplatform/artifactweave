package port

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// A tag pattern is a tag, or the start of one before "*"; a version
// without a tag matches no pattern that ends so.
func TestUnitMatchTag(t *testing.T) {
	for _, c := range []struct {
		patterns []string
		tag      string
		want     bool
	}{
		{[]string{"rc-1"}, "rc-1", true},
		{[]string{"rc-1"}, "RC-1", false},
		{[]string{"rc-1"}, "rc-10", false},
		{[]string{"rc-*"}, "rc-2", true},
		{[]string{"rc-*"}, "rc-", true},
		{[]string{"rc-*"}, "nightly", false},
		{[]string{"rc-*"}, "", false},
		{[]string{"*"}, "anything", true},
		{[]string{"*"}, "", false},
		{[]string{"nightly", "rc-*"}, "rc-2", true},
		{[]string{"nightly", "rc-1"}, "rc-2", false},
		{nil, "rc-1", false},
	} {
		if got := MatchTag(c.patterns, c.tag); got != c.want {
			t.Errorf("MatchTag(%q, %q) = %t", c.patterns, c.tag, got)
		}
	}
}

// The semantic order follows Semantic Versioning 2.0.0, build metadata
// apart, and puts the versions that are not semantic ones last whichever
// way it runs, as text in the direction asked for.
func TestUnitSortSemver(t *testing.T) {
	semantic := []string{
		"1.0.0-1", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11",
		"1.0.0-rc.1", "1.0.0", "1.0.0+build", "2.0.0", "10.0.0",
	}
	// Each is refused for its own reason: no number, a leading zero, two
	// numbers, empty build metadata, a character build metadata may not
	// have, an empty pre-release, a numeric identifier with a leading
	// zero, an empty identifier, and a letter in a number.
	other := []string{"", "01.0.0", "1.0", "1.0.0+", "1.0.0+b@d", "1.0.0-", "1.0.0-01", "1.0.0-a..b", "v1.0.0"}
	versions := func() []model.Version {
		var out []model.Version
		// Interleaved and backwards, so that no input order is the answer.
		all := slices.Concat(other, semantic)
		slices.Reverse(all)
		for i := range all {
			out = append(out, model.Version{Key: model.VersionKey{Name: "app", Version: all[(i*8)%len(all)]}})
		}
		return out
	}
	listed := func(vs []model.Version) []string {
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			out = append(out, v.Key.Version)
		}
		return out
	}
	if n := len(slices.Compact(slices.Sorted(slices.Values(listed(versions()))))); n != len(semantic)+len(other) {
		t.Fatalf("the fixture has %d distinct versions", n)
	}

	up := versions()
	SortSemver(up, true)
	if got, want := listed(up), slices.Concat(semantic, other); !slices.Equal(got, want) {
		t.Errorf("ascending %q, want %q", got, want)
	}
	// Downwards the two versions that differ in build metadata alone keep
	// their order, which is by text: they have the same precedence.
	down := versions()
	SortSemver(down, false)
	wantSemantic := slices.Clone(semantic)
	slices.Reverse(wantSemantic)
	wantSemantic[2], wantSemantic[3] = "1.0.0", "1.0.0+build"
	wantOther := slices.Clone(other)
	slices.Reverse(wantOther)
	if got, want := listed(down), slices.Concat(wantSemantic, wantOther); !slices.Equal(got, want) {
		t.Errorf("descending %q, want %q", got, want)
	}
}

func TestUnitGroupQuery(t *testing.T) {
	one := Window{Limit: 1}
	at := time.Date(2026, 3, 1, 12, 0, 0, 123_456_789, time.UTC)
	q, err := GroupQuery{Repository: "r", Window: one}.Normalize()
	if err != nil || q.OrderBy != OrderCreated || q.Event != "" {
		t.Fatalf("the defaults are %+v, %v", q, err)
	}
	q, err = GroupQuery{Repository: "r", From: at, To: at.Add(time.Hour), OrderBy: OrderLatestVersion, Window: one}.Normalize()
	if err != nil || q.Event != EventCreated || q.OrderBy != OrderLatestVersion ||
		!q.From.Equal(at.Truncate(time.Millisecond)) || !q.To.Equal(at.Add(time.Hour).Truncate(time.Millisecond)) {
		t.Fatalf("a range without an event is %+v, %v", q, err)
	}
	for _, event := range []string{EventCreated, EventUpdated, EventFinalized, EventPromoted, EventDistributed} {
		if q, err = (GroupQuery{Repository: "r", Event: event, OrderBy: OrderName, Window: one}).Normalize(); err != nil || q.Event != event {
			t.Errorf("event %s is %+v, %v", event, q, err)
		}
	}
	for what, q := range map[string]GroupQuery{
		"no repository":    {Window: one},
		"an unknown order": {Repository: "r", OrderBy: OrderVersion, Window: one},
		"an unknown event": {Repository: "r", Event: "created", Window: one},
		"no window":        {Repository: "r"},
	} {
		if _, err := q.Normalize(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("GroupQuery with %s = %v, want invalid", what, err)
		}
	}

	created, updated, promoted := at, at.Add(time.Minute), at.Add(time.Hour)
	v := model.Version{Created: created, Updated: updated, CurrentPromotion: promoted}
	for event, want := range map[string]time.Time{
		EventCreated: created, EventUpdated: updated, EventFinalized: updated, EventPromoted: promoted,
	} {
		if got, ok := (GroupQuery{Event: event}).EventTime(v); !ok || !got.Equal(want) {
			t.Errorf("the time of %s is %v, %t", event, got, ok)
		}
	}
	for what, c := range map[string]struct {
		event string
		v     model.Version
	}{
		"a version never promoted": {EventPromoted, model.Version{Created: created}},
		"a distribution":           {EventDistributed, v},
		"no event":                 {"", v},
	} {
		if got, ok := (GroupQuery{Event: c.event}).EventTime(c.v); ok {
			t.Errorf("%s has the time %v", what, got)
		}
	}

	bounded := GroupQuery{From: created, To: promoted}
	for when, want := range map[time.Time]bool{
		created: true, updated: true, promoted: true,
		created.Add(-time.Millisecond): false, promoted.Add(time.Millisecond): false,
	} {
		if got := bounded.InRange(when); got != want {
			t.Errorf("InRange(%v) = %t", when, got)
		}
	}
	if !(GroupQuery{}).InRange(created) || (GroupQuery{From: updated}).InRange(created) || (GroupQuery{To: created}).InRange(updated) {
		t.Error("a bound that is not set bounds, or one that is set does not")
	}

	groups := []model.VersionGroup{
		{Name: "app", LatestVersion: "2.0", Created: at.Add(3 * time.Second)},
		{Name: "base", LatestVersion: "9.0", Created: at.Add(time.Second)},
		{Name: "Core", LatestVersion: "1.0", Created: at.Add(2 * time.Second)},
		{Name: "bad", LatestVersion: "1.0", Created: at.Add(2 * time.Second)},
	}
	names := func(q GroupQuery) ([]string, int) {
		t.Helper()
		q.Repository = "r"
		if q.Limit == 0 {
			q.Limit = 10
		}
		q, err := q.Normalize()
		if err != nil {
			t.Fatal(err)
		}
		selected, total := q.Select(slices.Clone(groups))
		out := make([]string, 0, len(selected))
		for _, g := range selected {
			out = append(out, g.Name)
		}
		return out, total
	}
	for what, c := range map[string]struct {
		q     GroupQuery
		want  []string
		total int
	}{
		"the default order, ties by name": {GroupQuery{}, []string{"app", "Core", "bad", "base"}, 4},
		"created upwards":                 {GroupQuery{Asc: true}, []string{"base", "Core", "bad", "app"}, 4},
		"by name":                         {GroupQuery{OrderBy: OrderName, Asc: true}, []string{"Core", "app", "bad", "base"}, 4},
		"by latest version":               {GroupQuery{OrderBy: OrderLatestVersion}, []string{"base", "app", "Core", "bad"}, 4},
		"a prefix":                        {GroupQuery{Prefix: "ba"}, []string{"bad", "base"}, 2},
		"a prefix in another case":        {GroupQuery{Prefix: "core"}, []string{}, 0},
		"allowed names":                   {GroupQuery{Allowed: func(name string) bool { return name != "app" }}, []string{"Core", "bad", "base"}, 3},
		"a window":                        {GroupQuery{Window: Window{Offset: 1, Limit: 2}}, []string{"Core", "bad"}, 4},
		"a window past the names":         {GroupQuery{Window: Window{Offset: 9, Limit: 2}}, []string{}, 4},
	} {
		if got, total := names(c.q); !slices.Equal(got, c.want) || total != c.total {
			t.Errorf("%s: %q of %d, want %q of %d", what, got, total, c.want, c.total)
		}
	}
}
