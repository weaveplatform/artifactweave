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
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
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
	for _, f := range []string{tag, tag + "-linux-amd64", tag + "-linux-arm64"} {
		w.before(c, name, f)
	}
	w.purge(c, name, digestFolders(amd, arm)...)
}

// before takes from the manifest in folder of name in c the properties that
// no push gave it before #2881.
func (w *world) before(c repo.Config, name, folder string) {
	w.t.Helper()
	ctx := context.Background()
	it, ok, err := layout.FolderManifest(ctx, w.db.Items(), c.Key, false, name+"/"+folder)
	if err != nil || !ok {
		w.t.Fatalf("%s/%s: %v %v", name, folder, ok, err)
	}
	since := []string{layout.ContentTypeProperty}
	if it.Name == layout.ManifestFile {
		since = []string{layout.ConfigTypeProperty, layout.OCIArtifactTypeProperty}
	}
	if err := w.db.Items().PatchProperties(ctx, it.ID, nil, since, start); err != nil {
		w.t.Fatal(err)
	}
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
// own, for linux/amd64 and linux/arm64 by turns, and returns their manifests.
func (w *world) variants(c repo.Config, name string, n int) []string {
	w.t.Helper()
	w.deploy(c, layout.UploadPath(name, sum(layerA)), layerA, start)
	var out []string
	for i := range n {
		config := `{"architecture":"` + []string{"amd64", "arm64"}[i%2] + `","os":"linux","variant":"` + strconv.Itoa(i) + `"}`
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
			!slices.Equal(p[layout.ArchitectureProperty], []string{"arm64"}) {
			t.Fatalf("properties %v", p)
		}
		if _, _, err := w.svc.DeleteMultiArch(ctx, w.owner("tagged"), "v1"); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"arm", "v1-linux-amd64"}, sorted(w.tags(w.docker, "tagged"))); diff != "" {
			t.Fatalf("tags after the list's delete:\n%s", diff)
		}
		w.wantPullable(w.docker, "tagged", "after the list's delete", vs...)
	})
}

// Deleting a list, deleting the tags its platforms were pushed to, and
// pushing an image or another list over it all leave the platforms' digest
// folders, also when nothing names them any more, as captured on JFrog
// 7.184.0 (#2881). Nothing is asked about those folders, so a user whose
// patterns name the tags alone may do each of them, as there.
func TestAccDigestFoldersOutliveTheirList(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		for name, run := range map[string]func(o registry.Owner, vs []string, hash string) ([]string, error){
			"deleted": func(o registry.Owner, _ []string, _ string) ([]string, error) {
				return nil, w.svc.DeleteTag(ctx, o, "v1")
			},
			"deleted-by-digest": func(o registry.Owner, _ []string, hash string) ([]string, error) {
				return nil, w.svc.DeleteManifest(ctx, o, hash)
			},
			"image-over-it": func(o registry.Owner, vs []string, _ string) ([]string, error) {
				return []string{"v1"}, w.putAs(o, layout.MediaTypeOCIManifest, vs[2], "v1")
			},
			"list-over-it": func(o registry.Owner, vs []string, _ string) ([]string, error) {
				next, _ := platformIndex(entry(vs[1], "linux/arm64"))
				return []string{"v1"}, w.putAs(o, layout.MediaTypeOCIIndex, next, "v1")
			},
		} {
			vs := w.variants(w.docker, name, 3)
			w.pushTo(w.docker, name, vs[0], sum(vs[0]), "v1-linux-amd64")
			w.pushTo(w.docker, name, vs[1], sum(vs[1]), layout.DigestFolder(sum(vs[1])))
			list, hash := twoPlatforms(vs[0], vs[1])
			w.pushList(w.docker, name, list, hash, "v1")
			o := w.owner(name)
			o.CheckCurrent = func(_ context.Context, path string, want accessapi.Actions) error {
				if strings.HasPrefix(path, name+"/sha256:") && want.Has(accessapi.ActionDelete) {
					return errors.New("refused at " + path)
				}
				return nil
			}
			left, err := run(o, vs, hash)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			left = append(left, digestFolders(vs[:2]...)...)
			w.wantFolders(w.docker, name, name, append(slices.Clone(left), "v1-linux-amd64")...)
			if err := w.svc.DeleteTag(ctx, o, "v1-linux-amd64"); err != nil {
				t.Errorf("%s: the platform's tag: %v", name, err)
			}
			w.wantFolders(w.docker, name, name+", then the platform's tag", left...)
		}
	})
}

