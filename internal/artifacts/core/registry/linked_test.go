package registry_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// linked is the paths LinkedFiles returns for the file at path of c.
func (w *world) linked(c repo.Config, path string) ([]string, error) {
	w.t.Helper()
	m, err := w.item(c, path)
	if err != nil {
		w.t.Fatal(err)
	}
	files, err := w.svc.LinkedFiles(context.Background(), c, m)
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.FullPath())
	}
	return out, err
}

func (w *world) drop(c repo.Config, path string) {
	w.t.Helper()
	if _, err := w.db.Items().Delete(context.Background(), c.Key, false, path); err != nil {
		w.t.Fatal(err)
	}
}

// failingProperties fails every read of an item's properties.
type failingProperties struct{ port.ItemStore }

func (failingProperties) Properties(context.Context, int64) (model.Properties, error) {
	return nil, errBoom
}

// itemsStore is a store whose items are replaced.
type itemsStore struct {
	registry.Store
	items port.ItemStore
}

func (s itemsStore) Items() port.ItemStore { return s.items }

// TestUnitLinkedFiles: the files that belong with an image manifest are its
// config and layers in the manifest's own folder, in the manifest's order;
// with a list, each platform manifest it names followed by that manifest's
// own, a platform named twice once. A manifest stored without a media type
// is read as an OCI one. A config, a layer or a platform manifest that the
// repository does not hold is named with the path it would have. A file
// that is no manifest of a registry repository has none.
func TestUnitLinkedFiles(t *testing.T) {
	w := newWorld(t, inmem.New())
	ctx := context.Background()
	blob := func(folder, content string) string { return "app/" + folder + "/" + layout.BlobFile(sum(content)) }

	// An image by tag. Its layers are in another order than any platform's
	// below, so its manifest is no platform's.
	w.upload(imageConfig, layerA, layerB)
	body, digest := manifestOf(layerB, layerA)
	if err := w.push(body, digest, "v1"); err != nil {
		t.Fatal(err)
	}
	got, err := w.linked(w.docker, "app/v1/manifest.json")
	if want := []string{blob("v1", imageConfig), blob("v1", layerB), blob("v1", layerA)}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("an image links %q, %v, want %q", got, err, want)
	}

	// A list of two platforms, one of them named twice.
	platforms := w.platforms()
	index, indexDigest := indexOf(layout.MediaTypeOCIIndex, platforms[0], platforms[1], platforms[0])
	if err := w.pushAs(layout.MediaTypeOCIIndex, index, indexDigest, "multi"); err != nil {
		t.Fatal(err)
	}
	first, second := layout.DigestFolder(sum(platforms[0])), layout.DigestFolder(sum(platforms[1]))
	want := []string{
		"app/" + first + "/manifest.json", blob(first, imageConfig), blob(first, layerA),
		"app/" + second + "/manifest.json", blob(second, imageConfig), blob(second, layerB),
	}
	got, err = w.linked(w.docker, "app/multi/list.manifest.json")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("a list links %q, %v, want %q", got, err, want)
	}

	// Tags that hold a platform too change nothing: a tag can be pushed
	// over where the files are stored next. One that alone holds a platform,
	// as for a list stored before a push kept each in its digest folder, is
	// where it is read from.
	if err := w.push(platforms[0], sum(platforms[0]), "a", "zz"); err != nil {
		t.Fatal(err)
	}
	got, err = w.linked(w.docker, "app/multi/list.manifest.json")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("a list of a tagged platform links %q, %v, want %q", got, err, want)
	}
	w.drop(w.docker, "app/zz")
	w.drop(w.docker, "app/"+first)
	tagged := []string{"app/a/manifest.json", blob("a", imageConfig), blob("a", layerA)}
	got, err = w.linked(w.docker, "app/multi/list.manifest.json")
	if err != nil || !slices.Equal(got, append(tagged, want[3:]...)) {
		t.Fatalf("a list whose platform a tag holds links %q, %v", got, err)
	}
	if err := w.push(platforms[0], sum(platforms[0]), first); err != nil {
		t.Fatal(err)
	}
	w.drop(w.docker, "app/a")

	// A manifest deployed as a file carries no media type.
	bare := `{"schemaVersion":2,"config":` + descriptorOf("application/vnd.oci.image.config.v1+json", imageConfig) +
		`,"layers":[` + descriptorOf("application/vnd.oci.image.layer.v1.tar+gzip", layerA) + `]}`
	w.deploy(w.oci, "img/1/manifest.json", bare, start)
	w.deploy(w.oci, "img/1/"+layout.BlobFile(sum(imageConfig)), imageConfig, start)
	w.deploy(w.oci, "img/1/"+layout.BlobFile(sum(layerA)), layerA, start)
	got, err = w.linked(w.oci, "img/1/manifest.json")
	if want := []string{"img/1/" + layout.BlobFile(sum(imageConfig)), "img/1/" + layout.BlobFile(sum(layerA))}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("a manifest without a media type links %q, %v, want %q", got, err, want)
	}

	// What is no manifest of a registry repository.
	w.deploy(w.plain, "app/v1/manifest.json", body, start)
	for name, c := range map[string]struct {
		repo repo.Config
		path string
	}{
		"a layer":                            {w.docker, blob("v1", layerA)},
		"a folder":                           {w.docker, "app/v1"},
		"a manifest of a generic repository": {w.plain, "app/v1/manifest.json"},
	} {
		if got, err := w.linked(c.repo, c.path); err != nil || len(got) != 0 {
			t.Errorf("%s links %q, %v", name, got, err)
		}
	}

	// Faults of the store are not a missing file.
	manifest, err := w.item(w.docker, "app/v1/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	list, err := w.item(w.docker, "app/multi/list.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		items port.ItemStore
		of    model.Item
	}{
		"the properties": {failingProperties{w.db.Items()}, manifest},
		"a layer":        {failingItemGets{w.db.Items()}, manifest},
		"a platform":     {&faultyItems{ItemStore: w.db.Items(), search: errBoom}, list},
	} {
		svc := w.service(itemsStore{Store: w.db, items: c.items})
		if _, err := svc.LinkedFiles(ctx, w.docker, c.of); !errors.Is(err, errBoom) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("with %s failing: %v", name, err)
		}
	}
	// A manifest whose content the blob store does not hold cannot be read.
	lost, err := w.db.Items().Put(ctx, model.Item{
		RepoKey: w.docker.Key, Path: "lost/v1", Name: "manifest.json", Size: 2, Actual: kernel.Checksums{SHA256: sum("never stored")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.LinkedFiles(ctx, w.docker, lost); err == nil {
		t.Error("a manifest without content linked files")
	}

	// A layer of a platform, then a platform, then a layer of the image
	// are removed.
	wantMissing := func(step, path, digest, at string) {
		t.Helper()
		_, err := w.linked(w.docker, path)
		var missing *registry.MissingLinkedError
		if !errors.As(err, &missing) || !errors.Is(err, kernel.ErrNotFound) || missing.Digest != "sha256:"+digest || missing.Path != at {
			t.Fatalf("%s: %v (%+v), want %s missing at %s", step, err, missing, digest, at)
		}
	}
	w.drop(w.docker, blob(second, layerB))
	wantMissing("a platform's layer", "app/multi/list.manifest.json", sum(layerB), blob(second, layerB))
	w.drop(w.docker, "app/"+first+"/manifest.json")
	wantMissing("a platform", "app/multi/list.manifest.json", sum(platforms[0]), "app/"+first+"/manifest.json")
	w.drop(w.docker, blob("v1", imageConfig))
	wantMissing("a config", "app/v1/manifest.json", sum(imageConfig), blob("v1", imageConfig))
}
