package retention_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	retapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// TestAccCleanupItemTypePolicies proves criterion 1 of CLN-01a: a release
// bundle or build policy has the package policy's whole lifecycle on a service
// of its own type, and no service of another type can see it.
func TestAccCleanupItemTypePolicies(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		for _, itemType := range []model.CleanupItemType{model.CleanupReleaseBundle, model.CleanupBuild} {
			t.Run(string(itemType), func(t *testing.T) { cleanupItemTypePolicy(t, newSubjectFixture(t, newStore(t)), itemType) })
		}
		t.Run("disable_all", func(t *testing.T) { cleanupItemTypesDisableAll(t, newSubjectFixture(t, newStore(t))) })
	})
}

func cleanupItemTypePolicy(t *testing.T, f *subjectFixture, itemType model.CleanupItemType) {
	s := f.of(itemType)
	other := f.bundles
	if itemType == model.CleanupReleaseBundle {
		other = f.builds
	}
	const key = "subject-policy"
	in := subjectPolicy(key, itemType, "")
	in.CronExp = "0 0 2 * * ?"
	created := storekit.Get[model.CleanupPolicy](t)(s.Create(f.caller, key, in))
	if created.ItemType != itemType || created.Enabled || created.Revision == "" {
		t.Fatalf("created policy: type=%s enabled=%t", created.ItemType, created.Enabled)
	}
	// The package check would default a policy with no age to two years.
	if created.Criteria.LastDownloadedBeforeInDays != 0 || created.Criteria.CreatedBeforeInDays != 30 {
		t.Fatal("a subject policy passed through the package criteria check", created.Criteria)
	}
	got := storekit.Get[model.CleanupPolicy](t)(s.Get(f.caller, key, true))
	if got.Key != key || got.ItemType != itemType {
		t.Fatal("read lost the policy", got.Key, got.ItemType)
	}
	listed := storekit.Get[[]model.CleanupPolicy](t)(s.List(f.caller, ""))
	if !slices.ContainsFunc(listed, func(p model.CleanupPolicy) bool { return p.Key == key }) ||
		slices.ContainsFunc(listed, func(p model.CleanupPolicy) bool { return p.ItemType != itemType }) {
		t.Fatal("list is not the service's own type", listed)
	}
	in.Description = "edited"
	updated := storekit.Get[model.CleanupPolicy](t)(s.Update(f.caller, key, in))
	if updated.Description != "edited" || updated.Revision == created.Revision {
		t.Fatal("update did not replace the configuration")
	}
	storekit.Must(t, s.Enable(f.caller, key, true))
	position := storekit.Get[schedule.State](t)(f.db.Schedules().Get(f.ctx, schedule.Reference{Kind: cleanup.ScheduleKindOf(itemType), Key: key}))
	stored := storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, key))
	if !stored.Enabled || !position.Enabled || position.Revision != stored.Revision {
		t.Fatal("enablement did not schedule the policy under its own kind")
	}
	storekit.Must(t, s.Enable(f.caller, key, false))
	if storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, key)).Enabled {
		t.Fatal("disable left the policy enabled")
	}

	// Invisible to every service of another type, as a build policy is to
	// the package service: each answer is not-found, and nothing changes.
	for _, foreign := range []cleanup.Service{f.policies, other} {
		_, err := foreign.Get(f.caller, key, false)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, err = foreign.Update(f.caller, key, in)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		storekit.WantErr(t, foreign.Enable(f.caller, key, true), kernel.ErrNotFound)
		storekit.WantErr(t, foreign.Delete(f.caller, key), kernel.ErrNotFound)
		_, err = foreign.ManualRun(f.caller, key, true)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		if slices.ContainsFunc(storekit.Get[[]model.CleanupPolicy](t)(foreign.List(f.caller, "")), func(p model.CleanupPolicy) bool { return p.Key == key }) {
			t.Fatal("another type's list showed the policy")
		}
	}
	if storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, key)).Revision != storekit.Get[model.CleanupPolicy](t)(s.Get(f.caller, key, false)).Revision {
		t.Fatal("a foreign service changed the policy")
	}

	// A service of this type refuses another type, and one with no criteria
	// check refuses every policy rather than storing unchecked criteria.
	wrong := subjectPolicy("wrong-type", itemType, "")
	wrong.ItemType = model.CleanupPackage
	_, err := s.Create(f.caller, wrong.Key, wrong)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	unchecked := f.module.PoliciesOf(itemType)
	_, err = unchecked.Create(f.caller, "unchecked", subjectPolicy("unchecked", itemType, ""))
	storekit.WantErr(t, err, kernel.ErrInvalid)

	storekit.Must(t, s.Delete(f.caller, key))
	_, err = s.Get(f.caller, key, false)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = f.db.Schedules().Get(f.ctx, schedule.Reference{Kind: cleanup.ScheduleKindOf(itemType), Key: key})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	f.packageUntouched(t)
}

