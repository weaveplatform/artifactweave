package registry_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// Configs of a multi-architecture image's other platform and of its
// attestation manifests, which buildx lists under unknown/unknown.
const (
	armConfig    = `{"architecture":"arm64","os":"linux"}`
	attestConfig = `{"attestation":"in-toto"}`
)

// entry is an index entry for the image manifest body, naming platform as
// os/architecture[/variant]; "" names none, and "/" an empty one.
func entry(body, platform string) string {
	d := `{"mediaType":"` + layout.MediaTypeOCIManifest + `","digest":"sha256:` + sum(body) +
		`","size":` + strconv.Itoa(len(body))
	if platform != "" {
		parts := strings.Split(platform, "/")
		d += `,"platform":{"os":"` + parts[0] + `","architecture":"` + parts[1] + `"`
		if len(parts) == 3 {
			d += `,"variant":"` + parts[2] + `"`
		}
		d += `}`
	}
	return d + `}`
}

// platformIndex is an OCI image index of entries, with its SHA-256.
func platformIndex(entries ...string) (string, string) {
	body := `{"schemaVersion":2,"mediaType":"` + layout.MediaTypeOCIIndex + `","manifests":[` +
		strings.Join(entries, ",") + `]}`
	return body, sum(body)
}

// multiArch is a buildx-style image of name in c: an amd64 and an arm64
// manifest and an attestation for each, pushed by digest as clients push
// them before the index, which it returns with its SHA-256. bodies holds
// the four platform manifests in the index's order.
type multiArch struct {
	bodies     []string
	list, hash string
}

func (w *world) multiArch(c repo.Config, name string) multiArch {
	w.t.Helper()
	for _, b := range []string{imageConfig, armConfig, attestConfig, layerA, layerB} {
		w.deploy(c, layout.UploadPath(name, sum(b)), b, start)
	}
	var out multiArch
	var entries []string
	for _, p := range []struct{ config, layer, platform string }{
		{imageConfig, layerA, "linux/amd64"},
		{armConfig, layerB, "linux/arm64"},
		{attestConfig, layerA, "unknown/unknown"},
		{attestConfig, layerB, "unknown/unknown"},
	} {
		body, digest := manifestWith(p.config, p.layer)
		w.pushTo(c, name, body, digest, layout.DigestFolder(digest))
		out.bodies = append(out.bodies, body)
		entries = append(entries, entry(body, p.platform))
	}
	out.list, out.hash = platformIndex(entries...)
	return out
}

// pushList stores the index body of name in c's folders.
func (w *world) pushList(c repo.Config, name, body, digest string, folders ...string) {
	w.t.Helper()
	m, err := layout.ParseManifest(layout.MediaTypeOCIIndex, []byte(body), digest)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.svc.PutManifest(context.Background(), registry.Push{
		Owner:    registry.Owner{Repo: c, Name: name, By: "alice"},
		Manifest: m, Body: []byte(body), Folders: folders,
	}); err != nil {
		w.t.Fatal(err)
	}
}

// digestFolders are the digest folders of bodies.
func digestFolders(bodies ...string) []string {
	var out []string
	for _, b := range bodies {
		out = append(out, layout.DigestFolder(sum(b)))
	}
	return out
}

// twoPlatforms is an index of the image manifests bodies for linux/amd64 and
// linux/arm64, in that order, with its SHA-256.
func twoPlatforms(amd, arm string) (string, string) {
	return platformIndex(entry(amd, "linux/amd64"), entry(arm, "linux/arm64"))
}

// storedBefore stores the list of amd and arm in tag of name as a release
// before #2881 left it when both platforms had been pushed by tag: each is
// held by <tag>-linux-<arch> and by no digest folder.
func (w *world) storedBefore(c repo.Config, name, tag, amd, arm string) {
	w.t.Helper()
	w.pushTo(c, name, amd, sum(amd), tag+"-linux-amd64")
	w.pushTo(c, name, arm, sum(arm), tag+"-linux-arm64")
	list, hash := twoPlatforms(amd, arm)
	w.pushList(c, name, list, hash, tag)
	w.purge(c, name, digestFolders(amd, arm)...)
}

// purge removes folders of name in c as if they had never been written.
func (w *world) purge(c repo.Config, name string, folders ...string) {
	w.t.Helper()
	for _, f := range folders {
		if _, err := w.items().Purge(context.Background(), item.Target{Repo: c, Path: name + "/" + f}); err != nil {
			w.t.Fatal(err)
		}
	}
}

// variants uploads to name in c the blobs of n images with configs of their
// own, and returns their manifests.
func (w *world) variants(c repo.Config, name string, n int) []string {
	w.t.Helper()
	w.deploy(c, layout.UploadPath(name, sum(layerA)), layerA, start)
	var out []string
	for i := range n {
		config := `{"architecture":"amd64","os":"linux","variant":"` + strconv.Itoa(i) + `"}`
		w.deploy(c, layout.UploadPath(name, sum(config)), config, start)
		body, _ := manifestWith(config, layerA)
		out = append(out, body)
	}
	return out
}

