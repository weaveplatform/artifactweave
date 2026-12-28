package npmhttp_test

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// slsa is the predicate type of the bundles here.
const slsa = "https://slsa.dev/provenance/v1"

// statementOf is the in-toto statement npm publish --provenance makes for
// tarball as name at version.
func statementOf(name, version string, tarball []byte) map[string]any {
	sum := sha512.Sum512(tarball)
	return map[string]any{
		"_type": "https://in-toto.io/Statement/v1",
		"subject": []any{map[string]any{
			"name":   "pkg:npm/" + strings.Replace(name, "@", "%40", 1) + "@" + version,
			"digest": map[string]string{"sha512": hex.EncodeToString(sum[:])},
		}},
		"predicateType": slsa,
	}
}

// bundleOf is a bundle around statement, whose signature is no real one:
// nothing here checks it.
func bundleOf(t *testing.T, statement map[string]any) string {
	t.Helper()
	payload := encodeDoc(t, statement)
	return string(encodeDoc(t, map[string]any{
		"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"dsseEnvelope": map[string]any{
			"payload": payload, "payloadType": "application/vnd.in-toto+json",
			"signatures": []any{map[string]string{"sig": "c2ln"}},
		},
	}))
}

// attach adds bundle to doc as npm publish --provenance sends it: under the
// tarball attachment's name with .sigstore for .tgz, as text.
func attach(doc map[string]any, name, version, bundle string) {
	doc["_attachments"].(map[string]any)[name+"-"+version+npmfmt.AttestationSuffix] = map[string]any{
		"content_type": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"data":         bundle, "length": len(bundle),
	}
}

func (f *fixture) sendDoc(t *testing.T, name, user string, doc map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.send("PUT", registry+escapeName(name), user, bytes.NewReader(encodeDoc(t, doc)))
}

// publishAttested publishes name at version with its bundle, as writer, and
// returns the bundle.
func (f *fixture) publishAttested(t *testing.T, name, version string) string {
	t.Helper()
	tgz := tarball(manifestOf(name, version))
	bundle := bundleOf(t, statementOf(name, version, tgz))
	doc := publishDoc(name, version, tgz, nil)
	attach(doc, name, version, bundle)
	wantStatus(t, f.sendDoc(t, name, "writer", doc), http.StatusCreated)
	return bundle
}

// wantNeither fails when the tarball or the bundle of name at version is
// stored.
func (f *fixture) wantNeither(t *testing.T, name, version string) {
	t.Helper()
	for _, p := range []string{npmfmt.CanonicalPath(name, version), npmfmt.AttestationPath(name, version)} {
		if _, err := f.db.Items().Get(t.Context(), "npm-local", false, p); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s: %v, want it absent", p, err)
		}
	}
}

