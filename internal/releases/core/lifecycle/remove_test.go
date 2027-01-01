package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

var errProtected = errors.New("a promotion that stands still holds the file")

// guarded makes the fake of the artifacts module refuse what the real one
// refuses once the protector is bound: a delete of, and a write over, a
// file that a live promotion holds with the content its row names. The
// module's own removals must therefore drop or mark their rows first.
func guarded(w *world) {
	w.items.before = func(ctx context.Context, op, repository, path string) error {
		if !w.db.InTx(ctx) {
			return fmt.Errorf("%s %s/%s outside a transaction", op, repository, path)
		}
		current, ok := w.items.files[repository+"/"+path]
		if !ok {
			return nil
		}
		rows, err := w.store.Store.Promotions().At(ctx, repository, path)
		if err != nil {
			return err //nolint:wrapcheck // the test's own store
		}
		for _, r := range rows {
			if r.Promotion.Status.Live() && r.File.Holds() && r.File.SHA256 == current.sha {
				return fmt.Errorf("%s %s/%s, held by the promotion of %s to %s: %w",
					op, repository, path, r.Promotion.Key, r.Promotion.Stage, errProtected)
			}
		}
		return nil
	}
}

// guardedWorld is a world whose fake refuses as the protector does.
func guardedWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	guarded(w)
	return w
}

// moving is a request that waits for a move of the world's version.
func (w *world) moving(stage string) PromoteRequest {
	r := w.to(stage)
	r.Operation = model.PromotionMove
	return r
}

// replacing records the version web/2.0.0, whose one file is the world's
// app/f1.txt with other content.
func (w *world) replacing() model.VersionKey {
	w.t.Helper()
	k := model.VersionKey{Repository: storing, Name: "web", Version: "2.0.0"}
	w.version(k, model.VersionCompleted, "", 1)
	files, _, err := w.store.Store.VersionFiles().List(w.t.Context(), k, windowOf(10))
	must(w.t, err)
	files[0].SHA256 = "sha-new"
	must(w.t, w.store.Store.VersionFiles().Replace(w.t.Context(), k, files))
	return k
}

// wantStage fails unless the version k is at stage by the promotion
// created at created, or at none when stage is "".
func (w *world) wantStage(step string, k model.VersionKey, stage string, created time.Time, status model.ReleaseStatus) {
	w.t.Helper()
	v := w.stored(k)
	if v.CurrentStage != stage || !v.CurrentPromotion.Equal(created) || v.ReleaseStatus != status {
		w.t.Fatalf("%s: the version is at %q by %s, %s; want %q by %s, %s",
			step, v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus, stage, created, status)
	}
}

func notFoundText(k model.VersionKey, created time.Time) string {
	return fmt.Sprintf("Promotion record not found, repository: %s, name: %s, version: %s, created: %d",
		k.Repository, k.Name, k.Version, created.UnixMilli())
}

// TestUnitProtector: a file is protected while a live promotion lists it
// with a row that holds, and it still has the content the row names; the
// newest such promotion is named. A folder answers with its first
// protected file, passing over rows whose file is gone or changed.
func TestUnitProtector(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	p := Protector{Store: w.store, Items: w.items}
	file := func(step, repository, path, bundle string) {
		t.Helper()
		got, found, err := p.Protected(ctx, repository, path)
		must(t, err)
		want := artifactsapi.Protection{}
		if bundle != "" {
			want = artifactsapi.Protection{Repository: repository, Path: path, BundleName: bundle, BundleVersion: "1.0.0"}
		}
		if found != (bundle != "") || got != want {
			t.Fatalf("%s: Protected(%s/%s) = %+v, %v; want %+v", step, repository, path, got, found, want)
		}
	}
	below := func(step, repository, folder, path, bundle string) {
		t.Helper()
		got, found, err := p.ProtectedBelow(ctx, repository, folder)
		must(t, err)
		want := artifactsapi.Protection{}
		if path != "" {
			want = artifactsapi.Protection{Repository: repository, Path: path, BundleName: bundle, BundleVersion: "1.0.0"}
		}
		if found != (path != "") || got != want {
			t.Fatalf("%s: ProtectedBelow(%s/%s) = %+v, %v; want %+v", step, repository, folder, got, found, want)
		}
	}

	file("before any promotion", "dev-a", "app/f0.txt", "")
	below("before any promotion", "dev-a", "", "", "")
	w.promoted("to DEV", w.to("DEV"))
	file("a placed file", "dev-a", "app/f0.txt", "app")
	file("a path no promotion lists", "dev-a", "app/other.txt", "")
	file("a repository that is no target", "qa-a", "app/f0.txt", "")
	below("a folder", "dev-a", "app", "app/f0.txt", "app")

	// Another bundle finds the same content there: the newer is named.
	web := w.other("web")
	r := w.to("DEV")
	r.Key = web
	second := w.promoted("another bundle", r)
	file("a file two promotions hold", "dev-a", "app/f0.txt", "web")

	// A row whose file is gone or holds other content protects nothing,
	// and a folder's answer passes it over.
	w.items.files["dev-a/app/f0.txt"] = held{sha: shaOther}
	delete(w.items.files, "dev-a/app/f1.txt")
	file("a file with other content", "dev-a", "app/f0.txt", "")
	file("a file that is gone", "dev-a", "app/f1.txt", "")
	below("the folder, past two rows that hold nothing", "dev-a", "app", "app/f2.txt", "web")
	below("the repository's root", "dev-a", "", "app/f2.txt", "web")
	below("the file itself", "dev-a", "app/f2.txt", "app/f2.txt", "web")
	below("a file that is gone, as a folder", "dev-a", "app/f1.txt", "", "")
	below("a folder no promotion lists", "dev-a", "none", "", "")
	below("a repository that is no target", "qa-a", "", "", "")

	// A move takes the version's rows; the other bundle's still hold.
	w.promoted("a move to QA", w.moving("QA"))
	file("a file the other bundle still holds", "dev-b", "app/f0.txt", "web")
	file("a file the move placed", "qa-a", "app/f0.txt", "app")

	// A promotion that failed holds nothing; one that is placing does.
	rec := w.recorded(web, second.Created)
	rec.Status = model.PromotionFailed
	must(t, w.store.Store.Promotions().Update(ctx, rec))
	file("a failed promotion's file", "dev-b", "app/f0.txt", "")
	below("a failed promotion's folder", "dev-b", "", "", "")
	rec.Status = model.PromotionStarted
	must(t, w.store.Store.Promotions().Update(ctx, rec))
	file("a started promotion's file", "dev-b", "app/f0.txt", "web")

	for _, call := range []string{"Promotions.At", "Items.SHA256"} {
		w.f.fail[call] = everyCall
		if _, _, err := p.Protected(ctx, "dev-b", "app/f0.txt"); !errors.Is(err, errFault) {
			t.Fatalf("Protected with a failing %s = %v", call, err)
		}
		if _, _, err := p.ProtectedBelow(ctx, "dev-b", ""); !errors.Is(err, errFault) {
			t.Fatalf("ProtectedBelow with a failing %s = %v", call, err)
		}
		clear(w.f.fail)
	}
	w.f.fail["Promotions.ProtectingBelow"] = everyCall
	if _, _, err := p.ProtectedBelow(ctx, "dev-b", ""); !errors.Is(err, errFault) {
		t.Fatalf("ProtectedBelow with a failing read of the rows = %v", err)
	}
}

