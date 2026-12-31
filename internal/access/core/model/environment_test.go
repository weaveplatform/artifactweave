package model_test

import (
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

func TestUnitEnvironmentStored(t *testing.T) {
	zone := time.FixedZone("test", 3600)
	at := time.Date(2026, 12, 1, 10, 0, 0, 1_234_567, zone)
	got := model.Environment{Name: "QA", Created: at}.Stored()
	want := model.Environment{
		Name: "QA", Category: accessapi.StagePromote, Created: time.Date(2026, 12, 1, 9, 0, 0, 1_000_000, time.UTC),
	}
	if got != want {
		t.Errorf("Stored = %+v, want %+v", got, want)
	}
	if none := (model.Environment{Category: accessapi.StageNone}).Stored(); none.Category != accessapi.StageNone {
		t.Errorf("Stored changed the category to %q", none.Category)
	}
}

func TestUnitEnvironmentChanged(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name           string
		last, now, got time.Time
	}{
		{"unknown time", time.Time{}, at, at},
		{"later", at, at.Add(time.Second), at.Add(time.Second)},
		{"same millisecond", at, at.Add(time.Microsecond), at.Add(time.Millisecond)},
		{"clock set back", at, at.Add(-time.Hour), at.Add(time.Millisecond)},
	} {
		if got := (model.Environment{Modified: c.last}).Changed(c.now).Modified; !got.Equal(c.got) {
			t.Errorf("%s: modified %s, want %s", c.name, got, c.got)
		}
	}
}
