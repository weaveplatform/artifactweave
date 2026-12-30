package registry_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// attach puts a document about the content the file at p of c has now, as
// the evidence module stores one, and returns the document's path.
func (w *world) attach(c repo.Config, p, name string) string {
	w.t.Helper()
	it, err := w.item(c, p)
	if err != nil {
		w.t.Fatal(err)
	}
	doc := artapi.EvidenceSubjectFolder(p) + "/" + it.Actual.SHA256 + "/" + name + ".json"
	items := &item.Service{Store: w.db, Blobs: w.blobs, Now: w.svc.Now, Formats: ecosystem.For}
	if err := items.PutEvidence(context.Background(), c, artapi.EvidenceFile{
		Path: doc, Content: []byte(c.Key + ":" + doc), CreatedBy: "server",
		Properties: map[string][]string{artapi.EvidenceSubjectProperty: {p}},
	}); err != nil {
		w.t.Fatal(err)
	}
	return doc
}

// about is doc, a document about the file at from, as it lies when it is
// about the file at to.
func about(doc, from, to string) string {
	return artapi.EvidenceSubjectFolder(to) + strings.TrimPrefix(doc, artapi.EvidenceSubjectFolder(from))
}

// has reports whether c holds a file at p.
func (w *world) has(c repo.Config, p string) bool {
	w.t.Helper()
	it, err := w.item(c, p)
	return err == nil && !it.Folder
}

// A push to an existing tag is an overwrite of the tag's files: the
// evidence about the image it replaces stays where it is, about the
// manifest and about a layer the new image does not have, and the
// manifest's is the evidence of the tag's content again once the same
// image is pushed back. With Tag Retention the retained version takes a
// copy of it, naming its own files.
func TestAccTagOverwriteKeepsEvidence(t *testing.T) {
	for _, retention := range []int{1, 2} {
		each(t, func(t *testing.T, w *world, _ func() registry.Store) {
			c := &clock{}
			w.svc.Now = c.now
			kept := w.repoOf(&repo.Config{
				Key: "docker-kept", Class: repo.Local,
				PackageType: repo.Docker, DockerTagRetention: ptr(retention),
			})
			first, firstDigest := w.image(kept, "app", layerA)
			second, secondDigest := w.image(kept, "app", layerB)
			w.at(c, 1)
			w.pushTo(kept, "app", first, firstDigest, "v1")
			manifest, layer := "app/v1/manifest.json", "app/v1/"+layout.BlobFile(sum(layerA))
			docs := []string{w.attach(kept, manifest, "manifest"), w.attach(kept, layer, "layer")}

			w.at(c, 2)
			w.pushTo(kept, "app", second, secondDigest, "v1")
			if w.has(kept, layer) {
				t.Fatal("the tag still holds the first image's layer")
			}
			for _, doc := range docs {
				if !w.has(kept, doc) {
					t.Errorf("retention %d: the push over the tag removed %s", retention, doc)
				}
			}
			retained := "app/" + layout.DigestFolder(firstDigest)
			copies := []string{
				about(docs[0], manifest, retained+"/manifest.json"),
				about(docs[1], layer, retained+"/"+layout.BlobFile(sum(layerA))),
			}
			for i, doc := range copies {
				if got := w.has(kept, doc); got != (retention == 2) {
					t.Errorf("retention %d: the retained version's copy of %s is there: %v", retention, docs[i], got)
				}
			}
			if retention == 2 {
				subject := w.propertiesOf(kept, copies[0])[artapi.EvidenceSubjectProperty]
				if !slices.Equal(subject, []string{retained + "/manifest.json"}) {
					t.Errorf("the retained version's document names %q", subject)
				}
			}

			// The first image returns: its manifest's document is under the
			// digest the tag's manifest has again.
			first, firstDigest = w.image(kept, "app", layerA)
			w.at(c, 3)
			w.pushTo(kept, "app", first, firstDigest, "v1")
			it, err := w.item(kept, manifest)
			if err != nil || !strings.Contains(docs[0], "/"+it.Actual.SHA256+"/") || !w.has(kept, docs[0]) {
				t.Errorf("retention %d: the manifest %v, %v has no evidence at %s", retention, it.Actual.SHA256, err, docs[0])
			}
			if !w.has(kept, docs[1]) {
				t.Errorf("retention %d: the layer's evidence went with the push back", retention)
			}
		})
	}
}

