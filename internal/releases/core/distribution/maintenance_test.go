package distribution

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// clock is a settable clock for the rig's Distributor.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

var t0 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

// maintRig is a distribution rig on a clock the test moves.
func maintRig(t *testing.T, rnd ...uint64) (*distRig, *clock) {
	t.Helper()
	g := newDistRig(t, rnd...)
	c := &clock{at: t0}
	g.d.Now = c.now
	return g, c
}

// distributeTo distributes name/version, signed, to Lisbon now.
func (g *distRig) distributeTo(t *testing.T, name, version string) int64 {
	t.Helper()
	res, err := g.d.Distribute(t.Context(), admin, name, version, Request{
		Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}},
	})
	must(t, err)
	return res.Tracker
}

func (g *distRig) jobs(t *testing.T, id int64) []model.DistributionJob {
	t.Helper()
	jobs, err := g.store.Distribution().Jobs(t.Context(), id)
	must(t, err)
	return jobs
}

func (g *distRig) tracker(t *testing.T, id int64) model.DistributionTracker {
	t.Helper()
	tr, err := g.store.Distribution().Tracker(t.Context(), id)
	must(t, err)
	return tr
}

// TestUnitDynamicDistribution: a dynamic distribution names its version
// after the tracker it draws, creates it signed and distributes it to the
// edges its rules select, with the version's stream opened under that
// tracker.
func TestUnitDynamicDistribution(t *testing.T) {
	g := newDistRig(t, 7)
	var created []string
	g.d.CreateSigned = func(_ context.Context, name, version, project string, spec model.BundleSpec, passphrase string) error {
		created = append(created, name+"/"+version+" "+project+" "+spec.Queries[0].AQL+" "+passphrase)
		g.version(t, name, version, model.BundleSigned)
		return nil
	}
	res, err := g.d.Dynamic(t.Context(), admin, DynamicRequest{
		Rules: []model.DistributionRule{{SiteName: "edge-lisbon"}}, ProjectKey: "proj", Passphrase: "secret",
		Spec: model.BundleSpec{Queries: []model.BundleQuery{{AQL: "items.find()"}}},
	})
	must(t, err)
	if res.Name != "dynamic-7" || res.Version != DynamicVersion || res.Tracker != 7 ||
		len(res.Sites) != 1 || res.Sites[0].Name != "edge-lisbon" {
		t.Fatalf("result %+v", res)
	}
	if !slices.Equal(created, []string{"dynamic-7/1 proj items.find() secret"}) {
		t.Fatalf("created %v", created)
	}
	if !slices.Equal(g.tr.opened, []string{"distribution:7:jfrt@lisbon"}) {
		t.Fatalf("opened %v", g.tr.opened)
	}
	if b, err := g.store.Bundles().Get(t.Context(), "dynamic-7", "1"); err != nil || b.DistributedBy != "admin" {
		t.Fatalf("version %+v, %v", b, err)
	}
}

