package lifecycle

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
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
// records FAILED announces both at once, the failure with the refusal's
// text, and a refusal without a record nothing. A move announces nothing
// for the promotion it supersedes, and a rollback and a delete nothing at
// all.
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
			p.RepositoryKey != w.key.Repository || p.Name != w.key.Name || p.ReleaseVersion != w.key.Version || p.ProjectKey != "" ||
			p.CreatedBy != "alice" || p.Message != "" {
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
	want = append(want, started, failed)
	w.announced("a promotion the request fails", want...)
	if got := w.lastMessage(); got != "Invalid promotion overwrite strategy type was provided: never" {
		t.Fatalf("a promotion the request fails says %q", got)
	}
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
	if got := w.lastMessage(); got != "Promotion of Release Bundle "+w.key.String()+" failed" {
		t.Fatalf("work that fails says %q", got)
	}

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

// lastMessage is the message of the newest event.
func (w *world) lastMessage() string {
	w.t.Helper()
	all := storetest.ModuleEvents(w.t, w.store.Store)
	var p releasesapi.BundleV2Event
	must(w.t, json.Unmarshal(all[len(all)-1].Payload, &p))
	return p.Message
}

// TestUnitPromotionFailureTold: a failure is announced with the text a
// client is answered, and with a general one when it is a fault, whose own
// text may name a path on disk or a statement of the database.
func TestUnitPromotionFailureTold(t *testing.T) {
	k := model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1.0.0"}
	general := "Promotion of Release Bundle release-bundles-v2/app/1.0.0 failed"
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a failure":                 {&failure{message: "Target repository x does not exist"}, "Target repository x does not exist"},
		"a failure told otherwise":  {&failure{message: "open /data/x", told: "told"}, "told"},
		"an answer to the client":   {fmt.Errorf("store x: %w", conflict("x/a", model.OverwriteDisabled)), conflict("x/a", model.OverwriteDisabled).Error()},
		"an answer that is a fault": {apierror.New(http.StatusInternalServerError, "SELECT"), general},
		"a fault":                   {errors.New("open /data/blobs/x: permission denied"), general},
	} {
		if got := told(k, tc.err); got != tc.want {
			t.Errorf("%s is told as %q, want %q", name, got, tc.want)
		}
	}
}

// TestUnitPromotionFaultNotTold: a promotion that the last attempt leaves
// FAILED keeps the fault's text in its record and does not send it.
func TestUnitPromotionFaultNotTold(t *testing.T) {
	w := newWorld(t)
	r := w.to("DEV")
	r.Sync = false
	p, err := w.svc.Promote(w.ctx(), r)
	must(t, err)
	must(t, w.svc.Promoter.fail(w.ctx(), w.key, p.Created, errFault))
	if got := w.recorded(w.key, p.Created).Messages; !slices.Equal(got, []string{errFault.Error()}) {
		t.Fatalf("the record says %q", got)
	}
	if got := w.lastMessage(); got != "Promotion of Release Bundle "+w.key.String()+" failed" {
		t.Fatalf("the event says %q", got)
	}
}
