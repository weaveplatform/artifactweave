package distribution

import (
	"context"
	"errors"
	"fmt"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

var errFault = errors.New("injected fault")

// faults fails the nth call of the method fail names, counting calls of
// that method alone.
type faults struct {
	fail  string
	nth   int
	calls int
}

func (f *faults) hit(method string) error {
	if method != f.fail {
		return nil
	}
	f.calls++
	if f.calls == f.nth {
		return errFault
	}
	return nil
}

type faultyStore struct {
	*relinmem.Store
	f *faults
}

func (s faultyStore) Received() port.ReceiveStore { return faultyReceived{s.Store.Received(), s.f} }
func (s faultyStore) Bundles() port.BundleStore   { return faultyBundles{s.Store.Bundles(), s.f} }

type faultyBundles struct {
	port.BundleStore
	f *faults
}

func (b faultyBundles) Get(ctx context.Context, name, version string) (model.ReleaseBundle, error) {
	if err := b.f.hit("Bundles.Get"); err != nil {
		return model.ReleaseBundle{}, err
	}
	return b.BundleStore.Get(ctx, name, version) //nolint:wrapcheck // passed through
}

func (b faultyBundles) Create(ctx context.Context, rb model.ReleaseBundle, arts []model.BundleArtifact) error {
	if err := b.f.hit("Bundles.Create"); err != nil {
		return err
	}
	return b.BundleStore.Create(ctx, rb, arts) //nolint:wrapcheck // passed through
}

type faultyReceived struct {
	port.ReceiveStore
	f *faults
}

func (r faultyReceived) Staged(ctx context.Context, origin, stream string) (model.StagedBundle, error) {
	if err := r.f.hit("Staged"); err != nil {
		return model.StagedBundle{}, err
	}
	return r.ReceiveStore.Staged(ctx, origin, stream) //nolint:wrapcheck // passed through
}

func (r faultyReceived) PutStaged(ctx context.Context, b model.StagedBundle) error {
	if err := r.f.hit("PutStaged"); err != nil {
		return err
	}
	return r.ReceiveStore.PutStaged(ctx, b) //nolint:wrapcheck // passed through
}

func (r faultyReceived) StageArtifact(ctx context.Context, a model.StagedArtifact) error {
	if err := r.f.hit("StageArtifact"); err != nil {
		return err
	}
	return r.ReceiveStore.StageArtifact(ctx, a) //nolint:wrapcheck // passed through
}

func (r faultyReceived) StagedArtifacts(ctx context.Context, origin, stream string) ([]model.StagedArtifact, error) {
	if err := r.f.hit("StagedArtifacts"); err != nil {
		return nil, err
	}
	return r.ReceiveStore.StagedArtifacts(ctx, origin, stream) //nolint:wrapcheck // passed through
}

func (r faultyReceived) WaitingOn(ctx context.Context, stream, sha256 string) ([]model.StagedArtifact, error) {
	if err := r.f.hit("WaitingOn"); err != nil {
		return nil, err
	}
	return r.ReceiveStore.WaitingOn(ctx, stream, sha256) //nolint:wrapcheck // passed through
}

func (r faultyReceived) ClearStaging(ctx context.Context, origin, stream string) error {
	if err := r.f.hit("ClearStaging"); err != nil {
		return err
	}
	return r.ReceiveStore.ClearStaging(ctx, origin, stream) //nolint:wrapcheck // passed through
}

func (r faultyReceived) Receipt(ctx context.Context, origin, stream string) (model.BundleReceipt, error) {
	if err := r.f.hit("Receipt"); err != nil {
		return model.BundleReceipt{}, err
	}
	return r.ReceiveStore.Receipt(ctx, origin, stream) //nolint:wrapcheck // passed through
}

func (r faultyReceived) PutReceipt(ctx context.Context, rc model.BundleReceipt) error {
	if err := r.f.hit("PutReceipt"); err != nil {
		return err
	}
	return r.ReceiveStore.PutReceipt(ctx, rc) //nolint:wrapcheck // passed through
}

func (r faultyReceived) DeleteReceipt(ctx context.Context, origin, stream string) error {
	if err := r.f.hit("DeleteReceipt"); err != nil {
		return err
	}
	return r.ReceiveStore.DeleteReceipt(ctx, origin, stream) //nolint:wrapcheck // passed through
}

func (r faultyReceived) Jobs(ctx context.Context) ([]model.ReceivedJob, error) {
	if err := r.f.hit("Jobs"); err != nil {
		return nil, err
	}
	return r.ReceiveStore.Jobs(ctx) //nolint:wrapcheck // passed through
}

type faultyItems struct {
	*fakeItems
	f *faults
}

func (i faultyItems) Release(ctx context.Context, sha256 string) error {
	if err := i.f.hit("Release"); err != nil {
		return err
	}
	return i.fakeItems.Release(ctx, sha256)
}

type faultyWork struct {
	fakeWork
	f *faults
}

func (w faultyWork) Enqueue(ctx context.Context, kind, key string, payload []byte) error {
	if err := w.f.hit("Enqueue"); err != nil {
		return err
	}
	return w.fakeWork.Enqueue(ctx, kind, key, payload)
}

type faultyTransport struct {
	fakeTransport
	f *faults
}

func (t faultyTransport) Append(ctx context.Context, stream string, e releasesapi.Entry) error {
	if err := t.f.hit("Append"); err != nil {
		return err
	}
	return t.fakeTransport.Append(ctx, stream, e)
}

// scenario drives every receive path once, returning the errors its steps
// met: a job with content fetched late, completed and replayed and
// discarded, a second job that fails verification, and an aborted third.
func scenario(t *testing.T, g *rig) []error {
	t.Helper()
	ctx := t.Context()
	var errs []error
	do := func(err error) { errs = append(errs, err) }
	runAll := func() {
		for _, it := range g.work.take(t) {
			do(g.r.Run(ctx, it))
		}
	}
	a, b := art("libs", "a.bin", "a"), art("libs", "b.bin", "bb")
	j := newJob(a, b)
	do(g.r.Apply(ctx, origin, stream, j.manifestEntry(t, j.manifest()), true))
	do(g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, a), true))
	do(g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, a), true))
	do(g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, b), false))
	changed := b
	changed.SHA256 = a.SHA256
	do(g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, changed), true))
	do(g.r.Apply(ctx, origin, stream, entry(t, releasesapi.EntryArtifact, b), false))
	do(g.r.Apply(ctx, origin, stream, j.completeEntry(t), true))
	_, err := g.r.Pending(ctx, stream, b.SHA256)
	do(err)
	do(g.r.Publish(ctx, stream, b.SHA256, b.Size))
	runAll()
	_, _, err = g.r.Outcome(ctx, origin, stream)
	do(err)
	do(g.r.Apply(ctx, origin, stream, j.completeEntry(t), true))
	do(g.r.Discard(ctx, origin, stream))

	const second = "distribution:8:jfrt@edge"
	bad := newJob(art("libs", "c.bin", "c"))
	bad.signer = "stranger"
	do(g.r.Apply(ctx, origin, second, bad.manifestEntry(t, bad.manifest()), true))
	do(g.r.Apply(ctx, origin, second, entry(t, releasesapi.EntryArtifact, bad.arts[0]), true))
	do(g.r.Apply(ctx, origin, second, bad.completeEntry(t), true))
	runAll()

	const third = "distribution:9:jfrt@edge"
	do(g.r.Apply(ctx, origin, third, entry(t, releasesapi.EntryArtifact, a), true))
	do(g.r.Apply(ctx, origin, third, entry(t, releasesapi.EntryAbort, releasesapi.AbortEntry{V: 1}), true))

	const fourth = "distribution:10:jfrt@edge"
	do(g.r.Apply(ctx, origin, fourth, entry(t, releasesapi.EntryArtifact, a), true))
	do(g.r.Expire(ctx, origin, fourth))
	_, err = g.r.Jobs(ctx)
	do(err)
	return errs
}

