package npm_test

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const slsa = "https://slsa.dev/provenance/v1"

// envelope is a bundle whose DSSE payload is statement.
func envelope(statement string) []byte {
	b, err := json.Marshal(map[string]any{
		"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"dsseEnvelope": map[string]any{
			"payload": []byte(statement), "payloadType": "application/vnd.in-toto+json",
			"signatures": []map[string]string{{"sig": "c2ln"}},
		},
	})
	if err != nil {
		panic(err)
	}
	return b
}

// bundleOf is a bundle that attests tarball as name at version. Its
// signature is no real one: the format never checks it.
func bundleOf(name, version string, tarball []byte) []byte {
	sum := sha512.Sum512(tarball)
	return envelope(fmt.Sprintf(
		`{"predicateType":%q,"subject":[{"name":"pkg:npm/%s@%s","digest":{"sha512":%q}}]}`,
		slsa, strings.Replace(name, "@", "%40", 1), version, hex.EncodeToString(sum[:])))
}

func TestUnitParseAttestation(t *testing.T) {
	tarball := []byte("tarball")
	sum := sha512.Sum512(tarball)
	digest := hex.EncodeToString(sum[:])
	for _, name := range []string{"left-pad", "@acme/left-pad"} {
		b := bundleOf(name, "1.0.0", tarball)
		a, err := npm.ParseAttestation(b)
		if err != nil {
			t.Fatal(err)
		}
		if a.PredicateType != slsa || !bytes.Equal(a.Bundle, b) {
			t.Fatalf("%+v", a)
		}
		if err := a.Attests(name, "1.0.0", strings.ToUpper(digest)); err != nil {
			t.Fatal(err)
		}
		for want, err := range map[string]error{
			"its subject is":            a.Attests(name, "1.0.1", digest),
			"its subject's SHA-512 is ": a.Attests(name, "1.0.0", strings.Repeat("0", len(digest))),
		} {
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("%v, want %q", err, want)
			}
		}
		// A stored tarball without a SHA-512 matches nothing, not even a
		// statement that names none.
		if err := a.Attests(name, "1.0.0", ""); err == nil {
			t.Fatal("attested a tarball of unknown SHA-512")
		}
	}

	for _, c := range []struct{ name, body, want string }{
		{"no JSON", `{`, "it is not a JSON object with a DSSE envelope"},
		{"an array", `[]`, "it is not a JSON object with a DSSE envelope"},
		{"null", `null`, "it has no signed DSSE envelope"},
		{"no envelope", `{}`, "it has no signed DSSE envelope"},
		{"no payload", `{"dsseEnvelope":{"signatures":[{"sig":"c2ln"}]}}`, "it has no signed DSSE envelope"},
		{"no signature", `{"dsseEnvelope":{"payload":"e30="}}`, "it has no signed DSSE envelope"},
		{"empty signature", `{"dsseEnvelope":{"payload":"e30=","signatures":[{"sig":""}]}}`, "it has no signed DSSE envelope"},
		{"payload no JSON", string(envelope("statement")), "its envelope holds no in-toto statement"},
		{"no predicate type", string(envelope(`{"subject":[{}]}`)), "its envelope holds no in-toto statement"},
		{"no subject", string(envelope(`{"predicateType":"p"}`)), "its statement has 0 subjects, not one"},
		{"two subjects", string(envelope(`{"predicateType":"p","subject":[{},{}]}`)), "its statement has 2 subjects, not one"},
	} {
		if _, err := npm.ParseAttestation([]byte(c.body)); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// attestation is the predicate type the index records for left-pad at
// version.
func (w *world) attestation(version string) string {
	w.t.Helper()
	m, ok := w.index()["left-pad"][version]
	if !ok {
		w.t.Fatalf("left-pad %s is not indexed", version)
	}
	return m.Dist.Attestation
}

// The index records the bundle beside a tarball whichever of the two is
// written first, only while it attests the tarball, and says the same after
// a reindex.
func TestUnitAttestationIndexed(t *testing.T) {
	body := pkg("left-pad", "1.0.0", "")
	other := pkg("left-pad", "1.0.0", `"description":"other"`)
	tarball, bundle := canonical("1.0.0"), npm.AttestationPath("left-pad", "1.0.0")
	steps := []struct {
		what string
		do   func(w *world)
		want string
	}{
		{"a bundle after its tarball", func(w *world) {
			w.deploy(tarball, body, nil)
			w.deploy(bundle, bundleOf("left-pad", "1.0.0", body), nil)
		}, slsa},
		{"the same bundle again", func(w *world) {
			w.deploy(bundle, bundleOf("left-pad", "1.0.0", body), nil)
		}, slsa},
		{"a tarball the bundle does not attest", func(w *world) { w.deploy(tarball, other, nil) }, ""},
		{"a bundle for that tarball", func(w *world) {
			w.deploy(bundle, bundleOf("left-pad", "1.0.0", other), nil)
		}, slsa},
		{"content that is no bundle", func(w *world) { w.deploy(bundle, []byte("{}"), nil) }, ""},
		{"a bundle over the bound", func(w *world) {
			large := append(bundleOf("left-pad", "1.0.0", other), bytes.Repeat([]byte(" "), npm.MaxAttestationSize)...)
			w.deploy(bundle, large, nil)
		}, ""},
		{"a bundle again", func(w *world) {
			w.deploy(bundle, bundleOf("left-pad", "1.0.0", other), nil)
		}, slsa},
		{"the bundle deleted alone", func(w *world) { w.remove(bundle) }, ""},
		{"a bundle before its tarball", func(w *world) {
			w.remove(tarball)
			w.deploy(bundle, bundleOf("left-pad", "1.0.0", body), nil)
			w.deploy(tarball, body, nil)
		}, slsa},
	}
	w := newWorld(t)
	for _, s := range steps {
		s.do(w)
		if got := w.attestation("1.0.0"); got != s.want {
			t.Fatalf("%s: %q, want %q", s.what, got, s.want)
		}
		if err := reindex(w); err != nil {
			t.Fatal(err)
		}
		if got := w.attestation("1.0.0"); got != s.want {
			t.Fatalf("%s, reindexed: %q, want %q", s.what, got, s.want)
		}
	}
}

// Only a file beside where an indexed tarball could be is a bundle: a folder
// there, a stray .sigstore file, and a bundle beside a tarball that is no
// version leave the index alone.
func TestUnitAttestationElsewhere(t *testing.T) {
	w := newWorld(t)
	body := pkg("left-pad", "1.0.0", "")
	w.deploy(canonical("1.0.0"), body, nil)
	b := bundleOf("left-pad", "1.0.0", body)
	w.deploy("notes/left-pad-1.0.0.sigstore", b, nil)
	w.deploy(canonical("2.0.0"), []byte("garbage"), nil)
	w.deploy(npm.AttestationPath("left-pad", "2.0.0"), b, nil)
	if _, err := w.items.MakeFolder(w.ctx, item.Target{
		Repo: w.c, Path: npm.AttestationPath("left-pad", "1.0.0"),
	}, nil, "tester"); err != nil {
		t.Fatal(err)
	}
	w.deploy(canonical("1.0.0"), body, nil)
	for range 2 {
		if got := w.index()["left-pad"]; len(got) != 1 || got["1.0.0"].Dist.Attestation != "" {
			t.Fatalf("index %+v", got)
		}
		if err := reindex(w); err != nil {
			t.Fatal(err)
		}
	}
}

// Deleting a tarball deletes its bundle, which attests nothing without it.
func TestUnitAttestationFollowsItsTarball(t *testing.T) {
	w := newWorld(t)
	body := pkg("left-pad", "1.0.0", "")
	w.deploy(canonical("1.0.0"), body, nil)
	bundle := npm.AttestationPath("left-pad", "1.0.0")
	w.deploy(bundle, bundleOf("left-pad", "1.0.0", body), nil)
	w.remove(canonical("1.0.0"))
	if _, err := w.st.Items().Get(w.ctx, w.c.Key, false, bundle); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("bundle after its tarball: %v", err)
	}
	if got := w.index(); len(got) != 0 {
		t.Fatalf("index %+v", got)
	}
}

// A bundle whose content cannot be read fails the write or the reindex that
// needs it, rather than indexing its version as unattested.
func TestUnitAttestationUnreadable(t *testing.T) {
	w := newWorld(t)
	body := pkg("left-pad", "1.0.0", "")
	it := w.deploy(npm.AttestationPath("left-pad", "1.0.0"), bundleOf("left-pad", "1.0.0", body), nil)
	if err := w.items.Blobs.Delete(w.ctx, it.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := w.tryDeploy(canonical("1.0.0"), body, nil); err == nil {
		t.Fatal("deployed beside an unreadable bundle")
	}
	if err := reindex(w); err == nil {
		t.Fatal("reindexed an unreadable bundle")
	}
}
