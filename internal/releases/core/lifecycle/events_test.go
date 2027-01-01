package lifecycle

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

func (w *world) announced(step string, want ...string) {
	w.t.Helper()
	if got := storetest.Topics(w.t, w.store.Store); !slices.Equal(got, want) {
		w.t.Fatalf("%s: the events are %q, want %q", step, got, want)
	}
}

// TestUnitReleaseBundleV2PromotionEvents: a promotion announces its start
// when it is recorded and its end when its work ends, each in the
// project of the version and as its creator's; one the request itself
// records FAILED announces that alone, and a refusal without a record
// nothing. A move announces nothing for the promotion it supersedes, and a
// rollback and a delete nothing at all.
func TestUnitReleaseBundleV2PromotionEvents(t *testing.T) {
	const started, completed, failed = releasesapi.ReleaseBundleV2PromotionStarted,
		releasesapi.ReleaseBundleV2PromotionCompleted, releasesapi.ReleaseBundleV2PromotionFailed
	w := newWorld(t)
	r := w.to("DEV")
	r.Sync = false
	dev, err := w.svc.Promote(w.ctx(), r)
	must(t, err)
	want := []string{started}
	w.announced("a promotion that does not wait", want...)
	must(t, w.handle(w.work.keys[0]))
	want = append(want, completed)
	w.announced("its work", want...)
	must(t, w.handle(w.work.keys[0]))
	w.announced("its work again", want...)
	for _, e := range storetest.ModuleEvents(t, w.store.Store) {
		var p releasesapi.BundleV2Event
		must(t, json.Unmarshal(e.Payload, &p))
		if e.Key != "release_bundle_v2:"+w.key.String() || p.Stage != "DEV" || !p.Created.Equal(dev.Created) || p.Actor.Name != "alice" ||
			p.RepositoryKey != w.key.Repository || p.Name != w.key.Name || p.ReleaseVersion != w.key.Version || p.ProjectKey != "" {
			t.Fatalf("%s is keyed %q and carries %+v", e.Topic, e.Key, p)
		}
	}

	w.clock = w.clock.Add(time.Second)
	w.promoted("a move", w.moving("QA"))
	want = append(want, started, completed)
	w.announced("a move", want...)
	_, err = w.svc.RollbackPromotion(w.ctx(), RollbackRequest{Key: w.key, FromStage: "QA"})
	must(t, err)
	must(t, w.svc.DeletePromotion(w.ctx(), w.key, dev.Created))
	w.announced("a rollback and a delete", want...)

	w.clock = w.clock.Add(time.Second)
	bad := w.to("DEV")
	bad.OverwriteStrategy = "never"
	if _, err := w.svc.Promote(w.ctx(), bad); err == nil || w.promotions(w.key)[0].Status != model.PromotionFailed {
		t.Fatalf("a strategy that is none = %v", err)
	}
	want = append(want, failed)
	w.announced("a promotion the request fails", want...)
	recorded := len(w.promotions(w.key))
	if _, err := w.svc.Promote(w.ctx(), w.to("NOWHERE")); err == nil || len(w.promotions(w.key)) != recorded {
		t.Fatalf("a promotion to a stage that is none = %v, %d records", err, len(w.promotions(w.key)))
	}
	w.announced("a refusal without a record", want...)

	// The work fails: a file that is no longer stored.
	w = newWorld(t)
	w.items.gone["sha1"] = true
	r = w.to("DEV")
	r.Sync = false
	_, err = w.svc.Promote(w.ctx(), r)
	must(t, err)
	must(t, w.handle(w.work.keys[0]))
	w.announced("work that fails", started, failed)

	alpha := model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1.0.0"}
	w = newWorld(t)
	w.version(alpha, model.VersionCompleted, "alpha", 0)
	r = w.to("DEV")
	r.Key = alpha
	w.promoted("in a project", r)
	w.announced("in a project", started, completed)
	for _, e := range storetest.ModuleEvents(t, w.store.Store) {
		var p releasesapi.BundleV2Event
		must(t, json.Unmarshal(e.Payload, &p))
		if p.ProjectKey != "alpha" || p.RepositoryKey != alpha.Repository {
			t.Fatalf("%s carries %+v", e.Topic, p)
		}
	}
}
