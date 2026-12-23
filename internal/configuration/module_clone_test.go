package configuration

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// The names app calls reach the core rules: a stored urlBase is named, and
// rewritten to --base-url. The rules' refusals are core/system's tests.
func TestUnitCloneBindingsReachCore(t *testing.T) {
	ctx := t.Context()
	configs := inmem.New().Configs()
	if err := configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigURLBase, Key: configdoc.BaseURLKey, Enabled: true,
		Document: []byte(`{"` + configdoc.URLBaseField + `":"https://original.example"}`),
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := StoredBaseURLs(ctx, configs)
	if err != nil || !slices.Equal(stored, []string{configdoc.URLBaseField}) {
		t.Fatalf("stored %q %v", stored, err)
	}
	var r instance.CloneReport
	if err := PrepareClone(ctx, configs, nil, instance.Clone{BaseURL: "https://clone.example"}, &r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := configdoc.StoredScalar(ctx, configs, configdoc.ConfigURLBase, configdoc.URLBaseField)
	if err != nil || !ok || got != "https://clone.example" {
		t.Fatalf("urlBase %q %v %v", got, ok, err)
	}
}