// putAs stores body, of mediaType, in folder of o's image as o.
func (w *world) putAs(o registry.Owner, mediaType, body, folder string) error {
	w.t.Helper()
	m, err := layout.ParseManifest(mediaType, []byte(body), sum(body))
	if err != nil {
		w.t.Fatal(err)
	}
	return w.svc.PutManifest(context.Background(), registry.Push{
		Owner: o, Manifest: m, Body: []byte(body), Folders: []string{folder},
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
			// list is the tag of the list that stays; v1 unless given.
			list string
			run  func(r repo.Config, name string, vs []string) error
		}{
			{name: "tag-delete", run: func(r repo.Config, name string, _ []string) error {
				return w.svc.DeleteTag(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held)
			}},
			{name: "multi-arch-delete", run: func(r repo.Config, name string, _ []string) error {
				_, _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, held)
				return err
			}},
			{name: "another-list-deleted", run: func(r repo.Config, name string, vs []string) error {
				list, hash := twoPlatforms(vs[0], vs[2])
				w.pushTo(r, name, vs[2], sum(vs[2]), "extra")
				w.pushList(r, name, list, hash, "v2")
				w.purge(r, name, digestFolders(vs[0])...)
				if _, _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: r, Name: name, By: "alice"}, "v2"); err != nil {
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
			{name: "max-unique-tags", limit: 1, list: "keep", run: func(r repo.Config, name string, vs []string) error {
				unlimited := r
				unlimited.MaxUniqueTags = nil
				list, hash := platformIndex(entry(vs[0], ""), entry(vs[1], ""))
				w.at(c, 20)
				w.pushList(unlimited, name, list, hash, layout.DigestFolder(hash))
				w.before(r, name, layout.DigestFolder(hash))
				w.purge(r, name, digestFolders(vs[:2]...)...)
				// v1 goes with the tags of its platforms, which only a list
				// without a tag names now: that keeps no tag.
				w.at(c, 21)
				w.pushTo(r, name, vs[2], sum(vs[2]), "v2")
				if diff := cmp.Diff([]string{"v2"}, sorted(w.tags(r, name))); diff != "" {
					t.Errorf("tags:\n%s", diff)
				}
				w.pushList(unlimited, name, list, hash, "keep")
				w.purge(r, name, layout.DigestFolder(hash))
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
			// The multi-architecture delete of the list takes it in the end.
			list := "v1"
			if tc.list != "" {
				list = tc.list
			}
			if _, _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: stored, Name: "app", By: "alice"}, list); err != nil {
				t.Fatal(err)
			}
			if w.present(stored, "app/"+layout.DigestFolder(sum(vs[0]))) {
				t.Errorf("%s: the platform outlived the last list naming it", tc.name)
			}
		}
	})
}

