package service_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitCreateStoresEvidence: a signed envelope becomes a record, a file
// with the request's bytes and the properties that describe the record,
// under the names the register gives.
func TestUnitCreateStoresEvidence(t *testing.T) {
	w := newWorld(t)
	body := w.envelope(statement(strings.ToUpper(sha("content")), `,"stage":"dev","createdBy":"mallory","createdAt":"2020-01-01T00:00:00.000Z"`), "signer", "")
	got, err := w.create(alice(), "libs-local", "/"+subjectPath+"/", body)
	if err != nil {
		t.Fatal(err)
	}
	folder := register.Folder(subjectPath, sha("content"))
	name := "slsa-provenance-" + "1772366400000" + "-" + sha(string(body))[:8] + ".json"
	want := evidenceapi.Evidence{
		ID: register.ID("libs-local", folder+"/"+name),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectArtifact, Repository: "libs-local", Path: subjectPath, SHA256: sha("content"),
		},
		Name: name, Path: folder + "/" + name, SHA256: sha(string(body)), Size: int64(len(body)),
		PredicateType: slsa, PredicateSlug: "slsa-provenance", PredicateCategory: "Workflow",
		ProviderID: "ci", Stage: "dev", CreatedAt: clock, CreatedBy: "alice",
		Verdict: evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp-signer", DecidedAt: clock,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("created\n%+v, want\n%+v", got, want)
	}
	if recs := w.records(); len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Errorf("stored records %+v, want the created one", recs)
	}
	file, ok := w.files.stored["libs-local/"+want.Path]
	if !ok || string(file.Content) != string(body) || file.CreatedBy != "alice" ||
		!reflect.DeepEqual(file.Properties, facts.Of(want)) {
		t.Errorf("stored file %+v, want the request's bytes with the record's properties", file)
	}
	rebuilt, err := facts.RecordOf("libs-local", want.Path, want.SHA256, want.Size, file.Properties)
	if err != nil || !reflect.DeepEqual(rebuilt, want) {
		t.Errorf("rebuilt from the file\n%+v, %v; want\n%+v", rebuilt, err, want)
	}

	list, err := w.svc.BySubject(alice(), "libs-local", subjectPath, service.SubjectQuery{})
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], want) {
		t.Errorf("read by subject %+v, %v; want the created record", list, err)
	}
}

