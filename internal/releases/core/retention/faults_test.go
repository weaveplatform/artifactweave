package retention_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

var errFault = errors.New("injected store fault")

// faulty fails the bundle store method fail names, and passes every other
// call to the in-memory store.
type faulty struct {
	*inmem.Store
	fail string
}

func (f faulty) Bundles() port.BundleStore { return faultyBundles{f.Store.Bundles(), f.fail} }

type faultyBundles struct {
	port.BundleStore
	fail string
}

func (f faultyBundles) RetentionConfig(ctx context.Context) (model.BundleRetentionConfig, error) {
	if f.fail == "RetentionConfig" {
		return model.BundleRetentionConfig{}, errFault
	}
	return f.BundleStore.RetentionConfig(ctx) //nolint:wrapcheck // passed through
}

func (f faultyBundles) PutRetentionConfig(ctx context.Context, c model.BundleRetentionConfig) error {
	if f.fail == "PutRetentionConfig" {
		return errFault
	}
	return f.BundleStore.PutRetentionConfig(ctx, c) //nolint:wrapcheck // passed through
}

func (f faultyBundles) SetKeep(ctx context.Context, name, version string, keep bool) error {
	if f.fail == "SetKeep" {
		return errFault
	}
	return f.BundleStore.SetKeep(ctx, name, version, keep) //nolint:wrapcheck // passed through
}

func (f faultyBundles) Kept(ctx context.Context, name, version string) (bool, error) {
	if f.fail == "Kept" {
		return false, errFault
	}
	return f.BundleStore.Kept(ctx, name, version) //nolint:wrapcheck // passed through
}

func (f faultyBundles) AddAudit(ctx context.Context, a model.BundleRetentionAudit) error {
	if f.fail == "AddAudit" {
		return errFault
	}
	return f.BundleStore.AddAudit(ctx, a) //nolint:wrapcheck // passed through
}

func (f faultyBundles) Delete(ctx context.Context, name, version string) error {
	if f.fail == "Delete" {
		return errFault
	}
	return f.BundleStore.Delete(ctx, name, version) //nolint:wrapcheck // passed through
}

func (f faultyBundles) Candidates(ctx context.Context, q port.CandidateQuery) ([]model.RetentionCandidate, int, error) {
	if f.fail == "Candidates" {
		return nil, 0, errFault
	}
	return f.BundleStore.Candidates(ctx, q) //nolint:wrapcheck // passed through
}

// TestUnitRetentionStoreFaults: a store failure at any step is returned,
// and rolls back what its transaction wrote.
func TestUnitRetentionStoreFaults(t *testing.T) {
	db := inmem.New()
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	seed(t, db, "app", "1", 400, false)
	seed(t, db, "app", "2", 1, false)
	healthy := retention.Service{Store: db}
	must(t, healthy.UpdateConfig(ctx, retention.Update{
		MaxDaysToKeep: ptr(30), MaxDeletionsPerBackgroundRun: ptr(5), Automatic: ptr(true), CronPattern: ptr("0 0 * * * ?"),
	}))
	must(t, healthy.SetEnabled(ctx, true))
	on := func(fail string) retention.Service { return retention.Service{Store: faulty{db, fail}} }
	keep := []retention.Ref{{"app", "2"}}
	refs := []retention.Ref{{"app", "1"}}
	for name, err := range map[string]error{
		"update reads":   on("RetentionConfig").UpdateConfig(ctx, retention.Update{MaxDaysToKeep: ptr(1)}),
		"update writes":  on("PutRetentionConfig").SetEnabled(ctx, false),
		"keep reads":     on("RetentionConfig").Keep(ctx, keep, nil),
		"keep marks":     on("SetKeep").Keep(ctx, keep, nil),
		"keep audits":    on("AddAudit").Keep(ctx, keep, nil),
		"delete reads":   second(on("Kept").Delete(ctx, refs, false)),
		"delete removes": second(on("Delete").Delete(ctx, refs, false)),
		"delete audits":  second(on("AddAudit").Delete(ctx, refs, false)),
		"run reads":      second(on("RetentionConfig").ScheduledRun(ctx, schedule.Trigger{})),
		"run selects":    second(on("Candidates").ScheduledRun(ctx, schedule.Trigger{})),
		"run deletes":    second(on("AddAudit").ScheduledRun(ctx, schedule.Trigger{})),
		"run fence": second(healthy.ScheduledRun(ctx, schedule.Trigger{
			Fence: func(context.Context) error { return errFault },
		})),
	} {
		if !errors.Is(err, errFault) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !exists(t, db, "app", "1") || len(audits(t, db)) != 0 {
		t.Fatal("a failed step left its writes")
	}
	if c, _ := healthy.Config(ctx); !c.Enabled || c.MaxDaysToKeep != 30 {
		t.Fatalf("a failed write changed the configuration: %+v", c)
	}
	// The clock defaults to the wall clock, which the run's age rule reads.
	if n, err := healthy.ScheduledRun(ctx, schedule.Trigger{}); err != nil || n < 1 || exists(t, db, "app", "1") {
		t.Fatalf("run on the wall clock = %d, %v", n, err)
	}
	if err := healthy.UpdateConfig(ctx, retention.Update{MaxDaysToKeep: ptr(-3)}); err == nil ||
		err.Error() != "max_days_to_keep -3 is negative" {
		t.Fatalf("refusal text = %v", err)
	}
}

func second[V any](_ V, err error) error { return err }