// TestUnitDynamicDistributionRefusals: rules that select no edge and a
// spec the creation refuses leave no version; a distribution that fails
// to start removes the version it created; without rules, as a caller who
// is not an administrator, and without creation the request is refused
// before anything is written.
func TestUnitDynamicDistributionRefusals(t *testing.T) {
	ctx := t.Context()
	spec := model.BundleSpec{Queries: []model.BundleQuery{{AQL: "items.find()"}}}
	rules := []model.DistributionRule{{SiteName: "*"}}
	g := newDistRig(t, 9, 10)
	calls := 0
	refused := errors.New("query 1 selects no artifacts")
	g.d.CreateSigned = func(_ context.Context, name, version, _ string, s model.BundleSpec, _ string) error {
		calls++
		if len(s.Queries) == 0 {
			return refused
		}
		g.version(t, name, version, model.BundleSigned)
		return nil
	}
	var removed []string
	g.d.RemoveSource = func(ctx context.Context, name, version string) error {
		removed = append(removed, name+"/"+version)
		return g.store.Bundles().Delete(ctx, name, version)
	}

	_, err := g.d.Dynamic(ctx, admin, DynamicRequest{Rules: []model.DistributionRule{{SiteName: "nowhere"}}, Spec: spec})
	wantRefusal(t, err, kernel.ErrInvalid, "The distribution rules select no edge")
	_, err = g.d.Dynamic(ctx, admin, DynamicRequest{Spec: spec})
	wantRefusal(t, err, kernel.ErrInvalid, "at least one distribution rule")
	_, err = g.d.Dynamic(ctx, admin, DynamicRequest{Rules: []model.DistributionRule{{Priority: "urgent"}}, Spec: spec})
	wantRefusal(t, err, kernel.ErrInvalid, `Priority "urgent"`)
	if _, err := g.d.Dynamic(ctx, kernel.Principal{Name: "dev"}, DynamicRequest{Rules: rules, Spec: spec}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller who is not an administrator: %v", err)
	}
	if calls != 0 {
		t.Fatalf("%d creations before the refusals", calls)
	}
	if _, err := g.d.Dynamic(ctx, admin, DynamicRequest{Rules: rules}); !errors.Is(err, refused) {
		t.Fatalf("a spec the creation refuses: %v", err)
	}

	g.tr.openErr = errors.New("transport down")
	if _, err := g.d.Dynamic(ctx, admin, DynamicRequest{Rules: rules, Spec: spec}); err == nil {
		t.Fatal("a distribution that cannot open its stream started")
	}
	if !slices.Equal(removed, []string{"dynamic-10/1"}) {
		t.Fatalf("removed %v", removed)
	}
	if page, _, err := g.store.Bundles().List(ctx, port.BundleFilter{}, port.BundlePage{}); err != nil || len(page) != 0 {
		t.Fatalf("versions left behind: %+v, %v", page, err)
	}

	g.d.CreateSigned = nil
	if _, err := g.d.Dynamic(ctx, admin, DynamicRequest{Rules: rules, Spec: spec}); !errors.Is(err, ErrNoDynamic) {
		t.Fatalf("without creation: %v", err)
	}
}

// TestUnitMaintenanceTokens: a token runs its own action once within its
// time; a reused, expired, missing, unknown or other-action token is
// refused, and an unknown action is refused at issue. Only administrators
// are served.
func TestUnitMaintenanceTokens(t *testing.T) {
	ctx := t.Context()
	g, c := maintRig(t)
	issue := func(a model.MaintenanceAction) string {
		t.Helper()
		token, err := g.d.IssueToken(ctx, admin, a)
		must(t, err)
		return token
	}
	unlock := issue(model.UnlockStuck)
	if _, err := g.d.StopAll(ctx, admin, unlock, true); err == nil {
		t.Fatal("an UNLOCK_STUCK token ran STOP_ALL")
	} else {
		wantRefusal(t, err, kernel.ErrInvalid, "The maintenance token is for UNLOCK_STUCK, not STOP_ALL")
	}
	// Refused for the other action, the token still runs its own.
	_, err := g.d.Unlock(ctx, admin, " "+unlock+"\n", true)
	must(t, err)
	_, err = g.d.Unlock(ctx, admin, unlock, true)
	wantRefusal(t, err, kernel.ErrInvalid, "unknown or was already used")
	_, err = g.d.Unlock(ctx, admin, "", true)
	wantRefusal(t, err, kernel.ErrInvalid, "A maintenance token is required")

	stop := issue(model.StopAll)
	c.at = t0.Add(TokenTTL)
	_, err = g.d.StopAll(ctx, admin, stop, true)
	wantRefusal(t, err, kernel.ErrInvalid, "The maintenance token expired")
	if _, err := g.d.StopAll(ctx, admin, issue(model.StopAll), true); err != nil {
		t.Fatalf("a token used within its time: %v", err)
	}

	_, err = g.d.IssueToken(ctx, admin, "RESTART")
	wantRefusal(t, err, kernel.ErrInvalid, `"RESTART" is not UNLOCK_STUCK or STOP_ALL`)
	user := kernel.Principal{Name: "dev"}
	if _, err := g.d.IssueToken(ctx, user, model.StopAll); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a token for a user: %v", err)
	}
	if _, err := g.d.IssueToken(ctx, kernel.Principal{Anonymous: true}, model.StopAll); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("a token for anonymous: %v", err)
	}
	if _, err := g.d.Unlock(ctx, user, "x", true); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("unlock by a user: %v", err)
	}
	if _, err := g.d.StopAll(ctx, user, "x", true); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("stop all by a user: %v", err)
	}
	if _, err := g.d.StuckDistributions(ctx, user); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("stuck list for a user: %v", err)
	}
	if _, err := g.d.RedistributeLastDays(ctx, user, LastDaysRequest{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("redistribution by a user: %v", err)
	}
}

