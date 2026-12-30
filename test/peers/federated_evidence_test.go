package peers_test

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
	"github.com/weaveplatform/artifactweave/test/peers"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// evidenceForgery names an evidence file of a federated repository that a
// /forge control call applies again as another member's change would,
// with Verdict as its evidence.verdict. Again removes the file first, so
// the change arrives as a new file and not as one this member has judged.
type evidenceForgery struct {
	Repository, Path, Verdict string
	Again                     bool
}

// TestAccFederatedEvidenceInstance is the production runtime with a
// private loopback control endpoint that calls
// artifacts/api.FederatedItems as the federation stream does. The stream
// of an honest member never carries a verdict, so no route can send the
// change /forge applies.
func TestAccFederatedEvidenceInstance(t *testing.T) {
	peers.RunInstanceWith(t, func(ctx context.Context, cfg config.Config, log *slog.Logger, opts app.RuntimeOptions) error {
		rt, err := app.OpenRuntime(ctx, cfg, log, opts)
		if err != nil {
			return err
		}
		items := rt.Artifacts.API().FederatedItems
		r := chi.NewRouter()
		r.Post("/forge", func(w http.ResponseWriter, req *http.Request) {
			var f evidenceForgery
			if err := json.NewDecoder(req.Body).Decode(&f); err != nil {
				http.Error(w, "invalid forgery", http.StatusBadRequest)
				return
			}
			change, err := memberChange(req.Context(), items, f.Repository, f.Path)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			change.Properties[artifactsapi.EvidenceVerdictProperty] = []string{f.Verdict}
			if f.Again {
				err = items.Delete(req.Context(), f.Repository, f.Path, false, false)
			}
			if err == nil {
				err = items.Put(req.Context(), change)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		control := httptest.NewServer(r)
		defer control.Close()
		// The file evidenceControl reads; the calls use the loopback API.
		if err := os.WriteFile(filepath.Join(cfg.DataDir, "evidence-control-url"), []byte(control.URL), 0o600); err != nil {
			_ = rt.Close(context.WithoutCancel(ctx))
			return err
		}
		return app.RunRuntime(ctx, cfg, rt)
	})
}

// memberChange is the change this member would send for the file at path
// of repository: its state as a full synchronisation lists it.
func memberChange(ctx context.Context, items artifactsapi.FederatedItems, repository, path string) (artifactsapi.ItemChange, error) {
	after := ""
	for {
		page, err := items.List(ctx, repository, after, 500, true)
		if err != nil {
			return artifactsapi.ItemChange{}, err
		}
		if len(page) == 0 {
			return artifactsapi.ItemChange{}, fmt.Errorf("%s holds no %s", repository, path)
		}
		for _, c := range page {
			if c.Path == path && !c.Folder {
				if c.Properties == nil {
					c.Properties = map[string][]string{}
				}
				return c, nil
			}
		}
		after = page[len(page)-1].Path
	}
}

func TestAccFederatedEvidenceSQLite(t *testing.T) {
	t.Parallel()
	testFederatedEvidence(t, peers.SQLite)
}

func TestAccFederatedEvidencePostgres(t *testing.T) {
	t.Parallel()
	testFederatedEvidence(t, peers.Postgres)
}

const (
	evidenceSubjects = "/evidence/api/v1/subject/"
	evidenceEntities = "/evidence/api/v1/entity/"
	trustedKeysPath  = "/artifactory/api/security/keys/trusted"
	// unknownKey is the reason of a verdict on a member that does not
	// trust the key the document names.
	unknownKey = string(evidenceapi.ReasonUnknownKey)
)

// evidenceView is the part of a read's record the scenario compares.
type evidenceView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	URI        string    `json:"uri"`
	SHA256     string    `json:"sha256"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
	Verified   bool      `json:"verified"`
	Revoked    bool      `json:"revoked"`
	RevokedBy  string    `json:"revoked_by"`
	SigningKey struct {
		Alias string `json:"alias"`
	} `json:"signing_key"`
	Attachments []evidenceAttachment `json:"attachments"`
}

type evidenceAttachment struct {
	Name         string `json:"name"`
	SHA256       string `json:"sha256"`
	DownloadPath string `json:"download_path"`
}

// sameEvidence reports whether two members show one record: its id, name,
// place, bytes, creator, time, attachments and whether it is revoked.
// Verified is left out, because each member decides it. A store keeps
// microseconds, and the answer to a create has not been through one.
func sameEvidence(a, b evidenceView) bool {
	return a.ID == b.ID && a.Name == b.Name && a.URI == b.URI && a.SHA256 == b.SHA256 && a.CreatedBy == b.CreatedBy &&
		a.CreatedAt.Truncate(time.Microsecond).Equal(b.CreatedAt.Truncate(time.Microsecond)) &&
		a.Revoked == b.Revoked && slices.Equal(a.Attachments, b.Attachments)
}

// memberVerdict is the evidence.verdict property of a document on one
// member.
type memberVerdict struct {
	Signature string    `json:"signature"`
	KeyAlias  string    `json:"key_alias"`
	Reason    string    `json:"reason"`
	DecidedAt time.Time `json:"decided_at"`
}

// same compares two verdicts as a store returns them: to the microsecond.
func (v memberVerdict) same(o memberVerdict) bool {
	return v.Signature == o.Signature && v.KeyAlias == o.KeyAlias && v.Reason == o.Reason &&
		v.DecidedAt.Truncate(time.Microsecond).Equal(o.DecidedAt.Truncate(time.Microsecond))
}

func hexOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// evidenceFed is three members of the scenario's federated repositories
// and the keys its documents are signed with, by the alias a member that
// trusts one stores it under.
type evidenceFed struct {
	c       *peers.Cluster
	all     []*peers.Instance
	a, b, d *peers.Instance
	keys    map[string]ed25519.PrivateKey
}

// envelope is payload in a DSSE envelope signed by the key of alias, with
// extra top-level members appended.
func (w *evidenceFed) envelope(payload []byte, alias, extra string) string {
	sig := ed25519.Sign(w.keys[alias], attest.PAE(attest.PayloadType, payload))
	return `{"payload":"` + base64.StdEncoding.EncodeToString(payload) + `","payloadType":"` + attest.PayloadType +
		`","signatures":[{"keyid":"` + alias + `","sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]` + extra + `}`
}

// about is a document the key of alias signed about a file that holds
// content. The note tells one document from another.
func (w *evidenceFed) about(content, alias, note, extra string) string {
	payload := []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + hexOf(content) +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"note":"` + note + `"}}`)
	return w.envelope(payload, alias, extra)
}

// aboutEntity is a document the key of alias signed about a free entity.
func (w *evidenceFed) aboutEntity(entityType, id, alias string) string {
	payload := []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"` + entityType + `":"` + id +
		`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"note":"entity"}}`)
	return w.envelope(payload, alias, "")
}

