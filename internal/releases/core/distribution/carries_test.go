package distribution

import (
	"context"
	"errors"
	"testing"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// TestUnitDistributorCarries: a running distribution job carries its
// version's content and nothing else; a finished job, a remote delete
// and a stream of no job carry nothing (#2164).
func TestUnitDistributorCarries(t *testing.T) {
	g := newDistRig(t)
	ctx := t.Context()
	g.version(t, "app", "1", model.BundleSigned)
	g.d.Rand = ids(5)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{
		Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}},
	}); err != nil {
		t.Fatal(err)
	}
	stream := "distribution:5:jfrt@lisbon"
	sha := decode[releasesapi.ArtifactEntry](t, g.tr.entries[stream][1]).SHA256
	carries := func(stream, sha string) bool {
		t.Helper()
		ok, err := g.d.Carries(ctx, stream, sha)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !carries(stream, sha) || carries(stream, "other") || carries("distribution:9:jfrt@lisbon", sha) {
		t.Fatal("a running job's content")
	}
	// Each read's failure is returned.
	for _, method := range []string{"JobByStream", "Tracker", "Artifacts"} {
		d := *g.d
		d.Store = carriesFaults{Store: g.store, fail: method}
		if _, err := d.Carries(ctx, stream, sha); !errors.Is(err, errFault) {
			t.Errorf("%s failing: %v", method, err)
		}
	}
	must(t, g.d.Received(ctx, "jfrt@lisbon", stream, releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	if carries(stream, sha) {
		t.Fatal("a completed job carries its content")
	}
	g.d.Rand = ids(6)
	if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{}); err != nil {
		t.Fatal(err)
	}
	if carries("distribution:6:jfrt@lisbon", sha) {
		t.Fatal("a remote delete carries content")
	}
}

// carriesFaults fails the one read Carries makes that fail names.
type carriesFaults struct {
	port.Store
	fail string
}

func (s carriesFaults) Distribution() port.DistributionStore {
	return carriesDist{s.Store.Distribution(), s.fail}
}

func (s carriesFaults) Bundles() port.BundleStore { return carriesBundles{s.Store.Bundles(), s.fail} }

type carriesDist struct {
	port.DistributionStore
	fail string
}

func (d carriesDist) JobByStream(ctx context.Context, stream string) (model.DistributionJob, error) {
	if d.fail == "JobByStream" {
		return model.DistributionJob{}, errFault
	}
	return d.DistributionStore.JobByStream(ctx, stream) //nolint:wrapcheck // passed through
}

func (d carriesDist) Tracker(ctx context.Context, id int64) (model.DistributionTracker, error) {
	if d.fail == "Tracker" {
		return model.DistributionTracker{}, errFault
	}
	return d.DistributionStore.Tracker(ctx, id) //nolint:wrapcheck // passed through
}

type carriesBundles struct {
	port.BundleStore
	fail string
}

func (b carriesBundles) Artifacts(ctx context.Context, name, version string) ([]model.BundleArtifact, error) {
	if b.fail == "Artifacts" {
		return nil, errFault
	}
	return b.BundleStore.Artifacts(ctx, name, version) //nolint:wrapcheck // passed through
}