// wantPullable fails unless each of bodies is found by its digest in name of
// c, in a folder that also holds its config and its layer.
func (w *world) wantPullable(c repo.Config, name, when string, bodies ...string) {
	w.t.Helper()
	for i, b := range bodies {
		it, err := layout.FindManifest(context.Background(), w.db.Items(), c.Key, name, sum(b))
		if err != nil {
			w.t.Errorf("%s: platform %d cannot be pulled by digest: %v", when, i, err)
			continue
		}
		if got := w.treeOf(c, it.Path); len(got) != 3 || got["manifest.json"] != sum(b) {
			w.t.Errorf("%s: platform %d at %s holds %v", when, i, it.Path, got)
		}
	}
}

func (w *world) wantFolders(c repo.Config, name, when string, want ...string) {
	w.t.Helper()
	if diff := cmp.Diff(sorted(want), w.folders(c, name)); diff != "" {
		w.t.Errorf("%s:\n%s", when, diff)
	}
}

// The names a list's platforms had as tags, <tag>-<os>-<architecture> for
// each entry with a platform: unknown stands in for an empty field, the
// variant is left out, a name given twice holds the last entry giving it,
// and a name outside the tag grammar is skipped. An image manifest, a digest
// folder and an entry with no platform name none.
func TestAccPlatformTags(t *testing.T) {
	amd, _ := manifestWith(imageConfig, layerA)
	arm, _ := manifestWith(armConfig, layerB)
	att1, _ := manifestWith(attestConfig, layerA)
	att2, _ := manifestWith(attestConfig, layerB)
	empty, _ := manifestWith(attestConfig, layerA, layerB)
	body, hex := platformIndex(
		entry(amd, "linux/amd64"), entry(arm, "linux/arm/v7"), entry(att1, ""),
		entry(att1, "unknown/unknown"), entry(att2, "unknown/unknown"), entry(empty, "/"),
		`{"mediaType":"`+layout.MediaTypeOCIManifest+`","digest":"sha512:`+
			strings.Repeat("a", 128)+`","size":1,"platform":{"os":"linux","architecture":"s390x"}}`,
	)
	m, err := layout.ParseManifest(layout.MediaTypeOCIIndex, []byte(body), hex)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"v1-linux-amd64":     sum(amd),
		"v1-linux-arm":       sum(arm),
		"v1-unknown-unknown": sum(empty),
	}
	if diff := cmp.Diff(want, registry.PlatformTags(m, "v1")); diff != "" {
		t.Fatal(diff)
	}
	long := strings.Repeat("t", 120)
	for name, got := range map[string]map[string]string{
		"a digest folder": registry.PlatformTags(m, layout.DigestFolder(hex)),
		"a long tag":      registry.PlatformTags(m, long),
	} {
		if len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	image, _ := layout.ParseManifest(layout.MediaTypeOCIManifest, []byte(amd), sum(amd))
	if got := registry.PlatformTags(image, "v1"); len(got) != 0 {
		t.Errorf("an image: %v", got)
	}
}

// A list push adds the tag that was pushed and no other, as JFrog 7.184.0
// does, and every platform it names can be pulled by digest: one pushed by
// tag is stored in its digest folder too, under its own tag still. A tag a
// user gave one platform stays when the list is deleted, whatever its name.
// A single image push gives one tag and no digest folder.
func TestAccListPushAddsPlatformTags(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		ma := w.multiArch(w.docker, "app")
		for range 2 {
			w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		}
		w.wantFolders(w.docker, "app", "a list push", append(digestFolders(ma.bodies...), "v1")...)
		if diff := cmp.Diff([]string{"v1"}, w.tags(w.docker, "app")); diff != "" {
			t.Fatalf("tags:\n%s", diff)
		}
		w.wantPullable(w.docker, "app", "a list push", ma.bodies...)
		w.pushList(w.docker, "app", ma.list, ma.hash, layout.DigestFolder(ma.hash), "v2")
		if diff := cmp.Diff([]string{"v1", "v2"}, sorted(w.tags(w.docker, "app"))); diff != "" {
			t.Fatalf("tags after a push by digest with a tag:\n%s", diff)
		}

		// Platforms pushed by tag, then the list.
		vs := w.variants(w.docker, "tagged", 2)
		w.pushTo(w.docker, "tagged", vs[0], sum(vs[0]), "v1-linux-amd64")
		w.wantFolders(w.docker, "tagged", "a single image push", "v1-linux-amd64")
		w.pushTo(w.docker, "tagged", vs[1], sum(vs[1]), "arm")
		list, hash := twoPlatforms(vs[0], vs[1])
		w.pushList(w.docker, "tagged", list, hash, "v1")
		if diff := cmp.Diff([]string{"arm", "v1", "v1-linux-amd64"}, sorted(w.tags(w.docker, "tagged"))); diff != "" {
			t.Fatalf("tags:\n%s", diff)
		}
		kept := layout.DigestFolder(sum(vs[1]))
		if got := w.treeOf(w.docker, "tagged/"+kept); len(got) != 3 || got["manifest.json"] != sum(vs[1]) {
			t.Fatalf("%s holds %v", kept, got)
		}
		p := w.propertiesOf(w.docker, "tagged/"+kept+"/manifest.json")
		if !slices.Equal(p[layout.ManifestProperty], []string{kept}) ||
			!slices.Equal(p[layout.RepoNameProperty], []string{"tagged"}) ||
			!slices.Equal(p[layout.ArchitectureProperty], []string{"amd64"}) {
			t.Fatalf("properties %v", p)
		}
		if _, err := w.svc.DeleteMultiArch(ctx, w.owner("tagged"), "v1"); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"arm", "v1-linux-amd64"}, sorted(w.tags(w.docker, "tagged"))); diff != "" {
			t.Fatalf("tags after the list's delete:\n%s", diff)
		}
		w.wantPullable(w.docker, "tagged", "after the list's delete", vs...)
	})
}