// TestUnitStuckAndUnlock: a tracker is stuck once a job of it that is not
// final waited past the threshold with nothing acknowledged; a job whose
// edge acknowledged an entry, or one started within the threshold, is
// not. A dry run of UNLOCK_STUCK reports it and changes nothing; a run
// fails its jobs with "Unlocked by maintenance", cancels their streams and
// finishes the tracker.
func TestUnitStuckAndUnlock(t *testing.T) {
	ctx := t.Context()
	g, c := maintRig(t, 11, 12, 13)
	for _, v := range []string{"1", "2", "3"} {
		g.version(t, "app", v, model.BundleSigned)
	}
	stuck := g.distributeTo(t, "app", "1")
	moving := g.distributeTo(t, "app", "2")
	g.tr.progress["distribution:12:jfrt@lisbon"] = [2]int64{2, 1}
	c.at = t0.Add(DefaultStuckAfter - time.Minute)
	recent := g.distributeTo(t, "app", "3")
	c.at = t0.Add(DefaultStuckAfter)

	list, err := g.d.StuckDistributions(ctx, admin)
	must(t, err)
	if len(list) != 1 || list[0].Tracker.ID != stuck || list[0].Status != StuckQueued {
		t.Fatalf("stuck %+v", list)
	}
	g.d.StuckAfter = time.Minute
	list, err = g.d.StuckDistributions(ctx, admin)
	must(t, err)
	if len(list) != 2 || list[0].Tracker.ID != stuck || list[1].Tracker.ID != recent {
		t.Fatalf("stuck after a minute %+v", list)
	}
	g.d.StuckAfter = 0

	token, err := g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	dry, err := g.d.Unlock(ctx, admin, token, true)
	must(t, err)
	if len(dry) != 1 || dry[0].Tracker.ID != stuck || g.jobs(t, stuck)[0].Status != model.JobInQueue || len(g.tr.canceled) != 0 {
		t.Fatalf("dry run %+v changed %+v", dry, g.jobs(t, stuck))
	}

	token, err = g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	done, err := g.d.Unlock(ctx, admin, token, false)
	must(t, err)
	if len(done) != 1 || done[0].Tracker.ID != stuck {
		t.Fatalf("unlocked %+v", done)
	}
	j := g.jobs(t, stuck)[0]
	if j.Status != model.JobFailed || j.GeneralError != GeneralUnlocked || !j.Finished.Equal(c.at) {
		t.Fatalf("unlocked job %+v", j)
	}
	if tr := g.tracker(t, stuck); tr.Status != model.JobFailed || tr.Finished.IsZero() {
		t.Fatalf("unlocked tracker %+v", tr)
	}
	if !slices.Equal(g.tr.canceled, []string{"distribution:11:jfrt@lisbon"}) {
		t.Fatalf("canceled %v", g.tr.canceled)
	}
	for _, id := range []int64{moving, recent} {
		if jobs := g.jobs(t, id); jobs[0].Status != model.JobInQueue {
			t.Fatalf("tracker %d's job %+v", id, jobs[0])
		}
	}
	// An edge's later report does not change the unlocked job.
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:11:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	if j := g.jobs(t, stuck)[0]; j.Status != model.JobFailed {
		t.Fatalf("after a late report %+v", j)
	}
	list, err = g.d.StuckDistributions(ctx, admin)
	must(t, err)
	if len(list) != 0 {
		t.Fatalf("still stuck %+v", list)
	}
}