// TestUnitDeletePromotion: deleting a promotion removes its record, the
// files it placed that no other live promotion holds, and the folders that
// empties, and gives the version the stage of its newest remaining
// COMPLETED promotion. A file that was at its target before stays.
func TestUnitDeletePromotion(t *testing.T) {
	w := guardedWorld(t)
	w.seed("dev-a/app/f0.txt", "sha0", nil)
	dev := w.promoted("to DEV", w.to("DEV"))
	again := w.promoted("to DEV again", w.to("DEV"))
	qa := w.promoted("to QA", w.to("QA"))
	prod := w.promoted("to PROD", w.to("PROD"))
	w.wantStage("after the promotions", w.key, "PROD", prod.Created, model.Released)
	all := slices.Concat(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2), at("prod-a", 0, 1, 2), at("qa-a", 0, 1, 2))

	// The newer of two promotions to one stage: the older still holds the
	// files, so none goes, and the stage stays.
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, again.Created))
	if len(w.items.deleted) != 0 || !slices.Equal(w.tree(), all) {
		t.Fatalf("deleting the newer promotion to DEV removed %q and left %q", w.items.deleted, w.tree())
	}
	w.wantStage("after the newer promotion to DEV went", w.key, "PROD", prod.Created, model.Released)

	// The release stage: the version is no longer released.
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, prod.Created))
	if !slices.Equal(w.items.deleted, []string{"prod-a/app/f0.txt", "prod-a/app/f1.txt", "prod-a/app/f2.txt"}) ||
		!slices.Equal(w.items.pruned, []string{"prod-a/app", "prod-a/app", "prod-a/app"}) {
		t.Fatalf("deleting the promotion to PROD removed %q and pruned %q", w.items.deleted, w.items.pruned)
	}
	w.wantStage("after the promotion to PROD went", w.key, "QA", qa.Created, model.PreRelease)

	// An older promotion: the stage is the newest remaining one's still.
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, dev.Created))
	if got, want := w.tree(), slices.Concat([]string{"dev-a/app/f0.txt sha0"}, at("qa-a", 0, 1, 2)); !slices.Equal(got, want) {
		t.Fatalf("deleting the promotion to DEV left %q, want %q", got, want)
	}
	w.wantStage("after the promotion to DEV went", w.key, "QA", qa.Created, model.PreRelease)

	must(t, w.svc.DeletePromotion(w.ctx(), w.key, qa.Created))
	if got := w.tree(); !slices.Equal(got, []string{"dev-a/app/f0.txt sha0"}) {
		t.Fatalf("deleting the last promotion left %q", got)
	}
	w.wantStage("after the last promotion went", w.key, "", time.Time{}, model.PreRelease)
	if got := w.promotions(w.key); len(got) != 0 {
		t.Fatalf("%d promotions are left", len(got))
	}
	w.settled("after every delete", w.key)

	// A second delete finds nothing.
	err := w.svc.DeletePromotion(w.ctx(), w.key, qa.Created)
	wantAnswer(t, "a second delete", err, http.StatusNotFound, notFoundText(w.key, qa.Created))
}

