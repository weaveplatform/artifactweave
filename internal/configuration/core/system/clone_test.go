package system_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/system"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

func putBase(t *testing.T, configs configdoc.ConfigStore, kind configdoc.ConfigKind, field, value string) {
	t.Helper()
	if err := configs.Put(t.Context(), configdoc.ConfigDocument{
		Kind: kind, Key: configdoc.BaseURLKey, Enabled: true, Document: []byte(`{"` + field + `":"` + value + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
}

// The clone writes --base-url over each stored base URL scalar and leaves
// an unset one unset.
func TestAccPrepareCloneBaseURLs(t *testing.T) {
	ctx := t.Context()
	configs := inmem.New().Configs()
	if stored, err := system.StoredBaseURLs(ctx, configs); err != nil || len(stored) != 0 {
		t.Fatalf("nothing stored: %q %v", stored, err)
	}
	var r instance.CloneReport
	if err := system.PrepareClone(ctx, configs, nil, instance.Clone{}, &r); err != nil {
		t.Fatalf("no base URL stored and none given: %v", err)
	}
	putBase(t, configs, configdoc.ConfigURLBase, configdoc.URLBaseField, "https://original.example")
	stored, err := system.StoredBaseURLs(ctx, configs)
	if err != nil || !slices.Equal(stored, []string{"urlBase"}) {
		t.Fatalf("stored %q %v", stored, err)
	}
	for _, refused := range []struct{ base string }{{""}, {"ftp://clone.example"}, {"https://cdn.example"}} {
		err := system.PrepareClone(ctx, configs, []string{"cdn.example"}, instance.Clone{BaseURL: refused.base}, &r)
		if !errors.Is(err, kernel.ErrInvalid) && !errors.Is(err, configapi.ErrInvalid) {
			t.Fatalf("--base-url %q: %v", refused.base, err)
		}
	}
	r = instance.CloneReport{}
	if err := system.PrepareClone(ctx, configs, nil, instance.Clone{BaseURL: " https://clone.example "}, &r); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := configdoc.StoredScalar(ctx, configs, configdoc.ConfigURLBase, configdoc.URLBaseField); err != nil || !ok || got != "https://clone.example" {
		t.Fatalf("urlBase %q %v %v", got, ok, err)
	}
	if _, ok, _ := configdoc.StoredScalar(ctx, configs, configdoc.ConfigFederatedRepoURLBase, configdoc.FederatedRepoURLBaseField); ok {
		t.Fatal("an unset federatedRepoUrlBase was written")
	}
	if n, ok := r.Counted(instance.CloneChanged, "stored base URLs set to --base-url"); !ok || n != 1 {
		t.Fatalf("counted %d %v", n, ok)
	}
}

type brokenConfigs struct {
	configdoc.ConfigStore
	get, put error
}

func (b brokenConfigs) Get(ctx context.Context, kind configdoc.ConfigKind, key string) (configdoc.ConfigDocument, error) {
	if b.get != nil {
		return configdoc.ConfigDocument{}, b.get
	}
	return b.ConfigStore.Get(ctx, kind, key) //nolint:wrapcheck // test fake
}

func (b brokenConfigs) Put(ctx context.Context, d configdoc.ConfigDocument) error {
	if b.put != nil {
		return b.put
	}
	return b.ConfigStore.Put(ctx, d) //nolint:wrapcheck // test fake
}

func TestAccPrepareCloneBaseURLFails(t *testing.T) {
	ctx := t.Context()
	boom := errors.New("boom")
	configs := inmem.New().Configs()
	putBase(t, configs, configdoc.ConfigFederatedRepoURLBase, configdoc.FederatedRepoURLBaseField, "https://original.example")
	clone := instance.Clone{BaseURL: "https://clone.example"}
	var r instance.CloneReport
	for name, store := range map[string]configdoc.ConfigStore{
		"get": brokenConfigs{ConfigStore: configs, get: boom},
		"put": brokenConfigs{ConfigStore: configs, put: boom},
	} {
		if err := system.PrepareClone(ctx, store, nil, clone, &r); !errors.Is(err, boom) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := system.StoredBaseURLs(ctx, brokenConfigs{ConfigStore: configs, get: boom}); !errors.Is(err, boom) {
		t.Fatalf("StoredBaseURLs: %v", err)
	}
	if err := configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigURLBase, Key: configdoc.BaseURLKey, Document: []byte(`[1]`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := system.PrepareClone(ctx, configs, nil, clone, &r); err == nil {
		t.Fatal("an unreadable stored urlBase was overwritten")
	}
}
