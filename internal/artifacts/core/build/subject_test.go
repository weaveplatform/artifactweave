package build

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitDocumentOf: a run's document is found by the build's name and
// number alone, as the latest-started run of the number; by a start time
// in seconds, as the latest run of that second; and by one in
// milliseconds, exactly. A run the caller may not read is passed over as
// if it were not there. The number is literal, the default project has two
// names, and a start time that is not digits is refused.
func TestUnitDocumentOf(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	first, err := ParseStarted(started0)
	if err != nil {
		t.Fatal(err)
	}
	after := func(d time.Duration) time.Time { return first.Add(d) }
	// Number 1 ran twice, five seconds apart; number 2 twice in one second.
	runs := map[string]time.Time{
		"1 first": after(0), "1 again": after(5 * time.Second),
		"2 first": after(7 * time.Second), "2 again": after(7*time.Second + 300*time.Millisecond),
	}
	for label, started := range runs {
		w.publish(doc("app", label[:1], FormatStarted(started)))
	}
	w.publish(doc("other", "1", FormatStarted(after(time.Hour))))
	pathOf := func(label string) string {
		_, p := model.Build{Name: "app", Number: label[:1], Started: runs[label]}.DocumentItem()
		return p
	}
	seconds := func(label string) string { return strconv.FormatInt(runs[label].Unix(), 10) }
	millis := func(label string) string { return strconv.FormatInt(runs[label].UnixMilli(), 10) }
	all := func(string, string) bool { return true }
	not := func(labels ...string) func(string, string) bool {
		return func(_, p string) bool {
			for _, l := range labels {
				if p == pathOf(l) {
					return false
				}
			}
			return true
		}
	}

	for _, tc := range []struct {
		name                     string
		project, number, started string
		readable                 func(string, string) bool
		want                     string // a run's label, or empty for kernel.ErrNotFound
	}{
		{"the number alone", "", "1", "", all, "1 again"},
		{"the default project by its name", "default", "1", "", all, "1 again"},
		{"the number alone, the latest not readable", "", "1", "", not("1 again"), "1 first"},
		{"the number alone, none readable", "", "1", "", not("1 again", "1 first"), ""},
		{"seconds", "", "1", seconds("1 first"), all, "1 first"},
		{"seconds of the later run", "", "1", seconds("1 again"), all, "1 again"},
		{"seconds that two runs share", "", "2", seconds("2 first"), all, "2 again"},
		{"seconds that two runs share, the later not readable", "", "2", seconds("2 first"), not("2 again"), "2 first"},
		{"seconds of another number's run", "", "1", seconds("2 first"), all, ""},
		{"seconds no run started in", "", "1", strconv.FormatInt(runs["1 first"].Unix()+1, 10), all, ""},
		{"milliseconds", "", "2", millis("2 first"), all, "2 first"},
		{"milliseconds of the later run", "", "2", millis("2 again"), all, "2 again"},
		{"milliseconds, not readable", "", "2", millis("2 again"), not("2 again"), ""},
		{"milliseconds no run started at", "", "2", strconv.FormatInt(runs["2 first"].UnixMilli()+1, 10), all, ""},
		{"zero", "", "1", "0", all, ""},
		{"a number no run has", "", "3", "", all, ""},
		{"LATEST is a number, not an alias", "", Latest, "", all, ""},
		{"another project", "p1", "1", "", all, ""},
	} {
		repoKey, p, err := w.svc.DocumentOf(ctx, tc.project, "app", tc.number, tc.started, tc.readable)
		if tc.want == "" {
			if !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("%s: %q %q, %v; want kernel.ErrNotFound", tc.name, repoKey, p, err)
			}
			continue
		}
		if err != nil || repoKey != "artifactory-build-info" || p != pathOf(tc.want) {
			t.Errorf("%s: %q %q, %v; want the document of the run %q, %q", tc.name, repoKey, p, err, tc.want, pathOf(tc.want))
		}
	}
	if _, _, err := w.svc.DocumentOf(ctx, "", "nothing", "1", "", all); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a build that does not exist: %v", err)
	}

	for _, started := range []string{"12a", "-1", "+1", " 1", "1.5", "1e3", "٣", "99999999999999999999"} {
		asked := false
		_, _, err := w.svc.DocumentOf(ctx, "", "app", "1", started, func(string, string) bool { asked = true; return true })
		if !errors.Is(err, kernel.ErrInvalid) || errors.Is(err, kernel.ErrNotFound) || asked {
			t.Errorf("started %q: %v, permission asked %v; want kernel.ErrInvalid before any run is read", started, err, asked)
		}
	}

	failing := &Service{Store: faulty{w.db, "runs"}, Blobs: w.blobs, Formats: ecosystem.For}
	if _, _, err := failing.DocumentOf(ctx, "", "app", "1", "", all); !errors.Is(err, errBoom) ||
		errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a store that cannot list the runs: %v, want its error", err)
	}
}