// TestUnitDeletePromotionRefusals: the refusals of a delete, in their
// order, none of which changes anything.
func TestUnitDeletePromotionRefusals(t *testing.T) {
	w := guardedWorld(t)
	dev := w.promoted("to DEV", w.to("DEV"))
	waiting := w.to("QA")
	waiting.Sync = false
	w.clock = w.clock.Add(time.Second)
	started, err := w.svc.Promote(w.ctx(), waiting)
	if err != nil || started.Status != model.PromotionStarted {
		t.Fatalf("a promotion that does not wait: %+v, %v", started, err)
	}
	bad := w.to("DEV")
	bad.OverwriteStrategy = "sometimes"
	w.clock = w.clock.Add(time.Second)
	failed, err := w.svc.Promote(w.ctx(), bad)
	if err == nil || failed.Status != model.PromotionFailed {
		t.Fatalf("an unknown overwrite strategy: %+v, %v", failed, err)
	}
	unknown := model.VersionKey{Repository: storing, Name: "nope", Version: "1.0.0"}
	never := promotedAt.Add(-time.Minute)
	tree, records := w.tree(), len(w.promotions(w.key))
	admin := w.asked
	const noDelete = "No permission to delete a Release Bundle in path: release-bundles-v2/"

	for _, tc := range []struct {
		name           string
		asked, current *accessapitest.Decider
		key            model.VersionKey
		created        time.Time
		status         int
		text           string
	}{
		{
			"no Delete on the bundle", holding(accessapi.ActionRead | accessapi.ActionWrite | accessapi.ActionExecute), nil,
			w.key, dev.Created, http.StatusForbidden, noDelete + "app",
		},
		{"no Read on the bundle", holding(accessapi.ActionDelete), nil, w.key, dev.Created, http.StatusForbidden, noDelete + "app"},
		{"no Delete, and no such promotion", holding(accessapi.ActionRead), nil, w.key, never, http.StatusForbidden, noDelete + "app"},
		{"no Delete, and no such version", holding(accessapi.ActionRead), nil, unknown, dev.Created, http.StatusForbidden, noDelete + "nope"},
		{
			"Delete lost since the request was admitted", admin, holding(accessapi.ActionRead), w.key, dev.Created,
			http.StatusForbidden, noDelete + "app",
		},
		{"no such version", admin, nil, unknown, dev.Created, http.StatusNotFound, notFoundText(unknown, dev.Created)},
		{"no such promotion", admin, nil, w.key, never, http.StatusNotFound, notFoundText(w.key, never)},
		{
			"a promotion that is placing its files", admin, nil, w.key, started.Created, http.StatusConflict,
			"Promotion of Release Bundle release-bundles-v2/app/1.0.0 is in progress",
		},
		{
			"no delete on a path it removes", without("dev-b", accessapi.ActionDelete), nil, w.key, dev.Created, http.StatusForbidden,
			"No permission to delete an artifact in path: dev-b/app/f0.txt",
		},
	} {
		w.asked, w.current = tc.asked, tc.asked
		if tc.current != nil {
			w.current = tc.current
		}
		err := w.svc.DeletePromotion(w.ctx(), tc.key, tc.created)
		wantAnswer(t, tc.name, err, tc.status, tc.text)
		if !slices.Equal(w.tree(), tree) || len(w.promotions(w.key)) != records {
			t.Fatalf("%s: the refusal changed the world: %q, %d promotions", tc.name, w.tree(), len(w.promotions(w.key)))
		}
	}
	w.asked, w.current = admin, admin

	// The authority that cannot be read is a fault.
	w.decideErr = errFault
	wantFault(t, "an authority that fails", w.svc.DeletePromotion(w.ctx(), w.key, dev.Created))
	w.decideErr = nil

	// A failed record lists no file and goes like any other.
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, failed.Created))
	if !slices.Equal(w.tree(), tree) || len(w.promotions(w.key)) != records-1 {
		t.Fatalf("deleting a failed record left %q, %d promotions", w.tree(), len(w.promotions(w.key)))
	}
	// The started promotion ends, and can then be deleted.
	for _, key := range w.work.keys {
		must(t, w.handle(key))
	}
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, started.Created))
	w.wantStage("after the promotion to QA went", w.key, "DEV", dev.Created, model.PreRelease)
	w.settled("after the deletes", w.key)
}

