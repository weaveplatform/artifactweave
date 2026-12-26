package model_test

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// TestUnitConfigStampOrder is the order every member applies (#2711): the
// higher counter is newer, the origin that sorts higher settles equal
// counters, and a configuration nothing stamped is older than any stamped
// one. Both directions are checked, because the order only converges when
// two members comparing the same pair reach opposite answers.
func TestUnitConfigStampOrder(t *testing.T) {
	stamp := func(counter int64, origin string) model.ConfigStamp {
		return model.ConfigStamp{Counter: counter, Origin: origin}
	}
	for _, tc := range []struct {
		name         string
		older, newer model.ConfigStamp
	}{
		{"higher counter", stamp(2, "z"), stamp(3, "a")},
		{"equal counters, higher origin", stamp(2, "a"), stamp(2, "b")},
		{"unstamped against stamped", model.ConfigStamp{}, stamp(1, "a")},
		{"origins compare as text, not by length", stamp(4, "b"), stamp(4, "ba")},
	} {
		if got := tc.newer.Compare(tc.older); got <= 0 {
			t.Errorf("%s: newer.Compare(older) = %d, want above 0", tc.name, got)
		}
		if got := tc.older.Compare(tc.newer); got >= 0 {
			t.Errorf("%s: older.Compare(newer) = %d, want below 0", tc.name, got)
		}
	}
	for _, same := range []model.ConfigStamp{{}, stamp(1, "a"), stamp(7, "jfrt@x")} {
		if got := same.Compare(same); got != 0 {
			t.Errorf("%+v compared with itself = %d", same, got)
		}
	}
}

func TestUnitConfigStampNext(t *testing.T) {
	var none model.ConfigStamp
	if none.Stamped() {
		t.Error("the zero stamp is stamped")
	}
	first := none.Next("a")
	if first != (model.ConfigStamp{Counter: 1, Origin: "a"}) || !first.Stamped() {
		t.Errorf("first change = %+v", first)
	}
	// A change made over a configuration taken from another member counts
	// from that member's counter, and is newer than it whichever origin
	// sorts higher.
	adopted := model.ConfigStamp{Counter: 5, Origin: "z"}
	next := adopted.Next("a")
	if next != (model.ConfigStamp{Counter: 6, Origin: "a"}) || next.Compare(adopted) <= 0 {
		t.Errorf("change over an adopted configuration = %+v", next)
	}
}

func TestUnitConfigStampValid(t *testing.T) {
	for name, tc := range map[string]struct {
		stamp model.ConfigStamp
		want  bool
	}{
		"unstamped":                {model.ConfigStamp{}, true},
		"stamped":                  {model.ConfigStamp{Counter: 1, Origin: "a"}, true},
		"the highest counter":      {model.ConfigStamp{Counter: model.MaxConfigCounter, Origin: "a"}, true},
		"the longest origin":       {model.ConfigStamp{Counter: 1, Origin: strings.Repeat("a", model.MaxConfigOrigin)}, true},
		"an origin with no change": {model.ConfigStamp{Origin: "a"}, false},
		"a change with no origin":  {model.ConfigStamp{Counter: 1}, false},
		"a negative counter":       {model.ConfigStamp{Counter: -1, Origin: "a"}, false},
		"a counter past the bound": {model.ConfigStamp{Counter: model.MaxConfigCounter + 1, Origin: "a"}, false},
		"an origin past the bound": {model.ConfigStamp{Counter: 1, Origin: strings.Repeat("a", model.MaxConfigOrigin+1)}, false},
	} {
		if got := tc.stamp.Valid(); got != tc.want {
			t.Errorf("%s: Valid() = %t, want %t", name, got, tc.want)
		}
	}
}