// trust stores the key of alias as a trusted key of in, and returns the
// id it is removed by.
func (w *evidenceFed) trust(t *testing.T, in *peers.Instance, alias string) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(w.keys[alias].Public())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{
		"alias": alias, "key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	status, answer := in.Do(t, http.MethodPost, trustedKeysPath, string(body))
	var key struct {
		Kid string `json:"kid"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(answer), &key) != nil || key.Kid == "" {
		t.Fatalf("trust %s on %s: %d %s", alias, in.Name, status, answer)
	}
	return key.Kid
}

// attach posts body to target, a subject's or an entity's route, on in
// and returns the record of the 201.
func attach(t *testing.T, in *peers.Instance, target, body string) evidenceView {
	t.Helper()
	status, answer := in.Do(t, http.MethodPost, target, body)
	var e evidenceView
	if status != http.StatusCreated || json.Unmarshal([]byte(answer), &e) != nil || e.ID == "" || e.URI == "" {
		t.Fatalf("attach to %s on %s: %d %s", target, in.Name, status, answer)
	}
	return e
}

// evidenceAt is what a read of target answers on in, by id. A member that
// does not hold the subject yet answers no list, which is none.
func evidenceAt(t testing.TB, in *peers.Instance, target string) []evidenceView {
	t.Helper()
	status, body := in.Do(t, http.MethodGet, target, "")
	if status != http.StatusOK {
		return nil
	}
	var page struct {
		Evidence []evidenceView `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("GET %s on %s: %v: %s", target, in.Name, err, body)
	}
	slices.SortFunc(page.Evidence, func(x, y evidenceView) int { return cmp.Compare(x.ID, y.ID) })
	return page.Evidence
}

// awaitEvidence waits until a read of target on every instance of ins
// answers exactly the records want.
func awaitEvidence(t testing.TB, ins []*peers.Instance, target string, want ...evidenceView) {
	t.Helper()
	want = slices.Clone(want)
	slices.SortFunc(want, func(x, y evidenceView) int { return cmp.Compare(x.ID, y.ID) })
	for _, in := range ins {
		eventually(t, in, fmt.Sprintf("%d records at %s", len(want), target), func() (bool, string) {
			got := evidenceAt(t, in, target)
			return slices.EqualFunc(got, want, sameEvidence), fmt.Sprintf("%+v", got)
		})
	}
}

