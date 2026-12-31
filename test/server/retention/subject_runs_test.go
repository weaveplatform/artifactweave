package retention_test

import (
	"encoding/csv"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	retapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// TestAccSubjectRunRemovesAndReports proves criterion 3 of CLN-01a: a manual
// run removes exactly what Selects accepts through the type's Subjects and
// records each outcome; a dry run removes nothing.
func TestAccSubjectRunRemovesAndReports(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		t.Run("removes", func(t *testing.T) { subjectRunRemoves(t, newSubjectFixture(t, newStore(t))) })
		t.Run("dry_run", func(t *testing.T) { subjectDryRun(t, newSubjectFixture(t, newStore(t))) })
		t.Run("nothing_selected", func(t *testing.T) { subjectRunSelectsNothing(t, newSubjectFixture(t, newStore(t))) })
		t.Run("kept_paths", func(t *testing.T) { subjectRunKeepsPaths(t, newSubjectFixture(t, newStore(t))) })
		t.Run("report_columns", func(t *testing.T) { subjectReportColumns(t, newSubjectFixture(t, newStore(t))) })
		t.Run("subject_without_repository", func(t *testing.T) { subjectWithoutRepository(t, newSubjectFixture(t, newStore(t))) })
	})
}

// seedSelection stores two bundles a policy selects and three it does not:
// another name, too young, and promoted to a stage the policy spares.
func seedSelection(f *subjectFixture) (selected, spared []model.CleanupSubject) {
	selected = []model.CleanupSubject{
		f.subject(model.CleanupReleaseBundle, "app-a", "1.0", 100),
		f.subject(model.CleanupReleaseBundle, "app-b", "2.0", 0),
	}
	young := f.subject(model.CleanupReleaseBundle, "app-c", "3.0", 7)
	young.Created = f.now.AddDate(0, 0, -1)
	promoted := f.subject(model.CleanupReleaseBundle, "app-d", "4.0", 7)
	promoted.Stages = []string{"PROD"}
	spared = []model.CleanupSubject{f.subject(model.CleanupReleaseBundle, "other", "1.0", 7), young, promoted}
	f.subjects.add(selected...)
	f.subjects.add(spared...)
	// A build of a selected bundle's name is another type's subject.
	f.subjects.add(f.subject(model.CleanupBuild, "app-a", "1", 5))
	return selected, spared
}

func sparingPolicy(f *subjectFixture, t *testing.T) {
	t.Helper()
	p := subjectPolicy("bundle-policy", model.CleanupReleaseBundle, "")
	p.Criteria.ExcludePromotedEnvironments = []string{"prod"}
	storekit.Get[model.CleanupPolicy](t)(f.bundles.Create(f.caller, p.Key, p))
	storekit.Must(t, f.bundles.Enable(f.caller, p.Key, true))
}

func subjectRunRemoves(t *testing.T, f *subjectFixture) {
	selected, spared := seedSelection(f)
	f.subjects.pageSize = 1 // every listed subject crosses a page boundary
	sparingPolicy(f, t)
	r, w, _ := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	finished := f.run(t, r)
	if finished.Status != retapi.RunCompleted || finished.ItemType != model.CleanupReleaseBundle || finished.TotalItems != 2 || finished.CleanedItems != 2 ||
		finished.CleanedSize != 100 {
		t.Fatalf("status=%s total=%d cleaned=%d bytes=%d", finished.Status, finished.TotalItems, finished.CleanedItems, finished.CleanedSize)
	}
	for _, s := range selected {
		if f.subjects.removals(s) != 1 || f.subjects.present(s) {
			t.Fatal("a selected subject was not removed once", s.Name)
		}
	}
	for _, s := range append(spared, f.subject(model.CleanupBuild, "app-a", "1", 5)) {
		if f.subjects.removals(s) != 0 || !f.subjects.present(s) {
			t.Fatal("an unselected subject was removed", s.ItemType, s.Name)
		}
	}
	storekit.Same(t, "recorded outcomes", []string{"app-a deleted removed", "app-b deleted removed"}, f.outcomes(t, r))
	for i, e := range f.entries(t, r) {
		if e.EntityID != int64(i+1) || e.VersionID != e.EntityID || e.Subject.Revision != selected[i].Revision {
			t.Fatal("an entry lost its position or subject", e.EntityID, e.VersionID)
		}
	}
	p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, r.ID))
	if p.Phase != model.CleanupFinished || p.Subjects != 2 {
		t.Fatal("finished progress lost its subject count", p.Phase, p.Subjects)
	}
	report := storekit.Get[cleanup.RunReport](t)(f.bundles.Report(f.caller, "bundle-policy", r.ID))
	if report.Totals.Items != 2 || report.Totals.Deleted != 2 || report.Totals.DeletedVirtualBytes != 100 || report.Totals.DeletedContentBytes != 100 {
		t.Fatal("report totals do not count the removed subjects", report.Totals)
	}
	f.packageUntouched(t)
}

