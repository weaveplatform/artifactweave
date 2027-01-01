package releases_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	evidencelifecycle "github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const signingHeader = "X-JFrog-Signing-Key-Name"

// promotionFile is the path of the evidence of the promotion of k created
// at millis.
func (w *world) promotionFile(k model.VersionKey, millis int64) string {
	w.t.Helper()
	return register.Folder(k.ManifestPath(), w.digest(k)) + "/promotion-" + at(millis) + ".json"
}

// wantEvidence fails unless the evidence of k, by its files, its records
// and a read of its subject, is that of the promotions created at millis.
func (w *world) wantEvidence(step string, k model.VersionKey, millis ...int64) {
	w.t.Helper()
	files, names := []string{}, []string{}
	for _, created := range millis {
		files = append(files, w.promotionFile(k, created))
		names = append(names, "promotion-"+at(created)+".json")
	}
	slices.Sort(files)
	slices.Sort(names)
	if got := w.evidenceFiles(k); !slices.Equal(got, files) {
		w.t.Fatalf("%s: the evidence files are %q, want %q", step, got, files)
	}
	recorded := []string{}
	for _, e := range w.evidenceRecords(k.Repository, k.ManifestPath()) {
		recorded = append(recorded, e.Name)
	}
	slices.Sort(recorded)
	if !slices.Equal(recorded, names) {
		w.t.Fatalf("%s: the evidence records are %q, want %q", step, recorded, names)
	}
	listed := column(w.evidenceAt(step, "admin", onVersion(k)), "name")
	slices.Sort(listed)
	if !slices.Equal(listed, names) {
		w.t.Fatalf("%s: the version's evidence lists %q, want %q", step, listed, names)
	}
}