// stored is the content npm-local holds at path.
func (f *fixture) stored(t *testing.T, path string) string {
	t.Helper()
	it, err := f.db.Items().Get(t.Context(), "npm-local", false, path)
	if err != nil {
		t.Fatal(err)
	}
	rc, _, err := f.items.Blobs.Open(t.Context(), it.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// distOf is dist of the one version 1.0.0 in packument body.
func distOf(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	versions, _ := body["versions"].(map[string]any)
	v, _ := versions["1.0.0"].(map[string]any)
	dist, ok := v["dist"].(map[string]any)
	if !ok {
		t.Fatalf("no dist of 1.0.0 in %v", body)
	}
	return dist
}

// dist.attestations.url names the attestations route of the repository
// asked, in both forms of the packument, and every other field stays as the
// supplier wrote it. An attestations field with no string url is left alone,
// and a version without attestations gets none.
func TestAccAttestationURL(t *testing.T) {
	f := newRemoteFixture(t)
	if err := f.db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "npm-all", Class: repo.Virtual, PackageType: repo.NPM,
		Repositories: []string{"npm-local", "npm-remote"},
	})); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"near", "@acme/near"} {
		f.publishAttested(t, name, "1.0.0")
	}
	wantStatus(t, f.publish(t, "near-plain", "1.0.0", "writer", nil), http.StatusCreated)

	provenance := map[string]any{"predicateType": slsa}
	remote := func(name string, attestations any) {
		doc := f.packageDoc(t, name, "1.0.0")
		if attestations != nil {
			distOf(t, doc)["attestations"] = attestations
		}
		f.setJSON("/"+name, doc)
	}
	for _, name := range []string{"far", "@acme/far"} {
		remote(name, map[string]any{
			"url": f.up.URL + "/-/npm/v1/attestations/" + escapeName(name) + "@1.0.0", "provenance": provenance,
			"future-field": map[string]any{"kept": true},
		})
	}
	malformed := map[string]any{
		"far-text": "https://up.example/a", "far-list": []any{"a"}, "far-null-url": map[string]any{"url": nil},
		"far-number-url": map[string]any{"url": 5.0, "kept": true}, "far-no-url": map[string]any{"provenance": provenance},
	}
	for name, attestations := range malformed {
		remote(name, attestations)
	}
	remote("far-plain", nil)

	at := func(repository, name string, more map[string]any) map[string]any {
		out := map[string]any{
			"url": base + "/artifactory/api/npm/" + repository + "/-/npm/v1/attestations/" +
				escapeName(name) + "@1.0.0",
			"provenance": provenance,
		}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	kept := map[string]any{"future-field": map[string]any{"kept": true}}
	for _, c := range []struct {
		repository string
		member     map[string]map[string]any
	}{
		{"npm-local", map[string]map[string]any{"near": nil, "@acme/near": nil}},
		{"npm-remote", map[string]map[string]any{"far": kept, "@acme/far": kept}},
		{"npm-all", map[string]map[string]any{"near": nil, "@acme/near": nil, "far": kept, "@acme/far": kept}},
	} {
		want := map[string]any{}
		for name, more := range c.member {
			want[name] = at(c.repository, name, more)
		}
		if c.repository != "npm-remote" {
			want["near-plain"] = nil
		}
		if c.repository != "npm-local" {
			want["far-plain"] = nil
			for name, attestations := range malformed {
				want[name] = attestations
			}
		}
		for name, expected := range want {
			for _, accept := range []string{"application/json", abbreviatedAccept} {
				rec := f.do("GET", "/artifactory/api/npm/"+c.repository+"/"+escapeName(name), "reader", "Accept", accept)
				wantStatus(t, rec, http.StatusOK)
				dist := distOf(t, decode(t, rec))
				if diff := cmp.Diff(expected, dist["attestations"]); diff != "" {
					t.Errorf("%s/%s with Accept %s (-want +got):\n%s", c.repository, name, accept, diff)
				}
			}
		}
	}
}