// TestUnitCreateVerdicts: a document whose signature does not verify is
// stored with its reason. A Sigstore bundle is stored in a file named as a
// bundle and judged whole: one signed with a key by the trusted key its
// hint names, and one with a certificate by the trust roots and the signer
// rules.
func TestUnitCreateVerdicts(t *testing.T) {
	w := newWorld(t)
	payload := statement(sha("content"), "")
	unknown, err := w.create(alice(), "libs-local", subjectPath, w.envelope(payload, "nobody", ""))
	if err != nil || unknown.Verdict.Reason != evidenceapi.ReasonUnknownKey || unknown.Verdict.Verified() ||
		unknown.Verdict.KeyAlias != "nobody" {
		t.Errorf("unknown key: %+v, %v", unknown.Verdict, err)
	}

	bundle := func(hint string, sig []byte) []byte {
		return []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"` +
			hint + `"}},"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
			`","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]}}`)
	}
	good := ed25519.Sign(w.priv, attest.PAE(attest.PayloadType, payload))
	for _, tc := range []struct {
		name string
		body []byte
		want evidenceapi.Verdict
	}{
		{"a hint no trusted key has", bundle("bundle-key", good), evidenceapi.Verdict{
			Signature: evidenceapi.SignatureUnchecked, KeyAlias: "bundle-key", Reason: evidenceapi.ReasonUnknownKey, DecidedAt: clock,
		}},
		{"a signature the hinted key did not make", bundle("signer", []byte("sig")), evidenceapi.Verdict{
			Signature: evidenceapi.SignatureInvalid, KeyAlias: "signer", Reason: evidenceapi.ReasonSignatureMismatch, DecidedAt: clock,
		}},
		{"the hinted trusted key's signature", bundle("signer", good), evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, KeyAlias: "signer", KeyFingerprint: "fp-signer", DecidedAt: clock,
		}},
	} {
		got, err := w.create(alice(), "libs-local", subjectPath, tc.body)
		if err != nil || got.Verdict != tc.want || !strings.HasSuffix(got.Name, ".sigstore.json") {
			t.Errorf("%s: %+v named %q, %v; want %+v in a .sigstore.json file", tc.name, got.Verdict, got.Name, err, tc.want)
		}
	}
	// A key-signed bundle without a hint is refused by the parser.
	_, err = w.create(alice(), "libs-local", subjectPath, bundle("", good))
	wantRefusal(t, "a bundle without a hint", err, 400, "bundle")
	// The trusted keys cannot be read: no verdict, so no evidence.
	before := len(w.records())
	if _, err = w.create(alice(), "libs-local", subjectPath, bundle("broken", good)); !errors.Is(err, errBoom) || len(w.records()) != before {
		t.Errorf("a failing key read: %v with %d records, want the store's error and %d", err, len(w.records()), before)
	}

	// Certificate-signed bundles, first on a server without a trust root.
	const issuer, workflow = "https://issuer.test", "https://ci.test/app/release@refs/heads/main"
	services := attesttest.NewServices()
	authority := attesttest.NewAuthority("trusted", true)
	rootDoc := authority.RootJSON(services.Log(), nil)
	roots, err := attest.LoadRoots(rootDoc)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := verify.NewSigners([]verify.SignerRule{{Name: "release", Issuer: issuer, Subject: workflow}})
	if err != nil {
		t.Fatal(err)
	}
	certified := func(subject string) []byte {
		return services.BundleJSON(attesttest.Spec{From: authority, Logged: true, Payload: payload, Signer: subject, OIDCIssuer: issuer})
	}
	got, err := w.create(alice(), "libs-local", subjectPath, certified(workflow))
	if want := (evidenceapi.Verdict{
		Signature: evidenceapi.SignatureUnchecked, Reason: evidenceapi.ReasonNoTrustRoot, DecidedAt: clock,
	}); err != nil || got.Verdict != want {
		t.Errorf("no trust root: %+v, %v; want %+v", got.Verdict, err, want)
	}

	w.svc.Judge.Roots, w.svc.Judge.Signers = roots, rules
	identified := func(subject string) evidenceapi.Verdict {
		return evidenceapi.Verdict{
			Signature: evidenceapi.SignatureValid, CertificateIssuer: issuer, CertificateSubject: subject,
			TrustRootDigest: sha(string(bytes.TrimSpace(rootDoc))), DecidedAt: clock,
		}
	}
	trusted := identified(workflow)
	trusted.SignerRule = "release"
	got, err = w.create(alice(), "libs-local", subjectPath, certified(workflow))
	if err != nil || got.Verdict != trusted || !got.Verdict.Verified() || !strings.HasSuffix(got.Name, ".sigstore.json") {
		t.Errorf("a trusted signer: %+v named %q, %v; want %+v", got.Verdict, got.Name, err, trusted)
	}
	// What is stored is what was decided: the record and the file's
	// property both carry the rule and the signer.
	if stored := w.files.stored["libs-local/"+got.Path]; !reflect.DeepEqual(stored.Properties, facts.Of(got)) {
		t.Errorf("the bundle's file holds %v, want the record's properties", stored.Properties)
	}
	const stranger = "https://ci.test/other/release@refs/heads/main"
	other := identified(stranger)
	other.Reason = evidenceapi.ReasonSignerNotTrusted
	got, err = w.create(alice(), "libs-local", subjectPath, certified(stranger))
	if err != nil || got.Verdict != other || got.Verdict.Verified() {
		t.Errorf("another signer of the same root: %+v, %v; want %+v", got.Verdict, err, other)
	}
}

// TestUnitCreateSubjects: who may create, in each class of repository, and
// what each refusal answers.
func TestUnitCreateSubjects(t *testing.T) {
	w := newWorld(t)
	w.files.invalid["libs-local/org"] = true
	w.files.invalid["virt/dir"] = true
	w.file("fed-local", "f.bin", "content")
	w.file("up", "cached.bin", "content")
	w.file("up", "other.bin", "content")
	w.files.located["virt/other.bin"] = w.files.subjects["up/other.bin"]
	remote := as("ray", grant{accessapi.ResourceArtifact, "up", "", create})
	w.file("artifactory-build-info", "app/1-1.json", "content")
	w.files.located["virt/gone.bin"] = artifactsapi.EvidenceSubject{Repository: "deleted", Path: "gone.bin", SHA256: sha("content")}
	body := w.signed()
	readOnly := as("bob", grant{accessapi.ResourceArtifact, "libs-local", "", read})
	nothing := as("carol")
	anonymous := accessapi.WithCaller(context.Background(), kernel.Principal{Name: "anonymous", Anonymous: true}, decider())
	builder := as("dave", grant{accessapi.ResourceBuild, "artifactory-build-info", "app/", create})
	artifactsOnly := as("erin", grant{accessapi.ResourceArtifact, "artifactory-build-info", "", create})
	fed := as("fay", grant{accessapi.ResourceArtifact, "fed-local", "", create})

	for _, tc := range []struct {
		name       string
		ctx        context.Context //nolint:containedctx // a table of callers
		repo, path string
		status     int
		text       string
	}{
		{"an unknown repository", alice(), "nowhere", subjectPath, 404, "Repository nowhere not found"},
		{"an unknown repository, no rights", nothing, "nowhere", subjectPath, 404, "Repository nowhere not found"},
		{"no rights", nothing, "libs-local", subjectPath, 403, "Forbidden"},
		{"no rights, missing file", nothing, "libs-local", "none.bin", 403, "Forbidden"},
		{"read without annotate", readOnly, "libs-local", subjectPath, 403, "Forbidden"},
		{"read without annotate, missing file", readOnly, "libs-local", "none.bin", 403, "Forbidden"},
		{"anonymous", anonymous, "libs-local", subjectPath, 401, ""},
		{"a missing file", alice(), "libs-local", "none.bin", 404, "File not found: libs-local/none.bin"},
		{"a folder", alice(), "libs-local", "org", 400, "libs-local/org is not a file"},
		{"a remote repository, no rights", alice(), "up", "cached.bin", 403, "Forbidden"},
		{"a remote repository's cache, no rights", alice(), "up-cache", "cached.bin", 403, "Forbidden"},
		{"a file a remote repository has not cached", remote, "up", "none.bin", 404, "File not found: up/none.bin"},
		{"the cache of a repository that is not remote", alice(), "libs-local-cache", subjectPath, 404, "Repository libs-local-cache not found"},
		{"the cache of no repository", alice(), "nowhere-cache", subjectPath, 404, "Repository nowhere-cache not found"},
		{"a virtual's cached file, no rights in the remote", alice(), "virt", "other.bin", 404, "File not found: virt/other.bin"},
		{"a virtual's missing file", alice(), "virt", "none.bin", 404, "File not found: virt/none.bin"},
		{"a virtual's unreadable file", nothing, "virt", subjectPath, 404, "File not found: virt/" + subjectPath},
		{"a virtual's file, read without annotate", readOnly, "virt", subjectPath, 403, "Forbidden"},
		{"a virtual's file, anonymous with nothing", anonymous, "virt", subjectPath, 404, "File not found"},
		{"a virtual's folder", alice(), "virt", "dir", 400, "virt/dir is not a file"},
		{"a virtual's file in a member that is gone", alice(), "virt", "gone.bin", 404, "File not found: virt/gone.bin"},
		{"a build document, artifact rights", artifactsOnly, "artifactory-build-info", "app/1-1.json", 403, "Forbidden"},
	} {
		_, err := w.create(tc.ctx, tc.repo, tc.path, body)
		wantRefusal(t, tc.name, err, tc.status, tc.text)
	}
	if recs := w.records(); len(recs) != 0 || len(w.files.stored) != 0 {
		t.Fatalf("the refusals stored %d records and %d files", len(recs), len(w.files.stored))
	}

	// Through the virtual repository the evidence is the member's.
	via, err := w.create(alice(), "virt", subjectPath, body)
	if err != nil || via.Subject.Repository != "libs-local" || via.Subject.Type != evidenceapi.SubjectArtifact {
		t.Errorf("through the virtual repository: %+v, %v", via.Subject, err)
	}
	federated, err := w.create(fed, "fed-local", "f.bin", w.envelope(statement(sha("content"), ""), "signer", ""))
	if err != nil || federated.Subject.Repository != "fed-local" {
		t.Errorf("in a federated repository: %+v, %v", federated.Subject, err)
	}
	// A remote repository's cached file, named by the cache's key and
	// through the virtual repository: the evidence is the remote's, under
	// its own key (P23 decision 71, #2783).
	cached, err := w.create(remote, "up-cache", "cached.bin", body)
	if err != nil || cached.Subject.Repository != "up" || cached.Subject.Path != "cached.bin" {
		t.Errorf("in a remote repository's cache: %+v, %v", cached.Subject, err)
	}
	viaCache, err := w.create(remote, "virt", "other.bin", body)
	if err != nil || viaCache.Subject.Repository != "up" {
		t.Errorf("a cached file through the virtual repository: %+v, %v", viaCache.Subject, err)
	}
	upReader := as("uma", grant{accessapi.ResourceArtifact, "up", "", read})
	for _, key := range []string{"up", "up-cache"} {
		got, err := w.svc.BySubject(upReader, key, "cached.bin", service.SubjectQuery{})
		if err != nil || len(got) != 1 || got[0].ID != cached.ID {
			t.Errorf("a read of %s/cached.bin: %+v, %v; want the evidence created there", key, got, err)
		}
	}
	_, err = w.svc.BySubject(alice(), "up", "cached.bin", service.SubjectQuery{})
	wantRefusal(t, "a read in a remote repository without rights", err, 403, "Forbidden")
	if got, err := w.svc.BySubject(upReader, "up", "none.bin", service.SubjectQuery{}); err != nil || len(got) != 0 {
		t.Errorf("a read of a file the remote has not cached: %+v, %v; want none", got, err)
	}
	// Revoked under the cache's key: the record is the remote's.
	if err := w.svc.Revoke(as("rex", grant{accessapi.ResourceArtifact, "up", "", revoke}), "up-cache", "cached.bin", cached.Name); err != nil {
		t.Fatal(err)
	}
	if got := w.stored(cached.ID); got.RevokedAt.IsZero() || got.RevokedBy != "rex" {
		t.Errorf("revoked in a remote repository: %+v", got)
	}
	// A build's document is judged, and recorded, as a build.
	build, err := w.create(builder, "artifactory-build-info", "app/1-1.json", body)
	if err != nil || build.Subject.Type != evidenceapi.SubjectBuild {
		t.Errorf("a build document: %+v, %v", build.Subject, err)
	}

	// An edge node takes no evidence, before anything else is asked.
	w.svc.EdgeRole = true
	_, err = w.create(nothing, "nowhere", subjectPath, body)
	wantRefusal(t, "an edge node", err, 403, "edge node")
	w.svc.EdgeRole = false

	if _, err := w.create(context.Background(), "libs-local", subjectPath, body); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no principal: %v, want kernel.ErrUnauthenticated", err)
	}
	w.repos.fail["libs-local"] = errBoom
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing repository read: %v", err)
	}
	delete(w.repos.fail, "libs-local")
	w.files.fail["subject"] = errBoom
	if _, err := w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
		t.Errorf("a failing subject read: %v", err)
	}
}

// TestUnitCreateRefusesBadDocuments: each malformed body, and a statement
// about other content, is a 400 that stores nothing.
func TestUnitCreateRefusesBadDocuments(t *testing.T) {
	w := newWorld(t)
	good := statement(sha("content"), "")
	twoSubjects := []byte(strings.Replace(string(good), `"subject":[`, `"subject":[{"name":"x","digest":{"sha256":"`+sha("content")+`"}},`, 1))
	sha512Only := []byte(strings.Replace(string(good), `"sha256"`, `"sha512"`, 1))
	for name, tc := range map[string]struct {
		body []byte
		text string
	}{
		"an empty body":            {nil, "not a JSON object"},
		"text":                     {[]byte("evidence"), "not a JSON object"},
		"a list":                   {[]byte(`[]`), "not a JSON object"},
		"null":                     {[]byte(`null`), "not a JSON object"},
		"an OCI bundle":            {[]byte(`{"type":"oci.bundle","payload":"e30="}`), "oci.bundle"},
		"no signatures":            {[]byte(`{"payload":"e30=","payloadType":"application/vnd.in-toto+json"}`), "no signature"},
		"another payload type":     {[]byte(strings.Replace(string(w.envelope(good, "signer", "")), "vnd.in-toto+json", "json", 1)), "payloadType"},
		"a repeated member":        {[]byte(strings.Replace(string(w.envelope(good, "signer", "")), `{"payload"`, `{"payload":"e30=","payload"`, 1)), "repeats a member"},
		"a malformed bundle":       {[]byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`), "bundle"},
		"a statement of two":       {w.envelope(twoSubjects, "signer", ""), "exactly one subject"},
		"a payload of no kind":     {w.envelope([]byte(`{"subject":[]}`), "signer", ""), "_type"},
		"other content":            {w.envelope(statement(sha("other"), ""), "signer", ""), "is not the file's sha256"},
		"no sha256 digest":         {w.envelope(sha512Only, "signer", ""), "is not the file's sha256"},
		"attachments of no list":   {w.envelope(good, "signer", `,"attachments":{}`), "not a list"},
		"two attachments":          {w.envelope(good, "signer", `,"attachments":[{"repository":"a","path":"b","sha256":"c"},{"repository":"a","path":"b","sha256":"c"}]`), "more than one"},
		"an attachment of no path": {w.envelope(good, "signer", `,"attachments":[{"repository":"a","sha256":"c"}]`), "needs a repository"},
	} {
		_, err := w.create(alice(), "libs-local", subjectPath, tc.body)
		wantRefusal(t, name, err, 400, tc.text)
	}
	if recs := w.records(); len(recs) != 0 || len(w.files.stored) != 0 {
		t.Errorf("the refusals stored %d records and %d files", len(recs), len(w.files.stored))
	}
}