// An index stored before, which a tag alone holds and another list names,
// stays with the platforms it names when that tag goes: kept first, it still
// names them when the platforms that go with the tag are looked for.
func TestAccNestedIndexKeepsItsPlatforms(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		c := &clock{}
		w.svc.Now = c.now
		for name, run := range map[string]func(r repo.Config, vs []string) error{
			"deleted": func(r repo.Config, _ []string) error {
				_, _, err := w.svc.DeleteMultiArch(ctx, registry.Owner{Repo: r, Name: "app", By: "alice"}, "inner")
				return err
			},
			"limited": func(r repo.Config, vs []string) error {
				// The outer index has no tag, so it keeps the inner one's
				// manifest and not its tag.
				inner, innerHash := twoPlatforms(vs[0], vs[1])
				outer := `{"schemaVersion":2,"manifests":[` + descriptorOf(layout.MediaTypeOCIIndex, inner) + `]}`
				w.pushList(r, "app", outer, sum(outer), layout.DigestFolder(sum(outer)))
				w.before(r, "app", layout.DigestFolder(sum(outer)))
				if err := w.svc.DeleteTag(ctx, registry.Owner{Repo: r, Name: "app", By: "alice"}, "outer"); err != nil {
					return err
				}
				w.purge(r, "app", layout.DigestFolder(innerHash))
				r.MaxUniqueTags = ptr(1)
				w.at(c, 3)
				w.pushTo(r, "app", vs[2], sum(vs[2]), "v2")
				return nil
			},
			"trimmed": func(r repo.Config, vs []string) error {
				r.DockerTagRetention = ptr(2)
				for i, v := range vs[2:] {
					w.at(c, 3+i)
					w.pushTo(r, "app", v, sum(v), "inner")
				}
				return nil
			},
		} {
			r := w.repoOf(&repo.Config{Key: "docker-" + name, Class: repo.Local, PackageType: repo.Docker})
			vs := w.variants(r, "app", 4)
			w.at(c, 1)
			w.pushTo(r, "app", vs[0], sum(vs[0]), layout.DigestFolder(sum(vs[0])))
			w.pushTo(r, "app", vs[1], sum(vs[1]), layout.DigestFolder(sum(vs[1])))
			inner, innerHash := twoPlatforms(vs[0], vs[1])
			w.pushList(r, "app", inner, innerHash, "inner")
			w.before(r, "app", "inner")
			w.at(c, 2)
			outer := `{"schemaVersion":2,"manifests":[` + descriptorOf(layout.MediaTypeOCIIndex, inner) + `]}`
			w.pushList(r, "app", outer, sum(outer), "outer")
			w.before(r, "app", "outer")
			w.purge(r, "app", layout.DigestFolder(innerHash))

			if err := run(r, vs); err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if it, err := w.item(r, "app/inner/list.manifest.json"); err == nil {
				t.Errorf("%s left %s", name, it.FullPath())
			}
			it, err := w.item(r, "app/"+layout.DigestFolder(innerHash)+"/list.manifest.json")
			if err != nil || it.Actual.SHA256 != innerHash {
				t.Errorf("%s lost the nested index: %v", name, err)
			}
			w.wantPullable(r, "app", name, vs[:2]...)
		}
	})
}

// A manifest Tag Retention keeps for a tag is the manifest's own again once a
// list names it, so that trimming the tag's versions leaves it.
func TestAccListClaimsARetainedVersion(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		r := w.repoOf(&repo.Config{
			Key: "docker-kept", Class: repo.Local, PackageType: repo.Docker, DockerTagRetention: ptr(2),
		})
		vs := w.variants(r, "app", 4)
		for i, v := range vs[:2] {
			w.at(c, i)
			w.pushTo(r, "app", v, sum(v), "latest")
		}
		list, hash := platformIndex(entry(vs[0], "linux/amd64"))
		w.pushList(r, "app", list, hash, "v1")
		for i, v := range vs[2:] {
			w.at(c, 2+i)
			w.pushTo(r, "app", v, sum(v), "latest")
		}
		w.wantFolders(r, "app", "after two more pushes",
			append(digestFolders(vs[0], vs[2]), "latest", "v1")...)
		w.wantPullable(r, "app", "after two more pushes", vs[0])
	})
}