// A digest folder the registry wrote for a list goes with the last tag that
// holds the same manifest, once no list names it: with its delete, when it is
// pushed over, and when it is moved away. One a client pushed by digest, before or since,
// stays, as the delete of a tag leaves it.
func TestAccHeldPlatformGoesWithItsLastTag(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		prod := w.repoOf(&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker})
		for _, c := range []struct {
			name string
			// again pushes the platform by digest after the list.
			again bool
			last  func(name, other string) error
			want  []string
		}{
			{
				name: "deleted",
				last: func(name, _ string) error { return w.svc.DeleteTag(ctx, w.owner(name), "v1-linux-amd64") },
			},
			{
				name: "deleted-multi",
				last: func(name, _ string) error {
					_, err := w.svc.DeleteMultiArch(ctx, w.owner(name), "v1-linux-amd64")
					return err
				},
			},
			{
				name: "replaced",
				last: func(name, other string) error {
					w.pushTo(w.docker, name, other, sum(other), "v1-linux-amd64")
					return nil
				},
				want: []string{"v1-linux-amd64"},
			},
			{
				name: "moved",
				last: func(name, _ string) error {
					return w.svc.Promote(ctx, registry.Promotion{
						From: w.owner(name), To: registry.Owner{Repo: prod, Name: name, By: "bob"},
						Tags: []registry.Rename{{From: "v1-linux-amd64", To: "v1"}},
					})
				},
			},
			{
				name: "promoted-over",
				last: func(name, other string) error {
					w.pushTo(w.docker, name, other, sum(other), "next")
					return w.svc.Promote(ctx, registry.Promotion{
						From: w.owner(name), To: w.owner(name),
						Tags: []registry.Rename{{From: "next", To: "v1-linux-amd64"}},
					})
				},
				want: []string{"v1-linux-amd64"},
			},
			{
				name: "a-clients", again: true,
				last: func(name, _ string) error { return w.svc.DeleteTag(ctx, w.owner(name), "v1-linux-amd64") },
				want: []string{"digest"},
			},
		} {
			vs := w.variants(w.docker, c.name, 2)
			held := layout.DigestFolder(sum(vs[0]))
			w.pushTo(w.docker, c.name, vs[0], sum(vs[0]), "v1-linux-amd64", "other")
			list, hash := platformIndex(entry(vs[0], "linux/amd64"))
			w.pushList(w.docker, c.name, list, hash, "v1")
			if c.again {
				w.pushTo(w.docker, c.name, vs[0], sum(vs[0]), held)
			}
			if _, err := w.svc.DeleteMultiArch(ctx, w.owner(c.name), "v1"); err != nil {
				t.Fatal(err)
			}
			w.wantFolders(w.docker, c.name, c.name+" after the list", held, "other", "v1-linux-amd64")
			if err := w.svc.DeleteTag(ctx, w.owner(c.name), "other"); err != nil {
				t.Fatal(err)
			}
			w.wantFolders(w.docker, c.name, c.name+" after another tag", held, "v1-linux-amd64")
			if err := c.last(c.name, vs[1]); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			var want []string
			for _, f := range c.want {
				if f == "digest" {
					f = held
				}
				want = append(want, f)
			}
			if got := w.folders(w.docker, c.name); !slices.Equal(got, want) {
				t.Errorf("%s left %v, want %v", c.name, got, want)
			}
		}
	})
}

