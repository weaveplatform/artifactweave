package evidence_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	evidencehttp "github.com/weaveplatform/artifactweave/internal/evidence/adapters/http"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	subjectBase = base + "/subject/"
	// appPath is the file most cases attach evidence to, and appContent
	// what it holds.
	appPath    = "org/app/1.0/app-1.0.jar"
	appContent = "the application"
	slsaType   = "https://slsa.dev/provenance/v1"
	buildsPath = "/artifactory/api/build"
)

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// fileWorld is the production router over one store and a blob store, so
// the operations that store an evidence file are served.
//
// Repositories: the local libs-local, the federated fed-local, the remote
// up, and virt over libs-local and up. libs-local holds appPath.
//
// Users, each with the password "pw": alice holds Read and Annotate on
// libs-local's org/**; bob holds Read there; carol holds nothing; dave
// holds Read and Annotate on the build app and on no artifact.
//
// Trusted keys: signer, an Ed25519 key whose private half signs the
// envelopes; release, an OpenPGP key, which signs no evidence.
type fileWorld struct {
	world
	blobs blob.Store
	priv  ed25519.PrivateKey
}

func newFileWorld(t *testing.T, st harness.Store, tune ...harness.Tune) *fileWorld {
	t.Helper()
	ctx := t.Context()
	support.Seed(t, st)
	auth, err := authn.NewAuthenticator(st.Users(), st.Settings(), authn.Options{Hash: support.TestHash})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob", "carol", "dave"} {
		if err := st.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []repo.Config{
		{Key: "libs-local", Class: repo.Local, PackageType: repo.Generic},
		{Key: "fed-local", Class: repo.Federated, PackageType: repo.Generic},
		{Key: "up", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.invalid/"},
		{Key: "virt", Class: repo.Virtual, PackageType: repo.Generic, Repositories: []string{"libs-local", "up"}},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := harness.Config{Store: st, Blobs: blobs, Auth: auth}
	for _, f := range tune {
		f(&cfg)
	}
	w := &fileWorld{world: world{t: t, store: st, h: harness.Router(cfg)}, blobs: blobs}
	w.grant("alice-evidence", accessapi.ResourceArtifact, "libs-local", "org/**", "alice", accessapi.ActionRead|accessapi.ActionAnnotate)
	w.grant("bob-reads", accessapi.ResourceArtifact, "libs-local", "org/**", "bob", accessapi.ActionRead)
	w.grant("dave-builds", accessapi.ResourceBuild, accessapi.BuildInfoRepository, "app/**", "dave",
		accessapi.ActionRead|accessapi.ActionAnnotate)
	if cfg.EdgeRole {
		// An edge node takes no client's upload, so it has no file and
		// needs no key.
		return w
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w.priv = priv
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	w.trust("signer", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	w.put("libs-local/"+appPath, appContent)
	return w
}

func (w *fileWorld) grant(name string, rt accessapi.ResourceType, target, include, user string, actions accessapi.Actions) {
	w.t.Helper()
	if err := w.store.Permissions().Create(w.t.Context(), accesstest.Permission{
		Name: name, Resources: map[accessapi.ResourceType]accesstest.Resource{rt: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{user: actions}},
			Targets: map[string]accesstest.Target{target: {Include: []string{include}}},
		}},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// send serves one request as user with the password "pw"; an empty user
// sends no credentials.
func (w *fileWorld) send(method, path, user, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	var headers map[string]string
	if user != "" {
		headers = support.Basic(user, "pw")
	}
	return support.Do(w.t, w.h, method, path, headers, body)
}

func (w *fileWorld) must(rec *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
	}
	return rec
}

// trust stores key as a trusted key under alias.
func (w *fileWorld) trust(alias, key string) {
	w.t.Helper()
	body, err := json.Marshal(map[string]string{"alias": alias, "key": key})
	if err != nil {
		w.t.Fatal(err)
	}
	rec := support.Do(w.t, w.h, http.MethodPost, "/artifactory/api/security/keys/trusted",
		map[string]string{"Authorization": support.Basic("admin", "pw")["Authorization"], "Content-Type": "application/json"}, string(body))
	w.must(rec, http.StatusCreated)
}

// put uploads content to p, a repository key and path, as the
// administrator.
func (w *fileWorld) put(p, content string) {
	w.t.Helper()
	w.must(w.send(http.MethodPut, "/artifactory/"+p, "admin", content), http.StatusCreated)
}

// tree lists what a repository holds: each folder as "path/" and each
// file as "path sha256", in order.
func (w *fileWorld) tree(repoKey string) []string {
	w.t.Helper()
	out := []string{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.store.Items().Descendants(w.t.Context(), repoKey, false, "", page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, it := range batch {
			if it.Folder {
				out = append(out, it.FullPath()+"/")
				continue
			}
			out = append(out, it.FullPath()+" "+it.Actual.SHA256)
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// records are the stored evidence records, revoked ones included, as the
// module's store holds them.
func (w *fileWorld) records() []evidenceapi.Evidence {
	w.t.Helper()
	recs, ok := w.store.(evidence.Store)
	if !ok {
		w.t.Fatal("the composite store is not the evidence module's store")
	}
	out, next, err := recs.EvidenceRecords().Search(w.t.Context(), evidenceapi.Query{IncludeRevoked: true}, kernel.Page{Limit: kernel.MaxLimit})
	if err != nil || next != "" {
		w.t.Fatalf("stored records: %v, next page %q", err, next)
	}
	return out
}

// record is the stored record with id.
func (w *fileWorld) record(id string) evidenceapi.Evidence {
	w.t.Helper()
	for _, e := range w.records() {
		if e.ID == id {
			return e
		}
	}
	w.t.Fatalf("no stored record has the id %s", id)
	return evidenceapi.Evidence{}
}

// state is everything a refused create must leave as it was: the three
// repositories' items and the number of records.
type state struct {
	trees   map[string][]string
	records int
}

func (w *fileWorld) state() state {
	w.t.Helper()
	s := state{trees: map[string][]string{}, records: len(w.records())}
	for _, key := range []string{"libs-local", "fed-local", accessapi.BuildInfoRepository} {
		s.trees[key] = w.tree(key)
	}
	return s
}

// statementFor is an in-toto statement about content with the SHA-256
// digest, with extra members appended.
func statementFor(digest, extra string) []byte {
	return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"app-1.0.jar","digest":{"sha256":"` +
		digest + `"}}],"predicateType":"` + slsaType + `","predicate":{"builder":"ci"}` + extra + `}`)
}

// signature is one entry of an envelope's signatures.
type signature struct {
	keyID string
	sig   []byte
}

// sign is the world's key's signature over payload, under keyID.
func (w *fileWorld) sign(payload []byte, keyID string) signature {
	return signature{keyID: keyID, sig: ed25519.Sign(w.priv, attest.PAE(attest.PayloadType, payload))}
}

// envelopeOf is a DSSE envelope of payload with the signatures, and extra
// top-level members appended.
func envelopeOf(payload []byte, extra string, signatures ...signature) string {
	list := make([]string, 0, len(signatures))
	for _, s := range signatures {
		list = append(list, `{"keyid":"`+s.keyID+`","sig":"`+base64.StdEncoding.EncodeToString(s.sig)+`"}`)
	}
	return `{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[` + strings.Join(list, ",") + `]` + extra + `}`
}

// signed is an envelope the trusted key signer signed, about content,
// whose statement carries extra members.
func (w *fileWorld) signed(content, extra string) string {
	payload := statementFor(sha256Hex(content), extra)
	return envelopeOf(payload, "", w.sign(payload, "signer"))
}

// bundleOf is a Sigstore bundle of payload, signed with a key it names
// by hint.
func bundleOf(payload []byte, hint string) string {
	return `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"` + hint +
		`"}},"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"c2ln"}]}}`
}

// decoded is a response's JSON object.
func decoded(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("%d body is not a JSON object: %v: %s", rec.Code, err, rec.Body)
	}
	return doc
}

// created posts body about the file at p, a repository key and path, as
// user, and returns the 201's record.
func (w *fileWorld) created(user, p, body string) map[string]any {
	w.t.Helper()
	rec := w.must(w.send(http.MethodPost, subjectBase+p, user, body), http.StatusCreated)
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		w.t.Errorf("create answered Content-Type %q", got)
	}
	return decoded(w.t, rec)
}

// listed is the evidence a read by subject returns to user.
func (w *fileWorld) listed(user, p string) []any {
	w.t.Helper()
	rec := w.must(w.send(http.MethodGet, subjectBase+p, user, ""), http.StatusOK)
	list, ok := decoded(w.t, rec)["evidence"].([]any)
	if !ok {
		w.t.Fatalf("GET %s: %s, want an evidence list", p, rec.Body)
	}
	return list
}

// refused fails unless rec is an Evidence error of the status whose
// message is exactly text; an empty text accepts any message.
func refused(t *testing.T, name string, rec *httptest.ResponseRecorder, status int, text string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, status)
		return
	}
	messageOnly(t, name, rec)
	var doc struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
		return
	}
	if text != "" && doc.Errors[0].Message != text {
		t.Errorf("%s: message %q, want %q", name, doc.Errors[0].Message, text)
	}
}

// sameRecord reports whether two records are equal, comparing their times
// as instants: a store returns a time in its own location.
func sameRecord(a, b evidenceapi.Evidence) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) || !a.Verdict.DecidedAt.Equal(b.Verdict.DecidedAt) || !a.RevokedAt.Equal(b.RevokedAt) {
		return false
	}
	for _, e := range []*evidenceapi.Evidence{&a, &b} {
		e.CreatedAt, e.Verdict.DecidedAt, e.RevokedAt = time.Time{}, time.Time{}, time.Time{}
		if len(e.Attachments) == 0 {
			e.Attachments = nil
		}
	}
	return reflect.DeepEqual(a, b)
}

// TestAccEvidenceCreateAndReadBySubject: an envelope a trusted key signed
// is stored and answered 201 with verified true; the read by subject
// returns the same record at both spellings of the path; the file below
// the evidence folder holds the request's bytes; and the record's creator
// and time are the caller and the server's, whatever the statement claims.
func TestAccEvidenceCreateAndReadBySubject(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		body := w.signed(appContent, `,"stage":"dev","createdBy":"mallory","createdAt":"2001-01-01T00:00:00.000Z"`)
		got := w.created("alice", "libs-local/"+appPath+"?providerId=ci", body)

		folder := register.Folder(appPath, sha256Hex(appContent))
		name, _ := got["name"].(string)
		if !strings.HasPrefix(name, "slsa-provenance-") || !strings.HasSuffix(name, "-"+sha256Hex(body)[:8]+".json") {
			t.Errorf("file name %q, want slsa-provenance-<millis>-%s.json", name, sha256Hex(body)[:8])
		}
		createdAt, _ := got["created_at"].(string)
		want := map[string]any{
			"id":                 register.ID("libs-local", folder+"/"+name),
			"name":               name,
			"uri":                "libs-local/" + folder + "/" + name,
			"sha256":             sha256Hex(body),
			"repository":         "libs-local",
			"path":               appPath,
			"subject":            map[string]any{"name": "", "version": ""},
			"predicate_type":     slsaType,
			"predicate_slug":     "slsa-provenance",
			"predicate_category": "Workflow",
			"provider_id":        "ci",
			"stage":              "dev",
			"created_at":         createdAt,
			"created_by":         "alice",
			"attachments":        []any{},
			"signing_key":        map[string]any{"alias": "signer"},
			"system_evidence":    false,
			"verified":           true,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("created\n%v, want\n%v", got, want)
		}
		if strings.HasPrefix(createdAt, "2001") || createdAt == "" {
			t.Errorf("created_at %q is the statement's claim, want the server's time", createdAt)
		}

		for _, p := range []string{"libs-local/" + appPath, "libs-local%2Forg%2Fapp%2F1.0%2Fapp-1.0.jar"} {
			for _, user := range []string{"alice", "bob", "admin"} {
				if list := w.listed(user, p); len(list) != 1 || !reflect.DeepEqual(list[0], any(want)) {
					t.Errorf("GET %s as %s: %v, want the created record alone", p, user, list)
				}
			}
		}
		// The escaped spelling creates as the plain one does.
		second := w.signed(appContent, `,"stage":"qa"`)
		if got := w.created("alice", "libs-local%2Forg%2Fapp%2F1.0%2Fapp-1.0.jar", second); got["stage"] != "qa" || got["path"] != appPath {
			t.Errorf("created at the escaped path: %v", got)
		}
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 2 {
			t.Errorf("after a second document: %d records, want 2", len(list))
		}

		// The file is the request, byte for byte. alice's permission ends
		// at org/**, so the file itself is the administrator's to read, and
		// its path is outside what she may ask about.
		rec := w.must(w.send(http.MethodGet, "/artifactory/libs-local/"+folder+"/"+name, "admin", ""), http.StatusOK)
		if rec.Body.String() != body {
			t.Errorf("the evidence file holds %q, want the request's bytes", rec.Body)
		}
		refused(t, "a read by subject outside alice's paths",
			w.send(http.MethodGet, subjectBase+"libs-local/"+folder+"/"+name, "alice", ""), 403, "Forbidden")

		// Evidence belongs to content: another file has none, and this one
		// has none once it holds other content.
		w.put("libs-local/org/other.jar", "other")
		if list := w.listed("alice", "libs-local/org/other.jar"); len(list) != 0 {
			t.Errorf("a file without evidence lists %v", list)
		}
		w.put("libs-local/"+appPath, "the next build")
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 0 {
			t.Errorf("after an overwrite the read lists %v, want none", list)
		}
		w.put("libs-local/"+appPath, appContent)
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 2 {
			t.Errorf("after the content returned the read lists %d, want 2", len(list))
		}

		rec = w.send(http.MethodGet, subjectBase+"libs-local/"+appPath+"?predicate_categories=Workflow,Other", "alice", "")
		if list, _ := decoded(t, w.must(rec, 200))["evidence"].([]any); len(list) != 2 {
			t.Errorf("filtered by its category: %d records, want 2", len(list))
		}
		rec = w.send(http.MethodGet, subjectBase+"libs-local/"+appPath+"?predicate_categories=Other", "alice", "")
		if strings.TrimSpace(w.must(rec, 200).Body.String()) != `{"evidence":[]}` {
			t.Errorf("filtered by another category: %s, want an empty list", rec.Body)
		}
		refused(t, "include_revoked that is no boolean",
			w.send(http.MethodGet, subjectBase+"libs-local/"+appPath+"?include_revoked=maybe", "alice", ""), 400, "include_revoked is not a boolean")
	})
}