// TestUnitUnlockDiverged: a tracker one of whose jobs has a diverged
// stream is stuck at once, whatever the job's age and progress
// (DIST-RESET-01, #2414). A dry run, a refused token and an unlock whose
// Abandon fails change nothing and leave the token to run; the unlock
// fails only the diverged job, with "Distribution stream diverged",
// forgets its stream instead of cancelling it, and leaves the tracker's
// other job running, so the tracker settles only once that job reports.
// Before #2414 such a tracker was not listed while its job read In
// progress, and UNLOCK_STUCK ended every job of a listed tracker.
func TestUnitUnlockDiverged(t *testing.T) {
	ctx := t.Context()
	g, c := maintRig(t, 41, 42)
	g.version(t, "app", "1", model.BundleSigned)
	both, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}})
	must(t, err)
	const diverged, sibling = "distribution:41:jfrt@lisbon", "distribution:41:jfrt@paris"
	// Lisbon acknowledged the manifest before the source's backup was
	// taken; the restored source then found its stream diverged.
	g.tr.progress[diverged] = [2]int64{3, 3}
	g.tr.diverged = map[string]bool{diverged: true}
	g.tr.opened, g.tr.canceled = nil, nil

	list, err := g.d.StuckDistributions(ctx, admin)
	must(t, err)
	if len(list) != 1 || list[0].Tracker.ID != both.Tracker || list[0].Status != StuckInProgress {
		t.Fatalf("stuck %+v", list)
	}
	jobOf := func(stream string) model.DistributionJob {
		t.Helper()
		for _, j := range g.jobs(t, both.Tracker) {
			if j.Stream == stream {
				return j
			}
		}
		t.Fatalf("no job on %s", stream)
		return model.DistributionJob{}
	}
	unchanged := func(when string) {
		t.Helper()
		for _, s := range []string{diverged, sibling} {
			if j := jobOf(s); j.Status != model.JobInQueue || j.GeneralError != "" {
				t.Fatalf("%s: job on %s %+v", when, s, j)
			}
		}
		if len(g.tr.abandoned) != 0 || len(g.tr.canceled) != 0 || !g.tracker(t, both.Tracker).Finished.IsZero() {
			t.Fatalf("%s: abandoned %v, canceled %v", when, g.tr.abandoned, g.tr.canceled)
		}
	}

	token, err := g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	dry, err := g.d.Unlock(ctx, admin, token, true)
	must(t, err)
	if len(dry) != 1 || dry[0].Tracker.ID != both.Tracker {
		t.Fatalf("dry run %+v", dry)
	}
	unchanged("dry run")

	_, err = g.d.Unlock(ctx, admin, "not a token", false)
	wantRefusal(t, err, kernel.ErrInvalid, "unknown or was already used")
	if _, err := g.d.Unlock(ctx, kernel.Principal{Name: "dev"}, token, false); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("unlock by a user: %v", err)
	}
	unchanged("refused")

	token, err = g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	g.tr.abandonErr = errors.New("store down")
	if _, err := g.d.Unlock(ctx, admin, token, false); !errors.Is(err, g.tr.abandonErr) {
		t.Fatalf("unlock with Abandon failing: %v", err)
	}
	unchanged("failed")
	g.tr.abandonErr = nil

	c.at = t0.Add(time.Minute)
	done, err := g.d.Unlock(ctx, admin, token, false)
	must(t, err)
	if len(done) != 1 || done[0].Tracker.ID != both.Tracker {
		t.Fatalf("unlocked %+v", done)
	}
	if j := jobOf(diverged); j.Status != model.JobFailed || j.GeneralError != GeneralDiverged || !j.Finished.Equal(c.at) {
		t.Fatalf("diverged job %+v", j)
	}
	if j := jobOf(sibling); j.Status != model.JobInQueue || j.GeneralError != "" {
		t.Fatalf("sibling job %+v", j)
	}
	if !slices.Equal(g.tr.abandoned, []string{diverged}) || len(g.tr.canceled) != 0 {
		t.Fatalf("abandoned %v, canceled %v", g.tr.abandoned, g.tr.canceled)
	}
	if tr := g.tracker(t, both.Tracker); !tr.Finished.IsZero() {
		t.Fatalf("tracker finished with a job running: %+v", tr)
	}
	delete(g.tr.diverged, diverged)
	if list, err := g.d.StuckDistributions(ctx, admin); err != nil || len(list) != 0 {
		t.Fatalf("stuck after the unlock %+v, %v", list, err)
	}
	must(t, g.d.Received(ctx, "jfrt@paris", sibling, releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	if tr := g.tracker(t, both.Tracker); tr.Status != model.JobFailed || tr.Finished.IsZero() {
		t.Fatalf("tracker once its other job reported %+v", tr)
	}
}

// TestUnitUnlockDivergedAndAged: a tracker stuck by age that also has a
// diverged job is unlocked as before for its other jobs, which fail with
// "Unlocked by maintenance" and are cancelled, while the diverged job's
// stream is forgotten and the job fails with "Distribution stream
// diverged".
func TestUnitUnlockDivergedAndAged(t *testing.T) {
	ctx := t.Context()
	g, c := maintRig(t, 51)
	g.version(t, "app", "1", model.BundleSigned)
	both, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}})
	must(t, err)
	const diverged, aged = "distribution:51:jfrt@lisbon", "distribution:51:jfrt@paris"
	g.tr.diverged = map[string]bool{diverged: true}
	c.at = t0.Add(DefaultStuckAfter)
	token, err := g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	done, err := g.d.Unlock(ctx, admin, token, false)
	must(t, err)
	if len(done) != 1 || done[0].Status != StuckQueued {
		t.Fatalf("unlocked %+v", done)
	}
	for _, j := range g.jobs(t, both.Tracker) {
		want := map[string]string{diverged: GeneralDiverged, aged: GeneralUnlocked}[j.Stream]
		if j.Status != model.JobFailed || j.GeneralError != want {
			t.Fatalf("job on %s %+v, want %q", j.Stream, j, want)
		}
	}
	if !slices.Equal(g.tr.abandoned, []string{diverged}) || !slices.Equal(g.tr.canceled, []string{aged}) {
		t.Fatalf("abandoned %v, canceled %v", g.tr.abandoned, g.tr.canceled)
	}
	if tr := g.tracker(t, both.Tracker); tr.Status != model.JobFailed || tr.Finished.IsZero() {
		t.Fatalf("tracker %+v", tr)
	}
}