// Removing a tag reads no list that a push stored since pushes keep every
// platform in its digest folder: removals hold the store's write lock.
func TestAccTagRemovalReadsNoNewList(t *testing.T) {
	w := newWorld(t, inmem.New())
	vs := w.variants(w.docker, "app", 4)
	for i, v := range vs[:2] {
		w.pushTo(w.docker, "app", v, sum(v), "p"+strconv.Itoa(i))
	}
	list, hash := twoPlatforms(vs[0], vs[1])
	w.pushList(w.docker, "app", list, hash, "v1")
	w.pushTo(w.docker, "app", vs[2], sum(vs[2]), "solo")
	svc := &registry.Service{
		Store: w.db, Blobs: openFailingFor{w.blobs, hash}, Now: w.svc.Now, Formats: ecosystem.For,
	}
	for _, tag := range []string{"solo", "p0"} {
		if err := svc.DeleteTag(context.Background(), w.owner("app"), tag); err != nil {
			t.Errorf("%s: %v", tag, err)
		}
	}
	w.wantPullable(w.docker, "app", "after both", vs[:2]...)
}

// Digest folders that do not hold their own manifest, as the item API can
// leave them, are put right when the platform they are in the way of is kept.
// Two that hold each other's manifest are a conflict instead, whose message
// says how to get out, and nothing changes.
func TestAccMisplacedDigestFolders(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		misplace := func(name, from, to string) {
			t.Helper()
			res, err := w.items().Transfer(ctx, item.Transfer{
				From: item.Target{Repo: w.docker, Path: name + "/" + from},
				To:   item.Target{Repo: w.docker, Path: name + "/" + to}, Move: true, By: "alice",
			})
			if err != nil || res.Failed > 0 {
				t.Fatalf("%+v %v", res, err)
			}
		}
		vs := w.variants(w.docker, "app", 2)
		w.storedBefore(w.docker, "app", "v1", vs[0], vs[1])
		misplace("app", "v1-linux-arm64", layout.DigestFolder(sum(vs[0])))
		if err := w.svc.DeleteTag(ctx, w.owner("app"), "v1-linux-amd64"); err != nil {
			t.Fatal(err)
		}
		w.wantFolders(w.docker, "app", "put right", append(digestFolders(vs...), "v1")...)
		for _, v := range vs {
			if got := w.treeOf(w.docker, "app/"+layout.DigestFolder(sum(v))); got["manifest.json"] != sum(v) {
				t.Errorf("%s holds %v", layout.DigestFolder(sum(v)), got)
			}
		}

		vs = w.variants(w.docker, "swapped", 3)
		w.storedBefore(w.docker, "swapped", "v1", vs[0], vs[1])
		misplace("swapped", "v1-linux-arm64", layout.DigestFolder(sum(vs[0])))
		misplace("swapped", "v1-linux-amd64", layout.DigestFolder(sum(vs[1])))
		before := w.folders(w.docker, "swapped")
		list, _ := platformIndex(entry(vs[0], "linux/amd64"))
		push := func() error { return w.putAs(w.owner("swapped"), layout.MediaTypeOCIIndex, list, "v2") }
		err := push()
		var misplaced *registry.MisplacedError
		if !errors.As(err, &misplaced) || !errors.Is(err, item.ErrConflict) ||
			!strings.Contains(err.Error(), "Push sha256:"+sum(vs[1])+" to a new tag and try again.") {
			t.Fatalf("a push over swapped folders: %v", err)
		}
		w.wantFolders(w.docker, "swapped", "after the refused push", before...)
		w.wantPullable(w.docker, "swapped", "after the refused push", vs[:2]...)
		w.pushTo(w.docker, "swapped", vs[1], sum(vs[1]), "out")
		if err := push(); err != nil {
			t.Fatalf("after the push the message asks for: %v", err)
		}
		w.wantPullable(w.docker, "swapped", "after the second push", vs[:2]...)

		// A list pushed since is trusted to have its platforms in their
		// digest folders, but not where one of those was moved: the folder in
		// the way holds the last copy of what it names.
		vs = w.variants(w.docker, "moved", 2)
		w.pushTo(w.docker, "moved", vs[0], sum(vs[0]), "t")
		w.pushTo(w.docker, "moved", vs[1], sum(vs[1]), layout.DigestFolder(sum(vs[1])))
		both, hash := twoPlatforms(vs[0], vs[1])
		w.pushList(w.docker, "moved", both, hash, "v1")
		w.purge(w.docker, "moved", digestFolders(vs[0])...)
		misplace("moved", layout.DigestFolder(sum(vs[1])), layout.DigestFolder(sum(vs[0])))
		one, oneHash := platformIndex(entry(vs[0], "linux/amd64"))
		w.pushList(w.docker, "moved", one, oneHash, "v2")
		w.wantFolders(w.docker, "moved", "after a list of one", append(digestFolders(vs...), "t", "v1", "v2")...)
		w.wantPullable(w.docker, "moved", "after a list of one", vs...)
	})
}