// TestAccEvidenceStoresUnverifiedWithReason: a document whose signature
// does not verify is stored with verified false and the reason recorded,
// one case per reason; with several failing signatures the one that came
// furthest is kept, and the first in the document on a tie.
func TestAccEvidenceStoresUnverifiedWithReason(t *testing.T) {
	gpg, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	_, stranger, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.trust("release", gpg.Public)
		payload := statementFor(sha256Hex(appContent), "")
		good := w.sign(payload, "signer")
		mismatch := signature{keyID: "signer", sig: ed25519.Sign(stranger, attest.PAE(attest.PayloadType, payload))}
		unsupported := signature{keyID: "release", sig: good.sig}
		unknown := signature{keyID: "nobody", sig: good.sig}
		unnamed := signature{sig: good.sig}
		for _, c := range []struct {
			name, body string
			result     evidenceapi.SignatureResult
			reason     evidenceapi.Reason
			alias      string
		}{
			{"no key id", envelopeOf(payload, "", unnamed), evidenceapi.SignatureUnchecked, evidenceapi.ReasonNoKeyID, ""},
			{"an unknown alias", envelopeOf(payload, "", unknown), evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "nobody"},
			{"an OpenPGP key", envelopeOf(payload, "", unsupported), evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnsupportedKey, "release"},
			{"another key's signature", envelopeOf(payload, "", mismatch), evidenceapi.SignatureInvalid, evidenceapi.ReasonSignatureMismatch, "signer"},
			// A bundle signed with a key is judged by the trusted key its
			// hint names, as an envelope is by its keyid.
			{"a Sigstore bundle under a hint no key has", bundleOf(payload, "bundle-key"), evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "bundle-key"},
			{"unknown after unnamed", envelopeOf(payload, "", unnamed, unknown), evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "nobody"},
			{"unsupported before unknown", envelopeOf(payload, "", unsupported, unknown), evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnsupportedKey, "release"},
			{
				"mismatch among all", envelopeOf(payload, "", unnamed, unknown, mismatch, unsupported),
				evidenceapi.SignatureInvalid, evidenceapi.ReasonSignatureMismatch, "signer",
			},
			{
				"the first of two unknown", envelopeOf(payload, "", signature{keyID: "first", sig: good.sig}, signature{keyID: "second", sig: good.sig}),
				evidenceapi.SignatureUnchecked, evidenceapi.ReasonUnknownKey, "first",
			},
		} {
			got := w.created("alice", "libs-local/"+appPath, c.body)
			key, _ := got["signing_key"].(map[string]any)
			if got["verified"] != false || key["alias"] != c.alias {
				t.Errorf("%s: verified %v under %v, want false under %q", c.name, got["verified"], key["alias"], c.alias)
			}
			id, _ := got["id"].(string)
			v := w.record(id).Verdict
			if v.Signature != c.result || v.Reason != c.reason || v.KeyAlias != c.alias || v.KeyFingerprint != "" || v.DecidedAt.IsZero() {
				t.Errorf("%s: verdict %+v, want %s for %s under %q", c.name, v, c.result, c.reason, c.alias)
			}
			if name, _ := got["name"].(string); strings.HasSuffix(name, ".sigstore.json") != attest.IsBundle([]byte(c.body)) {
				t.Errorf("%s: file name %q", c.name, name)
			}
		}
		// One signature that verifies is enough, wherever it stands.
		got := w.created("alice", "libs-local/"+appPath, envelopeOf(payload, "", mismatch, unknown, good))
		id, _ := got["id"].(string)
		if v := w.record(id).Verdict; got["verified"] != true || v.Signature != evidenceapi.SignatureValid || v.Reason != "" ||
			v.KeyAlias != "signer" || v.KeyFingerprint == "" {
			t.Errorf("one verifying signature of three: verified %v, verdict %+v", got["verified"], v)
		}
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 10 {
			t.Errorf("the subject lists %d records, want all 10", len(list))
		}
	})
}

