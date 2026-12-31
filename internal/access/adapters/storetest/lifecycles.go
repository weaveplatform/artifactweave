package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func testLifecycles(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Projects()
	createProjects(t, s, "p1", "p2")
	for _, e := range []model.Environment{{Name: "QA"}, {ProjectKey: "p1", Name: "p1-A"}, {ProjectKey: "p1", Name: "p1-B"}} {
		storekit.Must(t, ps.CreateEnvironment(ctx, e))
	}
	check := func(when, key string, want []string, wantStored bool) {
		t.Helper()
		got, stored, err := ps.Lifecycle(ctx, key)
		if err != nil || stored != wantStored || !slices.Equal(got, want) {
			t.Fatalf("%s the lifecycle of %q = %v, stored %v, %v; want %v, %v", when, key, got, stored, err, want, wantStored)
		}
	}
	keys := func(when string, get func() ([]string, error), want ...string) {
		t.Helper()
		if got, err := get(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %q, %v; want %q", when, got, err, want)
		}
	}
	naming := func(stage string) func() ([]string, error) {
		return func() ([]string, error) { return ps.LifecyclesNaming(ctx, stage) }
	}
	all := func() ([]string, error) { return ps.StoredLifecycles(ctx) }

	for _, key := range []string{"", "p1", "nope"} {
		check("before any was set", key, nil, false)
	}
	keys("nothing stored", all)
	storekit.WantErr(t, ps.PutLifecycle(ctx, "nope", []string{"DEV"}), kernel.ErrNotFound)

	// The order given, which is not the order of the names.
	storekit.Must(t, ps.PutLifecycle(ctx, "p1", []string{"p1-B", "DEV", "QA", "p1-A"}))
	storekit.Must(t, ps.PutLifecycle(ctx, "p2", []string{"QA"}))
	storekit.Must(t, ps.PutLifecycle(ctx, "", []string{"QA", "DEV"}))
	check("set", "p1", []string{"p1-B", "DEV", "QA", "p1-A"}, true)
	check("set", "", []string{"QA", "DEV"}, true)
	keys("stored", all, "", "p1", "p2")
	keys("naming QA", naming("QA"), "", "p1", "p2")
	keys("naming p1-A", naming("p1-A"), "p1")
	keys("naming nothing", naming("p1-"))

	// A shorter list replaces the whole of a longer one, and an empty one is
	// stored too.
	storekit.Must(t, ps.PutLifecycle(ctx, "p1", []string{"p1-A", "p1-B"}))
	storekit.Must(t, ps.PutLifecycle(ctx, "p2", nil))
	check("replaced", "p1", []string{"p1-A", "p1-B"}, true)
	check("set to empty", "p2", nil, true)
	keys("naming QA after the replacement", naming("QA"), "")
	keys("stored with an empty one", all, "", "p1", "p2")

	// A deleted environment leaves the lifecycles, and the rest keep their
	// order.
	storekit.Must(t, ps.DeleteEnvironment(ctx, "p1", "p1-A"))
	storekit.Must(t, ps.DeleteEnvironment(ctx, "", "QA"))
	check("after p1-A was deleted", "p1", []string{"p1-B"}, true)
	check("after QA was deleted", "", []string{"DEV"}, true)
	storekit.Must(t, ps.DeleteEnvironment(ctx, "p1", "p1-B"))
	check("after its last stage was deleted", "p1", nil, true)

	// A deleted project's lifecycle goes with it: one created again under the
	// key starts with none set.
	storekit.Must(t, ps.PutLifecycle(ctx, "p1", []string{"DEV"}))
	storekit.Must(t, ps.Delete(ctx, "p1"))
	keys("naming DEV after the project", naming("DEV"), "")
	createProjects(t, s, "p1")
	check("created again", "p1", nil, false)
	check("untouched", "", []string{"DEV"}, true)
	keys("stored after the project", all, "", "p2")
}
