package schedule

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// Variant is one Quartz expression of a worker's schedule. A five-field
// cron whose two day fields are both restricted needs two: Quartz cannot
// say "this day of the month or this day of the week".
type Variant struct {
	// Expression is a six-field Quartz expression, seconds 0.
	Expression string
	// DayOfWeek marks the second variant, the one by day of week, which
	// the scheduler keeps under the worker's key with DowSuffix.
	DayOfWeek bool
}

// quartzDow is the field's lowest Quartz day-of-week number: Quartz
// numbers Sunday 1 to Saturday 7, cron Sunday 0 to Saturday 6.
const quartzDow = 1

// ToQuartz translates a worker's five-field cron, as model.ParseCron reads
// it, into the Quartz expressions whose fires together are exactly the
// cron's, and the timezone they are read in (UTC when none was saved).
//
// Each field is written as the values it selects: * when it selects them
// all, otherwise ranges and single values joined by commas, day-of-week
// numbers shifted up by one. When either day field is unrestricted in
// robfig's sense (model.Cron.DomStar, DowStar) the cron ANDs them, so that
// field becomes ? and one variant results. Otherwise the cron ORs them; a
// field that selects every day makes that every day too, and anything else
// gives two variants, by day of month and by day of week, whose union is
// the cron's fires. A minute both select fires twice unless the day-of-week
// variant's handler skips it (Plan.Overlaps).
func ToQuartz(cron, timezone string) ([]Variant, string, error) {
	c, err := model.ParseCron(cron)
	if err != nil {
		return nil, "", fmt.Errorf("translate schedule: %w", err)
	}
	if timezone == "" {
		timezone = model.DefaultTimezone
	}
	minute := field(c.Fields[model.CronMinute], 0, 59, 0)
	hour := field(c.Fields[model.CronHour], 0, 23, 0)
	month := field(c.Fields[model.CronMonth], 1, 12, 0)
	dom := field(c.Fields[model.CronDom], 1, 31, 0)
	dow := field(c.Fields[model.CronDow], 0, 6, quartzDow)
	quartz := func(dom, dow string) string {
		return strings.Join([]string{"0", minute, hour, dom, month, dow}, " ")
	}
	switch {
	case c.DowStar:
		// The day of week restricts nothing: by day of month alone, every
		// day when that is starred too.
		return []Variant{{Expression: quartz(dom, "?")}}, timezone, nil
	case c.DomStar:
		return []Variant{{Expression: quartz("?", dow)}}, timezone, nil
	case dom == "*" || dow == "*":
		// Either-or with a field that selects every day is every day.
		return []Variant{{Expression: quartz("*", "?")}}, timezone, nil
	}
	return []Variant{
		{Expression: quartz(dom, "?")},
		{Expression: quartz("?", dow), DayOfWeek: true},
	}, timezone, nil
}

// field writes the values set holds, lo to hi, as Quartz reads them after
// adding shift to each: * for all of them, else ascending ranges and
// values. set is never empty: every cron element selects a value.
func field(set uint64, lo, hi, shift int) string {
	all := uint64(1)<<(hi+1) - uint64(1)<<lo
	if set == all {
		return "*"
	}
	var parts []string
	for set != 0 {
		start := bits.TrailingZeros64(set)
		end := start
		for end+1 <= hi && set&(1<<(end+1)) != 0 {
			end++
		}
		set &^= (uint64(1)<<(end+1) - 1)
		part := strconv.Itoa(start + shift)
		if end > start {
			part += "-" + strconv.Itoa(end+shift)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ",")
}
