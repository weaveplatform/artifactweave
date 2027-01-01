package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// placedBy is the rows of a promotion that placed the world's files
// numbered in each repository, in the order the store lists them.
func placedBy(placed bool, repositories []string, numbers ...int) []model.PromotedFile {
	var rows []model.PromotedFile
	for _, repository := range repositories {
		for _, i := range numbers {
			rows = append(rows, model.PromotedFile{
				Repository: repository, Path: fmt.Sprintf("app/f%d.txt", i), SHA256: fmt.Sprintf("sha%d", i),
				PackageType: "generic", Placed: placed,
			})
		}
	}
	return rows
}

var devTargets = []string{"dev-a", "dev-b"}

// TestUnitPromoteRecordsAndPlaces: a promotion that waits records every
// field of its request, queues its work item, puts each file at each
// target of its package type with the recorded properties and the added
// ones, an added key replacing a recorded one, lists each as placed and
// gives the version its stage. One that does not wait answers STARTED with
// nothing placed, and its work item then does the same. Content that is
// already at a target is not put again: its properties are replaced.
func TestUnitPromoteRecordsAndPlaces(t *testing.T) {
	w := newWorld(t)
	r := w.to("DEV")
	r.Properties = []model.Property{{Key: "k", Values: []string{"added"}}, {Key: "stage", Values: []string{"dev"}}}
	r.ExcludedRepositories = []string{"nowhere"}
	p, err := w.svc.Promote(w.ctx(), r)
	must(t, err)
	want := model.Promotion{
		Key: w.key, Created: promotedAt, Stage: "DEV", Status: model.PromotionCompleted, Operation: model.PromotionCopy,
		IncludedRepositories: devTargets, ExcludedRepositories: []string{"nowhere"},
		Properties: r.Properties, KeyName: model.DefaultKeyName, ServiceID: "jfrt@unit", CreatedBy: "alice",
		OverwriteStrategy: model.OverwriteDisabled,
	}
	if diff := cmp.Diff(want, p, cmpopts.EquateEmpty()); diff != "" {
		t.Fatalf("the promotion (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want, w.recorded(w.key, promotedAt), cmpopts.EquateEmpty()); diff != "" {
		t.Fatalf("the record (-want +got):\n%s", diff)
	}
	// File by file, and for each file target by target.
	puts := []string{
		"dev-a/app/f0.txt", "dev-b/app/f0.txt", "dev-a/app/f1.txt", "dev-b/app/f1.txt", "dev-a/app/f2.txt", "dev-b/app/f2.txt",
	}
	if !slices.Equal(w.items.puts, puts) {
		t.Fatalf("put %q, want %q", w.items.puts, puts)
	}
	if got, want := w.tree(), append(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2)...); !slices.Equal(got, want) {
		t.Fatalf("the targets hold %q, want %q", got, want)
	}
	props := map[string][]string{"build.name": {"app"}, "k": {"added"}, "stage": {"dev"}}
	if diff := cmp.Diff(props, w.items.files["dev-b/app/f1.txt"].props); diff != "" {
		t.Fatalf("the properties of a placed file (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(placedBy(true, devTargets, 0, 1, 2), w.rows(w.key, promotedAt)); diff != "" {
		t.Fatalf("the promoted files (-want +got):\n%s", diff)
	}
	v := w.stored(w.key)
	if v.CurrentStage != "DEV" || !v.CurrentPromotion.Equal(promotedAt) || v.ReleaseStatus != model.PreRelease {
		t.Fatalf("the version is at %q since %s, %s", v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus)
	}
	key := fmt.Sprintf("release-bundles-v2/app/1.0.0/%d", promotedAt.UnixMilli())
	if !slices.Equal(w.work.kinds, []string{PromoteKind}) || !slices.Equal(w.work.keys, []string{key}) || Key(w.key, promotedAt) != key {
		t.Fatalf("queued %q %q, want one %s of %s", w.work.kinds, w.work.keys, PromoteKind, key)
	}
	// The queue's run of an item whose promotion has ended does nothing.
	must(t, w.handle(key))
	if len(w.items.puts) != len(puts) {
		t.Fatalf("a run for a completed promotion put %q", w.items.puts[len(puts):])
	}

	// A second promotion in the same millisecond is recorded one later.
	again := w.to("DEV")
	again.Sync = false
	started, err := w.svc.Promote(w.ctx(), again)
	must(t, err)
	next := promotedAt.Add(time.Millisecond)
	if started.Status != model.PromotionStarted || !started.Created.Equal(next) || started.SourceStage != "DEV" {
		t.Fatalf("a promotion that does not wait answers %+v", started)
	}
	if got := w.recorded(w.key, next); got.Status != model.PromotionStarted || len(w.rows(w.key, next)) != 0 {
		t.Fatalf("before its work ran the promotion is %+v with %d files", got, len(w.rows(w.key, next)))
	}
	must(t, w.handle(w.work.keys[1]))
	if got := w.recorded(w.key, next); got.Status != model.PromotionCompleted {
		t.Fatalf("after its work ran the promotion is %+v", got)
	}
	// The files were there with the same content, placed by a promotion
	// that stands: they are listed as placed, and not put again.
	if diff := cmp.Diff(placedBy(true, devTargets, 0, 1, 2), w.rows(w.key, next)); diff != "" {
		t.Fatalf("the promoted files of the second promotion (-want +got):\n%s", diff)
	}
	if len(w.items.puts) != len(puts) {
		t.Fatalf("the second promotion put %q", w.items.puts[len(puts):])
	}
	if diff := cmp.Diff(map[string][]string{"build.name": {"app"}, "k": {"1"}}, w.items.files["dev-b/app/f1.txt"].props); diff != "" {
		t.Fatalf("the properties after the second promotion (-want +got):\n%s", diff)
	}
	if v := w.stored(w.key); !v.CurrentPromotion.Equal(next) {
		t.Fatalf("the version's promotion is of %s, want %s", v.CurrentPromotion, next)
	}
	w.settled("after both", w.key)

	// The default batch and a logger; a key pair the header names.
	named := newWorld(t)
	named.svc.Promoter.Batch, named.svc.Promoter.Log = 0, slog.New(slog.DiscardHandler)
	named.keys.pairs["release"] = accessapi.Keypair{Name: "release", Type: accessapi.KeypairRSA}
	r = named.to("QA")
	r.KeyName = "release"
	if p := named.promoted("with a named key pair", r); p.KeyName != "release" || !slices.Equal(p.IncludedRepositories, []string{"qa-a"}) {
		t.Fatalf("with a named key pair: %+v", p)
	}
	if got := named.tree(); !slices.Equal(got, at("qa-a", 0, 1, 2)) {
		t.Fatalf("with the default batch the targets hold %q", got)
	}
}

// none fails unless the refused promotion left nothing behind.
func (w *world) none(step string) {
	w.t.Helper()
	if n := len(w.promotions(w.key)); n != 0 || len(w.items.puts) != 0 || len(w.work.keys) != 0 {
		w.t.Fatalf("%s: %d promotions, put %q, queued %q", step, n, w.items.puts, w.work.keys)
	}
}

// TestUnitPromoteRefusals: each refusal that leaves no record, in the
// captured words, with nothing placed and nothing queued. The permission on
// the bundle is asked before the version is looked up, and again, of the
// caller as it is now, in the transaction that would record the promotion.
func TestUnitPromoteRefusals(t *testing.T) {
	const (
		noRead       = "No permission to read a Release Bundle in path: release-bundles-v2/app"
		noDistribute = "No permission to distribute a Release Bundle in path: release-bundles-v2/app"
	)
	status := func(s model.VersionStatus) func(*world, *PromoteRequest) {
		return func(w *world, _ *PromoteRequest) {
			v := w.stored(w.key)
			v.Status = s
			must(w.t, w.store.Store.Versions().Update(w.t.Context(), v))
		}
	}
	project := func(key string) func(*world, *PromoteRequest) {
		return func(w *world, r *PromoteRequest) {
			v := w.stored(w.key)
			v.ProjectKey = key
			must(w.t, w.store.Store.Versions().Update(w.t.Context(), v))
			r.Stage = "QA"
		}
	}
	for _, c := range []struct {
		name      string
		tune      func(w *world, r *PromoteRequest)
		status    int
		text      string
		forbidden bool
	}{
		{"without Read", func(w *world, _ *PromoteRequest) { w.asked = holding(0) }, http.StatusForbidden, noRead, true},
		{"without Read, a version that does not exist", func(w *world, r *PromoteRequest) {
			w.asked, r.Key.Version = holding(0), "9"
		}, http.StatusForbidden, noRead, true},
		{"with Create and without distribute", func(w *world, _ *PromoteRequest) {
			w.asked = holding(accessapi.ActionRead | accessapi.ActionWrite)
		}, http.StatusForbidden, noDistribute, true},
		{"without Read by now", func(w *world, _ *PromoteRequest) { w.current = holding(0) }, http.StatusForbidden, noRead, true},
		{"without distribute by now", func(w *world, _ *PromoteRequest) {
			w.current = holding(accessapi.ActionRead)
		}, http.StatusForbidden, noDistribute, true},
		{
			"an unknown version", func(_ *world, r *PromoteRequest) { r.Key.Version = "9" }, http.StatusNotFound,
			"Record not found, repository: release-bundles-v2, name: app, version: 9", false,
		},
		{
			"a version that failed", status(model.VersionFailed), http.StatusBadRequest,
			"Invalid Release Bundle status: FAILED for promotion", false,
		},
		{
			"a version still being created", status(model.VersionStarted), http.StatusBadRequest,
			"Invalid Release Bundle status: STARTED for promotion", false,
		},
		{
			"a version being deleted", status(model.VersionDeleting), http.StatusBadRequest,
			"Invalid Release Bundle status: DELETING for promotion", false,
		},
		{"a version deleted since it was read", func(w *world, _ *PromoteRequest) {
			w.store.onLock = func(ctx context.Context) { must(w.t, w.store.Store.Versions().Delete(ctx, w.key)) }
		}, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 1.0.0", false},
		{"a version whose delete began since it was read", func(w *world, _ *PromoteRequest) {
			w.store.onLock = func(ctx context.Context) {
				v, err := w.store.Store.Versions().Get(ctx, w.key)
				must(w.t, err)
				v.Status = model.VersionDeleting
				must(w.t, w.store.Store.Versions().Update(ctx, v))
			}
		}, http.StatusBadRequest, "Invalid Release Bundle status: DELETING for promotion", false},
		{
			"an unknown key pair", func(_ *world, r *PromoteRequest) { r.KeyName = "nobody" }, http.StatusNotFound,
			"Key-pair nobody not found", false,
		},
		// Stage names are compared with regard to case.
		{
			"a stage of another case", func(_ *world, r *PromoteRequest) { r.Stage = "dev" }, http.StatusBadRequest,
			"Stage: dev is not a part of project: default lifecycle", false,
		},
		{
			"a stage outside the project's lifecycle", project("alpha"), http.StatusBadRequest,
			"Stage: QA is not a part of project: alpha lifecycle", false,
		},
		{
			"a project that is gone", project("ghost"), http.StatusBadRequest,
			"Stage: QA is not a part of project: ghost lifecycle", false,
		},
		{"an included repository of another stage", func(_ *world, r *PromoteRequest) {
			r.IncludedRepositories = []string{"dev-a", "qa-a"}
		}, http.StatusBadRequest, "Invalid included repository key: qa-a; not assigned to stage: DEV", false},
		{"an included repository of another project", func(_ *world, r *PromoteRequest) {
			r.IncludedRepositories = []string{"alpha-dev"}
		}, http.StatusBadRequest, "Invalid included repository key: alpha-dev; not assigned to stage: DEV", false},
		{"an included remote repository", func(_ *world, r *PromoteRequest) {
			r.IncludedRepositories = []string{"dev-remote"}
		}, http.StatusBadRequest, "Invalid included repository key: dev-remote; not assigned to stage: DEV", false},
		{"a repository included and excluded", func(_ *world, r *PromoteRequest) {
			r.IncludedRepositories, r.ExcludedRepositories = []string{"dev-a"}, []string{"dev-a"}
		}, http.StatusBadRequest, "Invalid included repository key: dev-a; not assigned to stage: DEV", false},
		{
			"every file excluded", func(_ *world, r *PromoteRequest) { r.ExcludedSourcePaths = []string{"app/**"} }, http.StatusBadRequest,
			"Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded", false,
		},
		{
			"no file included", func(_ *world, r *PromoteRequest) { r.IncludedSourcePaths = []string{"libs-local/**"} }, http.StatusBadRequest,
			"Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded", false,
		},
		{"only a repository of another package type", func(_ *world, r *PromoteRequest) {
			r.IncludedRepositories = []string{"dev-npm"}
		}, http.StatusBadRequest, "Invalid target stage: DEV; no repositories assigned", false},
		{"every repository of the type excluded", func(_ *world, r *PromoteRequest) {
			r.ExcludedRepositories = devTargets
		}, http.StatusBadRequest, "Invalid target stage: DEV; no repositories assigned", false},
		{
			"a stage without repositories", func(_ *world, r *PromoteRequest) { r.Stage = "STAGING" }, http.StatusBadRequest,
			"Invalid target stage: STAGING; no repositories assigned", false,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, wait := range []bool{true, false} {
				w := newWorld(t)
				r := w.to("DEV")
				r.Sync = wait
				c.tune(w, &r)
				_, err := w.svc.Promote(w.ctx(), r)
				wantAnswer(t, c.name, err, c.status, c.text)
				if errors.Is(err, kernel.ErrForbidden) != c.forbidden {
					t.Fatalf("%v is a missing permission: %t, want %t", err, !c.forbidden, c.forbidden)
				}
				w.store.onLock = nil
				w.none(c.name)
			}
		})
	}

	// A request without a caller holds nothing, and the caller's authority
	// as it is now is a fault when it cannot be read.
	w := newWorld(t)
	_, err := w.svc.Promote(t.Context(), w.to("DEV"))
	wantAnswer(t, "without a caller", err, http.StatusForbidden, noRead)
	w.decideErr = errFault
	_, err = w.svc.Promote(w.ctx(), w.to("DEV"))
	wantFault(t, "an authority that cannot be read", err)
	w.none("an authority that cannot be read")
}

// TestUnitPromoteLeavesFailedRecord: an overwrite strategy that is none, a
// missing right on a target path and other content at one are recorded as
// a FAILED promotion with the refusal as its message. The first is answered
// in both modes; the other two only to a request that waits. Nothing is
// placed or queued, and the version keeps its stage.
func TestUnitPromoteLeavesFailedRecord(t *testing.T) {
	other := func(strategy string) func(*world, *PromoteRequest) {
		return func(w *world, r *PromoteRequest) {
			w.seed("dev-a/app/f1.txt", shaOther, nil)
			r.OverwriteStrategy = strategy
		}
	}
	const exists = "Target artifact already exists, path: dev-a/app/f1.txt, can't be overwritten due to overwrite strategy: "
	for _, c := range []struct {
		name      string
		tune      func(w *world, r *PromoteRequest)
		status    int
		text      string
		forbidden bool
		// always: answered to a request that does not wait as well.
		always bool
	}{
		{
			"an unknown overwrite strategy", func(_ *world, r *PromoteRequest) { r.OverwriteStrategy = "sometimes" },
			http.StatusBadRequest, "Invalid promotion overwrite strategy type was provided: sometimes", false, true,
		},
		{
			"no write on a target path", func(w *world, _ *PromoteRequest) { w.current = without("dev-b", accessapi.ActionWrite) },
			http.StatusForbidden, "No permission to write an artifact in path: dev-b/app/f0.txt", true, false,
		},
		{
			"no annotate on a target path", func(w *world, _ *PromoteRequest) { w.current = without("dev-a", accessapi.ActionAnnotate) },
			http.StatusForbidden, "Promotion blocked: user 'alice' lacks ANNOTATE permission on 'dev-a/app/f0.txt'. " +
				"Existing artifact properties would be cleared. Grant ANNOTATE permission or use an account with sufficient privileges.", true, false,
		},
		{
			// The targets are walked by key, as the work walks the keys the
			// record holds, whatever order the repositories are listed in.
			"no write on any target, the repositories listed in another order", func(w *world, _ *PromoteRequest) {
				slices.Reverse(w.repos.configs)
				w.current = nowhere(accessapi.ActionWrite)
			},
			http.StatusForbidden, "No permission to write an artifact in path: dev-a/app/f0.txt", true, false,
		},
		{"other content, no strategy", other(""), http.StatusConflict, exists + "DISABLED", false, false},
		{"other content, disabled", other(model.OverwriteDisabled), http.StatusConflict, exists + "DISABLED", false, false},
		{"other content, latest", other(model.OverwriteLatest), http.StatusConflict, exists + "LATEST", false, false},
		{"other content, all, no delete on the path", func(w *world, r *PromoteRequest) {
			other(model.OverwriteAll)(w, r)
			w.current = without("dev-a", accessapi.ActionDelete)
		}, http.StatusForbidden, "No permission to overwrite an artifact in path: dev-a/app/f1.txt", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, wait := range []bool{true, false} {
				w := newWorld(t)
				r := w.to("DEV")
				r.Sync = wait
				c.tune(w, &r)
				before := w.tree()
				p, err := w.svc.Promote(w.ctx(), r)
				if wait || c.always {
					wantAnswer(t, c.name, err, c.status, c.text)
					if errors.Is(err, kernel.ErrForbidden) != c.forbidden {
						t.Fatalf("%v is a missing permission: %t, want %t", err, !c.forbidden, c.forbidden)
					}
				} else if err != nil {
					t.Fatalf("a request that does not wait is answered %v", err)
				}
				rec := w.recorded(w.key, promotedAt)
				for _, got := range []model.Promotion{p, rec} {
					if got.Status != model.PromotionFailed || !slices.Equal(got.Messages, []string{c.text}) || got.Stage != "DEV" {
						t.Fatalf("the promotion is %+v, want FAILED with %q", got, c.text)
					}
				}
				if len(w.rows(w.key, promotedAt)) != 0 || len(w.work.keys) != 0 || !slices.Equal(w.tree(), before) {
					t.Fatalf("a refused promotion left files %q, queued %q", w.tree(), w.work.keys)
				}
				if v := w.stored(w.key); v.CurrentStage != "" || !v.CurrentPromotion.IsZero() {
					t.Fatalf("a refused promotion moved the version to %q", v.CurrentStage)
				}
				w.settled(c.name, w.key)
			}
		})
	}
}