// TestUnitDeletePromotionAfterOverwrite: after a promotion replaced a file
// with the strategy "all", the older promotion lists the path and holds
// nothing there. Deleting the older leaves the file; deleting the newer
// removes it, whichever goes first.
func TestUnitDeletePromotionAfterOverwrite(t *testing.T) {
	arrange := func(t *testing.T) (w *world, web model.VersionKey, older, newer model.Promotion) {
		t.Helper()
		w = guardedWorld(t)
		older = w.promoted("to DEV", w.to("DEV"))
		web = w.replacing()
		r := w.to("DEV")
		r.Key, r.OverwriteStrategy = web, model.OverwriteAll
		newer = w.promoted("a replacement", r)
		return w, web, older, newer
	}
	replaced := []string{"dev-a/app/f1.txt sha-new", "dev-b/app/f1.txt sha-new"}

	t.Run("the older first", func(t *testing.T) {
		w, web, older, newer := arrange(t)
		must(t, w.svc.DeletePromotion(w.ctx(), w.key, older.Created))
		if got := w.tree(); !slices.Equal(got, replaced) {
			t.Fatalf("deleting the older promotion left %q, want %q", got, replaced)
		}
		must(t, w.svc.DeletePromotion(w.ctx(), web, newer.Created))
		if got := w.tree(); len(got) != 0 {
			t.Fatalf("deleting the newer promotion left %q", got)
		}
		w.settled("after both", w.key, web)
	})
	t.Run("the newer first", func(t *testing.T) {
		w, web, older, newer := arrange(t)
		must(t, w.svc.DeletePromotion(w.ctx(), web, newer.Created))
		want := slices.Concat(at("dev-a", 0, 2), at("dev-b", 0, 2))
		if got := w.tree(); !slices.Equal(got, want) {
			t.Fatalf("deleting the newer promotion left %q, want %q", got, want)
		}
		// The older promotion still lists the path it no longer holds.
		if got := len(w.rows(w.key, older.Created)); got != 6 {
			t.Fatalf("the older promotion keeps %d rows, want 6", got)
		}
		must(t, w.svc.DeletePromotion(w.ctx(), w.key, older.Created))
		if got := w.tree(); len(got) != 0 {
			t.Fatalf("deleting the older promotion left %q", got)
		}
		w.settled("after both", w.key, web)
	})
}

// TestUnitDeletePromotionOfMove: deleting a move does not put back what it
// took. The earlier promotion stays MOVED and lists nothing, so the
// version has no stage.
func TestUnitDeletePromotionOfMove(t *testing.T) {
	w := guardedWorld(t)
	dev := w.promoted("to DEV", w.to("DEV"))
	move := w.promoted("a move to QA", w.moving("QA"))
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, move.Created))
	if got := w.tree(); len(got) != 0 {
		t.Fatalf("deleting the move left %q", got)
	}
	if got := w.recorded(w.key, dev.Created); got.Status != model.PromotionMoved {
		t.Fatalf("the earlier promotion is %s", got.Status)
	}
	if got := w.rows(w.key, dev.Created); len(got) != 0 {
		t.Fatalf("the earlier promotion still lists %+v", got)
	}
	w.wantStage("after the move went", w.key, "", time.Time{}, model.PreRelease)
	w.settled("after the move went", w.key)
}

// TestUnitRemoveAll: the delete of a version takes every promotion of it
// and the files they placed, and leaves what another bundle holds and what
// was there before.
func TestUnitRemoveAll(t *testing.T) {
	w := guardedWorld(t)
	w.seed("dev-a/app/f0.txt", "sha0", nil)
	w.promoted("to DEV", w.to("DEV"))
	w.promoted("to DEV again", w.to("DEV"))
	w.promoted("a move to QA", w.moving("QA"))
	w.promoted("to DEV once more", w.to("DEV"))
	web := w.other("web")
	r := w.to("DEV")
	r.Key, r.IncludedRepositories = web, []string{"dev-b"}
	w.promoted("another bundle in dev-b", r)

	must(t, w.store.Tx(t.Context(), func(ctx context.Context) error { return w.svc.RemoveAll(ctx, w.key) }))
	if got := w.promotions(w.key); len(got) != 0 {
		t.Fatalf("%d promotions are left", len(got))
	}
	want := slices.Concat([]string{"dev-a/app/f0.txt sha0"}, at("dev-b", 0, 1, 2))
	if got := w.tree(); !slices.Equal(got, want) {
		t.Fatalf("the delete left %q, want %q", got, want)
	}
	w.settled("after the delete", w.key, web)

	// A version without a promotion has nothing to remove.
	must(t, w.store.Tx(t.Context(), func(ctx context.Context) error { return w.svc.RemoveAll(ctx, w.key) }))
}

// TestUnitRollback: a rollback reverses the version's newest COMPLETED
// promotion and answers the stage it left and the stage the version is
// then at.
func TestUnitRollback(t *testing.T) {
	w := guardedWorld(t)
	first := w.promoted("to DEV", w.to("DEV"))
	w.promoted("to DEV again", w.to("DEV"))
	w.promoted("to QA", w.to("QA"))
	from := func(stage string) RollbackRequest { return RollbackRequest{Key: w.key, FromStage: stage} }

	got, err := w.svc.RollbackPromotion(w.ctx(), from("QA"))
	must(t, err)
	if got != (Rollback{From: "QA", To: "DEV"}) {
		t.Fatalf("the rollback from QA = %+v", got)
	}
	if !slices.Equal(w.items.deleted, []string{"qa-a/app/f0.txt", "qa-a/app/f1.txt", "qa-a/app/f2.txt"}) ||
		!slices.Equal(w.items.pruned, []string{"qa-a/app", "qa-a/app", "qa-a/app"}) {
		t.Fatalf("the rollback from QA removed %q and pruned %q", w.items.deleted, w.items.pruned)
	}
	if got := len(w.promotions(w.key)); got != 2 {
		t.Fatalf("%d promotions after the rollback from QA, want 2", got)
	}

	// The newer of two promotions to DEV: the files the older placed stay.
	got, err = w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "DEV", OverwriteStrategy: RollbackLatest})
	must(t, err)
	if got != (Rollback{From: "DEV", To: "DEV"}) || !slices.Equal(w.tree(), slices.Concat(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2))) {
		t.Fatalf("the rollback of the newer promotion to DEV = %+v, leaving %q", got, w.tree())
	}
	w.wantStage("after two rollbacks", w.key, "DEV", first.Created, model.PreRelease)

	got, err = w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "DEV", OverwriteStrategy: RollbackSkip})
	must(t, err)
	if got != (Rollback{From: "DEV"}) || len(w.tree()) != 0 || len(w.promotions(w.key)) != 0 {
		t.Fatalf("the last rollback = %+v, leaving %q and %d promotions", got, w.tree(), len(w.promotions(w.key)))
	}
	w.wantStage("after the last rollback", w.key, "", time.Time{}, model.PreRelease)
	w.settled("after the rollbacks", w.key)
}