// TestAccEvidenceRefusesBadStatement: a body that is no envelope, an
// envelope or a statement with a changed structure, a statement about two
// subjects or about other content, another payload type, an OCI bundle and
// a body past the size limit are each refused, and none leaves a file, a
// folder or a record.
func TestAccEvidenceRefusesBadStatement(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		good := statementFor(sha256Hex(appContent), "")
		sign := func(payload []byte) string { return envelopeOf(payload, "", w.sign(payload, "signer")) }
		replaced := func(old, with string) []byte { return []byte(strings.Replace(string(good), old, with, 1)) }
		before := w.state()
		for _, c := range []struct{ name, body, text string }{
			{"text", "evidence", "the request body is not a JSON object"},
			{"a list", `[]`, "the request body is not a JSON object"},
			{"an OCI bundle", `{"type":"oci.bundle","payload":"e30="}`, "evidence of type oci.bundle is not supported"},
			{"no signature", `{"payload":"e30=","payloadType":"application/vnd.in-toto+json"}`, "the envelope has no signature"},
			{
				"another payload type", strings.Replace(sign(good), "vnd.in-toto+json", "json", 1),
				"the envelope's payloadType is not application/vnd.in-toto+json",
			},
			{"a repeated member", strings.Replace(sign(good), `{"payload"`, `{"payload":"e30=","payload"`, 1), "the envelope repeats a member"},
			{"a payload that is no base64", strings.Replace(sign(good), `{"payload":"`, `{"payload":"*`, 1), "the envelope's payload is not base64 text"},
			{"a statement of no type", sign(replaced(`"_type"`, `"type"`)), ""},
			{"a statement with a repeated member", sign(replaced(`"predicateType"`, `"predicateType":"x","predicateType"`)), "the statement repeats a member"},
			{"a predicate that is no object", sign(replaced(`{"builder":"ci"}`, `"ci"`)), "the statement's predicate is not a JSON object"},
			{
				"a second subject", sign(replaced(`"subject":[`, `"subject":[{"name":"x","digest":{"sha256":"`+sha256Hex(appContent)+`"}},`)),
				"the statement does not have exactly one subject",
			},
			{"no subject", sign(replaced(`"subject":[`, `"subject":[],"x":[`)), ""},
			{
				"other content", sign(statementFor(sha256Hex("other"), "")),
				"the statement's subject sha256 digest is not the file's sha256",
			},
			{"no sha256 digest", sign(replaced(`"sha256"`, `"sha512"`)), "the statement's subject sha256 digest is not the file's sha256"},
			{"a malformed bundle", `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`, ""},
			{"a bundle about other content", bundleOf(statementFor(sha256Hex("other"), ""), "k"), "the statement's subject sha256 digest is not the file's sha256"},
		} {
			refused(t, c.name, w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", c.body), 400, c.text)
			if after := w.state(); !reflect.DeepEqual(after, before) {
				t.Fatalf("%s left\n%+v, want\n%+v", c.name, after, before)
			}
		}
		refused(t, "a path that names no file", w.send(http.MethodPost, subjectBase+"libs-local", "alice", sign(good)), 400,
			"the path is not a repository key and a path")
		refused(t, "a folder", w.send(http.MethodPost, subjectBase+"libs-local/org/app", "alice", sign(good)), 400,
			"libs-local/org/app is not a file evidence can be attached to")
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused paths left\n%+v, want\n%+v", after, before)
		}
	})
}

