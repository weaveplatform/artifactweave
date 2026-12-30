package evidence_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// registry adds a local Docker repository that keeps retention manifests
// of a tag: 1 keeps the tag's own alone.
func (w *lifeWorld) registry(key string, retention int) {
	w.t.Helper()
	c := repo.Config{Key: key, Class: repo.Local, PackageType: repo.Docker, DockerTagRetention: &retention}
	if err := w.store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

// imageOf is an OCI image manifest of the shared config and one layer of
// the given content.
func imageOf(layer string) string {
	return `{"schemaVersion":2,"mediaType":"` + layout.MediaTypeOCIManifest + `",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` +
		support.SHA256Digest(support.RegistryConfig) + `","size":` + strconv.Itoa(len(support.RegistryConfig)) + `},` +
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"` +
		support.SHA256Digest(layer) + `","size":` + strconv.Itoa(len(layer)) + `}]}`
}

// indexOf is an OCI image index of the image manifests given.
func indexOf(manifests ...string) string {
	entries := make([]string, 0, len(manifests))
	for _, m := range manifests {
		entries = append(entries, `{"mediaType":"`+layout.MediaTypeOCIManifest+`","digest":"`+
			support.SHA256Digest(m)+`","size":`+strconv.Itoa(len(m))+`}`)
	}
	return `{"schemaVersion":2,"mediaType":"` + layout.MediaTypeOCIIndex + `","manifests":[` + strings.Join(entries, ",") + `]}`
}

// push sends, as a registry client does, the blobs an image needs and
// then body as the manifest of the image name at reference, a tag or a
// digest.
func (w *lifeWorld) push(repoKey, name, reference, mediaType, body string, blobs ...string) {
	w.t.Helper()
	for _, b := range blobs {
		w.must(w.send(http.MethodPost, "/v2/"+repoKey+"/"+name+"/blobs/uploads/?digest="+support.SHA256Digest(b), "admin", b), http.StatusCreated)
	}
	headers := support.Basic("admin", "pw")
	headers["Content-Type"] = mediaType
	w.must(support.Do(w.t, w.h, http.MethodPut, "/v2/"+repoKey+"/"+name+"/manifests/"+reference, headers, body), http.StatusCreated)
}

// pushImage pushes the image of one layer to the tag and returns its
// manifest.
func (w *lifeWorld) pushImage(repoKey, name, tag, layer string) string {
	w.t.Helper()
	body := imageOf(layer)
	w.push(repoKey, name, tag, layout.MediaTypeOCIManifest, body, support.RegistryConfig, layer)
	return body
}

// blobFile is the path of the layer in the folder of an image.
func blobFile(folder, layer string) string {
	return folder + "/" + layout.BlobFile(sha256Hex(layer))
}

// shown fails unless a read of the file at p of repoKey returns exactly
// the records given.
func (w *lifeWorld) shown(step, repoKey, p string, want ...evidenceapi.Evidence) {
	w.t.Helper()
	if got := w.reads(repoKey + "/" + p); !slices.Equal(got, ids(want...)) {
		w.t.Errorf("%s: a read of %s shows %v, want %v", step, p, got, ids(want...))
	}
}

// kept fails unless e's document is where it was, with its record, and
// nothing of its subject's evidence is in the trash can.
func (w *lifeWorld) kept(step string, e evidenceapi.Evidence) {
	w.t.Helper()
	if !slices.Contains(w.tree(e.Subject.Repository), e.Path+" "+e.SHA256) {
		w.t.Errorf("%s: the document %s is gone", step, e.Path)
	}
	w.wantRecord(step, e)
	if n := w.trashedEvidence(e.Subject.Repository, e.Subject.Path); n != 0 {
		w.t.Errorf("%s: %d evidence files of %s are in the trash can", step, n, e.Subject.Path)
	}
}

// TestAccEvidenceDockerTagOverwrite: a push of another image to a tag
// hides the evidence about the image it replaces and removes none of it,
// about the manifest and about a layer the new image does not have, with
// Tag Retention at 1 and at 2; pushing the first image back shows it
// again (#2782, LIFE-01c; decision 62).
func TestAccEvidenceDockerTagOverwrite(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		for _, retention := range []int{1, 2} {
			key := "docker-keep" + strconv.Itoa(retention)
			w.registry(key, retention)
			const manifest = "app/v1/manifest.json"
			layer := blobFile("app/v1", "layer one")
			first := w.pushImage(key, "app", "v1", "layer one")
			about := []evidenceapi.Evidence{w.evidenced(key, manifest, first), w.evidenced(key, layer, "layer one")}
			w.shown("pushed", key, manifest, about[0])
			w.shown("pushed", key, layer, about[1])

			second := w.pushImage(key, "app", "v1", "layer two")
			w.sync()
			for _, e := range about {
				w.kept("pushed over, retention "+strconv.Itoa(retention), e)
			}
			w.shown("pushed over", key, manifest)
			if slices.Contains(w.tree(key), layer+" "+sha256Hex("layer one")) {
				t.Fatal("the tag still holds the first image's layer")
			}
			// Evidence about the image the tag holds now is its own.
			now := w.evidenced(key, manifest, second)
			w.shown("pushed over, attached", key, manifest, now)

			w.pushImage(key, "app", "v1", "layer one")
			w.sync()
			for _, e := range append(about, now) {
				w.kept("pushed back, retention "+strconv.Itoa(retention), e)
			}
			w.shown("pushed back", key, manifest, about[0])
			w.shown("pushed back", key, layer, about[1])
		}
	})
}