// TestUnitPromoteStagesAndReleaseStatus: stage order is not enforced. A
// version goes straight to the release stage and is RELEASED, back to an
// earlier one and is PRE_RELEASE again, and a repeat adds a record whose
// source stage is the stage itself. A lifecycle that is gone when the
// promotion ends releases nothing, and one that cannot be read is a fault
// the queue clears.
func TestUnitPromoteStagesAndReleaseStatus(t *testing.T) {
	w := newWorld(t)
	for i, step := range []struct {
		stage, source string
		release       model.ReleaseStatus
	}{
		{"PROD", "", model.Released},
		{"DEV", "PROD", model.PreRelease},
		{"DEV", "DEV", model.PreRelease},
		{"PROD", "DEV", model.Released},
	} {
		p := w.promoted(step.stage, w.to(step.stage))
		v := w.stored(w.key)
		if p.SourceStage != step.source || v.CurrentStage != step.stage || v.ReleaseStatus != step.release ||
			!v.CurrentPromotion.Equal(p.Created) {
			t.Fatalf("step %d to %s: from %q, the version at %q %s", i, step.stage, p.SourceStage, v.CurrentStage, v.ReleaseStatus)
		}
	}
	if n := len(w.promotions(w.key)); n != 4 {
		t.Fatalf("%d promotions, want 4", n)
	}

	gone := newWorld(t)
	r := gone.to("PROD")
	r.Sync = false
	_, err := gone.svc.Promote(gone.ctx(), r)
	must(t, err)
	delete(gone.stages.lifecycles, "")
	must(t, gone.handle(gone.work.keys[0]))
	if v := gone.stored(gone.key); v.CurrentStage != "PROD" || v.ReleaseStatus != model.PreRelease {
		t.Fatalf("without a lifecycle the version is at %q %s", v.CurrentStage, v.ReleaseStatus)
	}

	// A version with no COMPLETED promotion has no stage.
	v := gone.stored(gone.key)
	must(t, gone.store.Store.Promotions().Delete(t.Context(), gone.key, promotedAt))
	must(t, stage(t.Context(), gone.store, gone.stages, v))
	if v := gone.stored(gone.key); v.CurrentStage != "" || !v.CurrentPromotion.IsZero() || v.ReleaseStatus != model.PreRelease {
		t.Fatalf("without a promotion the version is at %q since %s, %s", v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus)
	}
}