// npm publish --provenance stores the tarball and its bundle side by side,
// and the route answers the bundle with its statement's predicate type. A
// second publish of the version is refused and leaves both.
func TestAccPublishAttestation(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"acme", "@acme/tool"} {
		bundle := f.publishAttested(t, name, "1.0.0")
		if got := f.stored(t, npmfmt.AttestationPath(name, "1.0.0")); got != bundle {
			t.Fatalf("%s: stored %s, want %s", name, got, bundle)
		}
		for _, spec := range []string{escapeName(name) + "@1.0.0", name + "@1.0.0"} {
			rec := f.do("GET", registry+"-/npm/v1/attestations/"+spec, "reader")
			wantAnswer(t, rec, http.StatusOK,
				`{"attestations":[{"predicateType":"`+slsa+`","bundle":`+bundle+`}]}`)
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type %q", got)
			}
		}
		again := tarball(`{"name":"` + name + `","version":"1.0.0","description":"again"}`)
		doc := publishDoc(name, "1.0.0", again, nil)
		attach(doc, name, "1.0.0", bundleOf(t, statementOf(name, "1.0.0", again)))
		wantError(t, f.sendDoc(t, name, "writer", doc), http.StatusForbidden,
			"You cannot publish over the previously published versions: 1.0.0.")
		if got := f.stored(t, npmfmt.AttestationPath(name, "1.0.0")); got != bundle {
			t.Fatalf("%s: a refused publish replaced the bundle with %s", name, got)
		}
	}

	// A bundle of exactly the bound is accepted.
	tgz := tarball(manifestOf("acme", "2.0.0"))
	bundle := bundleOf(t, statementOf("acme", "2.0.0", tgz))
	bundle += strings.Repeat(" ", npmfmt.MaxAttestationSize-len(bundle))
	doc := publishDoc("acme", "2.0.0", tgz, nil)
	attach(doc, "acme", "2.0.0", bundle)
	wantStatus(t, f.sendDoc(t, "acme", "writer", doc), http.StatusCreated)
	wantStatus(t, f.do("GET", registry+"-/npm/v1/attestations/acme@2.0.0", "reader"), http.StatusOK)
}

// A publish whose bundle could never be served is refused with what is wrong
// before anything is stored: neither file exists afterwards.
func TestAccPublishAttestationRefusals(t *testing.T) {
	const version = "1.0.0"
	type edit func(t *testing.T, name string, tgz []byte, doc map[string]any)
	// statement attaches the bundle of a statement change made to the right one.
	statement := func(change func(name string, s map[string]any)) edit {
		return func(t *testing.T, name string, tgz []byte, doc map[string]any) {
			t.Helper()
			s := statementOf(name, version, tgz)
			change(name, s)
			attach(doc, name, version, bundleOf(t, s))
		}
	}
	text := func(bundle string) edit {
		return func(_ *testing.T, name string, _ []byte, doc map[string]any) { attach(doc, name, version, bundle) }
	}
	subject := func(s map[string]any) map[string]any { return s["subject"].([]any)[0].(map[string]any) }
	for _, tc := range []struct {
		name string
		edit edit
		msg  string
	}{
		{"two bundles", func(t *testing.T, name string, tgz []byte, doc map[string]any) {
			t.Helper()
			bundle := bundleOf(t, statementOf(name, version, tgz))
			attach(doc, name, version, bundle)
			attach(doc, name, "other", bundle)
		}, "only one attachment may be a .sigstore provenance bundle"},
		{"over the bound", func(t *testing.T, name string, tgz []byte, doc map[string]any) {
			t.Helper()
			bundle := bundleOf(t, statementOf(name, version, tgz))
			attach(doc, name, version, bundle+strings.Repeat(" ", npmfmt.MaxAttestationSize+1-len(bundle)))
		}, "larger than the 1048576 bytes"},
		{"base64", text("e30="), "it is not a JSON object with a DSSE envelope"},
		{"an array", text("[]"), "it is not a JSON object with a DSSE envelope"},
		{"no envelope", text("{}"), "it has no signed DSSE envelope"},
		{"no data", func(_ *testing.T, name string, _ []byte, doc map[string]any) {
			doc["_attachments"].(map[string]any)[name+"-"+version+".sigstore"] = map[string]any{"length": 0}
		}, "it is not a JSON object with a DSSE envelope"},
		{"no predicate type", statement(func(_ string, s map[string]any) {
			delete(s, "predicateType")
		}), "its envelope holds no in-toto statement"},
		{"no subject", statement(func(_ string, s map[string]any) {
			s["subject"] = []any{}
		}), "its statement has 0 subjects, not one"},
		{"two subjects", statement(func(_ string, s map[string]any) {
			s["subject"] = append(s["subject"].([]any), subject(s))
		}), "its statement has 2 subjects, not one"},
		{"another package", statement(func(_ string, s map[string]any) {
			subject(s)["name"] = "pkg:npm/other@" + version
		}), `its subject is "pkg:npm/other@1.0.0", not pkg:npm/`},
		{"another version", statement(func(_ string, s map[string]any) {
			subject(s)["name"] = strings.TrimSuffix(subject(s)["name"].(string), version) + "1.0.1"
		}), "@1.0.1\", not pkg:npm/"},
		{"another tarball", statement(func(_ string, s map[string]any) {
			subject(s)["digest"] = map[string]string{"sha512": strings.Repeat("0", 128)}
		}), "its subject's SHA-512 is not the tarball's"},
		{"no digest", statement(func(_ string, s map[string]any) {
			delete(subject(s), "digest")
		}), "its subject's SHA-512 is not the tarball's"},
	} {
		for _, name := range []string{"acme", "@acme/tool"} {
			t.Run(tc.name+" "+name, func(t *testing.T) {
				f := newFixture(t)
				tgz := tarball(manifestOf(name, version))
				doc := publishDoc(name, version, tgz, nil)
				tc.edit(t, name, tgz, doc)
				wantError(t, f.sendDoc(t, name, "writer", doc), http.StatusBadRequest, tc.msg)
				f.wantNeither(t, name, version)
			})
		}
	}
}