// TestAccEvidenceBodyLimit: a create whose declared length is past
// FileSizeLimitMB, the limit the configuration reports, is refused with
// 413 before a byte of it is read, and a body at the management limit's
// size, which is smaller, is read.
func TestAccEvidenceBodyLimit(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		const limit = int64(evidencehttp.FileSizeLimitMB) << 20
		w := newFileWorld(t, st, func(c *harness.Config) { c.ManagementBodyLimit = 1024 })
		for _, p := range []string{
			subjectBase + "libs-local/" + appPath, subjectBase + "libs-local%2Forg%2Fapp%2F1.0%2Fapp-1.0.jar",
			entityBase + "artifact/" + appPath + "?repo=libs-local", entityBase + "sbom/app-1?repo=libs-local",
		} {
			req := httptest.NewRequest(http.MethodPost, p, support.UnreadBody(t))
			req.ContentLength = limit + 1
			req.Header.Set("Authorization", support.Basic("alice", "pw")["Authorization"])
			rec := httptest.NewRecorder()
			w.h.ServeHTTP(rec, req)
			refused(t, "a declared length past the limit at "+p, rec, 413, "request body exceeds 16777216 bytes")
		}
		// Larger than a management request may be, and smaller than the
		// evidence limit: read, and refused for what it holds.
		large := `{"padding":"` + strings.Repeat("x", 4096) + `"}`
		refused(t, "a body past the management limit",
			w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", large), 400, "")
		refused(t, "a body past the management limit, about an entity",
			w.send(http.MethodPost, entityBase+"sbom/app-1?repo=libs-local", "admin", large), 400, "")
		if n := len(w.records()); n != 0 {
			t.Errorf("the refusals stored %d records", n)
		}
	})
}