// TestUnitRollbackRefusals: the refusals of a rollback, in their order,
// none of which changes anything.
func TestUnitRollbackRefusals(t *testing.T) {
	w := guardedWorld(t)
	w.promoted("to DEV", w.to("DEV"))
	w.promoted("to QA", w.to("QA"))
	fresh := w.other("fresh")
	unknown := model.VersionKey{Repository: storing, Name: "nope", Version: "1.0.0"}
	tree, records := w.tree(), len(w.promotions(w.key))
	admin := w.asked
	const (
		bundle   = "release-bundles-v2/app"
		version  = bundle + "/1.0.0"
		noneText = "No promotions found to rollback Release Bundle: release-bundles-v2/"
		failed   = "Failed to rollback from QA Release Bundle: " + version
	)
	read, run := accessapi.ActionRead, accessapi.ActionExecute

	for _, tc := range []struct {
		name           string
		asked, current *accessapitest.Decider
		in             RollbackRequest
		status         int
		text           string
	}{
		{
			"no Read", holding(accessapi.ActionDelete | run), nil,
			RollbackRequest{Key: w.key, FromStage: "QA"},
			http.StatusForbidden, "No permission to read a Release Bundle in path: " + bundle,
		},
		{
			"no distribute", holding(read | accessapi.ActionDelete | accessapi.ActionWrite), nil,
			RollbackRequest{Key: w.key, FromStage: "QA"},
			http.StatusForbidden, "No permission to distribute a Release Bundle in path: " + bundle,
		},
		{
			"no Delete", holding(read | run), nil,
			RollbackRequest{Key: w.key, FromStage: "QA"},
			http.StatusForbidden, "No permission to delete a Release Bundle in path: " + bundle,
		},
		{
			"no Delete, no stage and no such version", holding(read | run), nil,
			RollbackRequest{Key: unknown},
			http.StatusForbidden, "No permission to delete a Release Bundle in path: release-bundles-v2/nope",
		},
		{
			"Delete lost since the request was admitted", admin, holding(read | run),
			RollbackRequest{Key: w.key, FromStage: "QA"},
			http.StatusForbidden, "No permission to delete a Release Bundle in path: " + bundle,
		},
		{"no stage", admin, nil, RollbackRequest{Key: w.key}, http.StatusBadRequest, "Parameter from_stage must be provided"},
		{"no such version", admin, nil, RollbackRequest{Key: unknown, FromStage: "QA"}, http.StatusBadRequest, noneText + "nope/1.0.0"},
		{"a version never promoted", admin, nil, RollbackRequest{Key: fresh, FromStage: "QA"}, http.StatusBadRequest, noneText + "fresh/1.0.0"},
		{
			"another stage", admin, nil,
			RollbackRequest{Key: w.key, FromStage: "DEV"},
			http.StatusBadRequest,
			"Invalid rollback request for Release Bundle " + version + ": the latest promotion is at the stage QA, not DEV",
		},
		{
			"the stage in another case", admin, nil,
			RollbackRequest{Key: w.key, FromStage: "qa"},
			http.StatusBadRequest,
			"Invalid rollback request for Release Bundle " + version + ": the latest promotion is at the stage QA, not qa",
		},
		{
			"a strategy that is none", admin, nil,
			RollbackRequest{Key: w.key, FromStage: "QA", OverwriteStrategy: "sometimes"},
			http.StatusBadRequest, failed,
		},
		{
			"another stage and a strategy that is none", admin, nil,
			RollbackRequest{Key: w.key, FromStage: "DEV", OverwriteStrategy: "sometimes"},
			http.StatusBadRequest,
			"Invalid rollback request for Release Bundle " + version + ": the latest promotion is at the stage QA, not DEV",
		},
		{
			"no delete on a path it removes", without("qa-a", accessapi.ActionDelete), nil,
			RollbackRequest{Key: w.key, FromStage: "QA"},
			http.StatusForbidden, failed,
		},
	} {
		w.asked, w.current = tc.asked, tc.asked
		if tc.current != nil {
			w.current = tc.current
		}
		_, err := w.svc.RollbackPromotion(w.ctx(), tc.in)
		wantAnswer(t, tc.name, err, tc.status, tc.text)
		if !slices.Equal(w.tree(), tree) || len(w.promotions(w.key)) != records {
			t.Fatalf("%s: the refusal changed the world: %q, %d promotions", tc.name, w.tree(), len(w.promotions(w.key)))
		}
	}
	w.asked, w.current = admin, admin

	w.decideErr = errFault
	_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
	wantFault(t, "an authority that fails", err)
	w.decideErr = nil

	// A promotion to the stage that is still placing its files.
	waiting := w.to("PROD")
	waiting.Sync = false
	w.clock = w.clock.Add(time.Second)
	started, err := w.svc.Promote(w.ctx(), waiting)
	if err != nil || started.Status != model.PromotionStarted {
		t.Fatalf("a promotion that does not wait: %+v, %v", started, err)
	}
	_, err = w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "PROD"})
	wantAnswer(t, "a promotion in progress", err, http.StatusConflict, "Promotion of Release Bundle "+version+" is in progress")
	// It does not refuse the rollback of the promotion before it.
	got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
	must(t, err)
	if got != (Rollback{From: "QA", To: "DEV"}) {
		t.Fatalf("a rollback beside a promotion in progress = %+v", got)
	}
	for _, key := range w.work.keys {
		must(t, w.handle(key))
	}
	w.settled("after the promotion ended", w.key)
}

