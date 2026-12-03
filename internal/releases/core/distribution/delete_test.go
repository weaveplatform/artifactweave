package distribution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// queued records the removal items Received asks for.
type queued struct{ items []work.WorkItem }

func (q *queued) Enqueue(_ context.Context, kind, key string, payload []byte) error {
	if kind != RemoveSourceKind {
		return errors.New("unexpected kind " + kind)
	}
	q.items = append(q.items, work.WorkItem{Kind: kind, Key: key, Payload: payload})
	return nil
}

// removals records the versions RemoveSource was asked to delete and
// answers err.
type removals struct {
	asked []string
	err   error
}

func (r *removals) remove(_ context.Context, name, version string) error {
	r.asked = append(r.asked, name+"/"+version)
	return r.err
}

// distributed stores app/1 signed and completes a distribution of it to
// lisbon under tracker 5.
func distributed(t *testing.T, g *distRig) {
	t.Helper()
	g.version(t, "app", "1", model.BundleSigned)
	g.d.Rand = ids(5)
	if _, err := g.d.Distribute(t.Context(), admin, "app", "1", Request{
		Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}},
	}); err != nil {
		t.Fatal(err)
	}
	must(t, g.d.Received(t.Context(), "jfrt@lisbon", "distribution:5:jfrt@lisbon",
		releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
}

// TestUnitRemoteDeleteSelection: without rules a remote delete selects the
// edges holding a completed distribution of the version, with rules those
// the rules select; a dry run writes and sends nothing. Refused: a version
// that is unknown, OPEN or received, an on_success that is neither keep
// nor delete, rules that select no edge, and no rules where no edge holds
// the version.
func TestUnitRemoteDeleteSelection(t *testing.T) {
	g := newDistRig(t)
	distributed(t, g)
	ctx := t.Context()
	opened := len(g.tr.opened)

	res, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{DryRun: true})
	if err != nil || res.Tracker != 0 || !slices.Equal(res.Sites, []Site{{ServiceID: "jfrt@lisbon", Name: "edge-lisbon", Type: SiteEdge}}) {
		t.Fatalf("no rules: %+v, %v", res, err)
	}
	res, err = g.d.Delete(ctx, admin, "app", "1", DeleteRequest{
		DryRun: true, Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}, OnSuccess: model.OnSuccessDelete,
	})
	if err != nil || len(res.Sites) != 2 {
		t.Fatalf("every edge: %+v, %v", res, err)
	}
	if trackers, _ := g.store.Distribution().Trackers(ctx, "app", "1"); len(trackers) != 1 || len(g.tr.opened) != opened {
		t.Fatalf("a dry run wrote %d trackers and opened %v", len(trackers), g.tr.opened)
	}

	g.version(t, "app", "2", model.BundleSigned)
	g.version(t, "app", "open", model.BundleOpen)
	received := g.version(t, "app", "got", model.BundleSigned)
	received.Origin = model.BundleReceived
	must(t, g.store.Bundles().Update(ctx, received))
	for _, c := range []struct {
		version string
		req     DeleteRequest
		kind    error
		text    string
	}{
		{"none", DeleteRequest{}, kernel.ErrNotFound, "app/none does not exist"},
		{"open", DeleteRequest{}, kernel.ErrInvalid, "is not signed"},
		{"got", DeleteRequest{}, kernel.ErrInvalid, "was received from another instance"},
		{"1", DeleteRequest{OnSuccess: "archive"}, kernel.ErrInvalid, `on_success "archive" is not keep or delete`},
		{"1", DeleteRequest{Rules: []model.DistributionRule{{SiteName: "nowhere"}}}, kernel.ErrInvalid, "select no edge"},
		{"2", DeleteRequest{}, kernel.ErrInvalid, "Release bundle app/2 was distributed to no edge"},
	} {
		_, err := g.d.Delete(ctx, admin, "app", c.version, c.req)
		wantRefusal(t, err, c.kind, c.text)
	}
}

// TestUnitRemoteDeleteWhileDistributing: a remote delete selecting an edge
// the version is still being distributed to is refused, dry run or not,
// since the two streams are not ordered; an edge with no active
// distribution is not held back by another's, and an aborted distribution
// no longer holds the delete.
func TestUnitRemoteDeleteWhileDistributing(t *testing.T) {
	g := newDistRig(t)
	distributed(t, g)
	ctx := t.Context()
	g.d.Rand = ids(6, 9)
	if _, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-paris"}}}); err != nil {
		t.Fatal(err)
	}
	both := []model.DistributionRule{{CountryCodes: []string{"*"}}}
	for _, dry := range []bool{true, false} {
		_, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{Rules: both, DryRun: dry})
		wantRefusal(t, err, kernel.ErrInvalid, "Release bundle app/1 is still being distributed to edge-paris")
	}
	if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{DryRun: true}); err != nil {
		t.Fatalf("lisbon alone: %v", err)
	}
	if _, err := g.d.Abort(ctx, admin, "app", "1"); err != nil {
		t.Fatal(err)
	}
	if res, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{Rules: both}); err != nil || res.Tracker != 9 {
		t.Fatalf("after the abort: %+v, %v", res, err)
	}
}

