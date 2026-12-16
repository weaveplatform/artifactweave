package remote_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// quotaVolume is a measured volume whose usage a test moves.
type quotaVolume struct {
	mu   sync.Mutex
	used int64
	err  error
}

func (v *quotaVolume) Measure(context.Context) (int64, int64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return 1000, v.used, v.err
}

func (v *quotaVolume) set(used int64, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.used, v.err = used, err
}

// quotaWorld is policyFixture over a store whose global quota refuses
// growth at 95% of v.
func quotaWorld(t *testing.T) (*policyWorld, *quotaVolume) {
	t.Helper()
	v := &quotaVolume{used: 100}
	db := inmem.NewWithCapacity(v)
	// The kind and key are configuration/core/quota's ConfigKind and
	// ConfigKey, which this module may not import (decision 0044).
	if err := db.Configs().Put(t.Context(), configdoc.ConfigDocument{
		Kind: "storage_quota", Key: "default", Enabled: true,
		Document: []byte(`{"enabled":true,"diskSpaceLimitPercentage":95}`),
	}); err != nil {
		t.Fatal(err)
	}
	return policyFixtureOn(t, db), v
}

// TestAccPolicyQuotaRefusesAColdFill (#2497): at the storage quota's limit
// a cold fill answers kernel.ErrDiskQuota and keeps nothing, as 7.161.26's
// RemoteRepoBase.downloadAndSave refuses it with assertStorageQuota's 413,
// where it was served once without being kept; the next read asks the
// upstream again, as no miss was remembered. A copy the cache already holds
// is still served, a remote that stores nothing still streams, and a caller
// who may not fill the cache is refused for that first.
func TestAccPolicyQuotaRefusesAColdFill(t *testing.T) {
	w, v := quotaWorld(t)
	w.up.Set("/lib/warm.jar", fakeupstream.Resource{Body: []byte("warm")})
	w.up.Set("/lib/cold.jar", fakeupstream.Resource{Body: []byte("cold")})
	warm := w.request("lib/warm.jar", source.ResourceKindArtifact)
	w.mustRead(warm, "warm")
	v.set(960, nil)

	cold := w.request("lib/cold.jar", source.ResourceKindArtifact)
	for range 2 {
		if _, err := w.read(cold); err != kernel.ErrDiskQuota { //nolint:errorlint // the sentinel alone, never the store's wrapping
			t.Fatalf("cold fill at the limit: %v", err)
		}
	}
	if n := w.up.Count(http.MethodGet, "/lib/cold.jar"); n != 2 {
		t.Fatalf("upstream GETs %d, want 2: %v", n, w.up.Requests())
	}
	if e, err := w.db.RemoteCache().Read(t.Context(), w.p.CacheKey(cold, "credential-1")); err == nil && e.ItemID != 0 {
		t.Fatalf("the refused fill was kept: %+v", e)
	}

	asked := len(w.up.Requests())
	w.mustRead(warm, "warm")
	if len(w.up.Requests()) != asked {
		t.Fatalf("the warm copy asked the upstream: %v", w.up.Requests())
	}

	wantFillDenied(t, func() error { _, err := w.read(readOnly(cold)); return err }(), "lib/cold.jar")

	streamed := cold
	streamed.Repo.StoreArtifactsLocally = ptr(false)
	w.mustRead(streamed, "cold")

	// An unmeasurable volume keeps today's answer: served, not kept [I].
	v.set(0, errors.New("statfs failed"))
	w.mustRead(cold, "cold")
	if e, err := w.db.RemoteCache().Read(t.Context(), w.p.CacheKey(cold, "credential-1")); err == nil && e.ItemID != 0 {
		t.Fatalf("a fill the capacity refused was kept: %+v", e)
	}

	v.set(100, nil)
	w.mustRead(cold, "cold")
}
