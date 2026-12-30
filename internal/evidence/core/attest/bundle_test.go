package attest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
)

// The real bundle is the provenance of sigstore-js 2.0.0 and the real root
// is Sigstore's public one, both from sigstore-go's own test data.
const (
	realBundleFile = "sigstore.js@2.0.0-provenance.sigstore.json"
	realRootFile   = "public-good.json"
	realIssuer     = "https://token.actions.githubusercontent.com"
	realSubject    = "https://github.com/sigstore/sigstore-js/.github/workflows/release.yml@refs/heads/main"
)

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// digestOf is the root digest Verify reports for a root document.
func digestOf(doc []byte) string {
	sum := sha256.Sum256(bytes.TrimSpace(doc))
	return hex.EncodeToString(sum[:])
}

// lines joins root documents into one trust root file.
func lines(docs ...[]byte) []byte { return bytes.Join(docs, []byte("\n")) }

func loadRoots(t *testing.T, file []byte) *attest.Roots {
	t.Helper()
	roots, err := attest.LoadRoots(file)
	if err != nil {
		t.Fatalf("LoadRoots: %v", err)
	}
	return roots
}

func parseBundle(t *testing.T, raw []byte) attest.Bundle {
	t.Helper()
	if !attest.IsBundle(raw) {
		t.Fatal("IsBundle = false for a bundle")
	}
	b, err := attest.ParseBundle(raw)
	if err != nil {
		t.Fatalf("ParseBundle: %v", err)
	}
	return b
}

// world is the fixture most bundle tests share: a strong authority, whose
// root lists a transparency log and a certificate transparency log, and a
// weak one, whose root lists only a timestamp authority, as the root of a
// private deployment does.
type world struct {
	s            *attesttest.Services
	strong, weak *attesttest.Authority
	strongRoot   []byte
	weakRoot     []byte
}

func newWorld() world {
	s := attesttest.NewServices()
	w := world{s: s, strong: attesttest.NewAuthority("strong", true), weak: attesttest.NewAuthority("weak", false)}
	w.strongRoot = w.strong.RootJSON(s.Log(), nil)
	w.weakRoot = w.weak.RootJSON(nil, s.TSA())
	return w
}

// longAgo is a signing time whose certificate expired hours before the test
// verifies it.
func longAgo() time.Time { return time.Now().Add(-3 * time.Hour) }

func wantSigner(t *testing.T, roots *attest.Roots, b attest.Bundle, want attest.Signer) {
	t.Helper()
	got, err := roots.Verify(b)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got != want {
		t.Fatalf("Verify = %+v, want %+v", got, want)
	}
}

// wantRefused checks that Verify fails with want and no other sentinel, and
// names no signer.
func wantRefused(t *testing.T, roots *attest.Roots, b attest.Bundle, want error) {
	t.Helper()
	got, err := roots.Verify(b)
	if !errors.Is(err, want) {
		t.Fatalf("Verify error = %v, want %v", err, want)
	}
	for _, other := range []error{attest.ErrSignature, attest.ErrCertificate} {
		if !errors.Is(want, other) && errors.Is(err, other) {
			t.Fatalf("Verify error = %v also matches %v", err, other)
		}
	}
	if got != (attest.Signer{}) {
		t.Fatalf("Verify returned the signer %+v with its error", got)
	}
}