// TestUnitCreateAttachments: an attachment is checked against the caller's
// rights, its file and the statement, copied by digest beside the document,
// and shared by a second document of the subject.
func TestUnitCreateAttachments(t *testing.T) {
	w := newWorld(t)
	report := w.file("libs-local", "reports/scan.pdf", "report")
	w.file("fed-local", "secret.pdf", "secret")
	w.files.located["virt/reports/scan.pdf"] = report
	input := func(repository, p, digest string) string {
		return `,"attachments":[{"repository":"` + repository + `","path":"` + p + `","sha256":"` + digest + `"}]`
	}
	named := func(digest string) string {
		return `,"attachments":[{"name":"other.txt","sha256":"` + sha("else") + `"},{"name":"dir/Scan Report.pdf","sha256":"` +
			digest + `","type":"application/pdf"}]`
	}
	for name, body := range map[string][]byte{
		"an unreadable source":       w.envelope(statement(sha("content"), ""), "signer", input("fed-local", "secret.pdf", sha("secret"))),
		"a missing source":           w.envelope(statement(sha("content"), ""), "signer", input("libs-local", "none.pdf", sha("report"))),
		"an unknown repository":      w.envelope(statement(sha("content"), ""), "signer", input("nowhere", "scan.pdf", sha("report"))),
		"a remote repository":        w.envelope(statement(sha("content"), ""), "signer", input("up", "scan.pdf", sha("report"))),
		"another digest":             w.envelope(statement(sha("content"), ""), "signer", input("libs-local", "reports/scan.pdf", sha("else"))),
		"a virtual's deleted member": w.envelope(statement(sha("content"), ""), "signer", input("virt", "gone.pdf", sha("report"))),
		"a digest the statement lacks": w.envelope(statement(sha("content"), `,"attachments":[{"name":"x","sha256":"`+sha("else")+`"}]`), "signer",
			input("libs-local", "reports/scan.pdf", sha("report"))),
	} {
		if name == "a virtual's deleted member" {
			w.files.located["virt/gone.pdf"] = artifactsapi.EvidenceSubject{Repository: "deleted", Path: "gone.pdf", SHA256: sha("report")}
		}
		_, err := w.create(alice(), "libs-local", subjectPath, body)
		text := "the attachment is not a file the caller can read"
		if name == "a digest the statement lacks" {
			text = "the statement names no attachment"
		}
		wantRefusal(t, name, err, 400, text)
	}
	if len(w.records()) != 0 || len(w.files.stored) != 0 {
		t.Fatalf("the refusals stored %d records and %d files", len(w.records()), len(w.files.stored))
	}

	folder := register.Folder(subjectPath, sha("content"))
	// The statement names it: its name and type are the statement's, and
	// the digest is compared without regard to case.
	first, err := w.create(alice(), "libs-local", subjectPath, w.envelope(statement(sha("content"), named(strings.ToUpper(sha("report")))),
		"signer", input("virt", "reports/scan.pdf", strings.ToUpper(sha("report")))))
	stored := folder + "/attachments/" + sha("report") + "-" + sha("report")[:32] + "-Scan Report.pdf"
	want := []evidenceapi.Attachment{{Name: "dir/Scan Report.pdf", SHA256: sha("report"), Type: "application/pdf", Path: stored}}
	if err != nil || !reflect.DeepEqual(first.Attachments, want) {
		t.Fatalf("attachment %+v, %v; want %+v", first.Attachments, err, want)
	}
	copied := w.files.stored["libs-local/"+stored]
	if copied.SHA256 != sha("report") || copied.Content != nil || copied.CreatedBy != "alice" ||
		!reflect.DeepEqual(copied.Properties, facts.OfAttachment(subjectPath)) {
		t.Errorf("copied attachment %+v, want it stored by digest with the subject's path", copied)
	}
	// Another document of the subject brings the same file under the same
	// name: it is shared, not stored again.
	puts := len(w.files.puts)
	second, err := w.create(alice(), "libs-local", subjectPath,
		w.envelope(statement(sha("content"), `,"stage":"second"`+named(sha("report"))), "signer", input("libs-local", "reports/scan.pdf", sha("report"))))
	if err != nil || !reflect.DeepEqual(second.Attachments, want) || len(w.files.puts) != puts+1 {
		t.Errorf("shared attachment %+v, %v, %d files put; want the first one's and the document alone put",
			second.Attachments, err, len(w.files.puts)-puts)
	}
	// The statement lists none: the name is the source file's and there is
	// no type.
	w.file("libs-local", "plain.bin", "plain content")
	unnamed, err := w.create(alice(), "libs-local", "plain.bin",
		w.envelope(statement(sha("plain content"), ""), "signer", input("libs-local", "reports/scan.pdf", sha("report"))))
	wantPath := register.Folder("plain.bin", sha("plain content")) + "/attachments/" + sha("report") + "-" + sha("report")[:32] + "-scan.pdf"
	if err != nil || len(unnamed.Attachments) != 1 ||
		unnamed.Attachments[0] != (evidenceapi.Attachment{Name: "scan.pdf", SHA256: sha("report"), Path: wantPath}) {
		t.Errorf("unnamed attachment %+v, %v", unnamed.Attachments, err)
	}
	// A statement entry without a name keeps the source file's.
	w.file("libs-local", "third.bin", "third content")
	noName, err := w.create(alice(), "libs-local", "third.bin",
		w.envelope(statement(sha("third content"), `,"attachments":[{"name":"","sha256":"`+sha("report")+`","type":"text/plain"}]`),
			"signer", input("libs-local", "reports/scan.pdf", sha("report"))))
	if err != nil || len(noName.Attachments) != 1 || noName.Attachments[0].Name != "scan.pdf" || noName.Attachments[0].Type != "text/plain" {
		t.Errorf("attachment without a name %+v, %v", noName.Attachments, err)
	}
}