// TestAccEvidenceSubjectRights: who may create and read. Without Read, or
// with Read and no Annotate, a create is refused with the same bytes
// whether or not the subject exists; with both a missing file is 404. A
// read needs Read alone. A build's document is judged in the build
// section, so a user with rights on the build and on no artifact attaches
// evidence to it. An edge node refuses every create.
func TestAccEvidenceSubjectRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		body := w.signed(appContent, "")
		const stored, missing = "libs-local/" + appPath, "libs-local/org/app/1.0/none.jar"
		// Outside the paths alice's permission includes.
		w.put("libs-local/private/app.jar", appContent)
		before := w.state()

		for _, user := range []string{"bob", "carol"} {
			a := w.send(http.MethodPost, subjectBase+stored, user, body)
			b := w.send(http.MethodPost, subjectBase+missing, user, body)
			refused(t, user+" creates on a stored subject", a, 403, "Forbidden")
			if a.Code != b.Code || a.Body.String() != b.Body.String() {
				t.Errorf("%s: a stored subject answers %d %s and a missing one %d %s; want the same bytes",
					user, a.Code, a.Body, b.Code, b.Body)
			}
		}
		for _, p := range []string{stored, missing} {
			refused(t, "a create without credentials on "+p, w.send(http.MethodPost, subjectBase+p, "", body), 401, "")
			refused(t, "a read without credentials on "+p, w.send(http.MethodGet, subjectBase+p, "", ""), 401, "")
		}
		refused(t, "alice creates on a missing file", w.send(http.MethodPost, subjectBase+missing, "alice", body), 404,
			"File not found: "+missing)
		refused(t, "alice creates outside her paths", w.send(http.MethodPost, subjectBase+"libs-local/private/app.jar", "alice", body), 403, "Forbidden")
		for _, user := range []string{"alice", "bob", "carol", "admin"} {
			refused(t, user+" creates in an unknown repository", w.send(http.MethodPost, subjectBase+"nowhere/"+appPath, user, body), 404,
				"Repository nowhere not found")
			refused(t, user+" reads in an unknown repository", w.send(http.MethodGet, subjectBase+"nowhere/"+appPath, user, ""), 404,
				"Repository nowhere not found")
		}

		// A read needs Read, and is refused alike for a stored and a
		// missing file.
		a := w.send(http.MethodGet, subjectBase+stored, "carol", "")
		b := w.send(http.MethodGet, subjectBase+missing, "carol", "")
		refused(t, "carol reads a stored subject", a, 403, "Forbidden")
		if a.Code != b.Code || a.Body.String() != b.Body.String() {
			t.Errorf("carol's read of a stored subject answers %d %s and of a missing one %d %s", a.Code, a.Body, b.Code, b.Body)
		}
		for _, user := range []string{"alice", "bob"} {
			if list := w.listed(user, missing); len(list) != 0 {
				t.Errorf("%s reads a missing file's evidence: %v", user, list)
			}
		}
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refusals left\n%+v, want\n%+v", after, before)
		}

		// A build's document.
		w.must(support.Do(t, w.h, http.MethodPut, buildsPath, map[string]string{
			"Authorization": support.Basic("admin", "pw")["Authorization"],
			"Content-Type":  "application/vnd.org.jfrog.artifactory+json",
		}, `{"name":"app","number":"1","started":"2026-01-02T03:04:05.000+0000"}`), http.StatusNoContent)
		var document, digest string
		for _, line := range w.tree(accessapi.BuildInfoRepository) {
			if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, "app/") {
				document, digest = p, sum
			}
		}
		if document == "" {
			t.Fatalf("the build published no document: %q", w.tree(accessapi.BuildInfoRepository))
		}
		payload := statementFor(digest, "")
		about := envelopeOf(payload, "", w.sign(payload, "signer"))
		target := accessapi.BuildInfoRepository + "/" + document
		// alice holds Read and Annotate on artifacts and nothing on a build.
		refused(t, "alice creates on a build's document", w.send(http.MethodPost, subjectBase+target, "alice", about), 403, "Forbidden")
		got := w.created("dave", target, about)
		id, _ := got["id"].(string)
		if e := w.record(id); e.Subject.Type != evidenceapi.SubjectBuild || e.Subject.Repository != accessapi.BuildInfoRepository ||
			e.Subject.Path != document || e.CreatedBy != "dave" || got["verified"] != true {
			t.Errorf("a build's evidence: %+v, verified %v", e.Subject, got["verified"])
		}
		if list := w.listed("dave", target); len(list) != 1 {
			t.Errorf("dave reads the build's evidence: %v", list)
		}
		refused(t, "alice reads a build's evidence", w.send(http.MethodGet, subjectBase+target, "alice", ""), 403, "Forbidden")
		// dave's rights are on the build alone.
		refused(t, "dave creates on an artifact", w.send(http.MethodPost, subjectBase+stored, "dave", body), 403, "Forbidden")
		if e := w.record(w.created("alice", stored, body)["id"].(string)); e.Subject.Type != evidenceapi.SubjectArtifact {
			t.Errorf("an artifact's evidence has the subject type %q", e.Subject.Type)
		}
	})
	t.Run("edge", func(t *testing.T) {
		overStores(t, func(t *testing.T, st harness.Store) {
			w := newFileWorld(t, st, func(c *harness.Config) { c.EdgeRole = true })
			for _, user := range []string{"admin", "alice", "carol"} {
				for _, p := range []string{"libs-local/" + appPath, "nowhere/a.bin"} {
					refused(t, user+" creates on an edge node at "+p, w.send(http.MethodPost, subjectBase+p, user, "{}"), 403,
						"Evidence cannot be changed on an edge node")
				}
			}
			// Reads are untouched.
			if list := w.listed("alice", "libs-local/"+appPath); len(list) != 0 {
				t.Errorf("a read on an edge node: %v", list)
			}
		})
	})
}

// TestAccEvidenceAttachmentIsCopied: an attachment is stored again beside
// the evidence, by its digest, so it outlives the file it was copied
// from; two documents of one subject that name the same attachment share
// the one copy; and a second attachment, a digest that is not the file's,
// a file the caller may not read and one that does not exist are refused
// alike and store nothing.
func TestAccEvidenceAttachmentIsCopied(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		const report = "the scan report"
		w.put("libs-local/org/reports/scan.pdf", report)
		w.put("libs-local/private/secret.pdf", "a secret")
		attach := func(repository, p, digest string) string {
			return `,"attachments":[{"repository":"` + repository + `","path":"` + p + `","sha256":"` + digest + `"}]`
		}
		named := `,"attachments":[{"name":"Scan Report.pdf","sha256":"` + sha256Hex(report) + `","type":"application/pdf"}]`
		create := func(statementExtra, envelopeExtra string) *httptest.ResponseRecorder {
			payload := statementFor(sha256Hex(appContent), statementExtra)
			return w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice",
				envelopeOf(payload, envelopeExtra, w.sign(payload, "signer")))
		}

		before := w.state()
		const unreadable = "the attachment is not a file the caller can read with the sha256 the request gives"
		for _, c := range []struct{ name, statement, envelope, text string }{
			{
				"a second attachment", "",
				`,"attachments":[{"repository":"libs-local","path":"org/reports/scan.pdf","sha256":"` + sha256Hex(report) +
					`"},{"repository":"libs-local","path":"org/reports/scan.pdf","sha256":"` + sha256Hex(report) + `"}]`,
				"the request has more than one attachment",
			},
			{
				"an attachment without a path", "", `,"attachments":[{"repository":"libs-local","sha256":"` + sha256Hex(report) + `"}]`,
				"an attachment needs a repository, a path and a sha256",
			},
			{"attachments that are no list", "", `,"attachments":"scan.pdf"`, "the request's attachments are not a list of attachment references"},
			{"another digest", "", attach("libs-local", "org/reports/scan.pdf", sha256Hex("else")), unreadable},
			{"a source the caller may not read", "", attach("libs-local", "private/secret.pdf", sha256Hex("a secret")), unreadable},
			{"a missing source", "", attach("libs-local", "org/reports/none.pdf", sha256Hex(report)), unreadable},
			{"a source in an unknown repository", "", attach("nowhere", "org/reports/scan.pdf", sha256Hex(report)), unreadable},
			{
				"a digest the statement does not list", `,"attachments":[{"name":"x.pdf","sha256":"` + sha256Hex("else") + `"}]`,
				attach("libs-local", "org/reports/scan.pdf", sha256Hex(report)),
				"the statement names no attachment with the sha256 of the request's attachment",
			},
		} {
			refused(t, c.name, create(c.statement, c.envelope), 400, c.text)
			if after := w.state(); !reflect.DeepEqual(after, before) {
				t.Fatalf("%s left\n%+v, want\n%+v", c.name, after, before)
			}
		}

		// Through the virtual repository, with the digest in upper case.
		first := decoded(t, w.must(create(named, attach("virt", "org/reports/scan.pdf", strings.ToUpper(sha256Hex(report)))), 201))
		folder := register.Folder(appPath, sha256Hex(appContent))
		copyPath := folder + "/attachments/" + sha256Hex(report) + "-" + sha256Hex(report)[:32] + "-Scan Report.pdf"
		want := []any{map[string]any{
			"name": "Scan Report.pdf", "sha256": sha256Hex(report), "type": "application/pdf", "download_path": "libs-local/" + copyPath,
		}}
		if !reflect.DeepEqual(first["attachments"], any(want)) {
			t.Errorf("attachments %v, want %v", first["attachments"], want)
		}
		second := decoded(t, w.must(create(`,"stage":"second"`+named, attach("libs-local", "org/reports/scan.pdf", sha256Hex(report))), 201))
		if !reflect.DeepEqual(second["attachments"], any(want)) {
			t.Errorf("the second document's attachments %v, want the first one's", second["attachments"])
		}
		copies := 0
		for _, line := range w.tree("libs-local") {
			if strings.Contains(line, "/attachments/") && !strings.HasSuffix(line, "/") {
				copies++
				if line != copyPath+" "+sha256Hex(report) {
					t.Errorf("stored attachment %q, want %q", line, copyPath+" "+sha256Hex(report))
				}
			}
		}
		if copies != 1 {
			t.Errorf("%d attachment files stored, want the one both documents share", copies)
		}
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 2 {
			t.Fatalf("the subject lists %d records, want 2", len(list))
		}
		for _, e := range w.listed("alice", "libs-local/"+appPath) {
			if got, _ := e.(map[string]any); !reflect.DeepEqual(got["attachments"], any(want)) {
				t.Errorf("a listed record's attachments %v, want %v", got["attachments"], want)
			}
		}

		// The copy outlives its source.
		w.must(w.send(http.MethodDelete, "/artifactory/libs-local/org/reports/scan.pdf", "admin", ""), http.StatusNoContent)
		rec := w.must(w.send(http.MethodGet, "/artifactory/libs-local/"+strings.ReplaceAll(copyPath, " ", "%20"), "admin", ""), http.StatusOK)
		if rec.Body.String() != report {
			t.Errorf("the attachment holds %q after its source was deleted, want %q", rec.Body, report)
		}
		// With no entry in the statement, the name is the source file's.
		w.put("libs-local/org/notes.txt", "notes")
		third := decoded(t, w.must(create(`,"stage":"third"`, attach("libs-local", "org/notes.txt", sha256Hex("notes"))), 201))
		wantThird := []any{map[string]any{
			"name": "notes.txt", "sha256": sha256Hex("notes"), "type": "",
			"download_path": "libs-local/" + folder + "/attachments/" + sha256Hex("notes") + "-" + sha256Hex("notes")[:32] + "-notes.txt",
		}}
		if !reflect.DeepEqual(third["attachments"], any(wantThird)) {
			t.Errorf("an attachment the statement does not list: %v, want %v", third["attachments"], wantThird)
		}
	})
}

