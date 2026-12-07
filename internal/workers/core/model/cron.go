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
	fields := strings.Fields(expr)
	if len(fields) != len(cronFields) {
		return fmt.Errorf("%w: %w: want 5 fields, got %d", ErrInvalidWorker, errCron, len(fields))
	}
	for i, f := range fields {
		for part := range strings.SplitSeq(f, ",") {
			if !cronFields[i].valid(part) {
				return fmt.Errorf("%w: %w: %q", ErrInvalidWorker, errCron, f)
			}
		}
	}
	return nil
}

// valid reports whether part, one list element, is a value, range or star,
// optionally stepped, within the field's bounds.
func (c cronField) valid(part string) bool {
	rng, step, stepped := strings.Cut(part, "/")
	if stepped {
		n, ok := cronNumber(step)
		if !ok || n == 0 {
			return false
		}
	}
	if rng == "*" || rng == "?" {
		return true
	}
	low, high, isRange := strings.Cut(rng, "-")
	start, ok := c.value(low)
	if !ok {
		return false
	}
	end := start
	switch {
	case isRange:
		if end, ok = c.value(high); !ok {
			return false
		}
	case stepped:
		// A stepped single value, such as 5/15, runs to the field's end.
		end = c.hi
	}
	return start >= c.lo && end <= c.hi && start <= end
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