// DisableAll on any service disables every type's policies and stops their
// admitted runs.
func cleanupItemTypesDisableAll(t *testing.T, f *subjectFixture) {
	f.subjects.add(f.subject(model.CleanupReleaseBundle, "app-a", "1", 10))
	f.enabled(t, "bundle-policy", model.CleanupReleaseBundle)
	f.enabled(t, "build-policy", model.CleanupBuild)
	r := storekit.Get[model.CleanupRun](t)(f.bundles.ManualRun(f.caller, "bundle-policy", false))
	storekit.Must(t, f.builds.DisableAll(f.caller, ""))
	for _, key := range []string{"bundle-policy", "build-policy", "execution-policy"} {
		if storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, key)).Enabled {
			t.Fatal("force disable left a policy enabled", key)
		}
	}
	if status := f.run(t, r).Status; status != retapi.RunStopping {
		t.Fatal("force disable did not stop the admitted bundle run", status)
	}
	w, _ := f.lease(t, r, "disable-worker")
	storekit.Must(t, f.executor.Execute(f.ctx, w))
	finished := f.run(t, r)
	if finished.Status != retapi.RunStopped || finished.CleanedItems != 0 || f.subjects.removals(f.subject(model.CleanupReleaseBundle, "app-a", "1", 10)) != 0 {
		t.Fatal("a stopped subject run removed a subject", finished.Status, finished.CleanedItems)
	}
}

// TestAccCleanupItemTypeKeysAreShared proves criterion 2 of CLN-01a: one key
// names one policy across the three item types (ruling R29).
func TestAccCleanupItemTypeKeysAreShared(t *testing.T) {
	onEveryStore(t, func(t *testing.T, newStore func(*testing.T) harness.Store) {
		f := newSubjectFixture(t, newStore(t))
		// The fixture's package policy holds execution-policy.
		for _, itemType := range []model.CleanupItemType{model.CleanupReleaseBundle, model.CleanupBuild} {
			_, err := f.of(itemType).Create(f.caller, "execution-policy", subjectPolicy("execution-policy", itemType, ""))
			storekit.WantErr(t, err, kernel.ErrConflict)
		}
		storekit.Get[model.CleanupPolicy](t)(f.bundles.Create(f.caller, "shared-key", subjectPolicy("shared-key", model.CleanupReleaseBundle, "")))
		for _, itemType := range []model.CleanupItemType{model.CleanupReleaseBundle, model.CleanupBuild} {
			_, err := f.of(itemType).Create(f.caller, "shared-key", subjectPolicy("shared-key", itemType, ""))
			storekit.WantErr(t, err, kernel.ErrConflict)
		}
		w := policyWorld{t: t, store: f.db, h: f.handler}
		w.request(
			http.MethodPost,
			policies+"/shared-key",
			"admin",
			`{"key":"shared-key","searchCriteria":{"packageTypes":["generic"],"repos":["execution"],"includedPackages":["**"],"keepLastNVersions":1}}`,
			http.StatusConflict,
		)
		stored := storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, "shared-key"))
		if stored.ItemType != model.CleanupReleaseBundle || stored.Description != "old releaseBundle" {
			t.Fatal("a refused create replaced the key's policy", stored.ItemType)
		}
		if storekit.Get[model.CleanupPolicy](t)(f.db.Cleanup().Policy(f.ctx, "execution-policy")).ItemType != model.CleanupPackage {
			t.Fatal("a refused create replaced the package policy")
		}
	})
}