// TestAccEvidenceDuplicateRace: the same document posted twice at once for
// one subject is stored once: one request answers 201 and the other 409,
// on every store. A third, later, is 409 as well, and the same bytes about
// the same content at another path are another subject's evidence.
func TestAccEvidenceDuplicateRace(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		body := w.signed(appContent, "")
		const racers = 2
		codes := make([]int, racers)
		bodies := make([]string, racers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, subjectBase+"libs-local/"+appPath, strings.NewReader(body))
				req.Header.Set("Authorization", support.Basic("alice", "pw")["Authorization"])
				rec := httptest.NewRecorder()
				<-start
				w.h.ServeHTTP(rec, req)
				codes[i], bodies[i] = rec.Code, rec.Body.String()
			}()
		}
		close(start)
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{http.StatusCreated, http.StatusConflict}) {
			t.Fatalf("two identical creates at once answered %v: %q", codes, bodies)
		}
		refused(t, "the same document again", w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", body), 409,
			"The subject already holds this evidence document")
		if n := len(w.records()); n != 1 {
			t.Errorf("%d records stored, want 1", n)
		}
		files := 0
		for _, line := range w.tree("libs-local") {
			if strings.HasPrefix(line, ".evidence/") && !strings.HasSuffix(line, "/") {
				files++
			}
		}
		if files != 1 {
			t.Errorf("%d evidence files stored, want 1: %q", files, w.tree("libs-local"))
		}
		w.put("libs-local/org/copy.jar", appContent)
		w.created("alice", "libs-local/org/copy.jar", body)
	})
}

// overwriting is a store that overwrites a subject after a create's first
// read of it, and counts the transactions begun after that.
type overwriting struct {
	harness.Store
	mu sync.Mutex
	// path is the armed subject's path in libs-local; overwrite replaces
	// the file's content. Both are cleared when the overwrite runs.
	path      string
	overwrite func()
	done      bool
	// seen is the digest the armed read returned, before the overwrite.
	seen string
	// after counts the transactions begun once the overwrite has run.
	after int
}

func (s *overwriting) Items() artport.ItemStore { return overwritingItems{s.Store.Items(), s} }

func (s *overwriting) Tx(ctx context.Context, fn func(context.Context) error) error {
	s.mu.Lock()
	if s.done {
		s.after++
	}
	s.mu.Unlock()
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // the wrapped store's error is the answer
}

type overwritingItems struct {
	artport.ItemStore
	s *overwriting
}

func (i overwritingItems) Get(ctx context.Context, repoKey string, cached bool, fullPath string) (artmodel.Item, error) {
	it, err := i.ItemStore.Get(ctx, repoKey, cached, fullPath)
	i.s.mu.Lock()
	run := i.s.overwrite
	if run == nil || repoKey != "libs-local" || fullPath != i.s.path {
		i.s.mu.Unlock()
		return it, err //nolint:wrapcheck // the wrapped store's error is the answer
	}
	i.s.overwrite, i.s.seen = nil, it.Actual.SHA256
	i.s.mu.Unlock()
	run()
	i.s.mu.Lock()
	i.s.done = true
	i.s.mu.Unlock()
	return it, err //nolint:wrapcheck // the wrapped store's error is the answer
}