// A list stored before pushes kept every platform in its digest folder loses
// none of them, whichever way the tag that alone holds one is removed or
// replaced.
func TestAccRemainingListKeepsItsPlatforms(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		c := &clock{}
		w.svc.Now = c.now
		prod := w.repoOf(&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker})
		const held = "v1-linux-amd64" // the tag that alone holds vs[0]
		for _, tc := range []struct {
			name      string
			retention int
			limit     int
			run       func(r repo.Config, name string, vs []string) error
		}{
			{name: "tag-delete", run: func(r repo.Config, name string, _ []string) error {
				return w.svc.DeleteTag(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held)
			}},
			{name: "multi-arch-delete", run: func(r repo.Config, name string, _ []string) error {
				_, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held)
				return err
			}},
			{name: "another-list-deleted", run: func(r repo.Config, name string, vs []string) error {
				list, hash := twoPlatforms(vs[0], vs[2])
				w.pushTo(r, name, vs[2], sum(vs[2]), "extra")
				w.pushList(r, name, list, hash, "v2")
				w.purge(r, name, digestFolders(vs[0])...)
				if _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, "v2"); err != nil {
					return err
				}
				return w.svc.DeleteTag(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held)
			}},
			{name: "pushed-over", run: func(r repo.Config, name string, vs []string) error {
				w.pushTo(r, name, vs[2], sum(vs[2]), held)
				return nil
			}},
			{name: "pushed-over-by-a-list", run: func(r repo.Config, name string, vs []string) error {
				list, hash := platformIndex(entry(vs[1], "linux/arm64"))
				w.pushList(r, name, list, hash, held)
				return nil
			}},
			{name: "retained-and-trimmed", retention: 2, run: func(r repo.Config, name string, vs []string) error {
				for i, v := range vs[2:] {
					w.at(c, 10+i)
					w.pushTo(r, name, v, sum(v), held)
				}
				kept, err := layout.Retained(ctx, w.db.Items(), r.Key, name, held)
				if err != nil || len(kept) != 1 || kept[0].Actual.SHA256 != sum(vs[2]) {
					t.Errorf("retained %+v %v", kept, err)
				}
				return nil
			}},
			{name: "retained-and-removed", retention: 2, run: func(r repo.Config, name string, vs []string) error {
				w.pushTo(r, name, vs[2], sum(vs[2]), held)
				return w.svc.RemoveTag(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held,
					registry.Removal{Platforms: true, Retained: true, Twin: true})
			}},
			{name: "max-unique-tags", limit: 2, run: func(r repo.Config, name string, vs []string) error {
				// Another list, whose platforms have other names, so that the
				// limit counts the tags that hold them.
				unlimited := r
				unlimited.MaxUniqueTags = nil
				list, hash := platformIndex(entry(vs[0], ""), entry(vs[1], ""))
				w.at(c, 20)
				w.pushList(unlimited, name, list, hash, "v1")
				w.purge(r, name, digestFolders(vs[:2]...)...)
				w.at(c, 21)
				w.pushTo(r, name, vs[2], sum(vs[2]), "v2")
				if slices.Contains(w.tags(r, name), held) {
					t.Error("the limit kept the tag")
				}
				return nil
			}},
			{name: "promoted-over", run: func(r repo.Config, name string, vs []string) error {
				w.pushTo(r, name, vs[2], sum(vs[2]), "next")
				return w.svc.Promote(ctx, registry.Promotion{
					From: registry.Owner{Repo: r, Name: name, By: "alice"}, To: registry.Owner{Repo: r, Name: name, By: "bob"},
					Tags: []registry.Rename{{From: "next", To: held}}, Copy: true,
				})
			}},
			{name: "moved-away", run: func(r repo.Config, name string, _ []string) error {
				return w.svc.Promote(ctx, registry.Promotion{
					From: registry.Owner{Repo: r, Name: name, By: "alice"}, To: registry.Owner{Repo: prod, Name: name, By: "bob"},
					Tags: []registry.Rename{{From: held, To: "v1"}},
				})
			}},
		} {
			r := &repo.Config{Key: "docker-" + tc.name, Class: repo.Local, PackageType: repo.Docker}
			if tc.retention > 0 {
				r.DockerTagRetention = ptr(tc.retention)
			}
			w.at(c, 0)
			stored := w.repoOf(r)
			vs := w.variants(stored, "app", 4)
			w.storedBefore(stored, "app", "v1", vs[0], vs[1])
			if tc.limit > 0 {
				stored.MaxUniqueTags = ptr(tc.limit)
			}
			if err := tc.run(stored, "app", vs); err != nil {
				t.Errorf("%s: %v", tc.name, err)
				continue
			}
			it, ok, err := layout.FolderManifest(ctx, w.db.Items(), stored.Key, false, "app/"+held)
			if err != nil || ok && it.Actual.SHA256 == sum(vs[0]) {
				t.Errorf("%s left the tag as it was: %v", tc.name, err)
			}
			w.wantPullable(stored, "app", tc.name, vs[:2]...)
			got := w.propertiesOf(stored, "app/"+layout.DigestFolder(sum(vs[0]))+"/manifest.json")
			if !slices.Equal(got[layout.ManifestProperty], digestFolders(vs[0])) {
				t.Errorf("%s: the kept platform names %v", tc.name, got[layout.ManifestProperty])
			}
			// Nobody pushed the digest folder, so it goes with the list.
			if _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: stored, Name: "app", By: "alice"}, "v1"); err != nil {
				t.Fatal(err)
			}
			if w.present(stored, "app/"+layout.DigestFolder(sum(vs[0]))) {
				t.Errorf("%s: the platform outlived the last list naming it", tc.name)
			}
		}
	})
}

// A digest folder that holds other files than its manifest is replaced when a
// list's platform is kept there, to the trash can, for a caller who may
// delete it. Write on the folder itself is not asked, as a push by digest
// does not ask it.
func TestAccHeldPlatformReplacesOtherFiles(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		vs := w.variants(w.docker, "app", 1)
		w.pushTo(w.docker, "app", vs[0], sum(vs[0]), "amd")
		folder := layout.DigestFolder(sum(vs[0]))
		w.deploy(w.docker, "app/"+folder+"/notes.txt", "notes", start)
		list, hash := platformIndex(entry(vs[0], "linux/amd64"))
		m, err := layout.ParseManifest(layout.MediaTypeOCIIndex, []byte(list), hash)
		if err != nil {
			t.Fatal(err)
		}
		refused := errors.New("refused")
		push := func(right accessapi.Actions) error {
			o := w.owner("app")
			o.CheckCurrent = func(_ context.Context, path string, want accessapi.Actions) error {
				if strings.HasPrefix(path, "app/"+folder+"/") && want.Has(right) {
					return refused
				}
				return nil
			}
			return w.svc.PutManifest(context.Background(), registry.Push{
				Owner: o, Manifest: m, Body: []byte(list), Folders: []string{"v1"},
			})
		}
		if err := push(accessapi.ActionDelete); !errors.Is(err, refused) {
			t.Fatalf("without Delete: %v", err)
		}
		if !w.exists("app/"+folder+"/notes.txt") || w.exists("app/v1") {
			t.Fatal("the refused push changed the image")
		}
		if err := push(accessapi.ActionWrite); err != nil {
			t.Fatalf("without Write on the digest folder: %v", err)
		}
		w.wantPullable(w.docker, "app", "after the push", vs[0])
		if w.exists("app/"+folder+"/notes.txt") || !w.trashed(w.docker, "app/"+folder) {
			t.Error("the other file is not in the trash can")
		}
	})
}