func subjectDryRun(t *testing.T, f *subjectFixture) {
	selected, _ := seedSelection(f)
	sparingPolicy(f, t)
	storekit.Must(t, f.bundles.Enable(f.caller, "bundle-policy", false)) // a dry run needs no enablement
	r, w, _ := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, true)
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	finished := f.run(t, r)
	if finished.Status != retapi.RunCompleted || !finished.DryRun || finished.TotalItems != 2 || finished.CleanedItems != 0 || finished.CleanedSize != 0 {
		t.Fatalf("status=%s total=%d cleaned=%d", finished.Status, finished.TotalItems, finished.CleanedItems)
	}
	if len(f.subjects.attempted()) != 0 {
		t.Fatal("a dry run called Remove", f.subjects.attempted())
	}
	for _, s := range selected {
		if !f.subjects.present(s) {
			t.Fatal("a dry run removed a subject")
		}
	}
	storekit.Same(t, "dry outcomes", []string{"app-a selected selected", "app-b selected selected"}, f.outcomes(t, r))
	if p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, r.ID)); p.Phase != model.CleanupFinished {
		t.Fatal("a dry run entered another phase", p.Phase)
	}
	report := storekit.Get[cleanup.RunReport](t)(f.bundles.Report(f.caller, "bundle-policy", r.ID))
	if report.Totals.Selected != 2 || report.Totals.SelectedVirtualBytes != 100 || report.Totals.Deleted != 0 {
		t.Fatal("dry report totals", report.Totals)
	}
	f.packageUntouched(t)
}

