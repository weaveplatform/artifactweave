package schedule

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	pschedule "github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// robfig is the parser the pinned client validates schedules with
// (commands/common/manifest.go): the reference every translation is held to.
var robfig = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// robfigFires returns robfig's first n fires of expr after from, in zone.
func robfigFires(t *testing.T, expr, zone string, from time.Time, n int) []time.Time {
	t.Helper()
	sched, err := robfig.Parse(expr)
	if err != nil {
		t.Fatalf("robfig refuses %q: %v", expr, err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	var out []time.Time
	for at := from.In(loc); len(out) < n; {
		at = sched.Next(at)
		out = append(out, at.UTC())
	}
	return out
}

// planFires returns the schedule's first n runs after from as the
// scheduler makes them: each variant's fires, less the day-of-week
// variant's fires that Overlaps skips.
func planFires(t *testing.T, expr, zone string, from time.Time, n int) []time.Time {
	t.Helper()
	plan, err := NewPlan(model.Schedule{Cron: expr, Timezone: zone})
	if err != nil {
		t.Fatalf("%q: %v", expr, err)
	}
	var out []time.Time
	for i, e := range plan.variants {
		at := from
		for range n {
			next, err := e.Next(at)
			if errors.Is(err, pschedule.ErrNoFuture) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			at = next
			if i == 1 && plan.Overlaps(next) {
				continue
			}
			out = append(out, next.UTC())
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out[:min(n, len(out))]
}

// TestUnitCronToQuartz: each field form translates to the Quartz
// expressions named, day of week shifted by one, and each translation's
// next ten runs equal robfig/cron v3's for the same five-field input.
func TestUnitCronToQuartz(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		cron string
		want []string
	}{
		{"* * * * *", []string{"0 * * * * ?"}},
		{"*/1 * * * *", []string{"0 * * * * ?"}},
		{"? * * * ?", []string{"0 * * * * ?"}},
		{"*/15 9-17 * * MON-FRI", []string{"0 0,15,30,45 9-17 ? * 2-6"}},
		{"0 9-17/2 * * mon-fri", []string{"0 0 9,11,13,15,17 ? * 2-6"}},
		{"0 9 * * 1-5", []string{"0 0 9 ? * 2-6"}},
		{"5/15 * * jan,Mar,DEC *", []string{"0 5,20,35,50 * * 1,3,12 ?"}},
		{"1,2,3 0 1-31 * *", []string{"0 1-3 0 * * ?"}},
		{"0 0 1 * *", []string{"0 0 0 1 * ?"}},
		// Weekday numbers and names: cron's Sunday 0 is Quartz's 1.
		{"0 0 * * 0", []string{"0 0 0 ? * 1"}},
		{"0 0 ? * sun", []string{"0 0 0 ? * 1"}},
		{"0 0 * * SAT", []string{"0 0 0 ? * 7"}},
		{"0 0 * * 6,0", []string{"0 0 0 ? * 1,7"}},
		{"0 0 * * 0-2,4", []string{"0 0 0 ? * 1-3,5"}},
		{"0 0 * * */2", []string{"0 0 0 ? * 1,3,5,7"}},
		// A day field starred, or stepped by one, restricts nothing.
		{"0 0 1 * */1", []string{"0 0 0 1 * ?"}},
		{"0 0 1 * ?/1", []string{"0 0 0 1 * ?"}},
		{"0 0 */1 * 1", []string{"0 0 0 ? * 2"}},
		{"0 0 *,5 * 1", []string{"0 0 0 ? * 2"}},
		// Both restricted: either day. A field that selects every day makes
		// it every day; otherwise there are two variants.
		{"0 0 1-31 * 1", []string{"0 0 0 * * ?"}},
		{"0 0 1,15 * 0-6", []string{"0 0 0 * * ?"}},
		{"0 0 1 * 1", []string{"0 0 0 1 * ?", "0 0 0 ? * 2"}},
		{"0 0 */2 * 1", []string{"0 0 0 1,3,5,7,9,11,13,15,17,19,21,23,25,27,29,31 * ?", "0 0 0 ? * 2"}},
		{"59 23 31 12 6", []string{"0 59 23 31 12 ?", "0 59 23 ? 12 7"}},
		{"30 6 13 * FRI", []string{"0 30 6 13 * ?", "0 30 6 ? * 6"}},
	} {
		t.Run(tc.cron, func(t *testing.T) {
			variants, zone, err := ToQuartz(tc.cron, "")
			if err != nil || zone != "UTC" {
				t.Fatalf("ToQuartz = %v %q %v", variants, zone, err)
			}
			var got []string
			for i, v := range variants {
				got = append(got, v.Expression)
				if v.DayOfWeek != (i == 1) {
					t.Errorf("variant %d DayOfWeek %v", i, v.DayOfWeek)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ToQuartz(%q) = %q, want %q", tc.cron, got, tc.want)
			}
			want := robfigFires(t, tc.cron, "UTC", from, 10)
			if got := planFires(t, tc.cron, "UTC", from, 10); !slices.EqualFunc(got, want, time.Time.Equal) {
				t.Fatalf("fires %v, robfig %v", got, want)
			}
		})
	}
	// Day of week 7 is refused at save, as robfig refuses it, so nothing
	// reaches the translation with it.
	if _, _, err := ToQuartz("0 0 * * 7", "UTC"); !errors.Is(err, model.ErrInvalidWorker) {
		t.Fatalf("day of week 7: %v", err)
	}
}

// TestUnitCronToQuartzYear: "0 0 1 * 1" runs at midnight on every 1st and
// every Monday, once when the 1st is a Monday, as robfig does over a year
// of fires; in a timezone the runs follow its midnight across DST.
func TestUnitCronToQuartzYear(t *testing.T) {
	const fires = 63 // 52 Mondays and 12 firsts in 2026 less one: June 1st is a Monday.
	for _, zone := range []string{"UTC", "Europe/Paris", "America/New_York"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		from := time.Date(2026, 1, 1, 0, 0, 0, 0, loc).Add(-time.Second)
		want := robfigFires(t, "0 0 1 * 1", zone, from, fires)
		got := planFires(t, "0 0 1 * 1", zone, from, fires)
		if !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("%s: fires %v, robfig %v", zone, got, want)
		}
		if last := got[len(got)-1].In(loc); last.Year() != 2026 || last.Month() != time.December || last.Day() != 28 {
			t.Fatalf("%s: the %dth fire is %v, want the last Monday of 2026", zone, fires, last)
		}
	}
}

// TestUnitCronToQuartzGrammar: every expression the save accepts (the
// model's grammar table) translates to variants schedule.Parse accepts, and
// none of them is refused here.
func TestUnitCronToQuartzGrammar(t *testing.T) {
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, expr := range []string{
		"* * * * *", "*/5 * * * *", "0 0 1 1 0", "59 23 31 12 6", "0 9-17/2 * * MON-FRI",
		"0 0 ? * sun", "5/15 * * jan,Mar,DEC *", "1,2,3 0 1-31 * *", "  0  0 * * *  ",
		"0 0 29 2 *", "0 0 31 * 1-5", "0 0 30 2 0", "+5 * * * *", "0 0 1 * 0/9",
	} {
		if err := model.ValidateCron(expr); err != nil {
			t.Fatalf("the save refuses %q: %v", expr, err)
		}
		variants, zone, err := ToQuartz(expr, "Asia/Kolkata")
		if err != nil || zone != "Asia/Kolkata" {
			t.Fatalf("%q: %v %q %v", expr, variants, zone, err)
		}
		for _, v := range variants {
			if _, err := pschedule.Parse(v.Expression, zone); err != nil {
				t.Fatalf("%q: variant %q: %v", expr, v.Expression, err)
			}
		}
		want := robfigFires(t, expr, zone, from, 10)
		if got := planFires(t, expr, zone, from, 10); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("%q: fires %v, robfig %v", expr, got, want)
		}
	}
}
