package model

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// errCron is the reason every malformed cron expression gives. The pinned
// client prints the same text for the same expressions, so a schedule `jf
// worker deploy` accepts is accepted here and one it refuses is refused with
// its words (commands/common/manifest.go ValidateScheduleCriteria).
var errCron = errors.New("invalid cron expression")

// cronField is one field of a five-field cron expression: its bounds and,
// for month and day of week, the names that stand for its numbers.
type cronField struct {
	lo, hi int
	names  map[string]int
}

// cronFields are minute, hour, day of month, month and day of week, with the
// bounds and names of the parser the pinned client validates with
// (robfig/cron v3's standard fields, which number Sunday 0 and stop at 6).
var cronFields = [5]cronField{
	{lo: 0, hi: 59},
	{lo: 0, hi: 23},
	{lo: 1, hi: 31},
	{lo: 1, hi: 12, names: map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}},
	{lo: 0, hi: 6, names: map[string]int{
		"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	}},
}

// ValidateCron accepts the five-field cron expressions (minute, hour, day of
// month, month, day of week) that the pinned client's parser accepts [J]:
// each field a comma-separated list of *, ?, a value, a range a-b, each
// optionally stepped with /n, where a stepped single value runs to the
// field's end. Six fields, a seconds field, and descriptors such as @daily
// are refused. The error matches ErrInvalidWorker.
func ValidateCron(expr string) error {
	_, err := ParseCron(expr)
	return err
}

// Cron is a five-field cron expression as the pinned client's parser
// (robfig/cron v3) reads it: the values each field selects, and whether a
// day field is unrestricted.
type Cron struct {
	// Fields are minute, hour, day of month, month and day of week; bit v
	// is set when the field selects value v. Day of week numbers Sunday 0.
	Fields [5]uint64
	// DomStar and DowStar are robfig's star bit: the field holds a * or ?,
	// unstepped or stepped by 1. When either day field has it the two are
	// ANDed, so the starred one restricts nothing; when neither has it they
	// are ORed, so "0 0 1 * 1" runs on the 1st and on every Monday (robfig's
	// dayMatches). 1-31 selects every day but is still restricted.
	DomStar, DowStar bool
}

// Cron field indexes.
const (
	CronMinute = iota
	CronHour
	CronDom
	CronMonth
	CronDow
)

// ParseCron reads expr as ValidateCron accepts it. The error matches
// ErrInvalidWorker.
func ParseCron(expr string) (Cron, error) {
	var out Cron
	fields := strings.Fields(expr)
	if len(fields) != len(cronFields) {
		return Cron{}, fmt.Errorf("%w: %w: want 5 fields, got %d", ErrInvalidWorker, errCron, len(fields))
	}
	for i, f := range fields {
		for part := range strings.SplitSeq(f, ",") {
			bits, star, ok := cronFields[i].parse(part)
			if !ok {
				return Cron{}, fmt.Errorf("%w: %w: %q", ErrInvalidWorker, errCron, f)
			}
			out.Fields[i] |= bits
			// A list with one starred element is starred, as robfig ORs
			// each element's bits, its star bit included.
			out.DomStar = out.DomStar || i == CronDom && star
			out.DowStar = out.DowStar || i == CronDow && star
		}
	}
	return out, nil
}

// parse reads part, one list element: a value, range or star, optionally
// stepped, within the field's bounds. It returns the values part selects
// and whether it carries robfig's star bit.
func (c cronField) parse(part string) (bits uint64, star, ok bool) {
	rng, stepText, stepped := strings.Cut(part, "/")
	step := 1
	if stepped {
		n, ok := cronNumber(stepText)
		if !ok || n == 0 {
			return 0, false, false
		}
		// Any step past the field's end selects the start alone; capping it
		// keeps the loop below from overflowing on a huge one.
		step = min(n, c.hi+1)
	}
	start, end := c.lo, c.hi
	if rng == "*" || rng == "?" {
		star = step == 1
	} else {
		low, high, isRange := strings.Cut(rng, "-")
		if start, ok = c.value(low); !ok {
			return 0, false, false
		}
		end = start
		switch {
		case isRange:
			if end, ok = c.value(high); !ok {
				return 0, false, false
			}
		case stepped:
			// A stepped single value, such as 5/15, runs to the field's end.
			end = c.hi
		}
	}
	if start < c.lo || end > c.hi || start > end {
		return 0, false, false
	}
	for v := start; v <= end; v += step {
		bits |= 1 << v
	}
	return bits, star, true
}

// value reads a number or one of the field's names, case-insensitively.
func (c cronField) value(s string) (int, bool) {
	if n, ok := c.names[strings.ToLower(s)]; ok {
		return n, true
	}
	return cronNumber(s)
}

// cronNumber reads a non-negative decimal number.
func cronNumber(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 0
}

// ValidateTimezone accepts an IANA timezone name that time.LoadLocation
// loads. "Local", which names the server's own zone rather than one the
// author chose, and the empty name, which the caller replaces with
// DefaultTimezone, are refused. The error matches ErrInvalidWorker.
func ValidateTimezone(name string) error {
	if name == "" || name == "Local" {
		return fmt.Errorf("%w: invalid timezone %q", ErrInvalidWorker, name)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("%w: invalid timezone %q", ErrInvalidWorker, name)
	}
	return nil
}