// TestUnitUnlockDivergedFaults: a failure to read a stream's divergence
// fails the listing and the unlock, which changes nothing; a diverged
// stream the transport no longer knows still ends its job; without a
// transport nothing reads as diverged.
func TestUnitUnlockDivergedFaults(t *testing.T) {
	ctx := t.Context()
	g, _ := maintRig(t, 61)
	g.version(t, "app", "1", model.BundleSigned)
	id := g.distributeTo(t, "app", "1")
	const stream = "distribution:61:jfrt@lisbon"
	g.tr.diverged = map[string]bool{stream: true}

	g.tr.divergedErr = errors.New("store down")
	if _, err := g.d.StuckDistributions(ctx, admin); !errors.Is(err, g.tr.divergedErr) {
		t.Fatalf("listing: %v", err)
	}
	token, err := g.d.IssueToken(ctx, admin, model.UnlockStuck)
	must(t, err)
	if _, err := g.d.Unlock(ctx, admin, token, false); !errors.Is(err, g.tr.divergedErr) {
		t.Fatalf("unlock: %v", err)
	}
	g.tr.divergedErr = nil

	g.tr.abandonErr = kernel.ErrNotFound
	done, err := g.d.Unlock(ctx, admin, token, false)
	must(t, err)
	if j := g.jobs(t, id)[0]; len(done) != 1 || j.Status != model.JobFailed || j.GeneralError != GeneralDiverged {
		t.Fatalf("unlocked %+v, job %+v", done, j)
	}

	g.d.Transport = nil
	if list, err := g.d.StuckDistributions(ctx, admin); err != nil || len(list) != 0 {
		t.Fatalf("without a transport %+v, %v", list, err)
	}
}