// awaitCopies waits until a read of target on every instance answers one
// record of the document e is, at another place: the same name, bytes,
// creator, time and attachments, under the id and the paths of that
// place. It returns the record of the first instance.
func (w *evidenceFed) awaitCopies(t *testing.T, target string, e evidenceView) evidenceView {
	t.Helper()
	var first evidenceView
	for i, in := range w.all {
		eventually(t, in, "a copy of "+e.Name+" at "+target, func() (bool, string) {
			got := evidenceAt(t, in, target)
			if len(got) != 1 {
				return false, fmt.Sprintf("%+v", got)
			}
			if i == 0 {
				first = got[0]
			}
			moved := e
			moved.ID, moved.URI, moved.Attachments = got[0].ID, got[0].URI, got[0].Attachments
			attached := slices.EqualFunc(got[0].Attachments, e.Attachments, func(x, y evidenceAttachment) bool {
				return x.Name == y.Name && x.SHA256 == y.SHA256 && x.DownloadPath != y.DownloadPath
			})
			return attached && sameEvidence(got[0], moved) && sameEvidence(got[0], first) && got[0].ID != e.ID, fmt.Sprintf("%+v", got)
		})
	}
	return first
}

// verdictOf is the verdict the document at uri carries on in.
func verdictOf(t *testing.T, in *peers.Instance, uri string) (memberVerdict, bool) {
	t.Helper()
	raw := properties(t, in, uri)[facts.Verdict]
	var v memberVerdict
	if len(raw) != 1 || json.Unmarshal([]byte(raw[0]), &v) != nil {
		return memberVerdict{}, false
	}
	return v, true
}

// awaitVerdict waits until in shows e at target with verified as given,
// by a verdict of its own: valid, or unchecked for a key it does not
// know. It returns that verdict.
func awaitVerdict(t *testing.T, in *peers.Instance, target string, e evidenceView, verified bool) memberVerdict {
	t.Helper()
	var v memberVerdict
	eventually(t, in, fmt.Sprintf("%s verified %t", e.URI, verified), func() (bool, string) {
		for _, got := range evidenceAt(t, in, target) {
			if got.ID != e.ID {
				continue
			}
			var ok bool
			v, ok = verdictOf(t, in, e.URI)
			reason := ""
			if !verified {
				reason = unknownKey
			}
			return ok && got.Verified == verified && v.Reason == reason &&
				(v.Signature == string(evidenceapi.SignatureValid)) == verified, fmt.Sprintf("%+v with %+v", got, v)
		}
		return false, "no such record"
	})
	return v
}

// verdicts waits for the verdict of e at target on each member, verified
// on those of trusting only, and returns them in the members' order.
func (w *evidenceFed) verdicts(t *testing.T, target string, e evidenceView, trusting ...*peers.Instance) []memberVerdict {
	t.Helper()
	out := make([]memberVerdict, 0, len(w.all))
	for _, in := range w.all {
		out = append(out, awaitVerdict(t, in, target, e, slices.Contains(trusting, in)))
	}
	return out
}

// imageManifest is an OCI image manifest of the shared config and one
// layer of the given content.
func imageManifest(layer string) string {
	return `{"schemaVersion":2,"mediaType":"` + layout.MediaTypeOCIManifest + `",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` +
		support.SHA256Digest(support.RegistryConfig) + `","size":` + strconv.Itoa(len(support.RegistryConfig)) + `},` +
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"` +
		support.SHA256Digest(layer) + `","size":` + strconv.Itoa(len(layer)) + `}]}`
}

// pushImage pushes, as a registry client does, the image of one layer to
// the tag v1 of name on in, and returns its manifest.
func pushImage(t *testing.T, in *peers.Instance, key, name, layer string) string {
	t.Helper()
	for _, blob := range []string{support.RegistryConfig, layer} {
		do(t, in, http.MethodPost, "/v2/"+key+"/"+name+"/blobs/uploads/?digest="+support.SHA256Digest(blob), blob, http.StatusCreated)
	}
	manifest := imageManifest(layer)
	if status, _, body := in.DoHeader(t, http.MethodPut, "/v2/"+key+"/"+name+"/manifests/v1", manifest,
		http.Header{"Content-Type": {layout.MediaTypeOCIManifest}}); status != http.StatusCreated {
		t.Fatalf("push %s/%s:v1 to %s: %d %s", key, name, in.Name, status, body)
	}
	return manifest
}

// taggedImage is the tag v1 of an image of a Docker repository, with the
// evidence about the manifest and the layer of the image first pushed.
type taggedImage struct {
	key, name       string
	manifest, layer string
	first           string
	about           [2]evidenceView
}

// tagged pushes the image of "layer one" to name of key on the first
// member, attaches evidence to its manifest and to its layer, and waits
// until every member shows both.
func (w *evidenceFed) tagged(t *testing.T, key, name string) taggedImage {
	t.Helper()
	g := taggedImage{
		key: key, name: name, manifest: key + "/" + name + "/v1/manifest.json",
		layer: key + "/" + name + "/v1/" + layout.BlobFile(hexOf("layer one")),
	}
	g.first = pushImage(t, w.a, key, name, "layer one")
	awaitFile(t, w.all, g.manifest, g.first)
	awaitFile(t, w.all, g.layer, "layer one")
	g.about[0] = attach(t, w.a, evidenceSubjects+g.manifest, w.about(g.first, "nobody", name+" manifest", ""))
	g.about[1] = attach(t, w.a, evidenceSubjects+g.layer, w.about("layer one", "nobody", name+" layer", ""))
	awaitEvidence(t, w.all, evidenceSubjects+g.manifest, g.about[0])
	awaitEvidence(t, w.all, evidenceSubjects+g.layer, g.about[1])
	return g
}