// A list that the item API copied to another image came without its
// platforms, so a tag that alone holds one there keeps it when it goes.
func TestAccCopiedListKeepsItsPlatforms(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		ctx := context.Background()
		vs := w.variants(w.docker, "app", 1)
		w.pushTo(w.docker, "app", vs[0], sum(vs[0]), "amd")
		list, hash := platformIndex(entry(vs[0], "linux/amd64"))
		w.pushList(w.docker, "app", list, hash, "v1")
		for _, f := range []string{"amd", "v1"} {
			res, err := w.items().Transfer(ctx, item.Transfer{
				From: item.Target{Repo: w.docker, Path: "app/" + f},
				To:   item.Target{Repo: w.docker, Path: "copied/" + f}, By: "alice",
			})
			if err != nil || res.Failed > 0 {
				t.Fatalf("%+v %v", res, err)
			}
		}
		if err := w.svc.DeleteTag(ctx, w.owner("copied"), "amd"); err != nil {
			t.Fatal(err)
		}
		w.wantFolders(w.docker, "copied", "after the delete", append(digestFolders(vs[0]), "v1")...)
		w.wantPullable(w.docker, "copied", "after the delete", vs[0])
	})
}

// lockedStore tells when a transaction is open, which holds the write lock.
type lockedStore struct {
	registry.Store
	open *bool
}

func (s lockedStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	*s.open = true
	defer func() { *s.open = false }()
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // test double
}

// A list is read before the transaction that needs to know what it names,
// not while that holds the write lock.
func TestAccListsAreReadBeforeTheLock(t *testing.T) {
	ctx := context.Background()
	const held = "v1-linux-amd64"
	for name, run := range map[string]func(w *world, svc *registry.Service, prod repo.Config, vs []string) error{
		"delete": func(w *world, svc *registry.Service, _ repo.Config, _ []string) error {
			return svc.DeleteTag(ctx, w.owner("app"), held)
		},
		"multi-architecture delete": func(w *world, svc *registry.Service, _ repo.Config, _ []string) error {
			_, _, err := svc.DeleteMultiArch(ctx, w.owner("app"), "v1")
			return err
		},
		"push over": func(w *world, svc *registry.Service, _ repo.Config, vs []string) error {
			return putWith(w, svc, w.docker, vs[2], held)
		},
		"limit": func(w *world, svc *registry.Service, _ repo.Config, vs []string) error {
			c := w.docker
			c.MaxUniqueTags = ptr(1)
			return putWith(w, svc, c, vs[2], "v3")
		},
		"retention": func(w *world, svc *registry.Service, _ repo.Config, vs []string) error {
			c := w.docker
			c.DockerTagRetention = ptr(2)
			if err := putWith(w, svc, c, vs[2], held); err != nil {
				return err
			}
			return putWith(w, svc, c, vs[3], held)
		},
		"move": func(w *world, svc *registry.Service, prod repo.Config, _ []string) error {
			return svc.Promote(ctx, registry.Promotion{
				From: w.owner("app"), To: registry.Owner{Repo: prod, Name: "app", By: "bob"},
				Tags: []registry.Rename{{From: held, To: "amd"}},
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, inmem.New())
			prod := w.repoOf(&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker})
			vs := w.variants(w.docker, "app", 4)
			w.storedBefore(w.docker, "app", "v1", vs[0], vs[1])
			other, otherHash := platformIndex(entry(vs[0], ""))
			w.pushList(w.docker, "app", other, otherHash, "v2")
			w.before(w.docker, "app", "v2")
			w.purge(w.docker, "app", digestFolders(vs[0])...)
			_, hash := twoPlatforms(vs[0], vs[1])
			open, read := false, 0
			blobs := faultyOpens{w.blobs, func(sha string) bool {
				if sha == hash || sha == otherHash {
					read++
					if open {
						t.Errorf("%s is read under the lock", sha)
					}
				}
				return false
			}}
			svc := &registry.Service{
				Store: lockedStore{w.db, &open}, Blobs: blobs, Now: w.svc.Now, Formats: ecosystem.For,
			}
			if err := run(w, svc, prod, vs); err != nil {
				t.Fatal(err)
			}
			if read == 0 {
				t.Error("no list was read")
			}
		})
	}
}

