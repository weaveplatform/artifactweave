package retention_test

import (
	"encoding/json"
	"slices"
	"testing"

	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// TestUnitRetentionDeleteEmitsDeleted: retention deletes through the
// version delete path, so each version it deletes stages one
// release_bundle deleted, and a kept version it skips stages none.
func TestUnitRetentionDeleteEmitsDeleted(t *testing.T) {
	svc, _, _, ctx := world(t)
	signed(t, svc, "app", "1", model.BundleStored, "rb")
	signed(t, svc, "app", "2", model.BundleStored, "rb")
	must(t, svc.SetEnabled(ctx, true))
	must(t, svc.Keep(ctx, []retention.Ref{{"app", "2"}}, nil))
	if n, err := svc.Delete(ctx, []retention.Ref{{"app", "1"}, {"app", "2"}}, false); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want app/1 alone", n, err)
	}
	var got []string
	for _, e := range relstoretest.ModuleEvents(t, svc.Store) {
		var p releasesapi.BundleEvent
		must(t, json.Unmarshal(e.Payload, &p))
		got = append(got, e.Topic+" "+p.Bundle.Name+"/"+p.Bundle.Version)
	}
	if want := []string{releasesapi.ReleaseBundleDeleted + " app/1"}; !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}