func TestUnitBundleVerifies(t *testing.T) {
	w := newWorld()
	testSigner := func(root []byte) attest.Signer {
		return attest.Signer{Issuer: attesttest.Issuer, Subject: attesttest.Subject, RootDigest: digestOf(root)}
	}

	t.Run("after the certificate expired", func(t *testing.T) {
		raw := w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true, SignedAt: longAgo()})
		b := parseBundle(t, raw)
		wantSigner(t, loadRoots(t, w.strongRoot), b, testSigner(w.strongRoot))
		env := b.Envelope()
		if env.PayloadType != attest.PayloadType || !bytes.Equal(env.Payload, attesttest.Statement) || len(env.Signatures) != 1 {
			t.Fatalf("Envelope = %+v, want the signed statement and one signature", env)
		}
		if b.KeyHint() != "" {
			t.Fatalf("KeyHint = %q for a bundle with a certificate", b.KeyHint())
		}
	})

	t.Run("a statement with JFrog's members", func(t *testing.T) {
		payload := []byte(`{"_type":"https://in-toto.io/Statement/v1",` +
			`"subject":[{"digest":{"sha256":"2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"}}],` +
			`"predicateType":"https://evidence.test/approval/v1","predicate":{"approved":true},` +
			`"createdAt":"2026-01-02T03:04:05.006Z","createdBy":"builder","markdown":"# approved","stage":"dev"}`)
		b := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true, SignedAt: longAgo(), Payload: payload}))
		wantSigner(t, loadRoots(t, w.strongRoot), b, testSigner(w.strongRoot))
		st, err := attest.ParseStatement(b.Envelope().Payload)
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		if st.CreatedAt != "2026-01-02T03:04:05.006Z" || st.CreatedBy != "builder" || st.Markdown != "# approved" || st.Stage != "dev" {
			t.Fatalf("statement = %+v, want JFrog's members read", st)
		}
	})

	t.Run("a signed timestamp under a root without a log", func(t *testing.T) {
		b := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.weak, Stamped: true}))
		wantSigner(t, loadRoots(t, w.weakRoot), b, testSigner(w.weakRoot))
	})

	// The real certificate expired in 2023, ten minutes after it was issued.
	t.Run("the public root and a real bundle", func(t *testing.T) {
		root := testdata(t, realRootFile)
		b := parseBundle(t, testdata(t, realBundleFile))
		wantSigner(t, loadRoots(t, root), b, attest.Signer{Issuer: realIssuer, Subject: realSubject, RootDigest: digestOf(root)})
		st, err := attest.ParseStatement(b.Envelope().Payload)
		if err != nil || st.PredicateType != "https://slsa.dev/provenance/v1" {
			t.Fatalf("ParseStatement = %+v, %v; want SLSA provenance", st, err)
		}
	})

	t.Run("a key-signed bundle parses and gives its hint", func(t *testing.T) {
		hint := "evidence-signer"
		b := parseBundle(t, w.s.BundleJSON(attesttest.Spec{KeyHint: &hint}))
		if b.KeyHint() != hint || !bytes.Equal(b.Envelope().Payload, attesttest.Statement) {
			t.Fatalf("KeyHint = %q, payload %q; want the hint and the statement", b.KeyHint(), b.Envelope().Payload)
		}
	})
}