// TestAccEvidenceSubjectChangedDuringCreate: the subject is overwritten
// after the create read it and compared the statement with it, and before
// its transaction. The create's first read saw the content the statement
// names; the locked read inside the transaction decides, and refuses.
// Nothing is stored, and evidence about the new content is accepted.
func TestAccEvidenceSubjectChangedDuringCreate(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		over := &overwriting{Store: st}
		w := newFileWorld(t, st, func(c *harness.Config) { c.Store = over })
		const next = "the next build"
		body := w.signed(appContent, "")
		before := w.state()

		over.mu.Lock()
		over.path = appPath
		over.overwrite = func() { w.put("libs-local/"+appPath, next) }
		over.mu.Unlock()
		rec := w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", body)
		refused(t, "a subject overwritten during the create", rec, 400, "the statement's subject sha256 digest is not the file's sha256")
		over.mu.Lock()
		done, seen, after := over.done, over.seen, over.after
		over.mu.Unlock()
		if !done || seen != sha256Hex(appContent) {
			t.Fatalf("the overwrite ran: %t, after a read of %q; want it after the create read %q", done, seen, sha256Hex(appContent))
		}
		if after == 0 {
			t.Errorf("no transaction began after the overwrite: the create was not refused by its locked read")
		}
		before.trees["libs-local"] = w.tree("libs-local")
		for _, line := range before.trees["libs-local"] {
			if strings.HasPrefix(line, ".evidence") {
				t.Errorf("the refused create left %q", line)
			}
		}
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Errorf("the refused create left\n%+v, want\n%+v", after, before)
		}
		if got := w.created("alice", "libs-local/"+appPath, w.signed(next, "")); got["verified"] != true {
			t.Errorf("evidence about the new content: %v", got)
		}
	})
}

// TestAccEvidenceFileCarriesFacts: each evidence file carries, as
// properties no client can write, the facts its record is rebuilt from,
// and an attachment the path of its subject. The record rebuilt from the
// file alone is the stored record.
func TestAccEvidenceFileCarriesFacts(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/org/reports/scan.pdf", "report")
		properties := func(p string) (artmodel.Item, map[string][]string) {
			t.Helper()
			it, err := st.Items().Get(t.Context(), "libs-local", false, p)
			if err != nil {
				t.Fatal(err)
			}
			props, err := st.Items().Properties(t.Context(), it.ID)
			if err != nil {
				t.Fatal(err)
			}
			return it, props
		}
		payload := statementFor(sha256Hex(appContent), `,"stage":"dev","attachments":[{"name":"scan.pdf","sha256":"`+sha256Hex("report")+`","type":"application/pdf"}]`)
		verified := envelopeOf(payload, `,"attachments":[{"repository":"libs-local","path":"org/reports/scan.pdf","sha256":"`+
			sha256Hex("report")+`"}]`, w.sign(payload, "signer"))
		plain := statementFor(sha256Hex(appContent), "")
		for name, body := range map[string]string{
			"a verified document with an attachment": verified,
			"an unverified document":                 envelopeOf(plain, "", signature{keyID: "nobody", sig: []byte("sig")}),
			"a bundle":                               bundleOf(plain, "bundle-key"),
		} {
			got := w.created("alice", "libs-local/"+appPath+"?providerId=ci", body)
			id, _ := got["id"].(string)
			stored := w.record(id)
			it, props := properties(stored.Path)
			for _, key := range []string{facts.Subject, facts.Record, facts.Verdict} {
				if len(props[key]) != 1 || props[key][0] == "" {
					t.Errorf("%s: property %s is %q, want one value", name, key, props[key])
				}
			}
			if !slices.Equal(props[facts.Subject], []string{appPath}) {
				t.Errorf("%s: %s is %q, want the subject's path alone", name, facts.Subject, props[facts.Subject])
			}
			if _, revoked := props[facts.Revocation]; revoked || len(props) != 3 {
				t.Errorf("%s: the file carries %v, want the three facts of evidence that is not revoked", name, props)
			}
			rebuilt, err := facts.RecordOf("libs-local", stored.Path, it.Actual.SHA256, it.Size, props)
			if err != nil || !sameRecord(rebuilt, stored) {
				t.Errorf("%s: rebuilt from the file\n%+v, %v; want the stored record\n%+v", name, rebuilt, err, stored)
			}
			for _, a := range stored.Attachments {
				if _, props := properties(a.Path); !reflect.DeepEqual(props, map[string][]string(facts.OfAttachment(appPath))) {
					t.Errorf("%s: the attachment carries %v, want the subject's path alone", name, props)
				}
			}
			if name == "a verified document with an attachment" && len(stored.Attachments) != 1 {
				t.Errorf("%s: %d attachments stored", name, len(stored.Attachments))
			}
			// No client writes them.
			rec := w.send(http.MethodPut, "/artifactory/api/storage/libs-local/"+stored.Path+"?properties="+facts.Verdict+"=forged", "admin", "")
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s: a client's write of %s answered %d %s, want 403", name, facts.Verdict, rec.Code, rec.Body)
			}
		}
	})
}