// TestAccPromotionEvidenceRecord: a promotion that completes leaves one
// evidence, at the path its creation time gives, whose record has every
// captured member, whose statement has the captured predicate, and whose
// envelope verifies against the public key of the pair that signed it: the
// default GPG pair and an RSA pair. A created version, a draft, and a
// promotion that fails or is still running leave none.
func TestAccPromotionEvidenceRecord(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w, items := faulty(t, st)
		w.pair("release-rsa")
		w.put("libs-local/app/a.txt", "a")
		for _, c := range []struct {
			pair    string
			headers []string
		}{
			{model.DefaultKeyName, nil},
			{"release-rsa", []string{signingHeader, "release-rsa"}},
		} {
			k := w.version("app", c.pair, "libs-local/app/a.txt")
			w.wantEvidence(c.pair+": a created version", k)
			_, dev := w.promotion("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV","excluded_repository_keys":["dev-two"]}`, c.headers...),
				http.StatusCreated)
			prod := w.promoted("to PROD, a move", w.promote("admin", k, "async=false&operation=move", `{"stage":"PROD"}`, c.headers...),
				http.StatusCreated, k, "PROD", "DEV", "prod-local")
			w.wantEvidence(c.pair+": after two promotions", k, dev, prod)

			for _, p := range []struct {
				millis                     int64
				stage, operation           string
				includedKeys, excludedKeys []any
			}{
				{dev, "DEV", "COPY", texts("dev-local"), texts("dev-two")},
				{prod, "PROD", "MOVE", texts("prod-local"), texts()},
			} {
				w.wantPromotionEvidence(k, c.pair, p.millis, p.stage, map[string]any{
					"timestamp": time.UnixMilli(p.millis).UTC().Format(wireTime), "createdBy": "admin",
					"serviceId": instanceID, "baseUrl": platformURL, "operationType": p.operation,
					"target": map[string]any{
						"environment": p.stage, "includedRepositoryKeys": p.includedKeys,
						"excludedRepositoryKeys": p.excludedKeys, "pathMappings": []any{},
					},
					"mutable": false,
				})
			}
		}

		// One that fails at once, one whose work fails and one that runs.
		k := w.version("bad", "1.0.0", "libs-local/app/a.txt")
		w.put("dev-two/app/a.txt", "other")
		w.must(w.promote("admin", k, "async=false", `{"stage":"DEV","overwrite_strategy":"disabled"}`), http.StatusConflict)
		w.wantEvidence("a promotion refused for its target", k)
		away := func(err error) {
			items.arm(func(p artifactsapi.BundlePut) error {
				if p.Repository == "qa-local" {
					return err
				}
				return nil
			})
		}
		away(artifactsapi.ErrNoContent)
		w.must(w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusConflict)
		if got := w.statuses(k); !slices.Equal(got, []string{"FAILED", "FAILED"}) {
			t.Fatalf("the promotions are %q, want two that failed", got)
		}
		w.wantEvidence("a promotion whose work failed", k)
		// A promotion that waits leaves its work item behind, which ends
		// without effect; the run below is the next promotion's alone.
		w.drainPromotions()
		away(errors.New("the store is away"))
		w.promoted("the promotion that runs", w.promote("admin", k, "", `{"stage":"QA"}`), http.StatusOK, k, "QA", "", "qa-local")
		if n, err := w.queue.RunDue(t.Context(), lifecycle.PromoteKind); err != nil || n != 1 {
			t.Fatalf("the run: %d, %v", n, err)
		}
		w.wantEvidence("a promotion that has not ended", k)
	})
}

// wantPromotionEvidence fails unless the evidence of the promotion of k to
// stage created at millis reads as captured and its envelope, signed by
// pair, states predicate.
func (w *world) wantPromotionEvidence(k model.VersionKey, pair string, millis int64, stage string, predicate map[string]any) {
	w.t.Helper()
	ctx, path := w.t.Context(), w.promotionFile(k, millis)
	step := "the evidence " + path
	content := w.evidenceFile(k.Repository, path)
	created := time.UnixMilli(millis).UTC()
	id := register.ID(k.Repository, path)
	got := w.object(step, w.get("admin", evidenceBase+"/evidence-by-id/"+id))
	recorded, err := time.Parse(time.RFC3339, got["created_at"].(string))
	if err != nil || !recorded.Truncate(time.Millisecond).Equal(created) {
		w.t.Fatalf("%s: created_at %v, want %v", step, got["created_at"], created)
	}
	delete(got, "created_at")
	want := map[string]any{
		"id": id, "name": "promotion-" + at(millis) + ".json", "uri": k.Repository + "/" + path, "sha256": sum(content),
		"repository": k.Repository, "path": k.ManifestPath(), "subject": map[string]any{"name": k.Name, "version": k.Version},
		"predicate_type": "https://jfrog.com/evidence/promotion/v1", "predicate_slug": "promotion", "predicate_category": "Workflow",
		"provider_id": "jfrog", "stage": stage, "created_by": "admin", "attachments": []any{},
		"signing_key": map[string]any{"alias": pair}, "system_evidence": false, "verified": false,
	}
	if !reflect.DeepEqual(got, want) {
		w.t.Fatalf("%s: the record is\n%v, want\n%v", step, got, want)
	}

	stored, err := w.access.Keys.Keypair(ctx, pair)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, _, err := w.access.TrustedKeys.Ensure(ctx, stored.Name, stored.PublicKey); err != nil {
		w.t.Fatal(err)
	}
	name, payload, err := bundlev2.Verify(ctx, []byte(content), w.access.TrustedKeys)
	if err != nil || name != pair {
		w.t.Fatalf("%s: signed by %q, %v; want the pair %q", step, name, err, pair)
	}
	var statement map[string]any
	if err := json.Unmarshal(payload, &statement); err != nil {
		w.t.Fatal(err)
	}
	if want := map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"subject":       []any{map[string]any{"digest": map[string]any{"sha256": w.digest(k)}}},
		"predicateType": "https://jfrog.com/evidence/promotion/v1", "predicate": predicate,
		"createdAt": created.Format(wireTime), "createdBy": "admin", "stage": stage,
	}; !reflect.DeepEqual(statement, want) {
		w.t.Fatalf("%s: the statement is\n%v, want\n%v", step, statement, want)
	}
}

// TestAccPromotionEvidenceSigningKey: the pair the signing header of the
// promotion names signs its evidence, whatever pair signed the version,
// and the default pair does without the header. A pair deleted between the
// request and the work is replaced by the default pair.
func TestAccPromotionEvidenceSigningKey(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.pair("bundle-key")
		w.pair("promotion-key")
		w.pair("lost-key")
		w.put("libs-local/app/a.txt", "a")
		k := global("app", "1.0.0")
		w.created("the create", w.create("admin", "async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...),
			signingHeader, "bundle-key"), http.StatusCreated, k)
		signers := func(step string, want ...string) {
			t.Helper()
			got := []string{}
			for _, e := range w.evidenceAt(step, "admin", onVersion(k)) {
				key, _ := e["signing_key"].(map[string]any)
				alias, _ := key["alias"].(string)
				got = append(got, alias)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%s: signed by %q, want %q, the newest first", step, got, want)
			}
		}
		w.must(w.promote("admin", k, "async=false", `{"stage":"DEV"}`, signingHeader, "promotion-key"), http.StatusCreated)
		signers("with the header", "promotion-key")
		if got := w.keyPairs(); slices.Contains(got, model.DefaultKeyName) {
			t.Fatalf("a promotion with a pair of its own made the default one: %q", got)
		}
		w.must(w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated)
		signers("without the header", model.DefaultKeyName, "promotion-key")

		w.must(w.promote("admin", k, "", `{"stage":"PROD"}`, signingHeader, "lost-key"), http.StatusOK)
		w.must(w.send(http.MethodDelete, "/artifactory/api/security/keypair/lost-key", "admin", ""), http.StatusOK)
		w.drainPromotions()
		signers("with a pair that is gone", model.DefaultKeyName, model.DefaultKeyName, "promotion-key")
		if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED", "COMPLETED", "COMPLETED"}) {
			t.Fatalf("the promotions are %q", got)
		}
	})
}

// TestAccPromotionEvidenceRemovedWithPromotion: deleting a promotion and
// rolling one back remove its evidence, its file and its record, also when
// it was revoked, and leave that of the version's other promotions, of
// another version and what a client attached. A move keeps the evidence of
// the promotion it took the files of.
func TestAccPromotionEvidenceRemovedWithPromotion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k, other := w.version("app", "1.0.0", "libs-local/app/a.txt"), w.version("web", "1.0.0", "libs-local/app/a.txt")
		promote := func(k model.VersionKey, query, stage, source string, included ...string) int64 {
			t.Helper()
			return w.promoted(k.Name+" to "+stage, w.promote("admin", k, "async=false"+query, `{"stage":"`+stage+`"}`), http.StatusCreated,
				k, stage, source, included...)
		}
		dev := promote(k, "", "DEV", "", "dev-local", "dev-two")
		qa := promote(k, "", "QA", "DEV", "qa-local")
		prod := promote(k, "&operation=move", "PROD", "QA", "prod-local")
		kept := promote(other, "", "DEV", "", "dev-local", "dev-two")
		w.wantEvidence("after the promotions", k, dev, qa, prod)

		w.rolledBack("the rollback", w.rollback("admin", k, "from_stage=PROD&async=false", ""), http.StatusCreated, k, "PROD", "QA")
		w.wantEvidence("after the rollback", k, dev, qa)
		id := register.ID(storing, w.promotionFile(k, dev))
		w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/"+storing+"/"+k.ManifestPath()+"/promotion-"+at(dev)+".json", "admin", ""),
			http.StatusNoContent)
		w.must(w.get("admin", evidenceBase+"/evidence-by-id/"+id+"?include_revoked=true"), http.StatusOK)
		w.must(w.deletePromotion("admin", k, at(dev), "async=false"), http.StatusNoContent)
		w.must(w.get("admin", evidenceBase+"/evidence-by-id/"+id+"?include_revoked=true"), http.StatusNotFound)
		w.wantEvidence("after the delete", k, qa)
		w.wantEvidence("the other version", other, kept)

		client := w.decoded("a client's", w.send(http.MethodPost, onVersion(k), "admin", sign(approval(w.digest(k), ""))), http.StatusCreated)
		w.must(w.deletePromotion("admin", k, at(qa), "async=false"), http.StatusNoContent)
		if got := column(w.evidenceAt("the last delete", "admin", onVersion(k)), "name"); !slices.Equal(got, []string{client["name"].(string)}) {
			t.Fatalf("after the last delete the evidence is %q, want the client's alone", got)
		}
	})
}

// TestAccReleaseBundleEvidenceRemovedWithVersion: the delete of a version,
// waited for or not, removes all evidence about it at once: a promotion's,
// a client's and a revoked one. None is found by id, in a search or by
// subject, another version's stays, and the restored version has none.
func TestAccReleaseBundleEvidenceRemovedWithVersion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		other := w.version("web", "1.0.0", "libs-local/app/a.txt")
		kept := w.promoted("web to DEV", w.promote("admin", other, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			other, "DEV", "", "dev-local", "dev-two")
		for version, query := range map[string]string{"1.0.0": "async=false", "2.0.0": ""} {
			k := global("app", version)
			created := w.created("the create", w.create("admin", "async=false", fromArtifacts("app", version, named("libs-local/app/a.txt")...)),
				http.StatusCreated, k)
			w.must(w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated)
			post := func(extra string) map[string]any {
				return w.decoded("a client's", w.send(http.MethodPost, onVersion(k), "admin", sign(approval(w.digest(k), extra))), http.StatusCreated)
			}
			post("")
			revoked, _ := post(`,"stage":"other"`)["name"].(string)
			w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/"+storing+"/"+k.ManifestPath()+"/"+revoked, "admin", ""), http.StatusNoContent)
			records := w.evidenceRecords(storing, k.ManifestPath())
			if len(records) != 3 {
				t.Fatalf("%d records before the delete, want 3", len(records))
			}

			rec := w.del("admin", k, query)
			if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
				t.Fatalf("the delete answered %d %s", rec.Code, rec.Body)
			}
			w.runDeletes()
			w.gone("the delete", k)
			for _, e := range records {
				w.must(w.get("admin", evidenceBase+"/evidence-by-id/"+e.ID+"?include_revoked=true"), http.StatusNotFound)
			}
			if got := w.evidenceRecords(storing, k.ManifestPath()); len(got) != 0 {
				t.Fatalf("the delete left the records %+v", got)
			}
			if got := w.evidenceFiles(k); len(got) != 0 {
				t.Fatalf("the delete left the files %q", got)
			}
			search := evidenceBase + "/evidence-search?repository_key=" + storing + "&include_revoked=true"
			if got := column(w.evidenceAt("the search", "admin", search), "path"); !slices.Equal(got, []string{other.ManifestPath()}) {
				t.Fatalf("after the delete a search finds evidence about %q", got)
			}
			w.wantEvidence("the other version", other, kept)

			w.restored("the restore", w.restore("admin", k), k, created)
			w.wantEvidence("the restored version", k)
		}
	})
}

// reconciled runs the evidence module's index over the file at path of
// repository, as the events of the file do.
func (w *world) reconciled(repository, path string) {
	w.t.Helper()
	r := evidencelifecycle.Reconciler{Store: w.evidenceStore(), Files: w.artifacts.EvidenceFiles}
	if err := r.Reconcile(w.t.Context(), repository, path); err != nil {
		w.t.Fatal(err)
	}
}

// TestAccGeneratedEvidenceIsNotRejudged: the evidence of a promotion stays
// not verified after the key that signed it is a trusted key, after its
// file's events are handled again, after its record is made anew from its
// file, and after it was revoked and posted again. The same envelope from
// a client, and a client's evidence that names the provider jfrog, are
// judged as any other.
func TestAccGeneratedEvidenceIsNotRejudged(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		millis := w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		path := w.promotionFile(k, millis)
		id := register.ID(storing, path)
		pair, err := w.access.Keys.Keypair(t.Context(), model.DefaultKeyName)
		if err != nil {
			t.Fatal(err)
		}
		w.trust(pair.Name, pair.PublicKey)

		stored := w.evidenceRecords(storing, k.ManifestPath())
		if len(stored) != 1 || !stored[0].Generated || stored[0].Verdict.Verified() {
			t.Fatalf("the promotion's record is %+v", stored)
		}
		same := func(step string) {
			t.Helper()
			got := w.evidenceRecords(storing, k.ManifestPath())
			if len(got) != 1 || !got[0].CreatedAt.Equal(stored[0].CreatedAt) || !got[0].Verdict.DecidedAt.Equal(stored[0].Verdict.DecidedAt) {
				t.Fatalf("%s: the records are %+v, want %+v", step, got, stored)
			}
			// The times were compared as instants.
			got[0].CreatedAt, got[0].Verdict.DecidedAt = stored[0].CreatedAt, stored[0].Verdict.DecidedAt
			if len(got[0].Attachments) == 0 {
				got[0].Attachments = stored[0].Attachments
			}
			if !reflect.DeepEqual(got, stored) {
				t.Fatalf("%s: the records are %+v, want %+v", step, got, stored)
			}
			if doc := w.object(step, w.get("admin", evidenceBase+"/evidence-by-id/"+id)); doc["verified"] != false {
				t.Fatalf("%s: read by id verified is %v", step, doc["verified"])
			}
		}
		same("the key is trusted")
		w.reconciled(storing, path)
		same("the file's events again")
		if err := w.evidenceStore().EvidenceRecords().Delete(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		w.reconciled(storing, path)
		same("the record made anew")

		content := w.evidenceFile(storing, path)
		w.must(w.send(http.MethodDelete, evidenceBase+"/evidence/"+storing+"/"+k.ManifestPath()+"/promotion-"+at(millis)+".json", "admin", ""),
			http.StatusNoContent)
		w.must(w.send(http.MethodPost, onVersion(k), "admin", content), http.StatusCreated)
		same("revoked and posted again")
		w.reconciled(storing, path)
		same("the events of the reactivation")

		client := w.decoded("a client names the provider jfrog", w.send(http.MethodPost, onVersion(k)+"?providerId=jfrog", "admin",
			sign(approval(w.digest(k), ""))), http.StatusCreated)
		if client["provider_id"] != "jfrog" || client["verified"] != true {
			t.Fatalf("a client's evidence of the provider jfrog is %v", client)
		}
	})
}

// TestAccGeneratedFlagIsNotClientSettable: no request makes a record the
// server's own. Members of that name in the envelope and the statement are
// not read, and the files below .evidence/ and their properties, which
// carry the flag, are not a client's to write, in the storing repository or
// in another.
func TestAccGeneratedFlagIsNotClientSettable(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		sign := w.signer()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		flagged := func(digest string) string {
			body := sign(approval(digest, `,"generated":true`))
			return member(body, "generated", "true")
		}
		for p, digest := range map[string]string{storing + "/" + k.ManifestPath(): w.digest(k), "libs-local/app/a.txt": sum("a")} {
			rec := w.decoded("create on "+p, w.send(http.MethodPost, subjectRoute+p+"?providerId=jfrog&generated=true", "admin", flagged(digest)),
				http.StatusCreated)
			repository, path, _ := strings.Cut(p, "/")
			records := w.evidenceRecords(repository, path)
			if len(records) != 1 || records[0].Generated || rec["verified"] != true {
				t.Fatalf("%s: the record is %+v, answered %v; want one a client made, judged", p, records, rec)
			}
			e := records[0]
			forged := e
			forged.Generated = true
			value := facts.Of(forged)[facts.Record][0]
			tree := w.tree(repository)
			for step, req := range map[string][2]string{
				"a deploy over the document":        {http.MethodPut, "/artifactory/" + repository + "/" + e.Path},
				"a deploy beside it":                {http.MethodPut, "/artifactory/" + repository + "/" + register.Folder(path, digest) + "/promotion-1.json"},
				"a property of the document":        {http.MethodPut, "/artifactory/api/storage/" + repository + "/" + e.Path + "?properties=" + facts.Record + "=x"},
				"the removal of a document's facts": {http.MethodDelete, "/artifactory/api/storage/" + repository + "/" + e.Path + "?properties=" + facts.Record},
			} {
				answer := w.send(req[0], req[1], "admin", "")
				if answer.Code != http.StatusForbidden && answer.Code != http.StatusBadRequest {
					t.Errorf("%s in %s answered %d %s, want a refusal", step, repository, answer.Code, answer.Body)
				}
			}
			// The whole fact, as a client would have to write it.
			body, err := json.Marshal(map[string]any{"props": map[string]string{facts.Record: value}})
			if err != nil {
				t.Fatal(err)
			}
			if answer := w.send(http.MethodPatch, "/artifactory/api/metadata/"+repository+"/"+e.Path, "admin", string(body)); answer.Code < 400 {
				t.Errorf("a metadata update in %s answered %d %s, want a refusal", repository, answer.Code, answer.Body)
			}
			if got := w.tree(repository); !slices.Equal(got, tree) {
				t.Errorf("%s holds %q after the refusals, want %q", repository, got, tree)
			}
			w.reconciled(repository, e.Path)
			if got := w.evidenceRecords(repository, path); len(got) != 1 || got[0].Generated || !got[0].Verdict.Verified() {
				t.Errorf("%s: after the refusals the records are %+v", repository, got)
			}
		}
	})
}

// TestAccPromotionLifecycleAgrees: a version promoted through each stage of
// the lifecycle, rolled back once and deleted has after each step the
// files of the stages, the promotions, its current stage and its evidence
// that belong together.
func TestAccPromotionLifecycleAgrees(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		type state struct {
			at          map[string]bool // the repositories that hold the file
			statuses    []string        // the promotions, newest first
			stage, rel  string
			withCreated []int64
		}
		agree := func(step string, want state) {
			t.Helper()
			for _, repository := range []string{"dev-local", "dev-two", "qa-local", "prod-local"} {
				content := ""
				if want.at[repository] {
					content = "a"
				}
				w.wantFile(step, repository+"/app/a.txt", content)
			}
			if got := w.statuses(k); !slices.Equal(got, want.statuses) {
				t.Fatalf("%s: the promotions are %q, want %q", step, got, want.statuses)
			}
			if stage, rel := w.current(k); stage != want.stage || rel != want.rel {
				t.Fatalf("%s: the version is at %q, %s; want %q, %s", step, stage, rel, want.stage, want.rel)
			}
			w.wantEvidence(step, k, want.withCreated...)
		}
		const done = "COMPLETED"
		agree("created", state{statuses: []string{}, rel: "PRE_RELEASE"})
		dev := w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "dev-local", "dev-two")
		agree("at DEV", state{
			at: map[string]bool{"dev-local": true, "dev-two": true}, statuses: []string{done},
			stage: "DEV", rel: "PRE_RELEASE", withCreated: []int64{dev},
		})
		qa := w.promoted("to QA", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated, k, "QA", "DEV", "qa-local")
		agree("at QA", state{
			at: map[string]bool{"dev-local": true, "dev-two": true, "qa-local": true}, statuses: []string{done, done},
			stage: "QA", rel: "PRE_RELEASE", withCreated: []int64{dev, qa},
		})
		prod := w.promoted("to PROD", w.promote("admin", k, "async=false", `{"stage":"PROD"}`), http.StatusCreated, k, "PROD", "QA", "prod-local")
		agree("at PROD", state{
			at:       map[string]bool{"dev-local": true, "dev-two": true, "qa-local": true, "prod-local": true},
			statuses: []string{done, done, done}, stage: "PROD", rel: "RELEASED", withCreated: []int64{dev, qa, prod},
		})
		w.rolledBack("the rollback", w.rollback("admin", k, "from_stage=PROD&async=false", ""), http.StatusCreated, k, "PROD", "QA")
		agree("rolled back", state{
			at: map[string]bool{"dev-local": true, "dev-two": true, "qa-local": true}, statuses: []string{done, done},
			stage: "QA", rel: "PRE_RELEASE", withCreated: []int64{dev, qa},
		})

		w.bodiless("the delete", w.del("admin", k, "async=false"), http.StatusNoContent)
		w.gone("deleted", k)
		for _, repository := range []string{"dev-local", "dev-two", "qa-local", "prod-local"} {
			w.wantTree("deleted", repository)
		}
		if got := w.promotionsStored(k); got != 0 {
			t.Fatalf("%d promotions are left of the deleted version", got)
		}
		if records, files := w.evidenceRecords(storing, k.ManifestPath()), w.evidenceFiles(k); len(records) != 0 || len(files) != 0 {
			t.Fatalf("the deleted version left the evidence %+v, %q", records, files)
		}
	})
}

// failingRecorder is an evidence recorder that cannot store evidence.
type failingRecorder struct {
	evidenceapi.Recorder
	err error
}

func (r failingRecorder) Record(context.Context, evidenceapi.Generated) (evidenceapi.Evidence, error) {
	return evidenceapi.Evidence{}, r.err
}

// TestAccPromotionEvidenceFailure: evidence that cannot be stored is a
// failure of the promotion's last step. One that a retry may clear leaves
// the promotion running, its files not yet recorded as placed, and the next
// run completes it with its evidence; one that it will not fails the
// promotion and takes its files back.
func TestAccPromotionEvidenceFailure(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		working := service.Recorder{Store: w.evidenceStore(), Files: w.artifacts.EvidenceFiles}
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")

		w.module.RegisterRecorder(failingRecorder{working, errors.New("the evidence store is away")})
		qa := w.promoted("the promotion", w.promote("admin", k, "", `{"stage":"QA"}`), http.StatusOK, k, "QA", "", "qa-local")
		if n, err := w.queue.RunDue(t.Context(), lifecycle.PromoteKind); err != nil || n != 1 {
			t.Fatalf("the run: %d, %v", n, err)
		}
		w.wantPromotion("after the failed run", k, qa, "STARTED")
		w.wantTree("after the failed run", "qa-local")
		w.module.RegisterRecorder(working)
		if err := w.queue.EnqueueNow(t.Context(), lifecycle.PromoteKind, lifecycle.Key(k, time.UnixMilli(qa).UTC()), nil); err != nil {
			t.Fatal(err)
		}
		w.drainPromotions()
		w.wantPromotion("after the next run", k, qa, "COMPLETED")
		w.wantTree("after the next run", "qa-local", "app/a.txt", "a")
		w.wantEvidence("after the next run", k, qa)

		w.module.RegisterRecorder(failingRecorder{working, kernel.ErrInvalid})
		prod := w.promoted("the next promotion", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK, k, "PROD", "QA", "prod-local")
		w.drainPromotions()
		w.wantPromotion("after a refusal", k, prod, "FAILED")
		w.wantTree("after a refusal", "prod-local")
		w.wantEvidence("after a refusal", k, qa)
		if stage, _ := w.current(k); stage != "QA" {
			t.Fatalf("after a refusal the version is at %q", stage)
		}
	})
}

// withoutRecorder serves the world again from a router that is given an
// evidence module, which reads what is stored, and so registers no
// recorder with the releases module.
func (w *world) withoutRecorder() {
	w.t.Helper()
	m, err := evidence.New(evidence.Deps{
		Store: w.evidenceStore(), Access: w.access, Repositories: w.artifacts.Repositories, Files: w.artifacts.EvidenceFiles,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	m.RegisterBundleVersions(w.module.BundleVersions())
	w.module.RegisterRecorder(nil)
	w.h = harness.Router(harness.Config{Store: w.store, Blobs: w.blobs, Auth: w.auth, Releases: w.module, Evidence: m})
}

// TestAccPromotionWithoutEvidence: a server without the evidence module
// completes a promotion, deletes it and deletes the version, and keeps no
// evidence.
func TestAccPromotionWithoutEvidence(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.withoutRecorder()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		dev := w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "dev-local", "dev-two")
		w.wantPromotion("the promotion", k, dev, "COMPLETED")
		w.wantEvidence("after the promotion", k)
		w.must(w.deletePromotion("admin", k, at(dev), "async=false"), http.StatusNoContent)
		w.bodiless("the delete", w.del("admin", k, "async=false"), http.StatusNoContent)
	})
}