// A publisher who may not write the bundle's path stores neither file: a
// version without the attestation its publisher asked for would pass for one
// that never had any.
func TestAccPublishAttestationNeedsWriteOnBoth(t *testing.T) {
	f := newFixture(t)
	if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "tarballs",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"tarballs": api.ActionRead | api.ActionWrite}},
			Targets: map[string]accesstest.Target{"npm-local": {Include: []string{"acme/-/*.tgz"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	tgz := tarball(manifestOf("acme", "1.0.0"))
	doc := publishDoc("acme", "1.0.0", tgz, nil)
	attach(doc, "acme", "1.0.0", bundleOf(t, statementOf("acme", "1.0.0", tgz)))
	wantStatus(t, f.sendDoc(t, "acme", "tarballs", doc), http.StatusForbidden)
	f.wantNeither(t, "acme", "1.0.0")
	wantStatus(t, f.publish(t, "acme", "1.0.0", "tarballs", nil), http.StatusCreated)
}

// A bundle is stored as the text its JSON string holds, a character sent as
// two \u escapes included: decoded half by half, it would no longer be what
// the publisher signed over. What is no such pair reads as encoding/json
// reads it.
func TestAccPublishAttestationEscapes(t *testing.T) {
	for i, escaped := range []string{
		`\ud83d\ude00`, `\ud83dx`, `\ud83d\u0041`, `\ud83d\\u0041`, `\ude00\ud83d`, `\ud83d`, `\u00e9\/`,
	} {
		f := newFixture(t)
		version := fmt.Sprintf("1.0.%d", i)
		tgz := tarball(manifestOf("acme", version))
		bundle := bundleOf(t, statementOf("acme", version, tgz))
		doc := publishDoc("acme", version, tgz, nil)
		// The note is put into the encoded body, so its escapes arrive as
		// written here.
		attach(doc, "acme", version, strings.TrimSuffix(bundle, "}")+`,"note":"NOTE"}`)
		var note string
		if err := json.Unmarshal([]byte(`"`+escaped+`"`), &note); err != nil {
			t.Fatal(err)
		}
		body := strings.Replace(string(encodeDoc(t, doc)), "NOTE", escaped, 1)
		wantStatus(t, f.send("PUT", registry+"acme", "writer", strings.NewReader(body)), http.StatusCreated)
		want := strings.TrimSuffix(bundle, "}") + `,"note":"` + note + `"}`
		if got := f.stored(t, npmfmt.AttestationPath("acme", version)); got != want {
			t.Errorf("%s: stored %q, want %q", escaped, got, want)
		}
	}
}

// A path under the route that names no package and version, or one with no
// bundle, answers 404 in npm's envelope.
func TestAccAttestationsNotFound(t *testing.T) {
	f := newFixture(t)
	wantStatus(t, f.publish(t, "plain", "1.0.0", "writer", nil), http.StatusCreated)
	for _, spec := range []string{
		"plain@1.0.0", "absent@1.0.0", "plain@2.0.0", "plain", "@acme%2ftool", "plain@latest", "plain@",
		"@1.0.0", "plain@1.0.0/", "plain@1.0.0;k=v", "a/b/c@1.0.0", "",
	} {
		rec := f.do("GET", registry+"-/npm/v1/attestations/"+spec, "reader")
		wantError(t, rec, http.StatusNotFound, "not found: GET ")
	}
}

// The index or the blob store failing is a fault, never a version without
// attestations, which npm would pass over in silence.
func TestAccAttestationFaults(t *testing.T) {
	const path = registry + "-/npm/v1/attestations/acme@1.0.0"
	broken := &attestationFaults{}
	f := newFixture(t, func(st pkgroute.Store) pkgroute.Store {
		return attestationFaultStore{Store: st, faults: broken}
	})
	f.publishAttested(t, "acme", "1.0.0")
	wantStatus(t, f.do("GET", path, "reader"), http.StatusOK)
	broken.versionOf = true
	wantStatus(t, f.do("GET", path, "reader"), http.StatusInternalServerError)
	broken.versionOf = false

	it, err := f.db.Items().Get(t.Context(), "npm-local", false, npmfmt.AttestationPath("acme", "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.items.Blobs.Delete(t.Context(), it.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, f.do("GET", path, "reader"), http.StatusInternalServerError)

	p, err := f.db.Packages().Find(t.Context(), "npm-local", "acme")
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.db.Packages().Version(t.Context(), p.ID, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	v.Metadata = []byte("{")
	if _, err := f.db.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, f.do("GET", path, "reader"), http.StatusInternalServerError)
	if len(f.faults) != 3 {
		t.Fatalf("faults %v", f.faults)
	}
}

type attestationFaults struct{ versionOf bool }

// attestationFaultStore fails the lookup of a file's version on demand.
type attestationFaultStore struct {
	pkgroute.Store
	faults *attestationFaults
}

func (s attestationFaultStore) Packages() port.PackageStore {
	return attestationFaultPackages{PackageStore: s.Store.Packages(), faults: s.faults}
}

type attestationFaultPackages struct {
	port.PackageStore
	faults *attestationFaults
}

func (p attestationFaultPackages) VersionOf(ctx context.Context, id int64) (artmodel.PackageVersion, error) {
	if p.faults.versionOf {
		return artmodel.PackageVersion{}, errBroken
	}
	return p.PackageStore.VersionOf(ctx, id) //nolint:wrapcheck // a test's pass-through
}

// secondUploadFails takes the tarball's upload and refuses the bundle's.
type secondUploadFails struct {
	blob.Store
	begun int
}

func (s *secondUploadFails) BeginUpload(ctx context.Context, o ...blob.UploadOption) (blob.Upload, error) {
	s.begun++
	if s.begun > 1 {
		return nil, errBroken
	}
	return s.Store.BeginUpload(ctx, o...) //nolint:wrapcheck // a test's pass-through
}

// A bundle the blob store refuses fails the publish, tarball included.
func TestAccPublishAttestationUploadFault(t *testing.T) {
	f := newFixture(t)
	f.items.Blobs = &secondUploadFails{Store: f.items.Blobs}
	tgz := tarball(manifestOf("acme", "1.0.0"))
	doc := publishDoc("acme", "1.0.0", tgz, nil)
	attach(doc, "acme", "1.0.0", bundleOf(t, statementOf("acme", "1.0.0", tgz)))
	wantStatus(t, f.sendDoc(t, "acme", "writer", doc), http.StatusInternalServerError)
	f.wantNeither(t, "acme", "1.0.0")
}