// TestUnitPromoteOverwrite: the same content at a target is accepted under
// every strategy, is not put again, gets the promotion's properties in
// place of its own, and is listed as not placed unless a promotion that
// stands placed it. Other content is replaced only under "all": the file
// gets promotion.overwrittenBy, and the promotion that placed the old
// content keeps its row, marked, with the SHA-256 it placed.
func TestUnitPromoteOverwrite(t *testing.T) {
	for _, strategy := range []string{"", model.OverwriteDisabled, model.OverwriteLatest, model.OverwriteAll} {
		w := newWorld(t)
		w.seed("dev-a/app/f0.txt", "sha0", map[string][]string{"old": {"x"}})
		r := w.to("DEV")
		r.OverwriteStrategy = strategy
		r.Properties = []model.Property{{Key: "added", Values: []string{"1", "2"}}}
		p := w.promoted("same content under "+strategy, r)
		rows := placedBy(true, devTargets, 0, 1, 2)
		rows[0].Placed = false
		if diff := cmp.Diff(rows, w.rows(w.key, p.Created)); diff != "" {
			t.Fatalf("under %q the promoted files (-want +got):\n%s", strategy, diff)
		}
		if slices.Contains(w.items.puts, "dev-a/app/f0.txt") || len(w.items.puts) != 5 {
			t.Fatalf("under %q put %q", strategy, w.items.puts)
		}
		props := map[string][]string{"build.name": {"app"}, "k": {"0"}, "added": {"1", "2"}}
		if diff := cmp.Diff(props, w.items.files["dev-a/app/f0.txt"].props); diff != "" {
			t.Fatalf("under %q the properties of the file that was there (-want +got):\n%s", strategy, diff)
		}
		// Another bundle with the same files: the file nobody placed is
		// still not placed, the others were placed by a promotion that
		// stands.
		second := w.other("web")
		r = w.to("DEV")
		r.Key = second
		q := w.promoted("another bundle with the same content", r)
		if diff := cmp.Diff(rows, w.rows(second, q.Created)); diff != "" {
			t.Fatalf("under %q the promoted files of the second bundle (-want +got):\n%s", strategy, diff)
		}
		w.settled("same content", w.key, second)
	}

	w := newWorld(t)
	first := w.promoted("the first bundle", w.to("DEV"))
	replacing := model.VersionKey{Repository: storing, Name: "web", Version: "2.0.0"}
	w.version(replacing, model.VersionCompleted, "", 1)
	// The same path with other content.
	files, _, err := w.store.Store.VersionFiles().List(t.Context(), replacing, windowOf(10))
	must(t, err)
	files[0].SHA256 = "sha-new"
	must(t, w.store.Store.VersionFiles().Replace(t.Context(), replacing, files))
	r := w.to("DEV")
	r.Key, r.OverwriteStrategy, r.IncludedRepositories = replacing, model.OverwriteAll, []string{"dev-a"}
	second := w.promoted("a replacement", r)
	got := w.items.files["dev-a/app/f1.txt"]
	props := map[string][]string{"build.name": {"app"}, "k": {"1"}, model.OverwrittenByProperty: {"default/web:2.0.0"}}
	if got.sha != "sha-new" || cmp.Diff(props, got.props) != "" {
		t.Fatalf("the replaced file is %+v, want sha-new with %v", got, props)
	}
	rows := placedBy(true, devTargets, 0, 1, 2)
	rows[1].Overwritten = true
	if diff := cmp.Diff(rows, w.rows(w.key, first.Created)); diff != "" {
		t.Fatalf("the promoted files of the first bundle after the replacement (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]model.PromotedFile{{
		Repository: "dev-a", Path: "app/f1.txt", SHA256: "sha-new", PackageType: "generic", Placed: true,
	}}, w.rows(replacing, second.Created)); diff != "" {
		t.Fatalf("the promoted files of the replacement (-want +got):\n%s", diff)
	}
	// Both promotions still list the path.
	listing, err := w.store.Store.Promotions().Protecting(t.Context(), "dev-a", "app/f1.txt")
	must(t, err)
	if len(listing) != 2 || listing[0].Key != replacing || listing[1].Key != w.key {
		t.Fatalf("the path is listed by %+v", listing)
	}
	w.settled("after the replacement", w.key, replacing)

	if got := overwrittenBy(model.Version{Key: replacing, ProjectKey: "alpha"}); got != "alpha/web:2.0.0" {
		t.Fatalf("a project's bundle overwrites as %q", got)
	}
}