// Every store, content, queue and transport failure the receive paths meet
// is returned, never swallowed: each method fails on each call in turn and
// the failure surfaces from the step that made it.
func TestUnitReceiveFaults(t *testing.T) {
	methods := []string{
		"Staged", "PutStaged", "StageArtifact", "StagedArtifacts", "WaitingOn", "ClearStaging",
		"Receipt", "PutReceipt", "DeleteReceipt", "Jobs", "Bundles.Get", "Bundles.Create",
		"Release", "Enqueue", "Append",
	}
	for _, method := range methods {
		for nth := 1; ; nth++ {
			f := &faults{fail: method, nth: nth}
			g := newRig(t, "libs")
			g.r.Store = faultyStore{Store: g.r.Store.(*relinmem.Store), f: f}
			g.r.Items = faultyItems{fakeItems: g.items, f: f}
			g.r.Work = faultyWork{fakeWork: g.work, f: f}
			g.r.Transport = faultyTransport{fakeTransport: g.transport, f: f}
			errs := scenario(t, g)
			if f.calls < nth {
				if nth == 1 {
					t.Errorf("%s is never called", method)
				}
				break
			}
			if !errors.Is(errors.Join(errs...), errFault) {
				t.Errorf("%s failing on call %d: no step returned the fault", method, nth)
			}
		}
	}
}

// What the fault scenario does not reach: the default clock and logger,
// a refusal's text, and an artifact without properties.
func TestUnitReceiveDefaults(t *testing.T) {
	r := &Receiver{}
	if r.now().IsZero() || r.log() == nil {
		t.Fatal("defaults")
	}
	ref := &refusal{general: "g", cause: fmt.Errorf("c")}
	if ref.Error() != "g: c" || (&refusal{general: "g"}).Error() != "g" || !errors.Is(ref, ref.cause) {
		t.Fatalf("refusal %q", ref.Error())
	}
	if props(nil) != nil {
		t.Fatal("props of none")
	}
	if !sameProps(nil, []model.PropertyValues{}) || sameProps(nil, []model.PropertyValues{{Key: "k"}}) {
		t.Fatal("sameProps")
	}
	// Run's item names its job; a failure to read it is logged and dropped.
	if err := (&Receiver{}).Run(t.Context(), work.WorkItem{Payload: []byte("[]")}); err != nil {
		t.Fatal(err)
	}
	var _ artifactsapi.BundleItems = faultyItems{}
}