func TestUnitBundleRefused(t *testing.T) {
	w := newWorld()
	strong, weak := loadRoots(t, w.strongRoot), loadRoots(t, w.weakRoot)
	// The strong root with the timestamp authority as well: a signed
	// timestamp proves the time, and the log entry is still demanded.
	strongStamped := loadRoots(t, w.strong.RootJSON(w.s.Log(), w.s.TSA()))

	t.Run("a changed payload", func(t *testing.T) {
		for name, tc := range map[string]struct {
			spec  attesttest.Spec
			roots *attest.Roots
		}{
			"under a root with a log": {attesttest.Spec{From: w.strong, Logged: true}, strong},
			"under a root without":    {attesttest.Spec{From: w.weak, Stamped: true}, weak},
		} {
			pb := w.s.Build(tc.spec)
			env := pb.GetDsseEnvelope()
			env.Payload = bytes.Replace(env.GetPayload(), []byte("true"), []byte("null"), 1)
			raw, err := protojson.Marshal(pb)
			if err != nil {
				t.Fatal(err)
			}
			b := parseBundle(t, raw)
			if bytes.Equal(b.Envelope().Payload, attesttest.Statement) {
				t.Fatalf("%s: the payload was not changed", name)
			}
			wantRefused(t, tc.roots, b, attest.ErrSignature)
		}
	})

	t.Run("a changed signature", func(t *testing.T) {
		pb := w.s.Build(attesttest.Spec{From: w.strong, Logged: true})
		sig := pb.GetDsseEnvelope().GetSignatures()[0]
		sig.Sig = append([]byte{}, sig.GetSig()...)
		sig.Sig[len(sig.Sig)-1] ^= 1
		raw, err := protojson.Marshal(pb)
		if err != nil {
			t.Fatal(err)
		}
		wantRefused(t, strong, parseBundle(t, raw), attest.ErrSignature)
	})

	hint := "evidence-signer"
	for name, tc := range map[string]struct {
		spec  attesttest.Spec
		roots *attest.Roots
	}{
		"a certificate from another authority": {
			attesttest.Spec{From: attesttest.NewAuthority("other", true), Logged: true}, strong,
		},
		"a certificate from another authority, under a root without a log": {
			attesttest.Spec{From: attesttest.NewAuthority("other", false), Stamped: true}, weak,
		},
		"no proof of the signing time":        {attesttest.Spec{From: w.weak}, weak},
		"no log entry":                        {attesttest.Spec{From: w.strong}, strong},
		"no log entry, with a signed time":    {attesttest.Spec{From: w.strong, Stamped: true}, strongStamped},
		"no certificate timestamp":            {attesttest.Spec{From: w.strong, Logged: true, NoSCT: true}, strong},
		"a key-signed bundle":                 {attesttest.Spec{KeyHint: &hint}, strong},
		"a key-signed bundle, without a log":  {attesttest.Spec{KeyHint: &hint}, weak},
		"logged after the certificate's life": {attesttest.Spec{From: w.strong, Logged: true, LoggedAfter: time.Hour}, strong},
		"logged before the certificate's life": {
			attesttest.Spec{From: w.strong, Logged: true, SignedAt: longAgo(), LoggedAfter: -time.Hour}, strong,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantRefused(t, tc.roots, parseBundle(t, w.s.BundleJSON(tc.spec)), attest.ErrCertificate)
		})
	}

	// Each refusal above is of a bundle whose like verifies, so none passes
	// for a fault of the fixture.
	t.Run("the same bundles, whole", func(t *testing.T) {
		for _, tc := range []struct {
			spec  attesttest.Spec
			roots *attest.Roots
		}{
			{attesttest.Spec{From: w.strong, Logged: true}, strong},
			{attesttest.Spec{From: w.strong, Logged: true, Stamped: true}, strongStamped},
			{attesttest.Spec{From: w.weak, Stamped: true}, weak},
		} {
			if _, err := tc.roots.Verify(parseBundle(t, w.s.BundleJSON(tc.spec))); err != nil {
				t.Fatalf("Verify of %+v: %v", tc.spec, err)
			}
		}
	})

	t.Run("no roots and no bundle", func(t *testing.T) {
		b := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true}))
		var none *attest.Roots
		wantRefused(t, none, b, attest.ErrCertificate)
		wantRefused(t, strong, attest.Bundle{}, attest.ErrCertificate)
	})

	t.Run("ParseBundle", func(t *testing.T) {
		const media = `"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"`
		const key = `"verificationMaterial":{"publicKey":{"hint":"` + marker + `"}}`
		const envelope = `"dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"AAAA"}]}`
		for name, tc := range map[string]struct{ raw, fault string }{
			"not JSON":             {`{`, "the bundle is not valid JSON"},
			"not an object":        {`[]`, "the bundle is not a JSON object"},
			"trailing data":        {`{` + media + `}{}`, "the bundle has data after its JSON object"},
			"no media type":        {`{` + key + `,` + envelope + `}`, "the bundle's mediaType is not a Sigstore bundle's"},
			"a media type number":  {`{"mediaType":7}`, "the bundle's mediaType is not a Sigstore bundle's"},
			"another media type":   {`{"mediaType":"application/` + marker + `"}`, "the bundle's mediaType is not a Sigstore bundle's"},
			"a repeated member":    {`{` + media + `,` + media + `}`, "the bundle repeats a member"},
			"a case variant":       {`{` + media + `,"DsseEnvelope":{}}`, `differs from "dsseEnvelope" only in case`},
			"an unknown member":    {`{` + media + `,"` + marker + `":1}`, "the bundle is not a valid Sigstore bundle"},
			"no material":          {`{` + media + `,` + envelope + `}`, "the bundle is not a valid Sigstore bundle"},
			"a null signature":     {`{` + media + `,` + key + `,"dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[null]}}`, "the bundle is not a valid Sigstore bundle"},
			"a version not known":  {`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.9+json",` + key + `,` + envelope + `}`, "the bundle's version is not supported"},
			"a message signature":  {`{` + media + `,` + key + `,"messageSignature":{"messageDigest":{"algorithm":"SHA2_256","digest":"AAAA"},"signature":"AAAA"}}`, "the bundle has no DSSE envelope"},
			"another payload type": {`{` + media + `,` + key + `,"dsseEnvelope":{"payload":"e30=","payloadType":"text/` + marker + `","signatures":[{"sig":"AAAA"}]}}`, "the envelope's payloadType is not application/vnd.in-toto+json"},
			"no payload":           {`{` + media + `,` + key + `,"dsseEnvelope":{"payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"AAAA"}]}}`, "the envelope's payload is empty"},
			"no signature":         {`{` + media + `,` + key + `,"dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json"}}`, "does not have exactly one signature"},
			"an empty signature":   {`{` + media + `,` + key + `,"dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"k"}]}}`, "does not have exactly one signature"},
			"two signatures":       {`{` + media + `,` + key + `,"dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"AAAA"},{"sig":"AAAA"}]}}`, "does not have exactly one signature"},
			"a bad certificate":    {`{` + media + `,"verificationMaterial":{"certificate":{"rawBytes":"AAAA"}},` + envelope + `}`, "the bundle's certificate does not parse"},
			"a key without a hint": {`{` + media + `,"verificationMaterial":{"publicKey":{}},` + envelope + `}`, "signed with a key and gives no hint"},
			"a key, empty hint":    {`{` + media + `,"verificationMaterial":{"publicKey":{"hint":""}},` + envelope + `}`, "signed with a key and gives no hint"},
		} {
			t.Run(name, func(t *testing.T) {
				b, err := attest.ParseBundle([]byte(tc.raw))
				refused(t, err, tc.fault)
				if b.KeyHint() != "" || len(b.Envelope().Signatures) != 0 {
					t.Fatalf("ParseBundle returned %+v with its error", b)
				}
			})
		}
		// The same key-signed bundle, whole, parses: the refusals above are
		// of their one fault each.
		b, err := attest.ParseBundle([]byte(`{` + media + `,` + key + `,` + envelope + `}`))
		if err != nil || b.KeyHint() != marker {
			t.Fatalf("ParseBundle of the whole bundle = %q, %v", b.KeyHint(), err)
		}
	})

	t.Run("IsBundle", func(t *testing.T) {
		for raw, want := range map[string]bool{
			`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`:                   true,
			`{"mediaType":"application/vnd.dev.sigstore.bundle+json;version=0.1"}`:            true,
			`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","payload":"e30="}`:  true,
			`{"MediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`:                   false,
			`{"mediaType":"application/vnd.in-toto+json"}`:                                    false,
			`{"mediaType":["application/vnd.dev.sigstore.bundle.v0.3+json"]}`:                 false,
			`{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[]}`: false,
			`{"type":"oci.bundle"}`:                             false,
			`["application/vnd.dev.sigstore.bundle.v0.3+json"]`: false,
			`{`: false,
			``:  false,
		} {
			if got := attest.IsBundle([]byte(raw)); got != want {
				t.Errorf("IsBundle(%s) = %v, want %v", raw, got, want)
			}
		}
	})
}