// overwritten waits until every member of ins holds the image of "layer
// two" at the tag, and fails unless each still stores the evidence about
// the image it replaced, and shows none of it.
func (w *evidenceFed) overwritten(t *testing.T, ins []*peers.Instance, g taggedImage) {
	t.Helper()
	awaitFile(t, ins, g.manifest, imageManifest("layer two"))
	awaitFile(t, ins, g.layer, "")
	for _, in := range ins {
		for _, e := range g.about {
			if _, ok := file(t, in, e.URI); !ok {
				t.Errorf("%s lost the evidence %s to a push over the tag", in.Name, e.URI)
			}
		}
		if got := evidenceAt(t, in, evidenceSubjects+g.manifest); len(got) != 0 {
			t.Errorf("%s shows the replaced image's evidence about the tag's manifest: %+v", in.Name, got)
		}
	}
}

// returned pushes the first image back on the first member and waits
// until every member shows its evidence again; the tag's deletion then
// takes the evidence from every member.
func (w *evidenceFed) returned(t *testing.T, g taggedImage) {
	t.Helper()
	pushImage(t, w.a, g.key, g.name, "layer one")
	awaitFile(t, w.all, g.manifest, g.first)
	awaitEvidence(t, w.all, evidenceSubjects+g.manifest, g.about[0])
	awaitEvidence(t, w.all, evidenceSubjects+g.layer, g.about[1])
	do(t, w.a, http.MethodDelete, "/v2/"+g.key+"/"+g.name+"/manifests/v1", "", http.StatusAccepted)
	awaitFile(t, w.all, g.manifest, "")
	for _, e := range g.about {
		awaitFile(t, w.all, e.URI, "")
	}
}

// migratedWith makes the local repository key of the first member, which
// already holds its files, a federated one with every member, and runs
// the full synchronisation that gives the others its content.
func (w *evidenceFed) migratedWith(t *testing.T, key string) {
	t.Helper()
	// As migrated does: the conversion is later than every file's write.
	time.Sleep(20 * time.Millisecond)
	do(t, w.a, http.MethodPost, "/artifactory/api/federation/migrate/"+key, "", http.StatusOK)
	do(t, w.a, http.MethodPost, "/artifactory/api/repositories/"+key, membersBody(w.all, key, nil), http.StatusOK)
	for _, in := range w.all {
		await(t, in, key, "every member", func(r federatedRepo) bool { return len(r.Members) == len(w.all) })
	}
	do(t, w.a, http.MethodPost, "/artifactory/api/federation/fullSync/"+key, "", http.StatusOK)
}

// settled waits until no member has a change of key left to send.
func (w *evidenceFed) settled(t *testing.T, key string) {
	t.Helper()
	for _, from := range w.all {
		for _, to := range w.all {
			if from == to {
				continue
			}
			peer := to.Identity(t).InstanceID
			eventually(t, from, "nothing left to send "+to.Name+" of "+key, func() (bool, string) {
				return from.StreamDispatchSettled(t, peer, "repo:"+key), "a dispatch is queued"
			})
		}
	}
}

// changes is how many changes of key each member has made, in the
// members' order: the last sequence number of its own stream.
func (w *evidenceFed) changes(t *testing.T, key string) []int64 {
	t.Helper()
	out := make([]int64, 0, len(w.all))
	for _, in := range w.all {
		out = append(out, in.StreamHead(t, "repo:"+key).LastSeq)
	}
	return out
}

