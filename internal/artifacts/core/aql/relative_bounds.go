package aql

import "fmt"

// CheckCalendarBounds constrains relative calendar offsets for archive
// selection. Parse already checks fixed-length durations.
func (q *Query) CheckCalendarBounds() error {
	if excessiveSpan(q.Criteria) {
		return fmt.Errorf("%w: relative calendar time exceeds the supported range", ErrInvalid)
	}
	return nil
}

func excessiveSpan(node Node) bool {
	switch value := node.(type) {
	case And:
		return excessiveChildSpan(value)
	case Or:
		return excessiveChildSpan(value)
	case *Joined:
		return excessiveChildSpan(value.Criteria)
	case *FieldCriterion:
		return excessiveCalendarSpan(value.Op, value.Span)
	case *StatCriterion:
		return excessiveCalendarSpan(value.Op, value.Span)
	case *PathCriterion:
		return excessiveCalendarSpan(value.Op, value.Span)
	}
	return false
}

func excessiveChildSpan(children []Node) bool {
	for _, child := range children {
		if excessiveSpan(child) {
			return true
		}
	}
	return false
}

func excessiveCalendarSpan(op Op, span Span) bool {
	if op != OpBefore && op != OpLast {
		return false
	}
	// Calendar units go through time.AddDate and then the microsecond
	// timestamp stored by the metadata index. Keep well within both ranges.
	switch span.Unit {
	case "mo":
		return span.N > 1_200_000
	case "y":
		return span.N > 100_000
	default:
		return false
	}
}
