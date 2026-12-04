package aql

import (
	"fmt"
	"math"
)

// CheckRelativeBounds refuses relative times that a destructive consumer
// cannot evaluate safely. A wrapped duration can move a cutoff into the
// future and widen the selection.
func (q *Query) CheckRelativeBounds() error {
	if excessiveSpan(q.Criteria) {
		return fmt.Errorf("%w: relative time exceeds the supported range", ErrInvalid)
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
		return excessiveRelativeSpan(value.Op, value.Span)
	case *StatCriterion:
		return excessiveRelativeSpan(value.Op, value.Span)
	case *PathCriterion:
		return excessiveRelativeSpan(value.Op, value.Span)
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

func excessiveRelativeSpan(op Op, span Span) bool {
	if op != OpBefore && op != OpLast {
		return false
	}
	if unit := spanUnits[span.Unit]; unit != 0 {
		return int64(span.N) > math.MaxInt64/int64(unit)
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