// failingRecords is a store whose records fail the named call.
type failingRecords struct {
	port.Store
	fail string
}

func (f failingRecords) EvidenceRecords() port.EvidenceStore {
	return failingEvidence{f.Store.EvidenceRecords(), f.fail}
}

type failingEvidence struct {
	port.EvidenceStore
	fail string
}

func (f failingEvidence) Create(ctx context.Context, e evidenceapi.Evidence) error {
	if f.fail == "create" {
		return errBoom
	}
	return f.EvidenceStore.Create(ctx, e)
}

func (f failingEvidence) Search(ctx context.Context, q evidenceapi.Query, p kernel.Page) ([]evidenceapi.Evidence, string, error) {
	if f.fail == "search" {
		return nil, "", errBoom
	}
	return f.EvidenceStore.Search(ctx, q, p)
}

// TestUnitCreateTransaction: what the transaction decides. The caller's
// authority is asked again, the locked subject's digest decides, a
// duplicate is refused, and a failure of any write is the create's.
func TestUnitCreateTransaction(t *testing.T) {
	w := newWorld(t)
	body := w.signed()

	// The request's decider allows; the authority inside the transaction no
	// longer does.
	w.current = decider()
	_, err := w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "a permission removed during the request", err, 403, "Forbidden")
	w.current = nil

	// Overwritten between the first read and the lock.
	w.files.beforeLock = func() { w.file("libs-local", subjectPath, "newer content") }
	_, err = w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "a subject overwritten during the request", err, 400, "is not the file's sha256")
	w.files.beforeLock = nil
	w.file("libs-local", subjectPath, "content")

	for call, tc := range map[string]struct {
		err    error
		status int
		text   string
	}{
		"deleted before the lock":      {kernel.ErrNotFound, 404, "File not found: libs-local/" + subjectPath},
		"a folder by the time of lock": {kernel.ErrInvalid, 400, "is not a file"},
		"replaced again and again":     {kernel.ErrConflict, 409, "changed during the request"},
	} {
		w.files.fail["lock"] = tc.err
		_, err = w.create(alice(), "libs-local", subjectPath, body)
		wantRefusal(t, call, err, tc.status, tc.text)
	}
	for call, fail := range map[string]string{"a failing lock": "lock", "a failing look for the file": "open", "a failing file write": "put"} {
		w.files.fail = map[string]error{fail: errBoom}
		if _, err = w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v, want the store's error", call, err)
		}
	}
	w.files.fail = map[string]error{}
	if len(w.records()) != 0 {
		t.Fatalf("the refusals stored %d records", len(w.records()))
	}

	for _, fail := range []string{"search", "create"} {
		w.svc.Store = failingRecords{w.st, fail}
		w.files.stored = map[string]artifactsapi.EvidenceFile{}
		if _, err = w.create(alice(), "libs-local", subjectPath, body); !errors.Is(err, errBoom) {
			t.Errorf("a failing record %s: %v, want the store's error", fail, err)
		}
	}
	w.svc.Store = w.st
	w.files.stored = map[string]artifactsapi.EvidenceFile{}

	// The trusted keys cannot be read: no verdict, so no evidence.
	_, err = w.create(alice(), "libs-local", subjectPath, w.envelope(statement(sha("content"), ""), "broken", ""))
	if !errors.Is(err, errBoom) || len(w.files.stored) != 0 {
		t.Errorf("a failing key read: %v with %d files stored", err, len(w.files.stored))
	}

	first, err := w.create(alice(), "libs-local", subjectPath, body)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.create(alice(), "libs-local", subjectPath, body)
	wantRefusal(t, "the same document again", err, 409, "already holds this evidence")
	if len(w.records()) != 1 || len(w.files.stored) != 1 {
		t.Errorf("after the duplicate: %d records and %d files", len(w.records()), len(w.files.stored))
	}

	// A different document whose name is taken gets the next millisecond.
	other := w.envelope(statement(sha("content"), `,"stage":"qa"`), "signer", "")
	taken := register.Folder(subjectPath, sha("content")) + "/" + register.FileName("slsa-provenance", clock, sha(string(other)), false)
	w.files.stored["libs-local/"+taken] = artifactsapi.EvidenceFile{}
	second, err := w.create(alice(), "libs-local", subjectPath, other)
	wantName := register.FileName("slsa-provenance", clock.Add(time.Millisecond), sha(string(other)), false)
	if err != nil || second.Name != wantName || second.ID == first.ID || !second.CreatedAt.Equal(clock) {
		t.Errorf("a document whose name is taken: %q at %v, %v; want %q at the request's time", second.Name, second.CreatedAt, err, wantName)
	}

	// An attachment whose content went after it was read, and one whose
	// copy fails.
	w.file("libs-local", "scan.pdf", "report")
	withAttachment := w.envelope(statement(sha("content"), `,"stage":"att"`), "signer",
		`,"attachments":[{"repository":"libs-local","path":"scan.pdf","sha256":"`+sha("report")+`"}]`)
	w.files.fail["put attachment"] = kernel.ErrInvalid
	_, err = w.create(alice(), "libs-local", subjectPath, withAttachment)
	wantRefusal(t, "an attachment that went", err, 400, "the attachment is not a file")
	w.files.fail["put attachment"] = errBoom
	if _, err = w.create(alice(), "libs-local", subjectPath, withAttachment); !errors.Is(err, errBoom) {
		t.Errorf("a failing attachment copy: %v", err)
	}
	w.files.fail = map[string]error{"open": errBoom}
	if _, err = w.create(alice(), "libs-local", subjectPath, withAttachment); !errors.Is(err, errBoom) {
		t.Errorf("a failing look for the attachment: %v", err)
	}
}