// A list pushed over a tag that alone held one of its platforms keeps that
// platform in its digest folder, so the list never names a manifest the
// image lost.
func TestAccListOverwritesItsOwnPlatform(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		w.upload(imageConfig, layerA)
		amd, amdDigest := manifestWith(imageConfig, layerA)
		w.pushTo(w.docker, "app", amd, amdDigest, "v1")
		list, hash := platformIndex(entry(amd, "linux/amd64"))
		w.pushList(w.docker, "app", list, hash, "v1")
		w.wantFolders(w.docker, "app", "after the list", "v1", layout.DigestFolder(amdDigest))
		w.wantPullable(w.docker, "app", "after the list", amd)
	})
}

// A list overwritten by an image takes the platform manifests nothing else
// holds or names along, to the trash can, as 7.x removes "all of the
// sub-manifests related to the original revision". A tag a user gave a
// platform stays. Under Tag Retention the previous revision is kept whole
// instead.
func TestAccListOverwrittenByImage(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ma := w.multiArch(w.docker, "app")
		w.pushTo(w.docker, "app", ma.bodies[0], sum(ma.bodies[0]), "v1-linux-amd64")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		// Another list names the arm64 platform, which so stays.
		other, otherHash := platformIndex(entry(ma.bodies[1], ""))
		w.pushList(w.docker, "app", other, otherHash, "other")
		image, imageDigest := manifestOf(layerB)
		w.pushTo(w.docker, "app", image, imageDigest, "v1")
		w.wantFolders(w.docker, "app", "after the overwrite",
			append(digestFolders(ma.bodies[:2]...), "v1", "other", "v1-linux-amd64")...)
		for _, gone := range digestFolders(ma.bodies[2:]...) {
			if !w.trashed(w.docker, "app/"+gone) {
				t.Errorf("%s is not in the trash can", gone)
			}
		}

		kept := w.repoOf(&repo.Config{
			Key: "docker-kept", Class: repo.Local, PackageType: repo.Docker,
			DockerTagRetention: ptr(2),
		})
		ma = w.multiArch(kept, "app")
		w.pushList(kept, "app", ma.list, ma.hash, "v1")
		for _, b := range []string{imageConfig, layerB} {
			w.deploy(kept, layout.UploadPath("app", sum(b)), b, start)
		}
		w.pushTo(kept, "app", image, imageDigest, "v1")
		w.wantFolders(kept, "app", "under Tag Retention",
			append(digestFolders(ma.bodies...), "v1", layout.DigestFolder(ma.hash))...)
	})
}

// What goes with a list that an image overwrites asks Delete as the list's own
// delete does, and one folder that is refused refuses the push whole.
func TestAccListOverwriteAsksWhatItRemoves(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ma := w.multiArch(w.docker, "app")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		before := w.folders(w.docker, "app")
		image, digest := manifestOf(layerB)
		m, err := layout.ParseManifest(layout.MediaTypeOCIManifest, []byte(image), digest)
		if err != nil {
			t.Fatal(err)
		}
		refused := errors.New("refused")
		for _, folder := range digestFolders(ma.bodies[:2]...) {
			o := w.owner("app")
			o.CheckCurrent = func(_ context.Context, path string, want accessapi.Actions) error {
				if path == "app/"+folder+"/" && want.Has(accessapi.ActionDelete) {
					return refused
				}
				return nil
			}
			if err := w.svc.PutManifest(context.Background(), registry.Push{
				Owner: o, Manifest: m, Body: []byte(image), Folders: []string{"v1"},
			}); !errors.Is(err, refused) {
				t.Errorf("%s: %v", folder, err)
			}
			if diff := cmp.Diff(before, w.folders(w.docker, "app")); diff != "" {
				t.Errorf("%s: the refused push changed the image:\n%s", folder, diff)
			}
		}
	})
}

// A list overwritten by another list keeps the previous platform
// manifests, 7.x's default (DV-084), and leaves a tag of one platform as its
// user pushed it.
func TestAccListOverwrittenByList(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ma := w.multiArch(w.docker, "app")
		w.pushTo(w.docker, "app", ma.bodies[1], sum(ma.bodies[1]), "v1-linux-arm64")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		w.upload(armConfig, layerA)
		arm2, arm2Digest := manifestWith(armConfig, layerA)
		w.pushTo(w.docker, "app", arm2, arm2Digest, layout.DigestFolder(arm2Digest))
		next, nextHash := twoPlatforms(ma.bodies[0], arm2)
		w.pushList(w.docker, "app", next, nextHash, "v1")
		if got := w.tree("app/v1-linux-arm64")["manifest.json"]; got != sum(ma.bodies[1]) {
			t.Fatalf("v1-linux-arm64 holds %s", got)
		}
		w.wantFolders(w.docker, "app", "after the second list",
			append(digestFolders(append(slices.Clone(ma.bodies), arm2)...), "v1", "v1-linux-arm64")...)
	})
}