// TestUnitPromotionRowsBeforeFiles: wherever a promotion removes or
// replaces a file a promotion lists, the row is dropped or marked first,
// in the same transaction. The artifacts module is wrapped so that it
// refuses a removal of a path while a promotion that stands still holds a
// file there, and a write over one, answered from the rows the
// transaction of the call sees: what the protection of such files asks. A
// move, the cleanup of a failure and a replacement under "all" pass it,
// and a removal made before its row is dropped does not.
//
// The rows are read with PromotionStore.At, which carries each row's mark:
// a row a later promotion replaced stays listed and no longer holds the
// file, which PromotionStore.Protecting alone does not tell.
func TestUnitPromotionRowsBeforeFiles(t *testing.T) {
	errOrder := errors.New("a promotion that stands still holds the file")
	guard := func(w *world) {
		w.items.before = func(ctx context.Context, op, repository, path string) error {
			if !w.db.InTx(ctx) {
				return fmt.Errorf("%s %s/%s outside a transaction", op, repository, path)
			}
			rows, err := w.store.Store.Promotions().At(ctx, repository, path)
			if err != nil {
				return err //nolint:wrapcheck // the test's own store
			}
			for _, r := range rows {
				if r.Promotion.Status.Live() && r.File.Holds() {
					return fmt.Errorf("%s %s/%s, listed by the promotion of %s to %s: %w",
						op, repository, path, r.Promotion.Key, r.Promotion.Stage, errOrder)
				}
			}
			return nil
		}
	}

	t.Run("move", func(t *testing.T) {
		w := newWorld(t)
		guard(w)
		w.promoted("to DEV", w.to("DEV"))
		r := w.to("QA")
		r.Operation = model.PromotionMove
		w.promoted("a move to QA", r)
		removed := []string{
			"dev-a/app/f0.txt", "dev-a/app/f1.txt", "dev-a/app/f2.txt", "dev-b/app/f0.txt", "dev-b/app/f1.txt", "dev-b/app/f2.txt",
		}
		if !slices.Equal(w.items.deleted, removed) || !slices.Equal(w.tree(), at("qa-a", 0, 1, 2)) {
			t.Fatalf("the move removed %q and left %q", w.items.deleted, w.tree())
		}
	})

	t.Run("failure", func(t *testing.T) {
		w := newWorld(t)
		guard(w)
		// The second batch meets content that is gone, after the first
		// placed two files.
		w.items.gone["sha1"] = true
		_, err := w.svc.Promote(w.ctx(), w.to("DEV"))
		wantAnswer(t, "content that is gone", err, http.StatusConflict,
			"store dev-a/app/f1.txt: "+fmt.Errorf("%w: %w", kernel.ErrInvalid, artifactsapi.ErrNoContent).Error())
		if !slices.Equal(w.items.deleted, []string{"dev-a/app/f0.txt", "dev-b/app/f0.txt"}) || len(w.tree()) != 0 {
			t.Fatalf("the cleanup removed %q and left %q", w.items.deleted, w.tree())
		}
	})

	t.Run("replacement", func(t *testing.T) {
		w := newWorld(t)
		guard(w)
		w.promoted("the first bundle", w.to("DEV"))
		replacing := model.VersionKey{Repository: storing, Name: "web", Version: "2.0.0"}
		w.version(replacing, model.VersionCompleted, "", 1)
		files, _, err := w.store.Store.VersionFiles().List(t.Context(), replacing, windowOf(10))
		must(t, err)
		files[0].SHA256 = "sha-new"
		must(t, w.store.Store.VersionFiles().Replace(t.Context(), replacing, files))
		r := w.to("DEV")
		r.Key, r.OverwriteStrategy = replacing, model.OverwriteAll
		w.promoted("a replacement", r)
		if w.items.files["dev-a/app/f1.txt"].sha != "sha-new" || w.items.files["dev-b/app/f1.txt"].sha != "sha-new" {
			t.Fatalf("after the replacement the targets hold %q", w.tree())
		}
	})

	t.Run("files before rows is refused", func(t *testing.T) {
		w := newWorld(t)
		guard(w)
		p := w.promoted("to DEV", w.to("DEV"))
		// Read before the transaction: the memory store admits one at a time.
		rows := w.rows(w.key, p.Created)
		err := w.store.Tx(t.Context(), func(ctx context.Context) error {
			return w.svc.Promoter.remove(ctx, w.key, p.Created, rows)
		})
		if !errors.Is(err, errOrder) || len(w.items.deleted) != 0 {
			t.Fatalf("a removal before its row is dropped = %v, removed %q", err, w.items.deleted)
		}
	})
}

// TestUnitPromoteMove: a move takes every file of the version's previous
// COMPLETED promotion, also when it places fewer itself. That promotion is
// MOVED and lists no file. A file it did not place, one another promotion
// that stands holds, and one whose content changed since stay; so do the
// source repository's files. Without a previous promotion a move is a copy.
func TestUnitPromoteMove(t *testing.T) {
	w := newWorld(t)
	w.seed("libs-local/app/f0.txt", "sha0", nil)
	w.seed("dev-a/app/f0.txt", "sha0", nil)
	first := w.promoted("to DEV", w.to("DEV"))
	// A promotion that failed is not the previous one.
	bad := w.to("DEV")
	bad.OverwriteStrategy = "sometimes"
	w.clock = w.clock.Add(time.Second)
	if _, err := w.svc.Promote(w.ctx(), bad); err == nil {
		t.Fatal("an unknown overwrite strategy was accepted")
	}
	// Another bundle holds the files of dev-b.
	web := w.other("web")
	r := w.to("DEV")
	r.Key, r.IncludedRepositories = web, []string{"dev-b"}
	held := w.promoted("another bundle in dev-b", r)
	// Somebody replaced one of the files.
	w.seed("dev-a/app/f2.txt", shaOther, nil)

	r = w.to("QA")
	r.Operation, r.IncludedSourcePaths = model.PromotionMove, []string{"app/f0.txt"}
	move := w.promoted("a move to QA", r)
	if move.SourceStage != "DEV" || move.Operation != model.PromotionMove {
		t.Fatalf("the move is %+v", move)
	}
	want := slices.Concat(
		[]string{"dev-a/app/f0.txt sha0", "dev-a/app/f2.txt " + shaOther}, at("dev-b", 0, 1, 2),
		[]string{"libs-local/app/f0.txt sha0"}, at("qa-a", 0),
	)
	if got := w.tree(); !slices.Equal(got, want) {
		t.Fatalf("after the move the repositories hold %q, want %q", got, want)
	}
	if !slices.Equal(w.items.deleted, []string{"dev-a/app/f1.txt"}) {
		t.Fatalf("the move removed %q", w.items.deleted)
	}
	if got := w.recorded(w.key, first.Created); got.Status != model.PromotionMoved {
		t.Fatalf("the earlier promotion is %s", got.Status)
	}
	rows := w.rows(w.key, first.Created)
	if len(rows) != 6 {
		t.Fatalf("the earlier promotion keeps %d rows, want 6", len(rows))
	}
	for _, row := range rows {
		if !row.MovedBy.Equal(move.Created) {
			t.Fatalf("the row of %s/%s is moved by %s, want %s", row.Repository, row.Path, row.MovedBy, move.Created)
		}
	}
	listed, err := w.svc.PromotedFiles(w.ctx(), w.key, first.Created)
	must(t, err)
	if len(listed) != 0 {
		t.Fatalf("the earlier promotion lists %+v", listed)
	}
	if diff := cmp.Diff(placedBy(true, []string{"dev-b"}, 0, 1, 2), w.rows(web, held.Created)); diff != "" {
		t.Fatalf("the other bundle's promoted files (-want +got):\n%s", diff)
	}
	if v := w.stored(w.key); v.CurrentStage != "QA" || !v.CurrentPromotion.Equal(move.Created) {
		t.Fatalf("after the move the version is at %q", v.CurrentStage)
	}
	if got := len(w.promotions(w.key)); got != 3 {
		t.Fatalf("%d promotions, want 3", got)
	}
	w.settled("after the move", w.key, web)

	alone := newWorld(t)
	r = alone.to("DEV")
	r.Operation = model.PromotionMove
	alone.promoted("a move with nothing before it", r)
	if len(alone.items.deleted) != 0 || len(alone.tree()) != 6 {
		t.Fatalf("a first move removed %q and left %q", alone.items.deleted, alone.tree())
	}
}