// TestUnitRemoteDeleteKeep: a remote delete creates a delete tracker with
// one In queue job per edge, sends each a delete entry naming the version
// and complete, reads In progress once the edge acknowledges the delete
// entry, and with on_success keep leaves the version once it completes.
func TestUnitRemoteDeleteKeep(t *testing.T) {
	g := newDistRig(t)
	distributed(t, g)
	rm := &removals{}
	g.d.RemoveSource, g.d.Rand = rm.remove, ids(9)
	ctx := t.Context()

	res, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{})
	if err != nil || res.Tracker != 9 || len(res.Sites) != 1 {
		t.Fatalf("delete: %+v, %v", res, err)
	}
	s := "distribution:9:jfrt@lisbon"
	entries := g.tr.entries[s]
	if len(entries) != 2 || entries[0].Type != releasesapi.EntryDelete || entries[1].Type != releasesapi.EntryComplete ||
		!slices.Contains(g.tr.woken, s) {
		t.Fatalf("entries %+v, woken %v", entries, g.tr.woken)
	}
	if d := decode[releasesapi.DeleteEntry](t, entries[0]); d.TrackerID != 9 || d.Name != "app" || d.Version != "1" {
		t.Fatalf("delete entry %+v", d)
	}
	v, err := g.d.Tracker(ctx, admin, "app", "1", 9)
	if err != nil || v.Tracker.Kind != model.TrackerDelete || v.Tracker.OnSuccess != model.OnSuccessKeep ||
		v.Status != model.JobInQueue || v.Jobs[0].TotalFiles != 2 || v.Jobs[0].TotalBytes != 15 {
		t.Fatalf("queued: %+v, %v", v, err)
	}
	g.tr.progress[s] = [2]int64{2, 1}
	if v, _ := g.d.Tracker(ctx, admin, "app", "1", 9); v.Status != model.JobInProgress || v.Jobs[0].DistributedFiles != 0 {
		t.Fatalf("acknowledged: %+v", v)
	}
	must(t, g.d.Received(ctx, "jfrt@lisbon", s, releasesapi.StatusEntry{
		V: 1, Status: releasesapi.StatusCompleted, TotalFiles: 2, DistributedFiles: 2,
	}))
	if v, _ := g.d.Tracker(ctx, admin, "app", "1", 9); v.Status != model.JobCompleted || v.Tracker.Finished.IsZero() {
		t.Fatalf("completed: %+v", v)
	}
	if _, err := g.store.Bundles().Get(ctx, "app", "1"); err != nil || len(rm.asked) != 0 {
		t.Fatalf("keep removed the version: %v, %v", err, rm.asked)
	}
}

