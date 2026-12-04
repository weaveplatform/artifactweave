package aql

import (
	"errors"
	"testing"
)

func TestUnitRelativeBoundsRejectWrappedCutoffs(t *testing.T) {
	for name, tc := range map[string]struct {
		criteria Node
		wantErr  bool
	}{
		"fixed_span_within_bounds": {
			criteria: &FieldCriterion{Op: OpBefore, Span: Span{N: 106751, Unit: "d"}},
		},
		"fixed_span_wraps_into_future": {
			criteria: &FieldCriterion{Op: OpBefore, Span: Span{N: 106752, Unit: "d"}},
			wantErr:  true,
		},
		"nested_statistics": {
			criteria: And{Or{&StatCriterion{Op: OpLast, Span: Span{N: 15251, Unit: "w"}}}},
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
			err := (&Query{Criteria: tc.criteria}).CheckRelativeBounds()
			if tc.wantErr && !errors.Is(err, ErrInvalid) || !tc.wantErr && err != nil {
				t.Fatalf("bounds check = %v, want error: %v", err, tc.wantErr)
			}
		})
	}
}
