package deliverytest

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

// The embedded fixtures always read; these are the files a broken edit
// would leave.
func TestUnitFixturesRefuseBrokenFiles(t *testing.T) {
	good := `{"source":"s","updatedAt":"u","domain":"artifact","event_types":["deployed"],"inferred":["i"],"payload":{}}`
	for name, c := range map[string]struct {
		fsys fstest.MapFS
		want string
	}{
		"no directory":  {fstest.MapFS{"other/a.json": {Data: []byte(good)}}, "deliverytest:"},
		"unreadable":    {fstest.MapFS{"testdata/a.json/inner": {Data: []byte(good)}}, "deliverytest:"},
		"unknown field": {fstest.MapFS{"testdata/a.json": {Data: []byte(`{"sources":"s"}`)}}, "a.json"},
		"not JSON":      {fstest.MapFS{"testdata/a.json": {Data: []byte(`{`)}}, "a.json"},
	} {
		if _, err := fixturesIn(c.fsys); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := forIn(c.fsys, "artifact", "deployed"); err == nil || errors.Is(err, ErrNoFixture) {
			t.Errorf("%s: For %v", name, err)
		}
	}
	fsys := fstest.MapFS{"testdata/a.json": {Data: []byte(good)}}
	if f, err := forIn(fsys, "artifact", "deployed"); err != nil || f.Name != "a" {
		t.Errorf("good fixture: %+v, %v", f, err)
	}
	if _, err := forIn(fsys, "artifact", "deleted"); !errors.Is(err, ErrNoFixture) {
		t.Errorf("missing event type: %v", err)
	}
}