// movedWorld is a world whose version was copied to DEV, with one added
// property, and then moved to QA. After the move, at two of the paths it
// emptied: another bundle's file with other content at dev-a/app/f1.txt,
// and the same content, deployed by somebody, at dev-b/app/f2.txt.
func movedWorld(t *testing.T) (w *world, web model.VersionKey, dev, held model.Promotion) {
	t.Helper()
	w = guardedWorld(t)
	r := w.to("DEV")
	r.Properties = []model.Property{{Key: "added", Values: []string{"1"}}}
	dev = w.promoted("to DEV", r)
	w.promoted("a move to QA", w.moving("QA"))
	if got := w.tree(); !slices.Equal(got, at("qa-a", 0, 1, 2)) {
		t.Fatalf("after the move the repositories hold %q", got)
	}
	web = w.replacing()
	r = w.to("DEV")
	r.Key, r.IncludedRepositories = web, []string{"dev-a"}
	held = w.promoted("another bundle at dev-a", r)
	w.seed("dev-b/app/f2.txt", "sha2", map[string][]string{"mine": {"yes"}})
	return w, web, dev, held
}

// TestUnitRollbackOfMove: rolling a move back puts the files it took back
// at the earlier stage, with their recorded properties and the ones that
// promotion added, and that promotion is COMPLETED and holds them again.
// Other content at such a path stays under "skip" and "latest", and the
// earlier promotion then no longer lists the path; "all" replaces it, also
// when another bundle's promotion holds it. The same content, which
// somebody deployed, is held again without being the promotion's own.
func TestUnitRollbackOfMove(t *testing.T) {
	putBack := map[string][]string{"build.name": {"app"}, "k": {"0"}, "added": {"1"}}
	for _, strategy := range []string{"", RollbackSkip, RollbackLatest} {
		t.Run("strategy "+strategy, func(t *testing.T) {
			w, web, dev, held := movedWorld(t)
			got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA", OverwriteStrategy: strategy})
			must(t, err)
			if got != (Rollback{From: "QA", To: "DEV"}) {
				t.Fatalf("the rollback = %+v", got)
			}
			want := slices.Concat(
				[]string{"dev-a/app/f0.txt sha0", "dev-a/app/f1.txt sha-new", "dev-a/app/f2.txt sha2"}, at("dev-b", 0, 1, 2),
			)
			if got := w.tree(); !slices.Equal(got, want) {
				t.Fatalf("after the rollback the repositories hold %q, want %q", got, want)
			}
			rows := slices.Concat(
				placedBy(true, []string{"dev-a"}, 0, 2), placedBy(true, []string{"dev-b"}, 0, 1), placedBy(false, []string{"dev-b"}, 2),
			)
			if diff := cmp.Diff(rows, w.rows(w.key, dev.Created)); diff != "" {
				t.Fatalf("the earlier promotion's files (-want +got):\n%s", diff)
			}
			if got := w.recorded(w.key, dev.Created); got.Status != model.PromotionCompleted {
				t.Fatalf("the earlier promotion is %s", got.Status)
			}
			if got := w.rows(web, held.Created); len(got) != 1 || !got[0].Holds() {
				t.Fatalf("the other bundle's file: %+v", got)
			}
			if diff := cmp.Diff(putBack, w.items.files["dev-a/app/f0.txt"].props); diff != "" {
				t.Fatalf("the properties of a file put back (-want +got):\n%s", diff)
			}
			// Content that was there already is left as it is.
			if diff := cmp.Diff(map[string][]string{"mine": {"yes"}}, w.items.files["dev-b/app/f2.txt"].props); diff != "" {
				t.Fatalf("the properties of a file that was there (-want +got):\n%s", diff)
			}
			w.wantStage("after the rollback", w.key, "DEV", dev.Created, model.PreRelease)
			w.settled("after the rollback", w.key, web)

			// So it outlives the promotion that holds it again.
			must(t, w.svc.DeletePromotion(w.ctx(), w.key, dev.Created))
			if got, want := w.tree(), []string{"dev-a/app/f1.txt sha-new", "dev-b/app/f2.txt sha2"}; !slices.Equal(got, want) {
				t.Fatalf("after the delete of the earlier promotion the repositories hold %q, want %q", got, want)
			}
			w.settled("after the delete", w.key, web)
		})
	}

	t.Run("strategy all", func(t *testing.T) {
		w, web, dev, held := movedWorld(t)
		got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA", OverwriteStrategy: RollbackAll})
		must(t, err)
		if got != (Rollback{From: "QA", To: "DEV"}) {
			t.Fatalf("the rollback = %+v", got)
		}
		if got, want := w.tree(), slices.Concat(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2)); !slices.Equal(got, want) {
			t.Fatalf("after the rollback the repositories hold %q, want %q", got, want)
		}
		rows := slices.Concat(
			placedBy(true, []string{"dev-a"}, 0, 1, 2), placedBy(true, []string{"dev-b"}, 0, 1), placedBy(false, []string{"dev-b"}, 2),
		)
		if diff := cmp.Diff(rows, w.rows(w.key, dev.Created)); diff != "" {
			t.Fatalf("the earlier promotion's files (-want +got):\n%s", diff)
		}
		if got := w.rows(web, held.Created); len(got) != 1 || !got[0].Overwritten {
			t.Fatalf("the other bundle's file is not marked replaced: %+v", got)
		}
		replaced := map[string][]string{
			"build.name": {"app"}, "k": {"1"}, "added": {"1"}, model.OverwrittenByProperty: {"default/app:1.0.0"},
		}
		if diff := cmp.Diff(replaced, w.items.files["dev-a/app/f1.txt"].props); diff != "" {
			t.Fatalf("the properties of the file that replaced other content (-want +got):\n%s", diff)
		}
		w.settled("after the rollback", w.key, web)
	})

	t.Run("a missing right on a path", func(t *testing.T) {
		const refusal = "Failed to rollback from QA Release Bundle: release-bundles-v2/app/1.0.0"
		for _, tc := range []struct {
			name     string
			caller   *accessapitest.Decider
			strategy string
		}{
			{"write where a file is put back", without("dev-b", accessapi.ActionWrite), RollbackSkip},
			{"delete where a file is replaced", without("dev-a", accessapi.ActionDelete), RollbackAll},
			{"write where a file is replaced", without("dev-a", accessapi.ActionWrite), RollbackAll},
		} {
			w, web, _, _ := movedWorld(t)
			tree := w.tree()
			w.asked, w.current = tc.caller, tc.caller
			_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA", OverwriteStrategy: tc.strategy})
			wantAnswer(t, tc.name, err, http.StatusForbidden, refusal)
			if !slices.Equal(w.tree(), tree) || len(w.promotions(w.key)) != 2 {
				t.Fatalf("%s: the refusal changed the world: %q", tc.name, w.tree())
			}
			w.settled(tc.name, w.key, web)
		}
		// Delete on a path that keeps its content is not asked.
		w, _, _, _ := movedWorld(t)
		caller := without("dev-a", accessapi.ActionDelete)
		w.asked, w.current = caller, caller
		_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
		must(t, err)
	})
}