// TestUnitPromoteDraft: a draft is made final before its stage and targets
// are looked at, with the key pair the request names or else its own, and
// its promotion copies the version's files before it places any. A copy
// that fails for good fails the promotion with the version's message and
// places nothing; one that has not ended leaves the promotion for the
// queue.
func TestUnitPromoteDraft(t *testing.T) {
	draft := model.VersionKey{Repository: storing, Name: "app", Version: "2.0.0"}
	build := func(t *testing.T) (*world, PromoteRequest) {
		t.Helper()
		w := newWorld(t)
		w.version(draft, model.VersionDraft, "", 0, 1)
		w.keys.pairs[model.DefaultKeyName] = accessapi.Keypair{Name: model.DefaultKeyName, Type: accessapi.KeypairRSA}
		r := w.to("DEV")
		r.Key = draft
		return w, r
	}
	absent := func(w *world, step string) {
		t.Helper()
		if n := len(w.promotions(draft)); n != 0 || len(w.items.puts) != 0 {
			t.Fatalf("%s: %d promotions, put %q", step, n, w.items.puts)
		}
	}

	w, r := build(t)
	p := w.promoted("a draft", r)
	if !p.FinalizedDraft || !slices.Equal(w.fin.keyNames, []string{""}) || w.snap.runs != 1 || p.KeyName != model.DefaultKeyName {
		t.Fatalf("a draft: %+v, finalized with %q, %d copies", p, w.fin.keyNames, w.snap.runs)
	}
	if v := w.stored(draft); v.Status != model.VersionCompleted || v.CurrentStage != "DEV" {
		t.Fatalf("the promoted draft is %s at %q", v.Status, v.CurrentStage)
	}
	if got, want := w.tree(), append(at("dev-a", 0, 1), at("dev-b", 0, 1)...); !slices.Equal(got, want) {
		t.Fatalf("the targets hold %q, want %q", got, want)
	}

	// A request that does not wait leaves the copy to its work item.
	w, r = build(t)
	r.Sync = false
	started, err := w.svc.Promote(w.ctx(), r)
	must(t, err)
	if !started.FinalizedDraft || w.snap.runs != 0 || w.stored(draft).Status != model.VersionStarted {
		t.Fatalf("a draft, not waiting: %+v, %d copies, the version %s", started, w.snap.runs, w.stored(draft).Status)
	}
	must(t, w.handle(w.work.keys[0]))
	if w.snap.runs != 1 || w.recorded(draft, started.Created).Status != model.PromotionCompleted {
		t.Fatalf("after the work ran: %d copies, the promotion %s", w.snap.runs, w.recorded(draft, started.Created).Status)
	}

	// The key pair: the header's, else the draft's own, else the default,
	// which this world's signer cannot create.
	w, r = build(t)
	w.keys.pairs["release"] = accessapi.Keypair{Name: "release", Type: accessapi.KeypairRSA}
	r.KeyName = "release"
	if p := w.promoted("a draft with a named pair", r); p.KeyName != "release" || !slices.Equal(w.fin.keyNames, []string{"release"}) {
		t.Fatalf("a draft with a named pair: %+v, finalized with %q", p, w.fin.keyNames)
	}
	w, r = build(t)
	own := w.stored(draft)
	own.KeyName = "own"
	must(t, w.store.Store.Versions().Update(t.Context(), own))
	_, err = w.svc.Promote(w.ctx(), r)
	wantAnswer(t, "a draft whose own pair is gone", err, http.StatusNotFound, "Key-pair own not found")
	w.keys.pairs["own"] = accessapi.Keypair{Name: "own", Type: accessapi.KeypairRSA}
	delete(w.keys.pairs, model.DefaultKeyName)
	// The record names the pair that signed: the draft's own.
	if p := w.promoted("a draft with its own pair", r); p.KeyName != "own" || !slices.Equal(w.fin.keyNames, []string{""}) {
		t.Fatalf("a draft with its own pair: %+v, finalized with %q", p, w.fin.keyNames)
	}
	w, r = build(t)
	delete(w.keys.pairs, model.DefaultKeyName)
	_, err = w.svc.Promote(w.ctx(), r)
	wantAnswer(t, "a draft without the default pair", err, http.StatusNotFound, "Key-pair "+model.DefaultKeyName+" not found")
	if w.stored(draft).Status != model.VersionDraft || len(w.fin.keyNames) != 0 {
		t.Fatalf("a draft refused for its key pair is %s", w.stored(draft).Status)
	}
	absent(w, "a draft without the default pair")

	// Refused after the finalize: the version stays final.
	w, r = build(t)
	r.Stage = "dev"
	_, err = w.svc.Promote(w.ctx(), r)
	wantAnswer(t, "a draft to an unknown stage", err, http.StatusBadRequest, "Stage: dev is not a part of project: default lifecycle")
	if w.stored(draft).Status != model.VersionStarted {
		t.Fatalf("a draft refused for its stage is %s, want final", w.stored(draft).Status)
	}
	absent(w, "a draft to an unknown stage")

	// Refused before it: the caller's rights as they are now, and a fault.
	w, r = build(t)
	w.current = holding(accessapi.ActionRead)
	_, err = w.svc.Promote(w.ctx(), r)
	wantAnswer(t, "a draft, without distribute by now", err, http.StatusForbidden,
		"No permission to distribute a Release Bundle in path: release-bundles-v2/app")
	w.current, w.decideErr = w.asked, errFault
	_, err = w.svc.Promote(w.ctx(), r)
	wantFault(t, "a draft, with an authority that cannot be read", err)
	w.decideErr, w.fin.err = nil, errFault
	_, err = w.svc.Promote(w.ctx(), r)
	wantFault(t, "a finalize that fails", err)
	if w.stored(draft).Status != model.VersionDraft {
		t.Fatalf("after three refused finalizes the version is %s", w.stored(draft).Status)
	}
	absent(w, "a finalize that fails")

	// Another request made the draft final, and its copy has ended.
	w, r = build(t)
	w.store.between = func() {
		v, err := w.store.Store.Versions().Get(t.Context(), draft)
		must(t, err)
		v.Status = model.VersionCompleted
		must(t, w.store.Store.Versions().Update(t.Context(), v))
	}
	if p := w.promoted("a draft another request finalized", r); w.snap.runs != 0 || len(w.fin.keyNames) != 0 || !p.FinalizedDraft {
		t.Fatalf("a draft another request finalized: %+v, %d copies", p, w.snap.runs)
	}

	// The copy fails for good, with and without a message.
	for message, want := range map[string]string{
		"the copy failed": "the copy failed",
		"":                "Invalid Release Bundle status: FAILED for promotion",
	} {
		w, r = build(t)
		w.snap.failed, w.snap.message = true, message
		p, err := w.svc.Promote(w.ctx(), r)
		wantAnswer(t, "a draft whose copy fails", err, http.StatusConflict, want)
		if p.Status != model.PromotionFailed || !slices.Equal(p.Messages, []string{want}) || len(w.items.puts) != 0 {
			t.Fatalf("a draft whose copy fails: %+v, put %q", p, w.items.puts)
		}
		if v := w.stored(draft); v.Status != model.VersionFailed || v.CurrentStage != "" {
			t.Fatalf("the draft whose copy failed is %s at %q", v.Status, v.CurrentStage)
		}
		w.settled("a draft whose copy fails", draft)
	}

	// The copy has not ended: the promotion waits for the queue.
	for name, tune := range map[string]func(*world, bool){
		"a fault":         func(w *world, on bool) { w.snap.err = map[bool]error{true: errFault}[on] },
		"still being run": func(w *world, on bool) { w.snap.idle = on },
	} {
		w, r = build(t)
		tune(w, true)
		p, err := w.svc.Promote(w.ctx(), r)
		wantFault(t, name, err)
		if got := w.recorded(draft, p.Created); got.Status != model.PromotionStarted || len(w.items.puts) != 0 {
			t.Fatalf("%s: the promotion is %s, put %q", name, got.Status, w.items.puts)
		}
		if err := w.handle(w.work.keys[0]); err == nil {
			t.Fatalf("%s: the queue's run ended", name)
		}
		tune(w, false)
		must(t, w.handle(w.work.keys[0]))
		if got := w.recorded(draft, p.Created); got.Status != model.PromotionCompleted {
			t.Fatalf("%s: after the copy ended the promotion is %s", name, got.Status)
		}
		w.settled(name, draft)
	}

	// The version is deleted beside the copy: nothing is left to run.
	w, r = build(t)
	r.Sync = false
	_, err = w.svc.Promote(w.ctx(), r)
	must(t, err)
	w.snap.drop = true
	must(t, w.handle(w.work.keys[0]))
	if len(w.items.puts) != 0 {
		t.Fatalf("a promotion of a deleted version put %q", w.items.puts)
	}
}