func TestUnitBundleSeveralRoots(t *testing.T) {
	w := newWorld()
	realRoot := testdata(t, realRootFile)
	// The real root spreads over many lines, between two roots of one line
	// each and after a blank line.
	file := lines(w.strongRoot, nil, realRoot, w.weakRoot)
	roots := loadRoots(t, file)

	ofStrong := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true, SignedAt: longAgo()}))
	ofWeak := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.weak, Stamped: true}))
	wantSigner(t, roots, ofStrong, attest.Signer{Issuer: attesttest.Issuer, Subject: attesttest.Subject, RootDigest: digestOf(w.strongRoot)})
	wantSigner(t, roots, ofWeak, attest.Signer{Issuer: attesttest.Issuer, Subject: attesttest.Subject, RootDigest: digestOf(w.weakRoot)})
	wantSigner(t, roots, parseBundle(t, testdata(t, realBundleFile)),
		attest.Signer{Issuer: realIssuer, Subject: realSubject, RootDigest: digestOf(realRoot)})

	// The order of the file does not decide which root verifies a bundle.
	reversed := loadRoots(t, lines(w.weakRoot, w.strongRoot))
	wantSigner(t, reversed, ofStrong, attest.Signer{Issuer: attesttest.Issuer, Subject: attesttest.Subject, RootDigest: digestOf(w.strongRoot)})

	// The strong root's certificate with only what the weak root demands:
	// a signed timestamp, and no log entry. The strong root refuses it for
	// the missing entry and the weak root for the certificate. A merged
	// root would hold both the authority and the timestamp authority.
	crossed := parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Stamped: true}))
	wantRefused(t, roots, crossed, attest.ErrCertificate)
	wantRefused(t, reversed, crossed, attest.ErrCertificate)
	// The timestamp itself is sound: the weak root's own certificate
	// passes with one, as ofWeak did, and the strong root's passes once
	// its root lists the timestamp authority and the bundle has its entry.
	stamped := loadRoots(t, w.strong.RootJSON(w.s.Log(), w.s.TSA()))
	if _, err := stamped.Verify(parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true, Stamped: true}))); err != nil {
		t.Fatalf("Verify with a log entry and a timestamp: %v", err)
	}

	// A bundle of the test authorities under the public root alone, and
	// the real bundle under the test roots alone.
	wantRefused(t, loadRoots(t, realRoot), ofStrong, attest.ErrCertificate)
	wantRefused(t, reversed, parseBundle(t, testdata(t, realBundleFile)), attest.ErrCertificate)
}