// TestUnitRollbackOfMoveWithinStage: a move to the stage the version is at
// leaves the files where they are, held by the move. Rolling it back gives
// them to the earlier promotion again and removes none.
func TestUnitRollbackOfMoveWithinStage(t *testing.T) {
	w := guardedWorld(t)
	dev := w.promoted("to DEV", w.to("DEV"))
	w.promoted("a move to DEV", w.moving("DEV"))
	got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "DEV"})
	must(t, err)
	if got != (Rollback{From: "DEV", To: "DEV"}) || len(w.items.deleted) != 0 {
		t.Fatalf("the rollback = %+v, removing %q", got, w.items.deleted)
	}
	if got, want := w.tree(), slices.Concat(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2)); !slices.Equal(got, want) {
		t.Fatalf("after the rollback the repositories hold %q", got)
	}
	if diff := cmp.Diff(placedBy(true, devTargets, 0, 1, 2), w.rows(w.key, dev.Created)); diff != "" {
		t.Fatalf("the earlier promotion's files (-want +got):\n%s", diff)
	}
	w.wantStage("after the rollback", w.key, "DEV", dev.Created, model.PreRelease)
	w.settled("after the rollback", w.key)
}

// TestUnitRollbackAfterDeletedMove: a rollback puts back only what the
// move it reverses took. After a copy, a move, the delete of that move and
// another move, rolling the second move back restores nothing of the
// copy's.
func TestUnitRollbackAfterDeletedMove(t *testing.T) {
	w := guardedWorld(t)
	dev := w.promoted("to DEV", w.to("DEV"))
	first := w.promoted("a move to QA", w.moving("QA"))
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, first.Created))
	w.promoted("a move to PROD", w.moving("PROD"))
	if got := w.tree(); !slices.Equal(got, at("prod-a", 0, 1, 2)) {
		t.Fatalf("after the second move the repositories hold %q", got)
	}
	got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "PROD", OverwriteStrategy: RollbackAll})
	must(t, err)
	if got != (Rollback{From: "PROD"}) || len(w.tree()) != 0 {
		t.Fatalf("the rollback = %+v, leaving %q", got, w.tree())
	}
	if rec := w.recorded(w.key, dev.Created); rec.Status != model.PromotionMoved || len(w.rows(w.key, dev.Created)) != 0 {
		t.Fatalf("the copy is %s with %d rows", rec.Status, len(w.rows(w.key, dev.Created)))
	}
	w.wantStage("after the rollback", w.key, "", time.Time{}, model.PreRelease)
	w.settled("after the rollback", w.key)
}