// The multi-architecture delete leaves every tag but the one it names, one
// that has a platform's name included; RemoveTag with Platforms does the
// same.
func TestAccDeleteMultiArchTakesPlatformTags(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		ma := w.multiArch(w.docker, "app")
		w.pushTo(w.docker, "app", ma.bodies[0], sum(ma.bodies[0]), "v1-linux-amd64", "v2-linux-amd64")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v2")
		removed, err := w.svc.DeleteMultiArch(ctx, w.owner("app"), "v1")
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"v1"}, removed); diff != "" {
			t.Fatalf("removed:\n%s", diff)
		}
		if err := w.svc.RemoveTag(ctx, w.owner("app"), "v2",
			registry.Removal{Platforms: true}); err != nil {
			t.Fatal(err)
		}
		// The amd64 platform keeps its digest folder while a tag holds it.
		w.wantFolders(w.docker, "app", "after both",
			append(digestFolders(ma.bodies[0]), "v1-linux-amd64", "v2-linux-amd64")...)
	})
}

// Max Unique Tags counts a list and the tags that hold its platforms under
// their old names as one. Once the limit has removed the list, they are tags
// like any other, which a later push removes in turn.
func TestAccMaxUniqueTagsCountsAListOnce(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		r := w.repoOf(&repo.Config{Key: "docker-limited", Class: repo.Local, PackageType: repo.Docker})
		vs := w.variants(r, "app", 4)
		w.at(c, 1)
		w.storedBefore(r, "app", "v1", vs[0], vs[1])
		limited := r
		limited.MaxUniqueTags = ptr(1)
		list, hash := twoPlatforms(vs[0], vs[1])
		w.pushList(limited, "app", list, hash, "v1")
		tags := []string{"v1", "v1-linux-amd64", "v1-linux-arm64"}
		if diff := cmp.Diff(tags, sorted(w.tags(r, "app"))); diff != "" {
			t.Fatalf("after the list:\n%s", diff)
		}
		w.at(c, 2)
		w.pushTo(limited, "app", vs[2], sum(vs[2]), "v2")
		if diff := cmp.Diff([]string{"v1-linux-amd64", "v1-linux-arm64", "v2"}, sorted(w.tags(r, "app"))); diff != "" {
			t.Fatalf("after v2:\n%s", diff)
		}
		w.at(c, 3)
		w.pushTo(limited, "app", vs[3], sum(vs[3]), "v3")
		w.wantFolders(r, "app", "after v3", "v3")
	})
}

// A repository stored before lists stopped getting platform tags loses no
// image at its next push that it would not have lost: a list with its
// platform tags is one tag for the limit, as it was. Every platform of every
// list left can be pulled by digest, one that only a tag of the removed list
// still holds included.
func TestAccMaxUniqueTagsAfterUpgrade(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		r := w.repoOf(&repo.Config{Key: "docker-limited", Class: repo.Local, PackageType: repo.Docker})
		vs := w.variants(r, "app", 5)
		w.at(c, 1)
		w.storedBefore(r, "app", "v1", vs[0], vs[1])
		w.at(c, 2)
		w.storedBefore(r, "app", "v2", vs[2], vs[1])
		w.at(c, 3)
		w.storedBefore(r, "app", "v3", vs[2], vs[3])
		limited := r
		limited.MaxUniqueTags = ptr(3)
		// v2's arm64 tag is pushed over, so v1's alone holds what v2 names.
		w.at(c, 4)
		w.pushTo(r, "app", vs[4], sum(vs[4]), "v2-linux-arm64")
		w.purge(r, "app", digestFolders(vs[1])...)
		w.purge(r, "app", "v2-linux-arm64")

		w.at(c, 5)
		w.pushTo(limited, "app", vs[4], sum(vs[4]), "v4")
		want := []string{
			"v1-linux-amd64", "v1-linux-arm64", "v2", "v2-linux-amd64",
			"v3", "v3-linux-amd64", "v3-linux-arm64", "v4",
		}
		if diff := cmp.Diff(want, sorted(w.tags(r, "app"))); diff != "" {
			t.Fatalf("after the first push:\n%s", diff)
		}
		w.wantPullable(r, "app", "after the first push", vs[1:]...)

		// The next push removes the tags v1 left, and then v2.
		w.at(c, 6)
		w.pushTo(limited, "app", vs[0], sum(vs[0]), "v5")
		for _, tag := range []string{"v3", "v3-linux-amd64", "v3-linux-arm64", "v4", "v5"} {
			if !slices.Contains(w.tags(r, "app"), tag) {
				t.Errorf("%s went", tag)
			}
		}
		w.wantPullable(r, "app", "after the second push", vs[2], vs[3], vs[4], vs[0])
	})
}