// TestAccEvidenceDockerTagRetention: with Tag Retention at 2 the version
// a push retains shows the evidence that was attached through the tag,
// as evidence about its own files: when the tag folder moves to the
// digest folder, and when that folder was already there because the
// image had been pushed by digest too (#2782, LIFE-01c).
func TestAccEvidenceDockerTagRetention(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.registry("docker-kept", 2)
		for _, tc := range []struct {
			name     string
			byDigest bool
		}{{"moved", false}, {"twin", true}} {
			first := imageOf("layer one")
			retained := tc.name + "/" + layout.DigestFolder(sha256Hex(first))
			if tc.byDigest {
				w.push("docker-kept", tc.name, "sha256:"+sha256Hex(first), layout.MediaTypeOCIManifest, first, support.RegistryConfig, "layer one")
			}
			w.pushImage("docker-kept", tc.name, "v1", "layer one")
			manifest, layer := tc.name+"/v1/manifest.json", blobFile(tc.name+"/v1", "layer one")
			about := []evidenceapi.Evidence{w.evidenced("docker-kept", manifest, first), w.evidenced("docker-kept", layer, "layer one")}

			w.pushImage("docker-kept", tc.name, "v1", "layer two")
			w.sync()
			copies := []evidenceapi.Evidence{
				elsewhere(about[0], "docker-kept", retained+"/manifest.json"),
				elsewhere(about[1], "docker-kept", blobFile(retained, "layer one")),
			}
			for i, e := range copies {
				w.wantRecord(tc.name+", retained", e)
				w.shown(tc.name+", retained", "docker-kept", e.Subject.Path, e)
				// The tag keeps its own, for the push that brings the
				// image back.
				w.kept(tc.name+", the tag's own", about[i])
			}
			w.shown(tc.name+", the tag", "docker-kept", manifest)
		}
	})
}