// TestUnitPromoterResumes: a run interrupted at any file leaves the
// promotion STARTED with the rows of the batches that committed, and the
// next run places the rest: no file is put twice. A refusal no retry
// clears fails the promotion at once, and any other error does on the
// queue's last attempt: its files are removed, its rows dropped and the
// version's stage left as it was.
func TestUnitPromoterResumes(t *testing.T) {
	all := append(at("dev-a", 0, 1, 2), at("dev-b", 0, 1, 2)...)
	for interrupted := 1; interrupted <= 6; interrupted++ {
		w := newWorld(t)
		w.f.fail["Items.Put"] = interrupted
		p, err := w.svc.Promote(w.ctx(), w.to("DEV"))
		if !errors.Is(err, errFault) {
			t.Fatalf("a promotion interrupted at file %d = %v", interrupted, err)
		}
		// Batches of two: the files before the interrupted batch stay.
		kept := (interrupted - 1) / 2 * 2
		if got := w.recorded(w.key, p.Created); got.Status != model.PromotionStarted ||
			len(w.rows(w.key, p.Created)) != kept || len(w.items.puts) != kept {
			t.Fatalf("interrupted at file %d: %s with %d rows, put %q", interrupted, got.Status, len(w.rows(w.key, p.Created)), w.items.puts)
		}
		if v := w.stored(w.key); v.CurrentStage != "" {
			t.Fatalf("interrupted at file %d the version is at %q", interrupted, v.CurrentStage)
		}
		must(t, w.handle(w.work.keys[0]))
		sorted := slices.Sorted(slices.Values(w.items.puts))
		if len(sorted) != 6 || len(slices.Compact(sorted)) != 6 || !slices.Equal(w.tree(), all) {
			t.Fatalf("interrupted at file %d, the two runs put %q", interrupted, w.items.puts)
		}
		if got := w.recorded(w.key, p.Created); got.Status != model.PromotionCompleted || len(w.rows(w.key, p.Created)) != 6 {
			t.Fatalf("interrupted at file %d, after the second run: %s", interrupted, got.Status)
		}
		w.settled("resumed", w.key)
	}

	// The last attempt fails the promotion with the error's text.
	w := newWorld(t)
	w.seed("dev-a/app/f0.txt", "sha0", nil)
	w.promoted("an earlier promotion, to QA", w.to("QA"))
	r := w.to("DEV")
	r.Sync = false
	w.clock = w.clock.Add(time.Second)
	p, err := w.svc.Promote(w.ctx(), r)
	must(t, err)
	w.f.fail["Items.Put"] = len(w.items.puts) + 3
	final := workItem(w.work.keys[1], true)
	err = w.svc.Promoter.Handle(t.Context(), final)
	if !errors.Is(err, errFault) {
		t.Fatalf("the last attempt = %v", err)
	}
	got := w.recorded(w.key, p.Created)
	if got.Status != model.PromotionFailed || !slices.Equal(got.Messages, []string{err.Error()}) || len(w.rows(w.key, p.Created)) != 0 {
		t.Fatalf("after the last attempt the promotion is %+v", got)
	}
	// The file that was there stays; the one the first batch placed goes.
	if want := append([]string{"dev-a/app/f0.txt sha0"}, at("qa-a", 0, 1, 2)...); !slices.Equal(w.tree(), want) {
		t.Fatalf("after the last attempt the targets hold %q, want %q", w.tree(), want)
	}
	if v := w.stored(w.key); v.CurrentStage != "QA" {
		t.Fatalf("after the last attempt the version is at %q", v.CurrentStage)
	}
	w.settled("after the last attempt", w.key)
	// A run of an item whose promotion has failed does nothing.
	must(t, w.svc.Promoter.Handle(t.Context(), final))

	// The cleanup fails as well: the item is parked with both errors and
	// the promotion stays STARTED.
	w = newWorld(t)
	r = w.to("DEV")
	r.Sync = false
	p, err = w.svc.Promote(w.ctx(), r)
	must(t, err)
	w.f.fail["Items.Put"], w.f.fail["Promotions.DropFiles"] = 3, everyCall
	err = w.svc.Promoter.Handle(t.Context(), workItem(w.work.keys[0], true))
	if !errors.Is(err, errFault) || w.recorded(w.key, p.Created).Status != model.PromotionStarted {
		t.Fatalf("a cleanup that fails = %v, the promotion %s", err, w.recorded(w.key, p.Created).Status)
	}

	// An item that is no promotion is parked, whatever the attempt.
	for _, key := range []string{"", "a/b/c", "a/b/c/d", "/b/c/1", "a//c/1", "a/b//1", "a/b/c/1/2"} {
		err := w.svc.Promoter.Handle(t.Context(), workItem(key, true))
		if !errors.Is(err, work.ErrPermanent) {
			t.Fatalf("an item keyed %q = %v", key, err)
		}
	}
}

// TestUnitPromoterEnds: what a run finds changed since the request. A
// version or a promotion that is gone, and a promotion that has ended, end
// the run with nothing done. A target repository that is gone, a version
// that is no longer COMPLETED and a file the target refuses fail the
// promotion; a target's fault does not.
func TestUnitPromoterEnds(t *testing.T) {
	build := func(t *testing.T) (*world, model.Promotion) {
		t.Helper()
		w := newWorld(t)
		r := w.to("DEV")
		r.Sync = false
		p, err := w.svc.Promote(w.ctx(), r)
		must(t, err)
		return w, p
	}
	failed := func(w *world, p model.Promotion, step, message string) {
		t.Helper()
		must(t, w.handle(w.work.keys[0]))
		got := w.recorded(w.key, p.Created)
		if got.Status != model.PromotionFailed || !slices.Equal(got.Messages, []string{message}) {
			t.Fatalf("%s: the promotion is %+v, want FAILED with %q", step, got, message)
		}
		if v := w.stored(w.key); v.CurrentStage != "" {
			t.Fatalf("%s: the version is at %q", step, v.CurrentStage)
		}
		w.settled(step, w.key)
	}

	w, p := build(t)
	must(t, w.store.Store.Promotions().Delete(t.Context(), w.key, p.Created))
	must(t, w.handle(w.work.keys[0]))
	w, _ = build(t)
	must(t, w.store.Store.Versions().Delete(t.Context(), w.key))
	must(t, w.handle(w.work.keys[0]))
	// The version goes between the promotion's read and its own, and
	// between the plan and the first batch.
	w, _ = build(t)
	w.store.onRead = func(ctx context.Context) { _ = w.store.Store.Versions().Delete(ctx, w.key) }
	must(t, w.handle(w.work.keys[0]))
	w, _ = build(t)
	w.store.onLock = func(ctx context.Context) { _ = w.store.Store.Versions().Delete(ctx, w.key) }
	must(t, w.handle(w.work.keys[0]))
	if len(w.items.puts) != 0 {
		t.Fatalf("a run for a deleted version put %q", w.items.puts)
	}

	w, p = build(t)
	w.repos.configs = slices.DeleteFunc(w.repos.configs, func(c repo.Config) bool { return c.Key == "dev-b" })
	failed(w, p, "a target repository that is gone", "Target repository dev-b does not exist")

	w, p = build(t)
	v := w.stored(w.key)
	v.Status = model.VersionDeleting
	must(t, w.store.Store.Versions().Update(t.Context(), v))
	failed(w, p, "a version being deleted", "Invalid Release Bundle status: DELETING for promotion")

	w, p = build(t)
	w.store.onLock = func(ctx context.Context) {
		v, err := w.store.Store.Versions().Get(ctx, w.key)
		must(t, err)
		v.Status = model.VersionDeleting
		must(t, w.store.Store.Versions().Update(ctx, v))
	}
	must(t, w.handle(w.work.keys[0]))
	w.store.onLock = nil
	if got := w.recorded(w.key, p.Created); got.Status != model.PromotionFailed ||
		!slices.Equal(got.Messages, []string{"Invalid Release Bundle status: DELETING for promotion"}) {
		t.Fatalf("a version whose delete began beside the run: %+v", got)
	}

	// What the target says of a file it cannot take.
	for _, refusal := range []error{
		apierror.New(http.StatusForbidden, "the repository is in blackout"),
		fmt.Errorf("a folder is in the way: %w", kernel.ErrConflict),
		fmt.Errorf("no such repository: %w", kernel.ErrNotFound),
		fmt.Errorf("the path is reserved: %w", kernel.ErrForbidden),
	} {
		w, p = build(t)
		w.items.refuse = refusal
		failed(w, p, refusal.Error(), "store dev-a/app/f0.txt: "+refusal.Error())
	}
	w, p = build(t)
	w.items.refuse = apierror.New(http.StatusServiceUnavailable, "the blob store is away")
	if err := w.handle(w.work.keys[0]); err == nil || w.recorded(w.key, p.Created).Status != model.PromotionStarted {
		t.Fatalf("a target's fault = %v, the promotion %s", err, w.recorded(w.key, p.Created).Status)
	}
}