// TestAccEvidenceRepositoryClasses: what each class of repository does
// with a create and a read, for alice, whose permission names libs-local
// alone. Through the virtual repository she creates and reads, and the
// evidence is the member's; a file no member holds and one she may not
// read give the same answer; a file only the remote's cache holds takes
// evidence there and through the virtual repository, and the evidence is
// the remote repository's. A federated repository takes evidence as a
// local one does. TestAccEvidenceCached* hold the rest of what a remote
// repository does.
func TestAccEvidenceRepositoryClasses(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newFileWorld(t, st)
		w.put("libs-local/private/app.jar", "private")
		up, err := st.Repos().Get(t.Context(), "up")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&item.Service{Store: st, Blobs: w.blobs, Formats: ecosystem.For}).Deploy(t.Context(), item.Deploy{
			Target: item.Target{Repo: up, Cached: true, Path: "org/cached.jar"}, Body: bytes.NewReader([]byte("cached")),
		}); err != nil {
			t.Fatal(err)
		}
		body := w.signed(appContent, "")

		got := w.created("alice", "virt/"+appPath, body)
		folder := register.Folder(appPath, sha256Hex(appContent))
		uri, _ := got["uri"].(string)
		if got["repository"] != "libs-local" || got["path"] != appPath || !strings.HasPrefix(uri, "libs-local/"+folder+"/") {
			t.Errorf("created through the virtual repository: %v, want the member's evidence", got)
		}
		for _, p := range []string{"virt/" + appPath, "libs-local/" + appPath} {
			if list := w.listed("alice", p); len(list) != 1 || !reflect.DeepEqual(list[0], any(got)) {
				t.Errorf("GET %s: %v, want the record created through the virtual repository", p, list)
			}
		}
		refused(t, "the same document through the member", w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", body), 409, "")

		// A file no member holds and one alice may not read.
		private := envelopeOf(statementFor(sha256Hex("private"), ""), "", w.sign(statementFor(sha256Hex("private"), ""), "signer"))
		refused(t, "a file no member holds", w.send(http.MethodPost, subjectBase+"virt/org/none.jar", "alice", body), 404,
			"File not found: virt/org/none.jar")
		refused(t, "a file alice may not read", w.send(http.MethodPost, subjectBase+"virt/private/app.jar", "alice", private), 404,
			"File not found: virt/private/app.jar")
		refused(t, "carol creates through the virtual repository", w.send(http.MethodPost, subjectBase+"virt/"+appPath, "carol", body), 404,
			"File not found: virt/"+appPath)
		// Read without Annotate.
		refused(t, "bob creates through the virtual repository", w.send(http.MethodPost, subjectBase+"virt/"+appPath, "bob", body), 403, "Forbidden")
		for name, c := range map[string]struct{ user, p string }{
			"a file no member holds":    {"alice", "virt/org/none.jar"},
			"a file alice may not read": {"alice", "virt/private/app.jar"},
			"carol, who reads nothing":  {"carol", "virt/" + appPath},
		} {
			rec := w.must(w.send(http.MethodGet, subjectBase+c.p, c.user, ""), http.StatusOK)
			if strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` {
				t.Errorf("read through the virtual repository, %s: %s, want an empty list", name, rec.Body)
			}
		}
		if list := w.listed("bob", "virt/"+appPath); len(list) != 1 {
			t.Errorf("bob reads through the virtual repository: %v", list)
		}

		// Only the remote's cache holds it.
		cached := envelopeOf(statementFor(sha256Hex("cached"), ""), "", w.sign(statementFor(sha256Hex("cached"), ""), "signer"))
		// alice holds nothing on up, so the file is one no member holds.
		refused(t, "alice creates on a cached file through the virtual repository",
			w.send(http.MethodPost, subjectBase+"virt/org/cached.jar", "alice", cached), 404, "File not found: virt/org/cached.jar")
		refused(t, "alice creates on a cached file", w.send(http.MethodPost, subjectBase+"up/org/cached.jar", "alice", cached), 403, "Forbidden")
		refused(t, "alice reads a cached file's evidence", w.send(http.MethodGet, subjectBase+"up/org/cached.jar", "alice", ""), 403, "Forbidden")
		inCache := w.created("admin", "virt/org/cached.jar", cached)
		cachedURI, _ := inCache["uri"].(string)
		if inCache["repository"] != "up" || inCache["path"] != "org/cached.jar" ||
			!strings.HasPrefix(cachedURI, "up/"+register.Folder("org/cached.jar", sha256Hex("cached"))+"/") {
			t.Errorf("created on a cached file through the virtual repository: %v, want the remote repository's evidence", inCache)
		}
		refused(t, "the same document in the remote repository", w.send(http.MethodPost, subjectBase+"up/org/cached.jar", "admin", cached), 409, "")
		for _, p := range []string{"up/org/cached.jar", "up-cache/org/cached.jar", "virt/org/cached.jar"} {
			if list := w.listed("admin", p); len(list) != 1 || !reflect.DeepEqual(list[0], any(inCache)) {
				t.Errorf("GET %s: %v, want the record created on the cached file", p, list)
			}
		}
		if list := w.listed("alice", "virt/org/cached.jar"); len(list) != 0 {
			t.Errorf("alice reads a cached file's evidence through the virtual repository: %v", list)
		}

		// A federated repository.
		w.put("fed-local/"+appPath, appContent)
		fed := w.created("admin", "fed-local/"+appPath, body)
		if fed["repository"] != "fed-local" || fed["verified"] != true {
			t.Errorf("created in a federated repository: %v", fed)
		}
		if list := w.listed("admin", "fed-local/"+appPath); len(list) != 1 {
			t.Errorf("read in a federated repository: %v", list)
		}
		refused(t, "alice creates in the federated repository", w.send(http.MethodPost, subjectBase+"fed-local/"+appPath, "alice", body), 403, "Forbidden")
		if n := len(w.records()); n != 3 {
			t.Errorf("%d records stored, want the member's, the remote repository's and the federated repository's", n)
		}
	})
}

// failingRecords is a store whose evidence records refuse every create,
// after the evidence file and the attachment were written.
type failingRecords struct {
	harness.Store
	fail *bool
}

var errRecordStore = errors.New("the record store failed")

func (s failingRecords) EvidenceRecords() port.EvidenceStore {
	return failingCreates{s.Store.EvidenceRecords(), s.fail}
}

type failingCreates struct {
	port.EvidenceStore
	fail *bool
}

func (c failingCreates) Create(ctx context.Context, e evidenceapi.Evidence) error {
	if *c.fail {
		return errRecordStore
	}
	return c.EvidenceStore.Create(ctx, e) //nolint:wrapcheck // the wrapped store's error is the answer
}

// TestAccEvidenceRecordAndFileCommitTogether: the evidence file, the
// attachment and the record are one transaction. When the record cannot
// be stored, after both files were written, the create fails and none of
// the three exists; the same request then succeeds and all three do.
func TestAccEvidenceRecordAndFileCommitTogether(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		fail := false
		w := newFileWorld(t, st, func(c *harness.Config) { c.Store = failingRecords{Store: st, fail: &fail} })
		w.put("libs-local/org/reports/scan.pdf", "report")
		payload := statementFor(sha256Hex(appContent), "")
		body := envelopeOf(payload, `,"attachments":[{"repository":"libs-local","path":"org/reports/scan.pdf","sha256":"`+
			sha256Hex("report")+`"}]`, w.sign(payload, "signer"))
		before := w.state()

		fail = true
		rec := w.send(http.MethodPost, subjectBase+"libs-local/"+appPath, "alice", body)
		refused(t, "a create whose record cannot be stored", rec, 500, "")
		if strings.Contains(rec.Body.String(), errRecordStore.Error()) {
			t.Errorf("the 500 names the fault: %s", rec.Body)
		}
		if after := w.state(); !reflect.DeepEqual(after, before) {
			t.Fatalf("the failed create left\n%+v, want\n%+v", after, before)
		}
		if list := w.listed("alice", "libs-local/"+appPath); len(list) != 0 {
			t.Errorf("the failed create is listed: %v", list)
		}

		fail = false
		got := w.created("alice", "libs-local/"+appPath, body)
		evidenceFiles := 0
		for _, line := range w.tree("libs-local") {
			if strings.HasPrefix(line, ".evidence/") && !strings.HasSuffix(line, "/") {
				evidenceFiles++
			}
		}
		if n := len(w.records()); n != 1 || evidenceFiles != 2 || got["verified"] != true {
			t.Errorf("after the retry: %d records and %d evidence files, verified %v; want 1, 2 and true", n, evidenceFiles, got["verified"])
		}
	})
}
