package aql

import (
	"errors"
	"testing"
)

func TestUnitCalendarBoundsRejectOutOfRangeCutoffs(t *testing.T) {
	for name, tc := range map[string]struct {
		criteria Node
		wantErr  bool
	}{
		"nested_calendar_statistics": {
			criteria: And{Or{&StatCriterion{Op: OpLast, Span: Span{N: 1200001, Unit: "mo"}}}},
			wantErr:  true,
		},
		"joined_calendar_field": {
			criteria: &Joined{Criteria: And{&PathCriterion{Op: OpBefore, Span: Span{N: 100001, Unit: "y"}}}},
			wantErr:  true,
		},
		"safe_calendar_field": {
			criteria: &FieldCriterion{Op: OpLast, Span: Span{N: 1, Unit: "mo"}},
		},
		"ordinary_comparison": {
			criteria: &FieldCriterion{Op: OpEq, Field: FieldRepo},
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&Query{Criteria: tc.criteria}).CheckCalendarBounds()
			if tc.wantErr && !errors.Is(err, ErrInvalid) || !tc.wantErr && err != nil {
				t.Fatalf("bounds check = %v, want error: %v", err, tc.wantErr)
			}
		})
	}
}

func TestUnitCalendarBoundsPreservesMixedFindCriteria(t *testing.T) {
	q := mustParse(t, `items.find({"$or":[{"created":{"$before":"100000y"}},{"modified":{"$last":"30d"}},{"@retain":"yes"}]})`)
	if err := q.CheckCalendarBounds(); err != nil {
		t.Fatalf("valid mixed criteria: %v", err)
	}
}
