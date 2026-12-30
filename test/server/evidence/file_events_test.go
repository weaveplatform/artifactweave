package evidence_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// index is every stored record, in the order of their ids.
func (w *lifeWorld) index() []evidenceapi.Evidence {
	w.t.Helper()
	out := w.records()
	slices.SortFunc(out, func(a, b evidenceapi.Evidence) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// wantIndex fails unless the index holds want, record for record.
func (w *lifeWorld) wantIndex(step string, want []evidenceapi.Evidence) {
	w.t.Helper()
	got := w.index()
	if !slices.EqualFunc(got, want, sameRecord) {
		w.t.Errorf("%s: the index holds\n%+v\nwant\n%+v", step, got, want)
	}
}

// forget deletes the record with id from the index and leaves its file.
func (w *lifeWorld) forget(id string) {
	w.t.Helper()
	if err := w.evidenceStore().Delete(w.t.Context(), id); err != nil {
		w.t.Fatal(err)
	}
}

// TestAccEvidenceFileEvents: every change of an evidence file is
// published as evidence_file.changed and as nothing else, so no webhook
// or worker is told of one; a record rebuilt from its file equals the
// one the create stored, for an artifact, a package, a build and an
// entity; repeated and reordered events leave the index as it was; and a
// repository's deletion takes its records (#2780, LIFE-01; R14).
func TestAccEvidenceFileEvents(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newLifeWorld(t, st)
		w.put("libs-local/"+reportPath, reportContent)

		artifact := w.record(w.attached("alice", appPath, appContent))
		revokedID := w.about(appPath, appContent, `,"stage":"dev"`)
		w.revoke(revokedID)
		revoked := w.record(revokedID)
		document, digest := w.publish()
		payload := statementFor(digest, "")
		buildID, _ := w.created("admin", accessapi.BuildInfoRepository+"/"+document,
			envelopeOf(payload, "", w.sign(payload, "signer")))["id"].(string)
		build := w.record(buildID)
		if build.Subject.Type != evidenceapi.SubjectBuild || artifact.Subject.Type != evidenceapi.SubjectArtifact {
			t.Fatalf("the subjects are typed %s and %s", build.Subject.Type, artifact.Subject.Type)
		}
		// No route of this server types a subject as a package or an
		// entity yet, so those two are files written as such a create
		// would write them.
		w.put("libs-local/"+packagePath, packageContent)
		pkg := w.planted(evidenceapi.Subject{
			Type: evidenceapi.SubjectPackage, Repository: "libs-local", Path: packagePath, SHA256: sha256Hex(packageContent),
			Name: "p23pkg", Version: "1.0.0",
		}, "provenance-1-0b0b0b0b.json", "evidence about the package")
		entityPath := register.EntityPath("service", "checkout")
		w.put("libs-local/"+entityPath, "checkout")
		entity := w.planted(evidenceapi.Subject{
			Type: evidenceapi.SubjectEntity, Repository: "libs-local", Path: entityPath, SHA256: sha256Hex("checkout"),
			EntityType: "service", EntityID: "checkout",
		}, "approval-1-0c0c0c0c.json", "evidence about the service")
		w.announce("libs-local", pkg.Path)
		w.announce("libs-local", entity.Path)
		w.sync()
		w.wantRecord("a package's file", pkg)
		w.wantRecord("an entity's file", entity)
		all := []evidenceapi.Evidence{artifact, revoked, build, pkg, entity}
		slices.SortFunc(all, func(a, b evidenceapi.Evidence) int { return strings.Compare(a.ID, b.ID) })
		w.wantIndex("before any event is repeated", all)

		// Rebuilt from the file alone.
		for _, e := range all {
			w.forget(e.ID)
		}
		if got := w.index(); len(got) != 0 {
			t.Fatalf("the emptied index holds %d records", len(got))
		}
		for _, e := range all {
			w.announce(e.Subject.Repository, e.Path)
		}
		w.sync()
		w.wantIndex("rebuilt from the files", all)

		// Repeated, reordered, and about paths that are no document: an
		// attachment, a folder, and a file that is not there.
		for _, e := range slices.Backward(all) {
			w.announce(e.Subject.Repository, e.Path)
			w.announce(e.Subject.Repository, e.Path)
		}
		w.announce("libs-local", artifact.Attachments[0].Path)
		w.announce("libs-local", register.Folder(appPath, sha256Hex(appContent)))
		w.announce("libs-local", register.Folder(appPath, sha256Hex(appContent))+"/absent.json")
		w.announce("no-such-local", artifact.Path)
		w.sync()
		w.wantIndex("after repeated and reordered events", all)

		// The events of a move, heard again the other way round: the
		// file's state decides, not the order.
		w.transfer("move", "libs-local/"+packagePath, "other-local/"+packagePath, "admin")
		w.sync()
		movedPkg := elsewhere(pkg, "other-local", packagePath)
		w.wantRecord("a package moved", movedPkg)
		w.noRecord("a package moved", pkg.ID)
		w.announce("other-local", movedPkg.Path)
		w.announce("libs-local", pkg.Path)
		w.announce("libs-local", pkg.Path)
		w.announce("other-local", movedPkg.Path)
		w.sync()
		w.wantRecord("a move's events repeated", movedPkg)
		w.noRecord("a move's events repeated", pkg.ID)

		// The other changes, for their events.
		w.transfer("copy", "libs-local/"+appPath, "other-local/copied/app.jar", "admin")
		w.put("libs-local/"+appPath, "the next build")
		w.remove("libs-local/"+appPath, "admin")
		w.restore("libs-local/"+appPath, "")
		w.remove("libs-local/"+appPath, "admin")
		w.act(http.MethodDelete, "/artifactory/api/trash/clean/libs-local/"+appPath, "admin", http.StatusNoContent)
		w.sync()
		w.noRecord("cleaned from the trash can", artifact.ID)
		w.noRecord("cleaned from the trash can", revoked.ID)
		copied := elsewhere(artifact, "other-local", "copied/app.jar")
		w.wantRecord("the copy", copied)

		// A repository's deletion takes the records of its evidence.
		w.act(http.MethodDelete, "/artifactory/api/repositories/other-local", "admin", http.StatusOK)
		w.sync()
		for _, e := range w.records() {
			if e.Subject.Repository == "other-local" {
				t.Errorf("the deleted repository keeps the record of %s", e.Path)
			}
		}
		w.wantRecord("in another repository", build)
		w.wantRecord("in another repository", entity)

		// What was published.
		changed := map[string]int{}
		for _, ev := range w.published() {
			if ev.Topic != artifactsapi.EvidenceFileChanged {
				if strings.Contains(string(ev.Payload), artifactsapi.EvidenceFolder) || strings.Contains(ev.Key, artifactsapi.EvidenceFolder) {
					t.Errorf("the %s event %s names an evidence file: %s", ev.Topic, ev.Key, ev.Payload)
				}
				continue
			}
			var named artifactsapi.EvidenceFileEvent
			if err := json.Unmarshal(ev.Payload, &named); err != nil || named.Repository == "" ||
				!strings.HasPrefix(named.Path, artifactsapi.EvidenceFolder+"/") {
				t.Errorf("the evidence file event %s names %+v, %v", ev.Payload, named, err)
			}
			changed[named.Repository+":"+named.Path]++
		}
		// More events than this test announced itself: the operation's own.
		for step, want := range map[string]string{
			"a move, at the source": "libs-local:" + pkg.Path,
			"a move, at the target": "other-local:" + movedPkg.Path,
			"a copy":                "other-local:" + copied.Path,
			"a copied attachment":   "other-local:" + copied.Attachments[0].Path,
			"a delete":              "libs-local:" + artifact.Path,
		} {
			if changed[want] <= w.announced[want] {
				t.Errorf("%s published no evidence file event for %s", step, want)
			}
		}
	})
}