// TestUnitRemovalFaults: a delete, a rollback and the removal of a
// version's promotions are one transaction each. Whichever call of theirs
// fails, the answer is the fault and the world is as it was.
func TestUnitRemovalFaults(t *testing.T) {
	web := model.VersionKey{Repository: storing, Name: "web", Version: "2.0.0"}
	rollback := func(strategy string) func(w *world) error {
		return func(w *world) error {
			_, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA", OverwriteStrategy: strategy})
			return err
		}
	}
	moved := func(w *world) {
		r := w.to("DEV")
		r.Properties = []model.Property{{Key: "added", Values: []string{"1"}}}
		w.promoted("to DEV", r)
		w.promoted("a move to QA", w.moving("QA"))
		k := w.replacing()
		r = w.to("DEV")
		r.Key, r.IncludedRepositories = k, []string{"dev-a"}
		w.promoted("another bundle at dev-a", r)
	}
	for _, scenario := range []struct {
		name    string
		arrange func(w *world)
		act     func(w *world) error
		// kinds is the least number of kinds of call the run must make.
		kinds int
	}{
		{"the delete of a promotion", func(w *world) {
			w.promoted("to DEV", w.to("DEV"))
			w.promoted("to QA", w.to("QA"))
		}, func(w *world) error {
			return w.svc.DeletePromotion(w.ctx(), w.key, w.promotions(w.key)[0].Created)
		}, 12},
		{"the delete of a move", func(w *world) {
			w.promoted("to DEV", w.to("DEV"))
			w.promoted("a move to QA", w.moving("QA"))
		}, func(w *world) error {
			return w.svc.DeletePromotion(w.ctx(), w.key, w.promotions(w.key)[0].Created)
		}, 10},
		{"the rollback of a move that keeps other content", moved, rollback(RollbackSkip), 14},
		{"the rollback of a move that replaces other content", moved, rollback(RollbackAll), 15},
		{"the removal of a version's promotions", func(w *world) {
			w.promoted("to DEV", w.to("DEV"))
			w.promoted("to QA", w.to("QA"))
		}, func(w *world) error {
			return w.store.Tx(w.t.Context(), func(ctx context.Context) error { return w.svc.RemoveAll(ctx, w.key) })
		}, 6},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			clean := guardedWorld(t)
			scenario.arrange(clean)
			clear(clean.f.calls)
			must(t, scenario.act(clean))
			clean.settled("without a fault", clean.key, web)
			if len(clean.f.calls) < scenario.kinds {
				t.Fatalf("the run made calls of %d kinds only: %v", len(clean.f.calls), clean.f.calls)
			}
			for call, n := range clean.f.calls {
				for at := 1; at <= n; at++ {
					step := fmt.Sprintf("call %d of %s", at, call)
					w := guardedWorld(t)
					scenario.arrange(w)
					tree, records := w.tree(), len(w.promotions(w.key))
					clear(w.f.calls)
					w.f.fail[call] = at
					err := scenario.act(w)
					wantFault(t, step, err)
					if !errors.Is(err, errFault) {
						t.Fatalf("%s: the request = %v, want the fault", step, err)
					}
					clear(w.f.fail)
					if !slices.Equal(w.tree(), tree) || len(w.promotions(w.key)) != records {
						t.Fatalf("%s: the fault left %q and %d promotions, want %q and %d",
							step, w.tree(), len(w.promotions(w.key)), tree, records)
					}
					w.settled(step, w.key, web)
				}
			}
		})
	}
}

// TestUnitRollbackOfMoveFromDeletedRepository: a repository the move took
// files from may be gone by the time it is rolled back. The rollback puts
// back what it can, and the earlier promotion forgets the rest.
func TestUnitRollbackOfMoveFromDeletedRepository(t *testing.T) {
	w := guardedWorld(t)
	dev := w.promoted("to DEV", w.to("DEV"))
	w.promoted("a move to QA", w.moving("QA"))
	w.repos.configs = slices.DeleteFunc(w.repos.configs, func(c repo.Config) bool { return c.Key == "dev-b" })
	got, err := w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
	must(t, err)
	if got != (Rollback{From: "QA", To: "DEV"}) {
		t.Fatalf("the rollback = %+v", got)
	}
	if got, want := w.tree(), at("dev-a", 0, 1, 2); !slices.Equal(got, want) {
		t.Fatalf("after the rollback the repositories hold %q, want %q", got, want)
	}
	if diff := cmp.Diff(placedBy(true, []string{"dev-a"}, 0, 1, 2), w.rows(w.key, dev.Created)); diff != "" {
		t.Fatalf("the earlier promotion's files (-want +got):\n%s", diff)
	}
	w.settled("after the rollback", w.key)
}