func TestUnitLoadRootsRefusals(t *testing.T) {
	w := newWorld()
	const rootMedia = `{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1"}`
	for name, tc := range map[string]struct {
		file  []byte
		line  int
		fault string
	}{
		"an empty file":         {nil, 1, "the file holds no trust root"},
		"only white space":      {[]byte(" \n\t\r\n"), 1, "the file holds no trust root"},
		"not JSON":              {[]byte(`{"mediaType":`), 1, "not a JSON document"},
		"text":                  {[]byte("\n\nroot\n"), 3, "not a JSON document"},
		"a number":              {[]byte("12"), 1, "not a Sigstore trusted root"},
		"an empty object":       {[]byte("{}"), 1, "not a Sigstore trusted root"},
		"an unknown member":     {[]byte(`{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1","extra":1}`), 1, "not a Sigstore trusted root"},
		"no authority":          {[]byte(rootMedia), 1, "names no certificate authority"},
		"neither log nor clock": {w.strong.RootJSON(nil, nil), 1, "neither a transparency log nor a timestamp authority"},
		"a bad second root":     {lines(w.strongRoot, []byte(rootMedia)), 2, "names no certificate authority"},
		"a bad root after blank lines": {
			lines(w.strongRoot, nil, w.weakRoot, nil, nil, []byte("]")), 6, "not a JSON document",
		},
		"a bad root that spans lines": {
			lines(w.strongRoot, []byte("{\n\n\"mediaType\": 1\n}"), w.weakRoot), 2, "not a Sigstore trusted root",
		},
		"a root cut short": {w.strongRoot[:len(w.strongRoot)/2], 1, "not a JSON document"},
	} {
		t.Run(name, func(t *testing.T) {
			roots, err := attest.LoadRoots(tc.file)
			if err == nil || roots != nil {
				t.Fatalf("LoadRoots = %v, %v; want an error and no roots", roots, err)
			}
			if want := "line " + strconv.Itoa(tc.line) + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("error = %q, want it to start %q", err, want)
			}
			if !strings.Contains(err.Error(), tc.fault) {
				t.Errorf("error = %q, want it to name %q", err, tc.fault)
			}
		})
	}

	// Each root above that is refused for what it lacks loads once it has
	// it, and a file may end with or without a line end.
	for name, file := range map[string][]byte{
		"a log alone":                    w.strong.RootJSON(w.s.Log(), nil),
		"a timestamp authority alone":    w.strong.RootJSON(nil, w.s.TSA()),
		"line ends around the documents": append(append([]byte("\r\n"), lines(w.strongRoot, w.weakRoot)...), "\r\n\r\n"...),
	} {
		if _, err := attest.LoadRoots(file); err != nil {
			t.Errorf("%s: LoadRoots: %v", name, err)
		}
	}
}

