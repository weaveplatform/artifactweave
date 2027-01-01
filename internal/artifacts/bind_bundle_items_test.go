package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// The module binds BundleItems over its item service and its formats: a
// put lands in a releasebundles repository, which refuses a client, and in
// an ordinary local one; a missing repository is not found.
func TestUnitBundleItems(t *testing.T) {
	ctx := t.Context()
	st := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{Store: st, Blobs: blobs, Access: accesstest.Over(t, st).API(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []repo.Config{
		{Key: "release-bundles", Class: repo.Local, PackageType: repo.ReleaseBundles},
		{Key: "libs", Class: repo.Local, PackageType: repo.Generic},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	rb, err := st.Repos().Get(ctx, "release-bundles")
	if err != nil {
		t.Fatal(err)
	}
	libs, err := st.Repos().Get(ctx, "libs")
	if err != nil {
		t.Fatal(err)
	}
	held, err := m.items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: libs, Path: "held.bin"}, Body: strings.NewReader("held"), By: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	bi := m.API().BundleItems
	for _, key := range []string{"release-bundles", "libs"} {
		if err := bi.Put(ctx, artifactsapi.BundlePut{
			Repository: key, Path: "app/1/a.bin", SHA256: held.Actual.SHA256,
			Properties: map[string][]string{"k": {"v"}},
		}); err != nil {
			t.Fatalf("put into %s: %v", key, err)
		}
		if _, err := st.Items().Get(ctx, key, false, "app/1/a.bin"); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if _, err := m.items.Delete(ctx, item.Target{Repo: rb, Path: "app/1/a.bin"}, "alice"); err == nil {
		t.Fatal("a client's delete from release-bundles went through")
	}
	if err := bi.Delete(ctx, "release-bundles", "app/1/a.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Items().Get(ctx, "release-bundles", false, "app/1/a.bin"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("after the delete: %v", err)
	}
	if err := bi.Put(ctx, artifactsapi.BundlePut{Repository: "missing", Path: "a", SHA256: held.Actual.SHA256}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("put into a missing repository: %v", err)
	}
	if err := bi.Delete(ctx, "missing", "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("delete from a missing repository: %v", err)
	}
	// Hold and Release count references on the content, as an edge's
	// staging takes and drops them.
	before, err := st.Blobs().Get(ctx, held.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	content := artifactsapi.BundleContent{SHA256: held.Actual.SHA256, Size: held.Size}
	if err := bi.Hold(ctx, content); err != nil {
		t.Fatal(err)
	}
	if b, _ := st.Blobs().Get(ctx, held.Actual.SHA256); b.Refs != before.Refs+1 {
		t.Fatalf("refs after Hold = %d, want %d", b.Refs, before.Refs+1)
	}
	if err := bi.Release(ctx, held.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	if b, _ := st.Blobs().Get(ctx, held.Actual.SHA256); b.Refs != before.Refs {
		t.Fatalf("refs after Release = %d, want %d", b.Refs, before.Refs)
	}
	if err := bi.Hold(ctx, artifactsapi.BundleContent{}); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Hold without a SHA-256: %v", err)
	}
	// Content no blob holds is ErrNoContent beside the refusal; given
	// bytes are stored as they are.
	gone := strings.Repeat("0", 64)
	err = bi.Put(ctx, artifactsapi.BundlePut{Repository: "release-bundles", Path: "app/1/b.bin", SHA256: gone})
	if !errors.Is(err, artifactsapi.ErrNoContent) || !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("put of collected content: %v", err)
	}
	if err := bi.Put(ctx, artifactsapi.BundlePut{
		Repository: "release-bundles", Path: "app/1/release-bundle.json", Content: []byte("{}"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Items().Get(ctx, "release-bundles", false, "app/1/release-bundle.json"); err != nil {
		t.Fatalf("put of content: %v", err)
	}
	// A version's folder goes with everything below it.
	if err := bi.Put(ctx, artifactsapi.BundlePut{Repository: "release-bundles", Path: "app/1/a.bin", SHA256: held.Actual.SHA256}); err != nil {
		t.Fatal(err)
	}
	if err := bi.DeleteFolder(ctx, "release-bundles", "app/1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Items().Get(ctx, "release-bundles", false, "app/1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("after the folder delete: %v", err)
	}
	if err := bi.DeleteFolder(ctx, "missing", "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("folder delete from a missing repository: %v", err)
	}
	if err := bi.Put(ctx, artifactsapi.BundlePut{Repository: "release-bundles", Path: "app/2/x/a.bin", SHA256: held.Actual.SHA256}); err != nil {
		t.Fatal(err)
	}
	if err := bi.Delete(ctx, "release-bundles", "app/2/x/a.bin"); err != nil {
		t.Fatal(err)
	}
	if err := bi.PruneFolder(ctx, "release-bundles", "app/2/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Items().Get(ctx, "release-bundles", false, "app"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("after the prune: %v", err)
	}
	if err := bi.PruneFolder(ctx, "missing", "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("prune in a missing repository: %v", err)
	}
}

// TestUnitBundleItemsOpen: Open returns the bytes of a file a bundle put,
// and answers a path that holds nothing, a folder and a repository that
// does not exist alike, as not found.
func TestUnitBundleItemsOpen(t *testing.T) {
	ctx := t.Context()
	st := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{Store: st, Blobs: blobs, Access: accesstest.Over(t, st).API(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	c := repo.Config{Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles}
	if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	bi := m.API().BundleItems
	const envelope = `{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[]}`
	if err := bi.Put(ctx, artifactsapi.BundlePut{
		Repository: "release-bundles-v2", Path: "app/1/release-bundle.json.evd", Content: []byte(envelope),
	}); err != nil {
		t.Fatal(err)
	}
	rc, err := bi.Open(ctx, "release-bundles-v2", "app/1/release-bundle.json.evd")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	if cerr := rc.Close(); err != nil || cerr != nil || string(got) != envelope {
		t.Fatalf("Open read %q, %v, %v", got, err, cerr)
	}
	for name, at := range map[string][2]string{
		"a path that holds nothing": {"release-bundles-v2", "app/2/release-bundle.json.evd"},
		"a folder":                  {"release-bundles-v2", "app/1"},
		"a missing repository":      {"missing", "app/1/release-bundle.json.evd"},
	} {
		if rc, err := bi.Open(ctx, at[0], at[1]); !errors.Is(err, kernel.ErrNotFound) || rc != nil {
			t.Errorf("Open of %s = %v, %v; want kernel.ErrNotFound", name, rc, err)
		}
	}
}

// TestUnitBundleItemsSHA256AndSetProperties proves the two calls a promotion
// plans and annotates a target with reach the item service, and answer a
// path that holds nothing, a folder and a repository that does not exist
// alike, as not found.
func TestUnitBundleItemsSHA256AndSetProperties(t *testing.T) {
	ctx := t.Context()
	st := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{Store: st, Blobs: blobs, Access: accesstest.Over(t, st).API(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	c := repo.Config{Key: "libs-qa", Class: repo.Local, PackageType: repo.Generic}
	if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	bi := m.API().BundleItems
	const path = "a/file.bin"
	if err := bi.Put(ctx, artifactsapi.BundlePut{
		Repository: "libs-qa", Path: path, Content: []byte("v1"), Properties: map[string][]string{"old": {"1"}},
	}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("v1"))
	if got, err := bi.SHA256(ctx, "libs-qa", path); err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 = %q, %v", got, err)
	}
	if err := bi.SetProperties(ctx, "libs-qa", path, map[string][]string{"new": {"2"}}); err != nil {
		t.Fatal(err)
	}
	props, err := bi.Properties(ctx, "libs-qa", path)
	if err != nil || len(props) != 1 || !slices.Equal(props["new"], []string{"2"}) {
		t.Fatalf("properties after SetProperties = %v, %v", props, err)
	}
	for name, at := range map[string][2]string{
		"a path that holds nothing": {"libs-qa", "a/other.bin"},
		"a folder":                  {"libs-qa", "a"},
		"a missing repository":      {"missing", path},
	} {
		if got, err := bi.SHA256(ctx, at[0], at[1]); !errors.Is(err, kernel.ErrNotFound) || got != "" {
			t.Errorf("SHA256 of %s = %q, %v; want kernel.ErrNotFound", name, got, err)
		}
		if err := bi.SetProperties(ctx, at[0], at[1], nil); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("SetProperties of %s = %v, want kernel.ErrNotFound", name, err)
		}
	}
}