// A retained version that was not moved from the tag folder takes the
// tag's evidence too: a twin a push by digest made, and a version retained
// before that the same image, pushed back to the tag and pushed over
// again, meets. A digest folder that another tag holds, or that holds no
// manifest, is no retained version and takes none.
func TestAccTagRetentionSharesEvidence(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ func() registry.Store) {
		c := &clock{}
		w.svc.Now = c.now
		kept := w.repoOf(&repo.Config{
			Key: "docker-kept", Class: repo.Local,
			PackageType: repo.Docker, DockerTagRetention: ptr(3),
		})
		push := func(minute int, name, layer string, folders ...string) string {
			body, digest := w.image(kept, name, layer)
			w.at(c, minute)
			w.pushTo(kept, name, body, digest, folders...)
			return digest
		}

		// A twin: the image was pushed by digest and by tag.
		_, digest := manifestOf(layerA)
		push(1, "twin", layerA, "v1", layout.DigestFolder(digest))
		doc := w.attach(kept, "twin/v1/manifest.json", "manifest")
		push(2, "twin", layerB, "v1")
		twin := "twin/" + layout.DigestFolder(digest) + "/manifest.json"
		if !w.has(kept, about(doc, "twin/v1/manifest.json", twin)) {
			t.Error("the adopted twin has no copy of the tag's evidence")
		}
		if !w.has(kept, doc) {
			t.Error("the tag's evidence went to the twin")
		}

		// A version retained before: A, B, A, then evidence, then B.
		push(3, "again", layerA, "v1")
		push(4, "again", layerB, "v1")
		push(5, "again", layerA, "v1")
		doc = w.attach(kept, "again/v1/manifest.json", "later")
		push(6, "again", layerB, "v1")
		retained := "again/" + layout.DigestFolder(digest) + "/manifest.json"
		if !w.has(kept, about(doc, "again/v1/manifest.json", retained)) {
			t.Error("the version retained before has no copy of the evidence attached since")
		}

		// Another tag's: v2 holds the image too, so the digest folder is
		// not v1's retained version.
		push(7, "shared", layerA, "v1", "v2", layout.DigestFolder(digest))
		doc = w.attach(kept, "shared/v1/manifest.json", "manifest")
		push(8, "shared", layerB, "v1")
		other := "shared/" + layout.DigestFolder(digest) + "/manifest.json"
		if w.has(kept, about(doc, "shared/v1/manifest.json", other)) {
			t.Error("a digest folder another tag holds took the tag's evidence")
		}

		// No manifest: the folder is in the way and is nobody's version.
		w.deploy(kept, "bare/"+layout.DigestFolder(digest)+"/notes.txt", "not a manifest", start)
		push(9, "bare", layerA, "v1")
		doc = w.attach(kept, "bare/v1/manifest.json", "manifest")
		push(10, "bare", layerB, "v1")
		if !w.has(kept, doc) {
			t.Error("the tag's evidence went")
		}
	})
}

// Every store failure in giving a retained version the tag's evidence
// comes back to the caller, whose transaction rolls back.
func TestAccRetainedEvidenceFailures(t *testing.T) {
	body, digest := manifestOf(layerA)
	twinDir := "app/" + layout.DigestFolder(digest)
	cases := []struct {
		name    string
		folders []string
		faults  func(twin model.Item) twinFaults
	}{
		{
			name: "the retained folder's manifest", folders: []string{"v1", "v2", layout.DigestFolder(digest)},
			faults: func(model.Item) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == twinDir+"/manifest.json" },
				}}
			},
		},
		{
			name: "the retained folder's properties", folders: []string{"v1", "v2", layout.DigestFolder(digest)},
			faults: func(twin model.Item) twinFaults { return twinFaults{read: twin.ID} },
		},
		{
			name: "the evidence folder", folders: []string{"v1", layout.DigestFolder(digest)},
			faults: func(model.Item) twinFaults {
				return twinFaults{retentionFaults: retentionFaults{
					get: func(p string) bool { return p == artapi.EvidenceFolder },
				}}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, inmem.New())
			w.upload(imageConfig, layerA, layerB)
			if err := w.push(body, digest, tc.folders...); err != nil {
				t.Fatal(err)
			}
			doc := w.attach(w.docker, "app/v1/manifest.json", "manifest")
			twin, err := w.item(w.docker, twinDir+"/manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			f := tc.faults(twin)
			f.Store = w.db
			svc := &registry.Service{Store: &f, Blobs: w.blobs, Now: w.svc.Now, Formats: ecosystem.For}
			c := w.docker
			c.DockerTagRetention = ptr(2)
			other, otherDigest := manifestOf(layerB)
			m, err := layout.ParseManifest(layout.MediaTypeOCIManifest, []byte(other), otherDigest)
			if err != nil {
				t.Fatal(err)
			}
			err = svc.PutManifest(context.Background(), registry.Push{
				Owner: registry.Owner{Repo: c, Name: "app", By: "alice"}, Manifest: m,
				Body: []byte(other), Folders: []string{"v1"},
			})
			if !errors.Is(err, errBoom) {
				t.Fatalf("err = %v", err)
			}
			if got, _ := w.item(w.docker, "app/v1/manifest.json"); got.Actual.SHA256 != digest || !w.has(w.docker, doc) {
				t.Errorf("the failed push left the tag at %s and its evidence there: %v", got.Actual.SHA256, w.has(w.docker, doc))
			}
		})
	}
}
