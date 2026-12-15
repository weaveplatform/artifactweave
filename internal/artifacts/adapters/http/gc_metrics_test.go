package artifactshttp

import (
	"context"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

func TestUnitManualPassIsCounted(t *testing.T) {
	for _, test := range []struct {
		name     string
		injected bool
	}{{"runtime collector", true}, {"fallback collector", false}} {
		t.Run(test.name, func(t *testing.T) {
			telemetry, err := observe.New(observe.Options{Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := telemetry.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			store := inmem.New()
			blobs, err := fs.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			recorder := gc.NewPassRecorder(telemetry.Meters())
			deps := Deps{Store: store, Deps: itemkit.Deps{Blobs: blobs}, GCOnPass: recorder}
			if test.injected {
				deps.GC, err = gc.New(store, blobs, gc.Options{OnPass: recorder})
				if err != nil {
					t.Fatal(err)
				}
			}
			api := New(deps)
			ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
			reply, err := api.RunGarbageCollection(ctx, artgen.RunGarbageCollectionRequestObject{})
			if _, ok := reply.(artgen.RunGarbageCollection200Response); !ok || err != nil {
				t.Fatalf("manual pass: %T, %v", reply, err)
			}
			var out strings.Builder
			if err := telemetry.WriteText(t.Context(), &out, nil); err != nil {
				t.Fatal(err)
			}
			families := observetest.Parse(t, out.String())
			if value, ok := families.Value("artifactweave_gc_passes_total", map[string]string{"outcome": "completed"}); !ok || value != 1 {
				t.Errorf("completed passes: %v, present %t", value, ok)
			}
		})
	}
}