// A promotion copies a list with its platform manifests, each to its digest
// folder, and adds no tag at the target. A platform that a tag alone holds,
// in the source or only in the target, gets its folder too. A move takes the
// list's own platforms out of the source and leaves the tags of its
// platforms there.
func TestAccPromoteListWithPlatformTags(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		prod := w.repoOf(
			&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker},
		)
		promote := func(name string, p registry.Promotion) {
			t.Helper()
			p.From = w.owner(name)
			p.To.Name, p.To.By = name, "alice"
			if err := w.svc.Promote(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		ma := w.multiArch(w.docker, "app")
		w.pushList(w.docker, "app", ma.list, ma.hash, "v1")
		promote("app", registry.Promotion{
			To: registry.Owner{Repo: prod}, Tags: []registry.Rename{{From: "v1", To: "v1"}}, Copy: true,
		})
		w.wantFolders(prod, "app", "copied", append(digestFolders(ma.bodies...), "v1")...)
		// Into a repository without the platforms, so that they move too.
		staging := w.repoOf(&repo.Config{
			Key: "docker-staging", Class: repo.Local, PackageType: repo.Docker,
		})
		promote("app", registry.Promotion{
			To: registry.Owner{Repo: staging}, Tags: []registry.Rename{{From: "v1", To: "moved"}},
		})
		if got := w.folders(w.docker, "app"); len(got) != 0 {
			t.Fatalf("left in the source: %v", got)
		}

		// A list from before the upgrade, whose platforms tags alone hold.
		vs := w.variants(w.docker, "old", 3)
		w.storedBefore(w.docker, "old", "v1", vs[0], vs[1])
		promote("old", registry.Promotion{
			To: registry.Owner{Repo: prod}, Tags: []registry.Rename{{From: "v1", To: "v1"}}, Copy: true,
		})
		w.wantFolders(prod, "old", "an old list copied", append(digestFolders(vs[:2]...), "v1")...)
		w.wantPullable(prod, "old", "an old list copied", vs[:2]...)
		// A tag the caller may not read does not hide one that it may.
		w.pushTo(w.docker, "old", vs[0], sum(vs[0]), "secret")
		refused := errors.New("refused")
		from := w.owner("old")
		var hidden []string
		from.CheckCurrent = func(_ context.Context, path string, _ accessapi.Actions) error {
			if slices.ContainsFunc(hidden, func(f string) bool { return strings.HasPrefix(path, "old/"+f+"/") }) {
				return refused
			}
			return nil
		}
		into := registry.Owner{Repo: prod, Name: "again", By: "alice"}
		copied := registry.Promotion{From: from, To: into, Tags: []registry.Rename{{From: "v1", To: "v1"}}, Copy: true}
		hidden = []string{"secret", "v1-linux-amd64"}
		if err := w.svc.Promote(ctx, copied); !errors.Is(err, refused) {
			t.Fatalf("no readable copy of a platform: %v", err)
		}
		hidden = []string{"v1-linux-amd64"}
		if err := w.svc.Promote(ctx, copied); err != nil {
			t.Fatal(err)
		}
		w.wantPullable(prod, "again", "past an unreadable tag", vs[:2]...)
		promote("old", registry.Promotion{
			To: registry.Owner{Repo: staging}, Tags: []registry.Rename{{From: "v1", To: "v1"}},
		})
		w.wantFolders(w.docker, "old", "an old list moved", "secret", "v1-linux-amd64", "v1-linux-arm64")
		w.wantPullable(staging, "old", "an old list moved", vs[:2]...)

		// The source lost a platform that the target holds in the very tag
		// the list replaces; one that neither holds is passed over.
		ls := w.variants(w.docker, "lost", 2)
		w.pushTo(w.docker, "lost", ls[0], sum(ls[0]), "amd")
		w.pushTo(w.docker, "lost", ls[1], sum(ls[1]), "arm")
		list, hash := twoPlatforms(ls[0], ls[1])
		w.pushList(w.docker, "lost", list, hash, "v1")
		promote("lost", registry.Promotion{
			To: registry.Owner{Repo: prod}, Tags: []registry.Rename{{From: "amd", To: "v1"}}, Copy: true,
		})
		w.purge(w.docker, "lost", append(digestFolders(ls...), "amd", "arm")...)
		promote("lost", registry.Promotion{
			To: registry.Owner{Repo: prod}, Tags: []registry.Rename{{From: "v1", To: "v1"}}, Copy: true,
		})
		w.wantFolders(prod, "lost", "a platform the target's tag held", append(digestFolders(ls[0]), "v1")...)
		w.wantPullable(prod, "lost", "a platform the target's tag held", ls[0])
	})
}