// TestUnitRemoteDeleteOnSuccess: with on_success delete the version's
// removal is queued once every job completed, not before, and runs through
// RemoveSource; without a queue it runs at once. A failed edge keeps the
// version.
func TestUnitRemoteDeleteOnSuccess(t *testing.T) {
	ctx := t.Context()
	both := []model.DistributionRule{{CountryCodes: []string{"*"}}}
	t.Run("queued once every edge completed", func(t *testing.T) {
		g := newDistRig(t)
		distributed(t, g)
		rm, q := &removals{}, &queued{}
		g.d.RemoveSource, g.d.Work, g.d.Rand = rm.remove, q, ids(9)
		if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{Rules: both, OnSuccess: model.OnSuccessDelete}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		if len(q.items) != 0 {
			t.Fatalf("queued with paris still running: %+v", q.items)
		}
		must(t, g.d.Received(ctx, "jfrt@paris", "distribution:9:jfrt@paris", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		if len(q.items) != 1 || q.items[0].Key != "9" || len(rm.asked) != 0 {
			t.Fatalf("queued %+v, removed %v", q.items, rm.asked)
		}
		must(t, g.d.RunRemoveSource(ctx, q.items[0]))
		if !slices.Equal(rm.asked, []string{"app/1"}) {
			t.Fatalf("removed %v", rm.asked)
		}
	})
	t.Run("without a queue", func(t *testing.T) {
		g := newDistRig(t)
		distributed(t, g)
		rm := &removals{}
		g.d.RemoveSource, g.d.Rand = rm.remove, ids(9)
		if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{OnSuccess: model.OnSuccessDelete}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		if !slices.Equal(rm.asked, []string{"app/1"}) {
			t.Fatalf("removed %v", rm.asked)
		}
	})
	t.Run("a failed edge keeps the version", func(t *testing.T) {
		g := newDistRig(t)
		distributed(t, g)
		rm, q := &removals{}, &queued{}
		g.d.RemoveSource, g.d.Work, g.d.Rand = rm.remove, q, ids(9)
		if _, err := g.d.Delete(ctx, admin, "app", "1", DeleteRequest{Rules: both, OnSuccess: model.OnSuccessDelete}); err != nil {
			t.Fatal(err)
		}
		must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:9:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
		must(t, g.d.Received(ctx, "jfrt@paris", "distribution:9:jfrt@paris", releasesapi.StatusEntry{
			V: 1, Status: releasesapi.StatusFailed, GeneralError: releasesapi.GeneralRemoval,
		}))
		if v, _ := g.d.Tracker(ctx, admin, "app", "1", 9); v.Status != model.JobFailed || len(q.items) != 0 || len(rm.asked) != 0 {
			t.Fatalf("failed: %+v, queued %+v", v.Status, q.items)
		}
	})
}

// TestUnitRemoteDeleteRemoval: RunRemoveSource leaves a version the delete
// path refuses (a kept one) or that is already gone and reports nothing,
// returns a store failure for the queue to retry, and skips an item it
// cannot read or whose tracker is gone; without RemoveSource the version
// stays.
func TestUnitRemoteDeleteRemoval(t *testing.T) {
	g := newDistRig(t)
	distributed(t, g)
	ctx := t.Context()
	item := work.WorkItem{Kind: RemoveSourceKind, Key: "5", Payload: []byte(`{"tracker":5}`)}
	for _, c := range []struct {
		err  error
		fail bool
	}{
		{nil, false},
		{fmt.Errorf("release bundle app/1: %w", errors.New("the release bundle version is marked keep")), false},
		{kernel.ErrNotFound, false},
		{fmt.Errorf("%w: database gone", kernel.ErrStore), true},
	} {
		rm := &removals{err: c.err}
		g.d.RemoveSource = rm.remove
		err := g.d.RunRemoveSource(ctx, item)
		if (err != nil) != c.fail || len(rm.asked) != 1 {
			t.Fatalf("RemoveSource answering %v: %v, asked %v", c.err, err, rm.asked)
		}
	}
	rm := &removals{}
	g.d.RemoveSource = rm.remove
	for _, it := range []work.WorkItem{
		{Kind: RemoveSourceKind, Key: "x", Payload: []byte("{")},
		{Kind: RemoveSourceKind, Key: "6", Payload: []byte(`{"tracker":6}`)},
	} {
		if err := g.d.RunRemoveSource(ctx, it); err != nil || len(rm.asked) != 0 {
			t.Fatalf("%s: %v, asked %v", it.Key, err, rm.asked)
		}
	}
	g.d.RemoveSource = nil
	must(t, g.d.RunRemoveSource(ctx, item))
}

// TestUnitRemoteDeletePermissions: anyone but an administrator needs a
// destination permission with delete, distribute alone being refused
// before anything is read, on every edge selected.
func TestUnitRemoteDeletePermissions(t *testing.T) {
	g := newDistRig(t)
	distributed(t, g)
	ctx := t.Context()
	bob := kernel.Principal{Name: "bob"}
	g.perms.covered["edge-lisbon"] = ActionDistribute
	if _, err := g.d.Delete(ctx, bob, "app", "1", DeleteRequest{DryRun: true}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("distribute alone: %v", err)
	}
	g.perms.covered["edge-lisbon"] = ActionDelete
	if _, err := g.d.Delete(ctx, bob, "app", "1", DeleteRequest{DryRun: true}); err != nil {
		t.Fatalf("delete on lisbon: %v", err)
	}
	all := DeleteRequest{DryRun: true, Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}}
	if _, err := g.d.Delete(ctx, bob, "app", "1", all); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("paris uncovered: %v", err)
	}
	g.perms.covered["edge-paris"] = ActionDelete | accessapi.ActionRead
	if _, err := g.d.Delete(ctx, bob, "app", "1", all); err != nil {
		t.Fatalf("both covered: %v", err)
	}
	if _, err := g.d.Delete(ctx, kernel.Principal{Anonymous: true}, "app", "1", all); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("anonymous: %v", err)
	}
}

// TestUnitRemoteDeleteVersionRead: once the version is gone its version
// read answers 404, for an administrator and for the distributor, while
// the tracker read still answers.
func TestUnitRemoteDeleteVersionRead(t *testing.T) {
	g := newDistRig(t)
	ctx := t.Context()
	ann := kernel.Principal{Name: "ann"}
	g.perms.covered["edge-lisbon"] = ActionDistribute
	g.version(t, "app", "1", model.BundleSigned)
	g.d.Rand = ids(5)
	if _, err := g.d.Distribute(ctx, ann, "app", "1", Request{Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}}}); err != nil {
		t.Fatal(err)
	}
	if views, err := g.d.Trackers(ctx, ann, "app", "1"); err != nil || len(views) != 1 {
		t.Fatalf("while the version exists: %d, %v", len(views), err)
	}
	must(t, g.store.Bundles().Delete(ctx, "app", "1"))
	for _, p := range []kernel.Principal{admin, ann} {
		_, err := g.d.Trackers(ctx, p, "app", "1")
		wantRefusal(t, err, kernel.ErrNotFound, "app/1 does not exist")
	}
	if v, err := g.d.Tracker(ctx, ann, "app", "1", 5); err != nil || v.VersionCreatedBy != "" {
		t.Fatalf("the tracker read: %+v, %v", v, err)
	}
}