// TestAccEvidenceDockerTagDeletedAfterOverwrite: evidence about a file an
// overwrite of the tag no longer wrote, another layer or the list a
// single image replaced, goes when the tag is deleted: no file and no
// record. A restore of the tag returns all of it, and a clean of the tag
// from the trash can leaves no entry and no content reference (#2782,
// LIFE-01c).
func TestAccEvidenceDockerTagDeletedAfterOverwrite(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.registry("docker-local", 1)
		deleteTag := func(name string) {
			t.Helper()
			w.act(http.MethodDelete, "/v2/docker-local/"+name+"/manifests/v1", "admin", http.StatusAccepted)
			w.sync()
		}
		gone := func(step string, trashed map[string]int, all ...evidenceapi.Evidence) {
			t.Helper()
			for _, e := range all {
				w.noEvidence(step, "docker-local", e.Subject.Path)
				w.noRecord(step, e.ID)
			}
			for subject, want := range trashed {
				if n := w.trashedEvidence("docker-local", subject); n != want {
					t.Errorf("%s: the trash can holds %d evidence files of %s, want %d", step, n, subject, want)
				}
			}
		}

		// Another layer set.
		const manifest = "layers/v1/manifest.json"
		layer := blobFile("layers/v1", "layer one")
		first := w.pushImage("docker-local", "layers", "v1", "layer one")
		old := []evidenceapi.Evidence{w.evidenced("docker-local", manifest, first), w.evidenced("docker-local", layer, "layer one")}
		second := w.pushImage("docker-local", "layers", "v1", "layer two")
		current := w.evidenced("docker-local", manifest, second)
		all := append(old, current)

		deleteTag("layers")
		gone("tag deleted", map[string]int{manifest: 2, layer: 1}, all...)

		w.restore("docker-local/layers/v1", "")
		w.sync()
		for _, e := range all {
			w.kept("tag restored", e)
		}
		w.shown("tag restored", "docker-local", manifest, current)

		deleteTag("layers")
		w.act(http.MethodDelete, "/artifactory/api/trash/clean/docker-local/layers/v1", "admin", http.StatusNoContent)
		gone("tag cleaned", map[string]int{manifest: 0, layer: 0}, all...)
		for _, e := range all {
			if n := w.refs(e.SHA256); n != 0 {
				t.Errorf("the cleaned document %s still holds %d references", e.Path, n)
			}
		}
		for _, p := range w.trashed("docker-local") {
			if strings.HasPrefix(p, ".evidence/") {
				t.Errorf("the trash can still holds %s", p)
			}
		}

		// A multi-platform image replaced by a single one.
		const list = "multi/v1/list.manifest.json"
		platforms := []string{imageOf("layer amd64"), imageOf("layer arm64")}
		for i, layer := range []string{"layer amd64", "layer arm64"} {
			w.push("docker-local", "multi", "sha256:"+sha256Hex(platforms[i]), layout.MediaTypeOCIManifest, platforms[i], support.RegistryConfig, layer)
		}
		index := indexOf(platforms...)
		w.push("docker-local", "multi", "v1", layout.MediaTypeOCIIndex, index)
		listed := w.evidenced("docker-local", list, index)
		w.pushImage("docker-local", "multi", "v1", "layer one")
		w.sync()
		w.kept("list replaced", listed)
		if slices.Contains(w.tree("docker-local"), list+" "+sha256Hex(index)) {
			t.Fatal("the tag still holds the list")
		}

		deleteTag("multi")
		gone("list's tag deleted", map[string]int{list: 1}, listed)
		w.act(http.MethodDelete, "/artifactory/api/trash/clean/docker-local/multi/v1", "admin", http.StatusNoContent)
		gone("list's tag cleaned", map[string]int{list: 0}, listed)
		if n := w.refs(listed.SHA256); n != 0 {
			t.Errorf("the cleaned document about the list still holds %d references", n)
		}
	})
}

// TestAccEvidenceDockerTagPrefix: deleting the tag 1 of an image takes
// the evidence about paths below its folder alone. The tag 10, whose
// folder's path only starts alike, keeps the evidence about its manifest
// and about a layer an overwrite left without a file (#2782, LIFE-01c).
func TestAccEvidenceDockerTagPrefix(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.registry("docker-local", 1)
		held := map[string][]evidenceapi.Evidence{}
		for _, tag := range []string{"1", "10"} {
			folder := "app/" + tag
			first := w.pushImage("docker-local", "app", tag, "layer one")
			old := []evidenceapi.Evidence{
				w.evidenced("docker-local", folder+"/manifest.json", first),
				w.evidenced("docker-local", blobFile(folder, "layer one"), "layer one"),
			}
			second := w.pushImage("docker-local", "app", tag, "layer two")
			held[tag] = append(old, w.evidenced("docker-local", folder+"/manifest.json", second))
		}

		w.act(http.MethodDelete, "/v2/docker-local/app/manifests/1", "admin", http.StatusAccepted)
		w.sync()
		for _, e := range held["1"] {
			w.noEvidence("tag 1 deleted", "docker-local", e.Subject.Path)
			w.noRecord("tag 1 deleted", e.ID)
		}
		for _, e := range held["10"] {
			w.kept("tag 1 deleted", e)
		}
		w.shown("tag 1 deleted", "docker-local", "app/10/manifest.json", held["10"][2])
	})
}