// TestUnitStopAll: a dry run counts the unfinished trackers, their jobs
// that are not final and those jobs' artifacts not yet distributed, and
// changes nothing; a run aborts every such job, cancelling its stream, and
// every unfinished tracker ends Failed.
func TestUnitStopAll(t *testing.T) {
	ctx := t.Context()
	g, _ := maintRig(t, 21, 22, 23)
	for _, v := range []string{"1", "2", "3"} {
		g.version(t, "app", v, model.BundleSigned)
	}
	g.distributeTo(t, "app", "1")
	both, err := g.d.Distribute(ctx, admin, "app", "2", Request{Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}})
	must(t, err)
	finished := g.distributeTo(t, "app", "3")
	must(t, g.d.Received(ctx, "jfrt@lisbon", "distribution:23:jfrt@lisbon", releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	// Lisbon acknowledged app/2's manifest and first artifact.
	g.tr.progress["distribution:22:jfrt@lisbon"] = [2]int64{3, 2}

	token, err := g.d.IssueToken(ctx, admin, model.StopAll)
	must(t, err)
	rep, err := g.d.StopAll(ctx, admin, token, true)
	must(t, err)
	if rep != (StopReport{Trackers: 2, Jobs: 3, Artifacts: 5}) {
		t.Fatalf("dry run %+v", rep)
	}
	if len(g.tr.canceled) != 0 || g.jobs(t, both.Tracker)[0].Status != model.JobInQueue {
		t.Fatal("a dry run changed a job")
	}

	token, err = g.d.IssueToken(ctx, admin, model.StopAll)
	must(t, err)
	rep, err = g.d.StopAll(ctx, admin, token, false)
	must(t, err)
	if rep != (StopReport{Flushed: true, Trackers: 2, Jobs: 3, Artifacts: 5}) {
		t.Fatalf("run %+v", rep)
	}
	for _, id := range []int64{21, both.Tracker} {
		tr := g.tracker(t, id)
		if tr.Status != model.JobFailed || tr.Finished.IsZero() {
			t.Fatalf("tracker %d %+v", id, tr)
		}
		for _, j := range g.jobs(t, id) {
			if status, general := j.Wire(); status != model.JobFailed || general != model.GeneralAborted {
				t.Fatalf("tracker %d's job %+v", id, j)
			}
		}
	}
	if tr := g.tracker(t, finished); tr.Status != model.JobCompleted {
		t.Fatalf("a finished tracker changed: %+v", tr)
	}
	if len(g.tr.canceled) != 3 {
		t.Fatalf("canceled %v", g.tr.canceled)
	}
}

// TestUnitStopAllDiverged: STOP_ALL aborts a job whose stream diverged
// like any other, but forgets its stream instead of cancelling it, since
// the abort entry Cancel appends could never be delivered; a failure to
// read divergence or forget the stream changes nothing and keeps the
// token, and a stream already gone is no failure.
func TestUnitStopAllDiverged(t *testing.T) {
	ctx := t.Context()
	g, _ := maintRig(t, 71, 72)
	g.version(t, "app", "1", model.BundleSigned)
	both, err := g.d.Distribute(ctx, admin, "app", "1", Request{Rules: []model.DistributionRule{{CountryCodes: []string{"*"}}}})
	must(t, err)
	const diverged, sibling = "distribution:71:jfrt@lisbon", "distribution:71:jfrt@paris"
	g.tr.diverged = map[string]bool{diverged: true}
	g.tr.canceled = nil

	token, err := g.d.IssueToken(ctx, admin, model.StopAll)
	must(t, err)
	for _, fault := range []*error{&g.tr.divergedErr, &g.tr.abandonErr} {
		*fault = errors.New("store down")
		if _, err := g.d.StopAll(ctx, admin, token, false); !errors.Is(err, *fault) {
			t.Fatalf("stop all: %v", err)
		}
		*fault = nil
		for _, j := range g.jobs(t, both.Tracker) {
			if j.Status != model.JobInQueue {
				t.Fatalf("a failed stop changed %+v", j)
			}
		}
	}

	rep, err := g.d.StopAll(ctx, admin, token, false)
	must(t, err)
	if rep != (StopReport{Flushed: true, Trackers: 1, Jobs: 2, Artifacts: 4}) {
		t.Fatalf("run %+v", rep)
	}
	if !slices.Equal(g.tr.abandoned, []string{diverged}) || !slices.Equal(g.tr.canceled, []string{sibling}) {
		t.Fatalf("abandoned %v, canceled %v", g.tr.abandoned, g.tr.canceled)
	}
	for _, j := range g.jobs(t, both.Tracker) {
		if status, general := j.Wire(); status != model.JobFailed || general != model.GeneralAborted {
			t.Fatalf("job %+v", j)
		}
	}
	if tr := g.tracker(t, both.Tracker); tr.Status != model.JobFailed || tr.Finished.IsZero() {
		t.Fatalf("tracker %+v", tr)
	}

	g.version(t, "app", "2", model.BundleSigned)
	gone := g.distributeTo(t, "app", "2")
	g.tr.diverged = map[string]bool{g.jobs(t, gone)[0].Stream: true}
	g.tr.abandonErr = kernel.ErrNotFound
	token, err = g.d.IssueToken(ctx, admin, model.StopAll)
	must(t, err)
	_, err = g.d.StopAll(ctx, admin, token, false)
	must(t, err)
	if j := g.jobs(t, gone)[0]; j.Status != model.JobAborted {
		t.Fatalf("job of a stream already gone %+v", j)
	}
}

// TestUnitRedistributeLastDays: the window's versions with a completed
// job are redistributed once each, oldest first, to the edge named; a
// version only failed, distributed outside the window or deleted since is
// not; bad dates, windows, priorities and edges are refused.
func TestUnitRedistributeLastDays(t *testing.T) {
	ctx := t.Context()
	g, c := maintRig(t, 31, 32, 33, 34, 35, 36, 37, 38)
	for _, v := range []string{"old", "1", "2", "failed", "gone"} {
		g.version(t, "app", v, model.BundleSigned)
	}
	b, err := g.store.Bundles().Get(ctx, "app", "1")
	must(t, err)
	b.StoringRepository = "release-bundles"
	must(t, g.store.Bundles().Update(ctx, b))
	complete := func(id int64) {
		t.Helper()
		must(t, g.d.Received(ctx, "jfrt@lisbon", g.jobs(t, id)[0].Stream, releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted}))
	}
	c.at = time.Date(2026, 11, 24, 23, 59, 0, 0, time.UTC)
	complete(g.distributeTo(t, "app", "old"))
	c.at = time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	complete(g.distributeTo(t, "app", "2"))
	c.at = time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	complete(g.distributeTo(t, "app", "1"))
	complete(g.distributeTo(t, "app", "2"))
	must(t, g.d.Received(ctx, "jfrt@lisbon", g.jobs(t, g.distributeTo(t, "app", "failed"))[0].Stream,
		releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusFailed}))
	complete(g.distributeTo(t, "app", "gone"))
	must(t, g.store.Bundles().Delete(ctx, "app", "gone"))
	c.at = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	g.tr.opened = nil
	got, err := g.d.RedistributeLastDays(ctx, admin, LastDaysRequest{
		Date: "2026-12-01", Days: 7, EdgeName: "edge-paris", Priority: model.PriorityHigh, AutoCreate: true,
	})
	must(t, err)
	if !slices.Equal(got, []string{"app/2", "release-bundles/app/1"}) {
		t.Fatalf("triggered %v", got)
	}
	if !slices.Equal(g.tr.opened, []string{"distribution:37:jfrt@paris", "distribution:38:jfrt@paris"}) {
		t.Fatalf("opened %v", g.tr.opened)
	}
	trackers, err := g.store.Distribution().Trackers(ctx, "app", "1")
	must(t, err)
	if tr := trackers[0]; tr.Priority != model.PriorityHigh || !tr.AutoCreateMissingRepositories ||
		len(tr.Rules) != 1 || tr.Rules[0].SiteName != "edge-paris" {
		t.Fatalf("redistribution tracker %+v", tr)
	}
	if jobs := g.jobs(t, trackers[0].ID); len(jobs) != 1 || jobs[0].PeerInstanceID != "jfrt@paris" {
		t.Fatalf("redistribution jobs %+v", jobs)
	}

	for _, c := range []struct {
		req  LastDaysRequest
		text string
	}{
		{LastDaysRequest{Date: "01/12/2026", Days: 1, EdgeName: "edge-paris"}, `Date "01/12/2026" is not YYYY-MM-DD`},
		{LastDaysRequest{Date: "2026-12-01", Days: 0, EdgeName: "edge-paris"}, "lastNumberOfDays 0 is not between 1 and 7"},
		{LastDaysRequest{Date: "2026-12-01", Days: 8, EdgeName: "edge-paris"}, "lastNumberOfDays 8 is not between 1 and 7"},
		{LastDaysRequest{Date: "2026-12-01", Days: 1, EdgeName: "edge-paris", Priority: "urgent"}, `Priority "urgent"`},
		{LastDaysRequest{Date: "2026-12-01", Days: 1, EdgeName: "edge-former"}, `Edge "edge-former" is unknown`},
		{LastDaysRequest{Date: "2026-12-01", Days: 1}, `Edge "" is unknown`},
	} {
		_, err := g.d.RedistributeLastDays(ctx, admin, c.req)
		wantRefusal(t, err, kernel.ErrInvalid, c.text)
	}
	if got, err := g.d.RedistributeLastDays(ctx, admin, LastDaysRequest{Date: "2026-11-01", Days: 1, EdgeName: "edge-paris"}); err != nil || len(got) != 0 {
		t.Fatalf("an empty window: %v, %v", got, err)
	}
}