func subjectRunSelectsNothing(t *testing.T, f *subjectFixture) {
	f.subjects.add(f.subject(model.CleanupBuild, "other", "1", 5))
	f.enabled(t, "build-policy", model.CleanupBuild)
	r, w, _ := f.admit(t, "build-policy", model.CleanupBuild, false)
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	finished := f.run(t, r)
	if finished.Status != retapi.RunCompleted || finished.TotalItems != 0 || len(f.entries(t, r)) != 0 || len(f.subjects.attempted()) != 0 {
		t.Fatal("an empty selection removed or recorded something", finished.Status, finished.TotalItems)
	}
	p := storekit.Get[model.CleanupProgress](t)(f.db.Cleanup().Progress(f.ctx, r.ID))
	if p.Phase != model.CleanupFinished || p.Subjects != 0 {
		t.Fatal("an empty selection did not finish from its listing", p.Phase)
	}
	// A run that selected nothing has no downloadable report.
	_, err := f.builds.OpenItemReport(f.caller, "build-policy", r.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

func subjectRunKeepsPaths(t *testing.T, f *subjectFixture) {
	kept := f.subject(model.CleanupBuild, "app-a", "7", 40)
	plain := f.subject(model.CleanupBuild, "app-b", "8", 2)
	f.subjects.add(kept, plain)
	f.subjects.kept[subjectKey(kept)] = []string{"libs/app-a-7.jar", "libs/app-a-7.pom"}
	f.enabled(t, "build-policy", model.CleanupBuild)
	r, w, _ := f.admit(t, "build-policy", model.CleanupBuild, false)
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	if finished := f.run(t, r); finished.Status != retapi.RunCompleted || finished.CleanedItems != 2 || finished.CleanedSize != 42 {
		t.Fatal("kept paths changed the run's totals", finished.Status, finished.CleanedItems, finished.CleanedSize)
	}
	storekit.Same(t, "kept outcomes", []string{"app-a deleted removed_with_kept_paths", "app-b deleted removed"}, f.outcomes(t, r))
	entries := f.entries(t, r)
	storekit.Same(t, "kept paths", []string{"libs/app-a-7.jar", "libs/app-a-7.pom"}, entries[0].Subject.Kept)
	if len(entries[1].Subject.Kept) != 0 {
		t.Fatal("a removal that kept nothing recorded kept paths")
	}
}

// One run over a release bundle and one over a build, each downloaded through
// the package service's report route: every row follows research 47's layout.
func subjectReportColumns(t *testing.T, f *subjectFixture) {
	bundle := f.subject(model.CleanupReleaseBundle, "app-web", "1.2.0", 2048)
	build := f.subject(model.CleanupBuild, "app-ci", "42", 512)
	f.subjects.add(bundle, build)
	f.subjects.kept[subjectKey(build)] = []string{"libs/app.jar", "libs/app.pom"}
	f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
	f.enabled(t, "build-policy", model.CleanupBuild)
	w := policyWorld{t: t, store: f.db, h: f.handler}
	for _, tc := range []struct {
		key      string
		itemType model.CleanupItemType
		want     []string
	}{
		{"bundle-policy", model.CleanupReleaseBundle, []string{"release-bundles-v2", "app-web/1.2.0", "2048", "", "deleted", "removed"}},
		{"build-policy", model.CleanupBuild, []string{"artifactory-build-info", "app-ci/42", "512", "", "deleted", "removed_with_kept_paths: libs/app.jar, libs/app.pom"}},
	} {
		r, work, _ := f.admit(t, tc.key, tc.itemType, false)
		storekit.Must(t, f.executor.Execute(f.ctx, work))
		response := w.request(http.MethodGet, cleanupReports+"downloadReport?policyKey="+tc.key+"&runId="+strconv.FormatInt(r.ID, 10), "admin", "", http.StatusOK)
		rows, err := csv.NewReader(response.Body).ReadAll()
		storekit.Must(t, err)
		storekit.Same(t, tc.key+" report", [][]string{{"repository", "path", "size", "sha256", "outcome", "reason"}, tc.want}, rows)
		if !f.run(t, r).ReportDownloaded {
			t.Fatal("a complete subject report was not recorded as downloaded")
		}
	}
}

// Page must name where a subject is stored; the run refuses one that does
// not before writing anything, and fails.
func subjectWithoutRepository(t *testing.T, f *subjectFixture) {
	nowhere := f.subject(model.CleanupReleaseBundle, "app-a", "1.0", 10)
	nowhere.Repository = ""
	f.subjects.add(nowhere, f.subject(model.CleanupReleaseBundle, "app-b", "1.0", 10))
	f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
	r, w, _ := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
	w.FinalAttempt = true
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	if finished := f.run(t, r); finished.Status != retapi.RunFailed || finished.TotalItems != 0 {
		t.Fatal("a subject without a repository did not fail the run", finished.Status, finished.TotalItems)
	}
	if len(f.entries(t, r)) != 0 || len(f.subjects.attempted()) != 0 {
		t.Fatal("the refused listing wrote an entry or removed a subject")
	}
	// The failed run leaves its policy editable.
	storekit.Must(t, f.bundles.Delete(f.caller, "bundle-policy"))
}

// TestAccSubjectRunRefusals proves criterion 6 of CLN-01a: each refusal is
// recorded on its subject and the run goes on to remove the next one.
func TestAccSubjectRunRefusals(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		for _, tc := range []struct {
			name    string
			refuse  func(*subjectFixture, model.CleanupSubject)
			outcome string
			status  retapi.RunStatus
		}{
			{"stale", func(f *subjectFixture, s model.CleanupSubject) {
				f.subjects.change(s, func(current *model.CleanupSubject) { current.Revision = "replaced" })
			}, "app-a skipped snapshot_changed", retapi.RunCompleted},
			{"missing", func(f *subjectFixture, s model.CleanupSubject) { f.subjects.drop(s) }, "app-a skipped snapshot_changed", retapi.RunCompleted},
			{"refusal_with_reason", func(f *subjectFixture, s model.CleanupSubject) {
				f.subjects.refuse = func(attempt model.CleanupSubject) error {
					if attempt.Name == s.Name {
						return &cleanup.SubjectRefusal{Reason: "distributed_to_edges"}
					}
					return nil
				}
			}, "app-a skipped distributed_to_edges", retapi.RunCompleted},
			{"forbidden", func(f *subjectFixture, s model.CleanupSubject) {
				f.subjects.refuse = func(attempt model.CleanupSubject) error {
					if attempt.Name == s.Name {
						return kernel.ErrForbidden
					}
					return nil
				}
			}, "app-a failed delete_permission_denied", retapi.RunCompletedWithErrors},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newSubjectFixture(t, newStore(t))
				first, second := f.subject(model.CleanupReleaseBundle, "app-a", "1", 10), f.subject(model.CleanupReleaseBundle, "app-b", "1", 20)
				f.subjects.add(first, second)
				f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
				r, w, fence := f.admit(t, "bundle-policy", model.CleanupReleaseBundle, false)
				f.removing(t, r, fence, 0)
				tc.refuse(f, first)
				storekit.Must(t, f.executor.Execute(f.ctx, w))
				finished := f.run(t, r)
				if finished.Status != tc.status || finished.TotalItems != 2 || finished.CleanedItems != 1 || finished.CleanedSize != 20 {
					t.Fatalf("status=%s total=%d cleaned=%d bytes=%d", finished.Status, finished.TotalItems, finished.CleanedItems, finished.CleanedSize)
				}
				storekit.Same(t, "refusal outcomes", []string{tc.outcome, "app-b deleted removed"}, f.outcomes(t, r))
				if f.subjects.removals(first) != 0 || f.subjects.removals(second) != 1 {
					t.Fatal("a refused subject was removed, or the next one was not")
				}
				if !slices.Equal(f.subjects.attempted(), []string{subjectKey(first), subjectKey(second)}) {
					t.Fatal("a refused subject was attempted again", f.subjects.attempted())
				}
				report := storekit.Get[cleanup.RunReport](t)(f.bundles.Report(f.caller, "bundle-policy", r.ID))
				if report.Totals.Items != 2 || report.Totals.Deleted != 1 || report.Totals.Skipped+report.Totals.Failed != 1 {
					t.Fatal("report totals lost the refusal", report.Totals)
				}
			})
		}
	})
}