// TestUnitPromotionReads: the reads of a bundle's promotions ask Read
// before they look anything up, and answer the captured words for what is
// not recorded. The two reads that name no bundle refuse nobody: they
// leave out what the caller may not read before they cut the window.
func TestUnitPromotionReads(t *testing.T) {
	w := newWorld(t)
	first := w.promoted("app to DEV", w.to("DEV"))
	second := w.promoted("app to QA", w.to("QA"))
	web := w.other("web")
	r := w.to("DEV")
	r.Key = web
	third := w.promoted("web to DEV", r)
	ctx := w.ctx()

	page, total, err := w.svc.Promotions(ctx, PromotionQuery{Repository: storing, Name: "app", Version: "1.0.0", Window: windowOf(1)})
	must(t, err)
	if total != 2 || len(page) != 1 || !page[0].Created.Equal(second.Created) {
		t.Fatalf("the promotions of the version: %d of %d, %+v", len(page), total, page)
	}
	page, total, err = w.svc.Promotions(ctx, PromotionQuery{Repository: storing, Name: "app", Prefix: "DE", Asc: true, Window: windowOf(10)})
	must(t, err)
	if total != 1 || len(page) != 1 || !page[0].Created.Equal(first.Created) {
		t.Fatalf("the promotions of the name to DE*: %d of %d, %+v", len(page), total, page)
	}
	page, total, err = w.svc.Promotions(ctx, PromotionQuery{Repository: storing, Name: "nothing", Window: windowOf(10)})
	must(t, err)
	if total != 0 || len(page) != 0 {
		t.Fatalf("the promotions of an unknown name: %d of %d", len(page), total)
	}

	got, err := w.svc.Promotion(ctx, w.key, first.Created)
	must(t, err)
	if got.Stage != "DEV" {
		t.Fatalf("the first promotion is to %q", got.Stage)
	}
	files, err := w.svc.PromotedFiles(ctx, w.key, first.Created)
	must(t, err)
	if diff := cmp.Diff(placedBy(true, devTargets, 0, 1, 2), files); diff != "" {
		t.Fatalf("the files of the first promotion (-want +got):\n%s", diff)
	}
	unknown := first.Created.Add(time.Hour)
	_, err = w.svc.Promotion(ctx, w.key, unknown)
	wantAnswer(t, "an unknown promotion", err, http.StatusNotFound, fmt.Sprintf(
		"Promotion record not found, repository: release-bundles-v2, name: app, version: 1.0.0, created: %d", unknown.UnixMilli()))
	state, err := w.svc.Status(ctx, w.key, second.Created)
	must(t, err)
	if state.Status != model.PromotionCompleted {
		t.Fatalf("the status of the second promotion is %s", state.Status)
	}
	_, err = w.svc.Status(ctx, w.key, unknown)
	wantAnswer(t, "the status of an unknown promotion", err, http.StatusNotFound, "No audit record was found")
	missing := model.VersionKey{Repository: storing, Name: "app", Version: "9"}
	_, err = w.svc.Status(ctx, missing, unknown)
	wantAnswer(t, "the status of a promotion of an unknown version", err, http.StatusNotFound,
		"Record not found, repository: release-bundles-v2, name: app, version: 9")

	// Without Read, the same refusal for what exists and what does not.
	w.asked = holding(0)
	for _, k := range []model.VersionKey{w.key, missing} {
		refusals := map[string]error{}
		_, _, refusals["the version's promotions"] = w.svc.Promotions(w.ctx(), PromotionQuery{
			Repository: k.Repository, Name: k.Name, Version: k.Version, Window: windowOf(10),
		})
		_, _, refusals["the name's promotions"] = w.svc.Promotions(w.ctx(), PromotionQuery{
			Repository: k.Repository, Name: k.Name, Window: windowOf(10),
		})
		_, refusals["a promotion"] = w.svc.Promotion(w.ctx(), k, first.Created)
		_, refusals["a promotion's status"] = w.svc.Status(w.ctx(), k, first.Created)
		for read, err := range refusals {
			if !errors.Is(err, kernel.ErrForbidden) {
				t.Fatalf("%s of %s without Read = %v", read, k, err)
			}
		}
	}

	// The bundle web alone may be read.
	onlyWeb := &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, _ accessapi.Repo, path string, _ accessapi.Actions) bool {
			return rt == accessapi.ResourceReleaseBundle && path == web.ManifestPath()
		},
	}
	stages := func(list []model.Promotion) []string {
		out := make([]string, 0, len(list))
		for _, p := range list {
			out = append(out, p.Key.Name+" "+p.Stage)
		}
		return out
	}
	// app is at QA and web at DEV; a third bundle joins web.
	api := w.other("api")
	r = w.to("DEV")
	r.Key = api
	w.asked = &accessapitest.Decider{Admin: true}
	w.promoted("api to DEV", r)
	for _, c := range []struct {
		name   string
		asked  *accessapitest.Decider
		stage  string
		asc    bool
		window [2]int
		want   []string
	}{
		{"newest first", w.asked, "DEV", false, [2]int{0, 10}, []string{"api DEV", "web DEV"}},
		{"oldest first", w.asked, "DEV", true, [2]int{0, 10}, []string{"web DEV", "api DEV"}},
		{"the second entry", w.asked, "DEV", false, [2]int{1, 10}, []string{"web DEV"}},
		{"another stage", w.asked, "QA", false, [2]int{0, 10}, []string{"app QA"}},
		{"a stage of another case", w.asked, "qa", false, [2]int{0, 10}, []string{}},
		{"a caller who may read one bundle", onlyWeb, "DEV", false, [2]int{0, 10}, []string{"web DEV"}},
		// The offset counts what the caller may read.
		{"that caller's second entry", onlyWeb, "DEV", false, [2]int{1, 10}, []string{}},
		{"a caller who may read none", holding(0), "DEV", false, [2]int{0, 10}, []string{}},
	} {
		w.asked = c.asked
		list, err := w.svc.ByStage(w.ctx(), storing, c.stage, c.asc, windowAt(c.window[0], c.window[1]))
		must(t, err)
		if got := stages(list); !slices.Equal(got, c.want) {
			t.Fatalf("at a stage, %s: %q, want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		name       string
		asked      *accessapitest.Decider
		repository string
		path       string
		window     [2]int
		want       []string
	}{
		{"newest first", &accessapitest.Decider{Admin: true}, storing, "dev-a/app/f0.txt", [2]int{0, 10}, []string{"api DEV", "web DEV", "app DEV"}},
		{"slashes around the path", &accessapitest.Decider{Admin: true}, storing, "/dev-a/app/f0.txt/", [2]int{0, 10}, []string{"api DEV", "web DEV", "app DEV"}},
		{"a window", &accessapitest.Decider{Admin: true}, storing, "dev-a/app/f0.txt", [2]int{1, 1}, []string{"web DEV"}},
		{"a path of another stage", &accessapitest.Decider{Admin: true}, storing, "qa-a/app/f0.txt", [2]int{0, 10}, []string{"app QA"}},
		{"a folder", &accessapitest.Decider{Admin: true}, storing, "dev-a/app", [2]int{0, 10}, []string{}},
		{"a repository", &accessapitest.Decider{Admin: true}, storing, "dev-a", [2]int{0, 10}, []string{}},
		{"a repository and a slash", &accessapitest.Decider{Admin: true}, storing, "dev-a/", [2]int{0, 10}, []string{}},
		{"another storing repository", &accessapitest.Decider{Admin: true}, "alpha-" + storing, "dev-a/app/f0.txt", [2]int{0, 10}, []string{}},
		{"a caller who may read one bundle", onlyWeb, storing, "dev-a/app/f0.txt", [2]int{0, 10}, []string{"web DEV"}},
		{"that caller's second entry", onlyWeb, storing, "dev-a/app/f0.txt", [2]int{1, 10}, []string{}},
		{"a caller who may read none", holding(0), storing, "dev-a/app/f0.txt", [2]int{0, 10}, []string{}},
	} {
		w.asked = c.asked
		list, err := w.svc.ByArtifact(w.ctx(), c.repository, c.path, windowAt(c.window[0], c.window[1]))
		must(t, err)
		if got := stages(list); !slices.Equal(got, c.want) {
			t.Fatalf("at a path, %s: %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := w.svc.ByArtifact(w.ctx(), storing, "dev-a/app/f0.txt", windowOf(0)); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a window without a limit = %v", err)
	}
	// A promotion deleted since the list of versions was read is left out.
	w.asked = &accessapitest.Decider{Admin: true}
	must(t, w.store.Store.Promotions().Delete(t.Context(), web, third.Created))
	list, err := w.svc.ByStage(w.ctx(), storing, "DEV", false, windowOf(10))
	must(t, err)
	if got := stages(list); !slices.Equal(got, []string{"api DEV"}) {
		t.Fatalf("at a stage, after a promotion was deleted: %q", got)
	}

	// A project's bundle goes to the project's repositories only.
	inAlpha := model.VersionKey{Repository: "alpha-" + storing, Name: "app", Version: "1.0.0"}
	w.version(inAlpha, model.VersionCompleted, "alpha", 0)
	r = w.to("DEV")
	r.Key = inAlpha
	if p := w.promoted("a project's bundle", r); !slices.Equal(p.IncludedRepositories, []string{"alpha-dev"}) {
		t.Fatalf("a project's bundle went to %q", p.IncludedRepositories)
	}
	list, err = w.svc.ByArtifact(w.ctx(), "alpha-"+storing, "alpha-dev/app/f0.txt", windowOf(10))
	must(t, err)
	if len(list) != 1 || list[0].Key != inAlpha {
		t.Fatalf("the promotions at the project's path: %+v", list)
	}
}

// TestUnitPromoteFaults: every call a promotion makes of its store, of the
// artifacts module, of the stages, of the repositories and of the queue is
// failed in turn, in each kind of promotion. The request is then answered
// a fault and never a refusal, and once the fault has passed the queue's
// run of what was queued ends every promotion recorded, with each file a
// promotion holds at its path and no other file left at a target.
func TestUnitPromoteFaults(t *testing.T) {
	web := model.VersionKey{Repository: storing, Name: "web", Version: "2.0.0"}
	draft := model.VersionKey{Repository: storing, Name: "app", Version: "2.0.0"}
	for _, scenario := range []struct {
		name string
		// arrange prepares the world and returns the request under test.
		arrange func(w *world) PromoteRequest
		// status is the answer of the request without a fault, 0 for none.
		status int
	}{
		{"a copy", func(w *world) PromoteRequest {
			r := w.to("DEV")
			r.Properties = []model.Property{{Key: "added", Values: []string{"1"}}}
			return r
		}, 0},
		{"the same content again", func(w *world) PromoteRequest {
			w.seed("dev-a/app/f0.txt", "sha0", nil)
			w.promoted("to DEV", w.to("DEV"))
			return w.to("DEV")
		}, 0},
		{"a move", func(w *world) PromoteRequest {
			w.seed("dev-a/app/f0.txt", "sha0", nil)
			w.promoted("to DEV", w.to("DEV"))
			r := w.to("DEV")
			r.Key, r.IncludedRepositories = w.other("api"), []string{"dev-b"}
			w.promoted("another bundle in dev-b", r)
			r = w.to("QA")
			r.Operation = model.PromotionMove
			return r
		}, 0},
		{"a replacement", func(w *world) PromoteRequest {
			w.promoted("to DEV", w.to("DEV"))
			w.version(web, model.VersionCompleted, "", 1)
			files, _, err := w.store.Store.VersionFiles().List(w.t.Context(), web, windowOf(10))
			must(w.t, err)
			files[0].SHA256 = "sha-new"
			must(w.t, w.store.Store.VersionFiles().Replace(w.t.Context(), web, files))
			r := w.to("DEV")
			r.Key, r.OverwriteStrategy = web, model.OverwriteAll
			return r
		}, 0},
		{"a draft", func(w *world) PromoteRequest {
			w.version(draft, model.VersionDraft, "", 0, 1)
			w.keys.pairs[model.DefaultKeyName] = accessapi.Keypair{Name: model.DefaultKeyName, Type: accessapi.KeypairRSA}
			r := w.to("DEV")
			r.Key = draft
			return r
		}, 0},
		{"content that is gone", func(w *world) PromoteRequest {
			w.seed("dev-a/app/f0.txt", "sha0", nil)
			w.promoted("to QA", w.to("QA"))
			w.items.gone["sha1"] = true
			return w.to("DEV")
		}, http.StatusConflict},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			// One run without a fault counts the calls.
			clean := newWorld(t)
			r := scenario.arrange(clean)
			clear(clean.f.calls)
			clean.clock = clean.clock.Add(time.Second)
			_, err := clean.svc.Promote(clean.ctx(), r)
			if scenario.status == 0 {
				must(t, err)
			} else if !refused(err) {
				t.Fatalf("without a fault the request = %v, want %d", err, scenario.status)
			}
			keys := []model.VersionKey{clean.key, web, draft, {Repository: storing, Name: "api", Version: "1.0.0"}}
			clean.settled("without a fault", keys...)
			if len(clean.f.calls) < 8 {
				t.Fatalf("the run made calls of %d kinds only: %v", len(clean.f.calls), clean.f.calls)
			}
			for call, n := range clean.f.calls {
				for at := 1; at <= n; at++ {
					step := fmt.Sprintf("call %d of %s", at, call)
					w := newWorld(t)
					r := scenario.arrange(w)
					clear(w.f.calls)
					w.f.fail[call] = at
					w.clock = w.clock.Add(time.Second)
					_, err := w.svc.Promote(w.ctx(), r)
					wantFault(t, step, err)
					if !errors.Is(err, errFault) {
						t.Fatalf("%s: the request = %v, want the fault", step, err)
					}
					clear(w.f.fail)
					// A draft's copy is the queue's as well.
					if _, err := w.store.Store.Versions().Get(t.Context(), draft); err == nil {
						must(t, w.snap.Run(t.Context(), draft))
					}
					for _, key := range w.work.keys {
						must(t, w.handle(key))
					}
					w.settled(step, keys...)
				}
			}
		})
	}
}