// testFederatedEvidence federates repositories across three members, of
// which only the first trusts the key most documents are signed with
// (#2784, LIFE-02; P23 decisions 64 and 72, rulings R13 and R17).
//
// Evidence, with its attachment, created on one member is read on the
// others, by the change stream and by a full synchronisation, about a
// file and about a free entity. Each member decides for itself whether it
// is verified, keeps that verdict whatever its trust becomes, gives it to
// the copies another member makes, and ignores a verdict a change brings.
// A revocation and a reactivation show on every member, and a
// reactivation is judged by each member's trust of that moment. Copy,
// move, delete and restore leave the members with the same evidence. A
// push over a Docker tag takes no evidence from any member, by the stream
// and by the full synchronisation a member cut off past the retention
// window makes. And once the last change has arrived, no member sends
// another.
func testFederatedEvidence(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 3, Driver: driver, Retention: retention, InstanceTest: "TestAccFederatedEvidenceInstance",
	})
	w := &evidenceFed{c: c, all: c.Instances, a: c.Instances[0], b: c.Instances[1], d: c.Instances[2], keys: map[string]ed25519.PrivateKey{}}
	a, b, d, all := w.a, w.b, w.d, w.all
	for _, alias := range []string{"signer", "late", "nobody"} {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		w.keys[alias] = priv
	}
	pair(t, a, b)
	pair(t, a, d)
	pair(t, b, d)
	signerOnA := w.trust(t, a, "signer")
	federate(t, all, "ev-fed", "generic")

	const (
		report = "the scan report"
		one    = "ev-fed/app/one.bin"
		two    = "ev-fed/app/two.bin"
	)
	attachment := func(key string) string {
		return `,"attachments":[{"repository":"` + key + `","path":"reports/scan.pdf","sha256":"` + hexOf(report) + `"}]`
	}
	// Evidence about one.bin, created on the first member, and about
	// two.bin, created on the second; the subtests after "stream" use
	// them.
	var first, second evidenceView

	t.Run("stream", func(t *testing.T) {
		do(t, a, http.MethodPut, "/artifactory/"+one, "one", http.StatusCreated)
		do(t, a, http.MethodPut, "/artifactory/ev-fed/reports/scan.pdf", report, http.StatusCreated)
		body := w.about("one", "signer", "stream", attachment("ev-fed"))
		first = attach(t, a, evidenceSubjects+one, body)
		if !first.Verified || first.CreatedBy != peers.AdminUser || len(first.Attachments) != 1 || first.Attachments[0].SHA256 != hexOf(report) {
			t.Fatalf("the evidence created on %s: %+v", a.Name, first)
		}
		awaitFile(t, all, one, "one")
		awaitEvidence(t, all, evidenceSubjects+one, first)
		awaitFile(t, all, first.URI, body)
		awaitFile(t, all, first.Attachments[0].DownloadPath, report)
	})

	t.Run("full sync", func(t *testing.T) {
		const subject = "ev-mig/app/mig.bin"
		do(t, a, http.MethodPut, "/artifactory/api/repositories/ev-mig", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
		do(t, a, http.MethodPut, "/artifactory/"+subject, "migrated", http.StatusCreated)
		do(t, a, http.MethodPut, "/artifactory/ev-mig/reports/scan.pdf", report, http.StatusCreated)
		body := w.about("migrated", "signer", "full sync", attachment("ev-mig"))
		e := attach(t, a, evidenceSubjects+subject, body)
		w.migratedWith(t, "ev-mig")
		awaitFile(t, all, subject, "migrated")
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		awaitFile(t, all, e.URI, body)
		awaitFile(t, all, e.Attachments[0].DownloadPath, report)
		w.verdicts(t, evidenceSubjects+subject, e, a)
	})

	t.Run("entity", func(t *testing.T) {
		// By the stream: the repository of a free entity's type, federated.
		federate(t, all, "sbom-entity", "generic")
		body := w.aboutEntity("sbom", "app-1", "signer")
		e := attach(t, a, evidenceEntities+"sbom/app-1", body)
		placeholder := "sbom-entity/" + register.EntityPath("sbom", "app-1")
		if !e.Verified || e.URI == "" || !strings.HasPrefix(e.URI, "sbom-entity/.evidence/") {
			t.Fatalf("the entity's evidence on %s: %+v", a.Name, e)
		}
		awaitFile(t, all, placeholder, "app-1")
		awaitEvidence(t, all, evidenceEntities+"sbom/app-1", e)
		awaitEvidence(t, all, evidenceSubjects+placeholder, e)
		awaitFile(t, all, e.URI, body)
		w.verdicts(t, evidenceEntities+"sbom/app-1", e, a)

		// By a full synchronisation: another type's repository, made
		// federated once it holds the entity and its evidence.
		do(t, a, http.MethodPut, "/artifactory/api/repositories/scan-entity", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
		body = w.aboutEntity("scan", "app-2", "signer")
		e = attach(t, a, evidenceEntities+"scan/app-2", body)
		w.migratedWith(t, "scan-entity")
		awaitFile(t, all, "scan-entity/"+register.EntityPath("scan", "app-2"), "app-2")
		awaitEvidence(t, all, evidenceEntities+"scan/app-2", e)
		awaitFile(t, all, e.URI, body)
		w.verdicts(t, evidenceEntities+"scan/app-2", e, a)
	})

	// Each member's verdict of first and of second, in the members' order,
	// as "own verdict" found them.
	var firstVerdicts, secondVerdicts []memberVerdict

	t.Run("own verdict", func(t *testing.T) {
		// Created where the key is: verified there alone.
		firstVerdicts = w.verdicts(t, evidenceSubjects+one, first, a)
		for i, in := range all[1:] {
			// The member's own decision, made when the document arrived.
			if v := firstVerdicts[i+1]; v.DecidedAt.Before(first.CreatedAt.Truncate(time.Microsecond)) || v.KeyAlias != "signer" {
				t.Errorf("%s's verdict %+v was not decided by it after the create at %v", in.Name, v, first.CreatedAt)
			}
		}
		// Created where the key is not: verified where it is.
		do(t, b, http.MethodPut, "/artifactory/"+two, "two", http.StatusCreated)
		second = attach(t, b, evidenceSubjects+two, w.about("two", "signer", "own verdict", ""))
		if second.Verified {
			t.Fatalf("%s, which does not hold the key, verified %+v", b.Name, second)
		}
		awaitFile(t, all, two, "two")
		awaitEvidence(t, all, evidenceSubjects+two, second)
		secondVerdicts = w.verdicts(t, evidenceSubjects+two, second, a)
	})

	t.Run("forged verdict", func(t *testing.T) {
		forged := facts.OfVerdict(evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "forged", DecidedAt: time.Unix(60, 0).UTC(),
		})[facts.Verdict][0]
		path := strings.TrimPrefix(first.URI, "ev-fed/")
		// A change to a document this member has judged.
		evidenceControl(t, b, "/forge", evidenceForgery{Repository: "ev-fed", Path: path, Verdict: forged})
		if v, ok := verdictOf(t, b, first.URI); !ok || !v.same(firstVerdicts[1]) {
			t.Fatalf("%s took a verdict from a change: %+v, want its own %+v", b.Name, v, firstVerdicts[1])
		}
		awaitVerdict(t, b, evidenceSubjects+one, first, false)
		// The same change for a document this member does not hold: it
		// judges the document itself.
		evidenceControl(t, b, "/forge", evidenceForgery{Repository: "ev-fed", Path: path, Verdict: forged, Again: true})
		v := awaitVerdict(t, b, evidenceSubjects+one, first, false)
		if v.DecidedAt.Before(first.CreatedAt.Truncate(time.Microsecond)) {
			t.Fatalf("%s's verdict of a document that arrived with one is %+v: the forged one's time", b.Name, v)
		}
		firstVerdicts[1] = v
		awaitEvidence(t, all, evidenceSubjects+one, first)
	})

	t.Run("verdict is fixed", func(t *testing.T) {
		// The second member gains the key and the first loses it.
		w.trust(t, b, "signer")
		do(t, a, http.MethodDelete, trustedKeysPath+"/"+signerOnA, "", http.StatusNoContent)
		// A change made after both arrives everywhere before the verdicts
		// are read again.
		do(t, a, http.MethodPut, "/artifactory/ev-fed/app/after-keys.bin", "after", http.StatusCreated)
		awaitFile(t, all, "ev-fed/app/after-keys.bin", "after")
		for i, in := range all {
			for _, c := range []struct {
				e    evidenceView
				was  memberVerdict
				from string
			}{{first, firstVerdicts[i], one}, {second, secondVerdicts[i], two}} {
				v, ok := verdictOf(t, in, c.e.URI)
				if !ok || !v.same(c.was) {
					t.Errorf("%s's verdict of %s became %+v, was %+v", in.Name, c.e.URI, v, c.was)
				}
				awaitVerdict(t, in, evidenceSubjects+c.from, c.e, in == a)
			}
		}
	})

	t.Run("copy keeps the verdict", func(t *testing.T) {
		// The third member copies and then moves the subject. The first
		// no longer trusts the key and the second now does: a verdict
		// decided again would differ from the one each holds.
		const copied, moved = "ev-fed/copied/one.bin", "ev-fed/moved/one.bin"
		kept := func(step, subject string) evidenceView {
			t.Helper()
			awaitFile(t, all, subject, "one")
			e := w.awaitCopies(t, evidenceSubjects+subject, first)
			for i, in := range all {
				if v := awaitVerdict(t, in, evidenceSubjects+subject, e, in == a); !v.same(firstVerdicts[i]) {
					t.Errorf("%s: %s's verdict of the document at %s is %+v, want the one it held, %+v", step, in.Name, subject, v, firstVerdicts[i])
				}
			}
			return e
		}
		do(t, d, http.MethodPost, "/artifactory/api/copy/"+one+"?to=/"+copied, "", http.StatusOK)
		e := kept("copied", copied)
		do(t, d, http.MethodPost, "/artifactory/api/move/"+copied+"?to=/"+moved, "", http.StatusOK)
		kept("moved", moved)
		awaitFile(t, all, copied, "")
		awaitFile(t, all, e.URI, "")
		awaitEvidence(t, all, evidenceSubjects+one, first)
	})

	t.Run("revocation", func(t *testing.T) {
		const subject = "ev-fed/app/revoked.bin"
		lateOnA := w.trust(t, a, "late")
		do(t, a, http.MethodPut, "/artifactory/"+subject, "revoked", http.StatusCreated)
		body := w.about("revoked", "late", "revocation", "")
		e := attach(t, a, evidenceSubjects+subject, body)
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		w.verdicts(t, evidenceSubjects+subject, e, a)
		revoke := "/evidence/api/v1/evidence/" + subject + "/" + e.Name
		revoked := func(by *peers.Instance) {
			t.Helper()
			do(t, by, http.MethodDelete, revoke, "", http.StatusNoContent)
			for _, in := range all {
				eventually(t, in, "the revocation of "+e.URI, func() (bool, string) {
					got := evidenceAt(t, in, evidenceSubjects+subject+"?include_revoked=true")
					return len(evidenceAt(t, in, evidenceSubjects+subject)) == 0 && len(got) == 1 && got[0].ID == e.ID &&
						got[0].Revoked && got[0].RevokedBy == peers.AdminUser, fmt.Sprintf("%+v", got)
				})
			}
		}
		// Revoked on the first member. The second gains the key before
		// the document is uploaded again, so it verifies the reactivation
		// that it did not verify the first time.
		revoked(a)
		w.trust(t, b, "late")
		if again := attach(t, a, evidenceSubjects+subject, body); again.ID != e.ID {
			t.Fatalf("the reactivation on %s answered %+v", a.Name, again)
		}
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		w.verdicts(t, evidenceSubjects+subject, e, a, b)
		// Revoked on the second member. The first loses the key before
		// the second takes the upload, and no longer verifies it.
		revoked(b)
		do(t, a, http.MethodDelete, trustedKeysPath+"/"+lateOnA, "", http.StatusNoContent)
		attach(t, b, evidenceSubjects+subject, body)
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		w.verdicts(t, evidenceSubjects+subject, e, b)
	})

	// What the members hold when one of them is cut off past the retention
	// window: the subject the first member then deletes, with its
	// evidence, and in each Docker repository the tag it pushes over.
	const gapSubject = "ev-fed/gap/app.bin"
	var (
		gapEvidence evidenceView
		gapTags     []taggedImage
	)

	t.Run("lifecycle", func(t *testing.T) {
		const subject, copied, moved = "ev-fed/life/app.bin", "ev-fed/life-copy/app.bin", "ev-fed/life-moved/app.bin"
		do(t, a, http.MethodPut, "/artifactory/"+subject, "life", http.StatusCreated)
		e := attach(t, a, evidenceSubjects+subject, w.about("life", "nobody", "lifecycle", ""))
		awaitEvidence(t, all, evidenceSubjects+subject, e)

		do(t, a, http.MethodPost, "/artifactory/api/copy/"+subject+"?to=/"+copied, "", http.StatusOK)
		awaitFile(t, all, copied, "life")
		atCopy := w.awaitCopies(t, evidenceSubjects+copied, e)

		do(t, a, http.MethodPost, "/artifactory/api/move/"+copied+"?to=/"+moved, "", http.StatusOK)
		awaitFile(t, all, moved, "life")
		atMoved := w.awaitCopies(t, evidenceSubjects+moved, e)
		awaitFile(t, all, copied, "")
		awaitFile(t, all, atCopy.URI, "")

		// A delete takes the evidence from every member, and a restore on
		// the member that deleted returns it to all of them.
		do(t, a, http.MethodDelete, "/artifactory/"+moved, "", http.StatusNoContent)
		awaitFile(t, all, moved, "")
		awaitFile(t, all, atMoved.URI, "")
		do(t, a, http.MethodPost, "/artifactory/api/trash/restore/"+moved, "", http.StatusAccepted)
		awaitFile(t, all, moved, "life")
		awaitEvidence(t, all, evidenceSubjects+moved, atMoved)

		// So does a restore on a member that received the deletion. It is
		// of another subject, so that member's trash can holds one entry
		// of the path it restores.
		do(t, a, http.MethodDelete, "/artifactory/"+subject, "", http.StatusNoContent)
		awaitFile(t, all, subject, "")
		awaitFile(t, all, e.URI, "")
		do(t, b, http.MethodPost, "/artifactory/api/trash/restore/"+subject, "", http.StatusAccepted)
		awaitFile(t, all, subject, "life")
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		awaitEvidence(t, all, evidenceSubjects+moved, atMoved)

		do(t, a, http.MethodPut, "/artifactory/"+gapSubject, "gap", http.StatusCreated)
		gapEvidence = attach(t, a, evidenceSubjects+gapSubject, w.about("gap", "nobody", "gap", ""))
		awaitEvidence(t, all, evidenceSubjects+gapSubject, gapEvidence)
	})

	t.Run("docker tag overwrite", func(t *testing.T) {
		for _, kept := range []int{1, 2} {
			key := "ev-dk" + strconv.Itoa(kept)
			members := make([]string, 0, len(all)-1)
			for _, in := range all[1:] {
				members = append(members, `{"url":"`+member(in, key)+`","enabled":true}`)
			}
			do(t, a, http.MethodPut, "/artifactory/api/repositories/"+key, `{"rclass":"federated","packageType":"docker","dockerTagRetention":`+
				strconv.Itoa(kept)+`,"members":[`+strings.Join(members, ",")+`]}`, http.StatusOK)
			for _, in := range all {
				await(t, in, key, "every member", func(r federatedRepo) bool { return len(r.Members) == len(all) })
			}
			g := w.tagged(t, key, "app")
			pushImage(t, a, key, "app", "layer two")
			w.overwritten(t, all, g)
			w.returned(t, g)
			gapTags = append(gapTags, w.tagged(t, key, "gap"))
		}
	})

	// The third member is cut off from the first, which makes one change
	// to each repository and prunes it with the window. The changes it
	// makes then, just before the cut heals, are still in its stream, but
	// the third member cannot reach them across what was pruned: it
	// synchronises in full, and learns of the removals from their stamps.
	origin := a.Identity(t).InstanceID
	streams := []string{"repo:ev-fed"}
	for _, g := range gapTags {
		streams = append(streams, "repo:"+g.key)
	}
	prior := map[string]int64{}
	for _, s := range streams {
		prior[s] = d.LatestRestoreRun(t, origin, s).ID
	}
	c.Partition(0, 2)
	do(t, a, http.MethodPut, "/artifactory/ev-fed/gap/unrelated.bin", "unrelated", http.StatusCreated)
	for _, g := range gapTags {
		pushImage(t, a, g.key, "unrelated", "layer three")
	}
	time.Sleep(retention + 25*time.Second)
	for _, g := range gapTags {
		pushImage(t, a, g.key, g.name, "layer two")
	}
	do(t, a, http.MethodDelete, "/artifactory/"+gapSubject, "", http.StatusNoContent)
	c.Heal(0, 2)
	for _, s := range streams {
		key := strings.TrimPrefix(s, "repo:")
		if status, body := a.Do(t, http.MethodPost, "/artifactory/api/federation/recovery?repoKey="+key, ""); status != http.StatusOK {
			t.Fatalf("recovery of %s: %d %s", key, status, body)
		}
		eventually(t, d, "a full synchronisation of "+s, func() (bool, string) {
			run := d.LatestRestoreRun(t, origin, s)
			return run.ID > prior[s] && run.Status == retentionapi.RunCompleted, fmt.Sprintf("run %d is %s", run.ID, run.Status)
		})
	}
	awaitFile(t, all, "ev-fed/gap/unrelated.bin", "unrelated")

	t.Run("lifecycle through a full sync", func(t *testing.T) {
		// The deletion reached the third member as a stamp of the full
		// synchronisation. Its restore there returns the evidence.
		awaitFile(t, all, gapSubject, "")
		awaitFile(t, all, gapEvidence.URI, "")
		do(t, d, http.MethodPost, "/artifactory/api/trash/restore/"+gapSubject, "", http.StatusAccepted)
		awaitFile(t, all, gapSubject, "gap")
		awaitEvidence(t, all, evidenceSubjects+gapSubject, gapEvidence)
	})

	t.Run("docker tag overwrite through a full sync", func(t *testing.T) {
		for _, g := range gapTags {
			w.overwritten(t, all, g)
			w.returned(t, g)
		}
	})

	t.Run("settles", func(t *testing.T) {
		// One more document, which the other members receive and judge.
		const subject = "ev-fed/app/last.bin"
		w.settled(t, "ev-fed")
		before := w.changes(t, "ev-fed")
		do(t, a, http.MethodPut, "/artifactory/"+subject, "last", http.StatusCreated)
		e := attach(t, a, evidenceSubjects+subject, w.about("last", "nobody", "settles", ""))
		awaitEvidence(t, all, evidenceSubjects+subject, e)
		w.verdicts(t, evidenceSubjects+subject, e)
		w.settled(t, "ev-fed")
		after := w.changes(t, "ev-fed")
		// Receiving and judging is no change of the member's own: a verdict
		// written back to the others would be answered with theirs.
		if !slices.Equal(after[1:], before[1:]) || after[0] <= before[0] {
			t.Fatalf("the members' change counts went from %v to %v: only %s made changes", before, after, a.Name)
		}
		time.Sleep(quiet)
		if now := w.changes(t, "ev-fed"); !slices.Equal(now, after) {
			t.Fatalf("the members' change counts went from %v to %v with nothing changed", after, now)
		}
		w.settled(t, "ev-fed")
		awaitEvidence(t, all, evidenceSubjects+subject, e)
	})
}