// A store that fails while a platform is kept, or while a folder kept for
// one is looked at, fails the push, the delete or the promotion, and changes
// nothing.
func TestAccPlatformTagStoreFailures(t *testing.T) {
	ctx := context.Background()
	const held = "v1-linux-amd64"
	type state struct {
		w    *world
		vs   []string
		prod repo.Config
	}
	pushImage := func(s state, svc *registry.Service, folder string) error {
		m, err := layout.ParseManifest(layout.MediaTypeOCIManifest, []byte(s.vs[2]), sum(s.vs[2]))
		if err != nil {
			return err
		}
		return svc.PutManifest(ctx, registry.Push{
			Owner: s.w.owner("app"), Manifest: m, Body: []byte(s.vs[2]), Folders: []string{folder},
		})
	}
	pushList := func(s state, svc *registry.Service) error {
		list, hash := twoPlatforms(s.vs[0], s.vs[1])
		m, err := layout.ParseManifest(layout.MediaTypeOCIIndex, []byte(list), hash)
		if err != nil {
			return err
		}
		return svc.PutManifest(ctx, registry.Push{
			Owner: s.w.owner("app"), Manifest: m, Body: []byte(list), Folders: []string{"v2"},
		})
	}
	promote := func(s state, svc *registry.Service, from string, copies bool) error {
		return svc.Promote(ctx, registry.Promotion{
			From: s.w.owner("app"), To: registry.Owner{Repo: s.prod, Name: "app", By: "bob"},
			Tags: []registry.Rename{{From: from, To: "v1"}}, Copy: copies,
		})
	}
	for name, tc := range map[string]struct {
		// stored keeps the digest folders the push of the list wrote.
		stored bool
		faults func(s state) twinFaults
		open   func(s state) string
		run    func(s state, svc *registry.Service) error
	}{
		"push: look at a digest folder": {
			faults: func(s state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == "app/"+layout.DigestFolder(sum(s.vs[0])) },
				}}
			},
			run: pushList,
		},
		"push: copy a platform": {
			faults: func(state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return strings.HasPrefix(p, "app/"+held) },
				}}
			},
			run: pushList,
		},
		"push: a repeated push by digest": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{patch: s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[2])))}
			},
			run: func(s state, svc *registry.Service) error {
				return pushImage(s, svc, layout.DigestFolder(sum(s.vs[2])))
			},
		},
		"push: the kept folder's properties": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{read: s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[0])))}
			},
			run: func(s state, svc *registry.Service) error { return pushImage(s, svc, held) },
		},
		"delete: read a remaining list": {
			open: func(s state) string {
				_, hash := twoPlatforms(s.vs[0], s.vs[1])
				return hash
			},
			run: func(s state, svc *registry.Service) error { return svc.DeleteTag(ctx, s.w.owner("app"), held) },
		},
		"delete: list the image": {
			faults: func(state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{search: manifestsQuery}}
			},
			run: func(s state, svc *registry.Service) error { return svc.DeleteTag(ctx, s.w.owner("app"), held) },
		},
		"multi-architecture delete: keep the platform": {
			faults: func(s state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == "app/"+layout.DigestFolder(sum(s.vs[0])) },
				}}
			},
			run: func(s state, svc *registry.Service) error {
				_, err := svc.DeleteMultiArch(ctx, s.w.owner("app"), held)
				return err
			},
		},
		"multi-architecture delete: the kept folder": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{read: s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[0])))}
			},
			run: func(s state, svc *registry.Service) error {
				_, err := svc.DeleteMultiArch(ctx, s.w.owner("app"), held)
				return err
			},
		},
		"multi-architecture delete: remove the kept folder": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					del: func(p string) bool { return p == "app/"+layout.DigestFolder(sum(s.vs[2])) },
				}}
			},
			run: func(s state, svc *registry.Service) error {
				_, err := svc.DeleteMultiArch(ctx, s.w.owner("app"), "lone")
				return err
			},
		},
		"overwrite: keep the platform": {
			faults: func(s state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == "app/"+layout.DigestFolder(sum(s.vs[0])) },
				}}
			},
			run: func(s state, svc *registry.Service) error { return pushImage(s, svc, held) },
		},
		"promotion: find a platform": {
			faults: func(state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{search: func(*aql.Query) bool { return true }}}
			},
			run: func(s state, svc *registry.Service) error { return promote(s, svc, "v1", true) },
		},
		"promotion: copy a platform": {
			faults: func(state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == "app/"+held },
				}}
			},
			run: func(s state, svc *registry.Service) error { return promote(s, svc, "v1", true) },
		},
		"promotion: keep what a move takes": {
			faults: func(state) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{search: manifestsQuery}}
			},
			run: func(s state, svc *registry.Service) error { return promote(s, svc, held, false) },
		},
		"promotion: the kept folder a move leaves": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{read: s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[2])))}
			},
			run: func(s state, svc *registry.Service) error { return promote(s, svc, "lone", false) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, inmem.New())
			s := state{w: w, vs: w.variants(w.docker, "app", 3)}
			s.prod = w.repoOf(&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker})
			// A folder kept for a list that is gone, which the tag lone holds.
			w.pushTo(w.docker, "app", s.vs[2], sum(s.vs[2]), "lone")
			gone, hash := platformIndex(entry(s.vs[2], "linux/amd64"))
			w.pushList(w.docker, "app", gone, hash, "gone")
			if _, err := w.svc.DeleteMultiArch(ctx, w.owner("app"), "gone"); err != nil {
				t.Fatal(err)
			}
			w.storedBefore(w.docker, "app", "v1", s.vs[0], s.vs[1])
			if tc.stored {
				list, hash := twoPlatforms(s.vs[0], s.vs[1])
				w.pushList(w.docker, "app", list, hash, "v1")
			}
			var f twinFaults
			if tc.faults != nil {
				f = tc.faults(s)
			}
			f.Store = w.db
			svc := &registry.Service{Store: &f, Blobs: w.blobs, Now: w.svc.Now, Formats: ecosystem.For}
			if tc.open != nil {
				svc.Blobs = openFailingFor{w.blobs, tc.open(s)}
			}
			before := w.folders(w.docker, "app")
			if err := tc.run(s, svc); !errors.Is(err, errBoom) {
				t.Fatalf("err = %v", err)
			}
			if diff := cmp.Diff(before, w.folders(w.docker, "app")); diff != "" {
				t.Fatalf("a failure changed the image:\n%s", diff)
			}
		})
	}
}

// manifestID is the ID of the image manifest in dir of docker-local.
func (w *world) manifestID(dir string) int64 {
	w.t.Helper()
	it, err := w.item(w.docker, dir+"/manifest.json")
	if err != nil {
		w.t.Fatal(err)
	}
	return it.ID
}