// TestUnitPromotionReadFaults: a read whose store fails is a fault, and
// tells the client nothing.
func TestUnitPromotionReadFaults(t *testing.T) {
	for call, read := range map[string]func(w *world, p model.Promotion) error{
		"Promotions.List": func(w *world, _ model.Promotion) error {
			_, _, err := w.svc.Promotions(w.ctx(), PromotionQuery{Repository: storing, Name: "app", Window: windowOf(10)})
			return err
		},
		"Promotions.Get": func(w *world, p model.Promotion) error {
			_, err := w.svc.Promotion(w.ctx(), w.key, p.Created)
			_, status := w.svc.Status(w.ctx(), w.key, p.Created)
			_, stage := w.svc.ByStage(w.ctx(), storing, "DEV", false, windowOf(10))
			if err == nil || status == nil || stage == nil {
				return nil
			}
			return errors.Join(err, status, stage)
		},
		"Versions.Get": func(w *world, p model.Promotion) error {
			_, err := w.svc.Status(w.ctx(), w.key, p.Created)
			return err
		},
		"Promotions.Files": func(w *world, p model.Promotion) error {
			_, err := w.svc.PromotedFiles(w.ctx(), w.key, p.Created)
			return err
		},
		"Versions.List": func(w *world, _ model.Promotion) error {
			_, err := w.svc.ByStage(w.ctx(), storing, "DEV", false, windowOf(10))
			return err
		},
		"Promotions.Protecting": func(w *world, _ model.Promotion) error {
			_, err := w.svc.ByArtifact(w.ctx(), storing, "dev-a/app/f0.txt", windowOf(10))
			return err
		},
	} {
		w := newWorld(t)
		p := w.promoted("to DEV", w.to("DEV"))
		w.f.fail[call] = everyCall
		err := read(w, p)
		wantFault(t, call, err)
		if !errors.Is(err, errFault) {
			t.Fatalf("%s: %v, want the fault", call, err)
		}
	}
}

// TestUnitPermanent: which errors of a run end its promotion.
func TestUnitPermanent(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{apierror.New(http.StatusConflict, "in the way"), true},
		{apierror.New(http.StatusInternalServerError, "broken"), false},
		{fmt.Errorf("store: %w", artifactsapi.ErrNoContent), true},
		{fmt.Errorf("store: %w", kernel.ErrInvalid), true},
		{errFault, false},
		{errNotReady, false},
		{context.Canceled, false},
	} {
		if got := permanent(c.err); got != c.want {
			t.Errorf("permanent(%v) = %t, want %t", c.err, got, c.want)
		}
	}
	if got := firstMessage(model.Promotion{Key: model.VersionKey{Repository: storing, Name: "app", Version: "1"}}); got !=
		"Promotion of Release Bundle release-bundles-v2/app/1 failed" {
		t.Errorf("a failed promotion without a message is answered %q", got)
	}
	// The zero service reads the wall clock, to the millisecond.
	if now := (Service{}).now(); now.Nanosecond()%int(time.Millisecond) != 0 || time.Since(now) > time.Minute {
		t.Errorf("the default clock reads %s", now)
	}
}