// dials records every attempt to reach the network that the process-wide
// hooks see.
type dials struct {
	mu   sync.Mutex
	seen []string
}

var errOffline = errors.New("the test allows no connection")

func (d *dials) add(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen = append(d.seen, what)
}

func (d *dials) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.seen
	d.seen = nil
	return out
}

func (d *dials) RoundTrip(r *http.Request) (*http.Response, error) {
	d.add("HTTP " + r.URL.Host)
	return nil, errOffline
}

// TestUnitBundleVerificationIsOffline is not parallel: it replaces the
// process's default HTTP transport and resolver, the two ways a library
// reaches a host it knows by name. The roots name such hosts, the public
// one Sigstore's own, and nothing may be asked of them.
func TestUnitBundleVerificationIsOffline(t *testing.T) {
	seen := &dials{}
	transport, resolver := http.DefaultTransport, net.DefaultResolver
	t.Cleanup(func() { http.DefaultTransport, net.DefaultResolver = transport, resolver })
	http.DefaultTransport = seen
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(_ context.Context, network, address string) (net.Conn, error) {
			seen.add("DNS " + network + " " + address)
			return nil, errOffline
		},
	}

	// The hook does see a request made the default way.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://fulcio.test/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if got := seen.take(); !errors.Is(err, errOffline) || len(got) != 1 || got[0] != "HTTP fulcio.test" {
		t.Fatalf("the control request gave %v and recorded %v", err, got)
	}

	w := newWorld()
	realRoot := testdata(t, realRootFile)
	roots := loadRoots(t, lines(w.strongRoot, realRoot, w.weakRoot))
	if _, err := roots.Verify(parseBundle(t, testdata(t, realBundleFile))); err != nil {
		t.Fatalf("Verify of the real bundle: %v", err)
	}
	if _, err := roots.Verify(parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.strong, Logged: true}))); err != nil {
		t.Fatalf("Verify under a root with a log: %v", err)
	}
	if _, err := roots.Verify(parseBundle(t, w.s.BundleJSON(attesttest.Spec{From: w.weak, Stamped: true}))); err != nil {
		t.Fatalf("Verify under a root with a timestamp authority: %v", err)
	}
	// A bundle without its proofs is refused, not looked up.
	hint := "evidence-signer"
	for _, spec := range []attesttest.Spec{
		{From: w.strong},
		{From: w.strong, Logged: true, NoSCT: true},
		{From: w.weak},
		{From: attesttest.NewAuthority("other", true), Logged: true},
		{KeyHint: &hint},
	} {
		wantRefused(t, roots, parseBundle(t, w.s.BundleJSON(spec)), attest.ErrCertificate)
	}
	if got := seen.take(); len(got) != 0 {
		t.Fatalf("verification reached for the network: %v", got)
	}
}