// putWith stores the image manifest body in folder of app in c through svc.
func putWith(w *world, svc *registry.Service, c repo.Config, body, folder string) error {
	w.t.Helper()
	m, err := layout.ParseManifest(layout.MediaTypeOCIManifest, []byte(body), sum(body))
	if err != nil {
		w.t.Fatal(err)
	}
	return svc.PutManifest(context.Background(), registry.Push{
		Owner:    registry.Owner{Repo: c, Name: "app", By: "alice"},
		Manifest: m, Body: []byte(body), Folders: []string{folder},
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

// A list overwritten by an image leaves its platform manifests in their
// digest folders, as captured on JFrog 7.184.0. Under Tag Retention the
// previous revision is kept whole.
func TestAccListOverwrittenByImage(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		for key, retention := range map[string]int{"docker-one": 1, "docker-two": 2} {
			r := w.repoOf(&repo.Config{
				Key: key, Class: repo.Local, PackageType: repo.Docker, DockerTagRetention: ptr(retention),
			})
			ma := w.multiArch(r, "app")
			w.pushTo(r, "app", ma.bodies[0], sum(ma.bodies[0]), "v1-linux-amd64")
			w.pushList(r, "app", ma.list, ma.hash, "v1")
			image, imageDigest := manifestOf(layerB)
			w.pushTo(r, "app", image, imageDigest, "v1")
			want := append(digestFolders(ma.bodies...), "v1", "v1-linux-amd64")
			if retention > 1 {
				want = append(want, layout.DigestFolder(ma.hash))
			}
			w.wantFolders(r, "app", key, want...)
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
		removed, _, err := w.svc.DeleteMultiArch(ctx, w.owner("app"), "v1")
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

// Max Unique Tags keeps what a list that stays names without counting it,
// whatever the tag's name, and counts every other tag by its age. The first
// rows are captured on JFrog 7.184.0 (#2881), the last ones inferred [I].
func TestAccMaxUniqueTagsFollowsTheListsThatStay(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		for i, tc := range []struct {
			limit  int
			pushes string
			want   []string
		}{
			{1, "foo T", []string{"T", "foo"}},
			{1, "old foo T", []string{"T", "foo"}},
			{1, "foo T i1", []string{"i1"}},
			{2, "old foo T", []string{"T", "foo", "old"}},
			{2, "foo T i1", []string{"T", "foo", "i1"}},
			{2, "foo T i1 i2", []string{"i1", "i2"}},
			{1, "T-linux-amd64 T new", []string{"T"}},
			{2, "T-linux-amd64 T new i1", []string{"T", "i1"}},

			{1, "T foo", []string{"T", "foo"}},
			{2, "old T foo", []string{"T", "foo", "old"}},
			{1, "foo T outer", []string{"T", "foo", "outer"}},
		} {
			r := w.repoOf(&repo.Config{
				Key: "docker-row-" + strconv.Itoa(i), Class: repo.Local, PackageType: repo.Docker,
				MaxUniqueTags: ptr(tc.limit),
			})
			vs := w.variants(r, "app", 5)
			images := map[string]string{
				"foo": vs[0], "T-linux-amd64": vs[0], "old": vs[1], "i1": vs[2], "i2": vs[3],
			}
			// What T names is stored by digest first, as clients push it, and
			// so is what the list pushed over it names.
			for _, v := range []string{vs[0], vs[4]} {
				w.pushTo(r, "app", v, sum(v), layout.DigestFolder(sum(v)))
			}
			list, hash := platformIndex(entry(vs[0], "linux/amd64"))
			next, nextHash := platformIndex(entry(vs[4], "linux/amd64"))
			outer := `{"schemaVersion":2,"manifests":[` + descriptorOf(layout.MediaTypeOCIIndex, list) + `]}`
			for j, push := range strings.Fields(tc.pushes) {
				w.at(c, j)
				switch push {
				case "T":
					w.pushList(r, "app", list, hash, "T")
				case "new":
					w.pushList(r, "app", next, nextHash, "T")
				case "outer":
					w.pushList(r, "app", outer, sum(outer), "outer")
				default:
					w.pushTo(r, "app", images[push], sum(images[push]), push)
				}
			}
			if diff := cmp.Diff(tc.want, sorted(w.tags(r, "app"))); diff != "" {
				t.Errorf("limit %d, %s:\n%s", tc.limit, tc.pushes, diff)
			}
		}
	})
}

// The tags that artifactweave itself added for a list's platforms, before it
// stopped, make no image go that the limit has room for: they are not
// counted while anything stands at the list's tag, be it a new list or an
// image, and go with it. One that a list left names stays, one pushed over
// since counts as its user's tag, and all do once the list's tag is deleted.
func TestAccMaxUniqueTagsAfterUpgrade(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		r := w.repoOf(&repo.Config{Key: "docker-limited", Class: repo.Local, PackageType: repo.Docker})
		limit := func(n int) repo.Config {
			limited := r
			limited.MaxUniqueTags = ptr(n)
			return limited
		}
		wantTags := func(name, when string, want ...string) {
			t.Helper()
			if diff := cmp.Diff(sorted(want), sorted(w.tags(r, name))); diff != "" {
				t.Fatalf("%s, %s:\n%s", name, when, diff)
			}
		}

		// Lists that share platforms.
		vs := w.variants(r, "app", 5)
		w.at(c, 1)
		w.storedBefore(r, "app", "v1", vs[0], vs[1])
		w.at(c, 2)
		w.storedBefore(r, "app", "v2", vs[2], vs[1])
		w.at(c, 3)
		w.storedBefore(r, "app", "v3", vs[2], vs[3])
		// A tag of v2's platform is gone, so v1's alone holds what v2 names.
		w.purge(r, "app", "v2-linux-arm64")
		w.at(c, 4)
		w.pushTo(limit(3), "app", vs[4], sum(vs[4]), "v4")
		wantTags("app", "after the next push", "v1-linux-arm64",
			"v2", "v2-linux-amd64", "v3", "v3-linux-amd64", "v3-linux-arm64", "v4")
		w.wantPullable(r, "app", "after the next push", vs[1:]...)

		// A push to the tag of a list from before.
		for name, push := range map[string]func(repo.Config, string, []string){
			"list": func(limited repo.Config, name string, vs []string) {
				for _, v := range vs {
					w.pushTo(r, name, v, sum(v), layout.DigestFolder(sum(v)))
				}
				next, hash := twoPlatforms(vs[0], vs[1])
				w.pushList(limited, name, next, hash, "latest")
			},
			"image": func(limited repo.Config, name string, vs []string) {
				w.pushTo(limited, name, vs[0], sum(vs[0]), "latest")
			},
		} {
			vs := w.variants(r, name, 7)
			for i, tag := range []string{"a", "b"} {
				w.at(c, 10+i)
				w.pushTo(r, name, vs[i], sum(vs[i]), tag)
			}
			w.at(c, 12)
			w.storedBefore(r, name, "latest", vs[2], vs[3])
			w.at(c, 13)
			push(limit(3), name, vs[4:6])
			wantTags(name, "after the push", "a", "b", "latest", "latest-linux-amd64", "latest-linux-arm64")
			// They go with the tag.
			w.at(c, 14)
			w.pushTo(limit(1), name, vs[6], sum(vs[6]), "newest")
			wantTags(name, "after the newest", "newest")
		}

		// A newer build on such a tag is an image of its own.
		vs = w.variants(r, "rebuilt", 5)
		w.at(c, 20)
		w.storedBefore(r, "rebuilt", "v1", vs[0], vs[1])
		for i, tag := range []string{"v2", "v1-linux-amd64", "v3"} {
			w.at(c, 21+i)
			w.pushTo(limit(2), "rebuilt", vs[2+i], sum(vs[2+i]), tag)
		}
		wantTags("rebuilt", "after v3", "v1-linux-amd64", "v3")

		// So is one pushed there before the upgrade, and one pushed
		// elsewhere before it and promoted there after it.
		for name, build := range map[string]func(name, body string){
			"rebuilt-before": func(name, body string) {
				w.pushTo(r, name, body, sum(body), "v1-linux-amd64")
				w.before(r, name, "v1-linux-amd64")
			},
			"promoted": func(name, body string) {
				w.variants(r, "builds", 5)
				w.pushTo(r, "builds", body, sum(body), "next")
				w.before(r, "builds", "next")
				w.at(c, 23)
				if err := w.svc.Promote(context.Background(), registry.Promotion{
					From: registry.Owner{Repo: r, Name: "builds", By: "alice"},
					To:   registry.Owner{Repo: r, Name: name, By: "alice"},
					Tags: []registry.Rename{{From: "next", To: "v1-linux-amd64"}}, Copy: true,
				}); err != nil {
					t.Fatal(err)
				}
			},
		} {
			vs := w.variants(r, name, 5)
			w.at(c, 20)
			w.storedBefore(r, name, "v1", vs[0], vs[1])
			w.at(c, 21)
			w.pushTo(r, name, vs[3], sum(vs[3]), "v2")
			w.at(c, 22)
			build(name, vs[2])
			w.at(c, 24)
			w.pushTo(limit(2), name, vs[4], sum(vs[4]), "v3")
			wantTags(name, "after v3", "v1-linux-amd64", "v3")
		}

		// A list deleted by hand leaves them to be counted.
		vs = w.variants(r, "deleted", 3)
		w.at(c, 30)
		w.storedBefore(r, "deleted", "v1", vs[0], vs[1])
		if err := w.svc.DeleteTag(context.Background(),
			registry.Owner{Repo: r, Name: "deleted", By: "alice"}, "v1"); err != nil {
			t.Fatal(err)
		}
		w.at(c, 31)
		w.pushTo(limit(1), "deleted", vs[2], sum(vs[2]), "v2")
		w.wantFolders(r, "deleted", "after v2", "v2")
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
		"push: the digest folder's properties": {
			stored: true,
			faults: func(s state) twinFaults {
				return twinFaults{read: s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[0])))}
			},
			run: pushList,
		},
		"push: claim a retained version": {
			stored: true,
			faults: func(s state) twinFaults {
				id := s.w.manifestID("app/" + layout.DigestFolder(sum(s.vs[0])))
				if err := s.w.db.Items().PatchProperties(ctx, id,
					model.Properties{layout.ManifestProperty: {"old"}}, nil, start); err != nil {
					s.w.t.Fatal(err)
				}
				return twinFaults{patch: id}
			},
			run: pushList,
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
				_, _, err := svc.DeleteMultiArch(ctx, s.w.owner("app"), held)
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
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, inmem.New())
			s := state{w: w, vs: w.variants(w.docker, "app", 3)}
			s.prod = w.repoOf(&repo.Config{Key: "docker-prod", Class: repo.Local, PackageType: repo.Docker})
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
