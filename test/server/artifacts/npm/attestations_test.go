package npm_test

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	npmfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const npmSLSA = "https://slsa.dev/provenance/v1"

// onBothDatabases runs test with virtualNPMWorld's database SQLite, then
// PostgreSQL.
func onBothDatabases(t *testing.T, test func(t *testing.T)) {
	t.Helper()
	const variable = "ARTIFACTWEAVE_TEST_POSTGRES_DSN"
	t.Run("sqlite", func(t *testing.T) {
		t.Setenv(variable, "")
		test(t)
	})
	t.Run("postgres", func(t *testing.T) {
		t.Setenv(variable, sqltest.PostgresDSN(t))
		test(t)
	})
}

// npmBundle is a provenance bundle that attests tarball as name at version.
// Its signature is no real one, which the server does not check; note tells
// two bundles of one version apart.
func npmBundle(name, version string, tarball []byte, note string) string {
	sum := sha512.Sum512(tarball)
	statement, _ := json.Marshal(map[string]any{
		"predicateType": npmSLSA,
		"subject": []any{map[string]any{
			"name":   "pkg:npm/" + strings.Replace(name, "@", "%40", 1) + "@" + version,
			"digest": map[string]string{"sha512": hex.EncodeToString(sum[:])},
		}},
	})
	b, _ := json.Marshal(map[string]any{"note": note, "dsseEnvelope": map[string]any{
		"payload": statement, "signatures": []any{map[string]string{"sig": "c2ln"}},
	}})
	return string(b)
}

// npmAttestedBody is npm publish --provenance's body for name at version,
// and the bundle in it.
func npmAttestedBody(t *testing.T, name, version, note string) (body, bundle string) {
	t.Helper()
	bundle = npmBundle(name, version, npmTarballOf(name, version), note)
	doc := virtualNPMJSON(t, []byte(npmPublishBody(name, version)))
	doc["_attachments"].(map[string]any)[name+"-"+version+".sigstore"] = map[string]any{
		"content_type": "application/vnd.dev.sigstore.bundle.v0.3+json", "data": bundle, "length": len(bundle),
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), bundle
}

func npmEscaped(name string) string { return strings.Replace(name, "/", "%2f", 1) }

func npmAttestationsPath(key, name, version string) string {
	return npmBase + key + "/-/npm/v1/attestations/" + npmEscaped(name) + "@" + version
}

// attestedWorld is virtualNPMWorld with the calls these tests repeat.
type attestedWorld struct{ *harness.RemoteWorld }

// publish publishes name at version with a bundle noted note into key, and
// returns the bundle.
func (w attestedWorld) publish(t *testing.T, key, name, version, note string) string {
	t.Helper()
	body, bundle := npmAttestedBody(t, name, version, note)
	harness.WantStatus(t, w.Request("PUT", npmBase+key+"/"+npmEscaped(name), "admin", body), 201)
	return bundle
}

// serves fails unless key answers bundle for name at version, to GET and
// HEAD, and advertises the route in its packument; an empty bundle is
// neither served nor advertised.
func (w attestedWorld) serves(t *testing.T, what, key, name, version, bundle string) {
	t.Helper()
	target := npmAttestationsPath(key, name, version)
	got := w.Request("GET", target, "admin", "")
	head := w.Request("HEAD", target, "admin", "")
	advertised := w.advertised(t, key, name, version)
	if bundle == "" {
		if got.Code != 404 || head.Code != 404 || advertised != nil {
			t.Fatalf("%s: %s serves %d %s, HEAD %d, advertises %v", what, key, got.Code, got.Body, head.Code, advertised)
		}
		return
	}
	want := `{"attestations":[{"predicateType":"` + npmSLSA + `","bundle":` + bundle + `}]}`
	if got.Code != 200 || strings.TrimSpace(got.Body.String()) != want || head.Code != 200 {
		t.Fatalf("%s: %s serves %d %s, HEAD %d; want %s", what, key, got.Code, got.Body, head.Code, want)
	}
	fields, _ := advertised.(map[string]any)
	link, _ := fields["url"].(string)
	provenance, _ := fields["provenance"].(map[string]any)
	if u, err := url.Parse(link); err != nil || u.EscapedPath() != target || provenance["predicateType"] != npmSLSA {
		t.Fatalf("%s: %s advertises %v, want %s", what, key, advertised, target)
	}
}

// advertised is dist.attestations of name at version in key's packument, nil
// without one.
func (w attestedWorld) advertised(t *testing.T, key, name, version string) any {
	t.Helper()
	rec := w.Request("GET", npmBase+key+"/"+npmEscaped(name), "admin", "")
	if rec.Code == 404 {
		return nil
	}
	harness.WantStatus(t, rec, 200)
	versions, _ := virtualNPMJSON(t, rec.Body.Bytes())["versions"].(map[string]any)
	manifest, _ := versions[version].(map[string]any)
	dist, _ := manifest["dist"].(map[string]any)
	return dist["attestations"]
}

func attestationResource(body string) fakeupstream.Resource {
	return fakeupstream.Resource{Body: []byte(body), Header: http.Header{"Content-Type": {"application/json"}}}
}

// A remote repository relays its upstream's attestations document byte for
// byte, keeps it for the retrieval cache period and while offline, and
// answers an upstream's 404 and failures as its keys document does. Whoever
// may not read the tarball gets the tarball's answer, and the upstream is
// not asked.
func TestAccNPMRemoteAttestations(t *testing.T) {
	onBothDatabases(t, func(t *testing.T) {
		w := virtualNPMWorld(t, npmfmt.Settings{})
		// Spacing, a number's form and an unknown field show the bytes are
		// not re-encoded.
		const doc = `{"attestations": [ {"predicateType":"` + npmSLSA + `", "bundle":{"kept":1.50}} ], "future":true}` + "\n"
		for _, c := range []struct {
			name  string
			specs []string
		}{
			{"plain", []string{"plain@1.0.0", "plain@1.0.0"}},
			{"@acme/scoped", []string{"@acme%2fscoped@1.0.0", "@acme/scoped@1.0.0"}},
		} {
			upstream := "/-/npm/v1/attestations/" + c.name + "@1.0.0"
			w.Upstream.Set(upstream, fakeupstream.Resource{
				Body: []byte(doc), Header: http.Header{"Content-Type": {"text/plain"}},
			})
			before := len(w.Upstream.Requests())
			for _, user := range []string{"denied", ""} {
				got := w.Request("GET", npmAttestationsPath("remote", c.name, "1.0.0"), user, "")
				tarball := w.Request("GET", npmBase+"remote/"+npmfmt.CanonicalPath(c.name, "1.0.0"), user, "")
				if got.Code != tarball.Code || got.Code == 200 || got.Body.String() != tarball.Body.String() {
					t.Fatalf("%q: %d %s, the tarball %d %s", user, got.Code, got.Body, tarball.Code, tarball.Body)
				}
			}
			if n := len(w.Upstream.Requests()); n != before {
				t.Fatalf("a refused read asked the upstream %d times", n-before)
			}
			for _, spec := range c.specs {
				got := w.Request("GET", npmBase+"remote/-/npm/v1/attestations/"+spec, "reader", "")
				if got.Code != 200 || got.Body.String() != doc || got.Header().Get("Content-Type") != "application/json" {
					t.Fatalf("%s: %d %q %s", spec, got.Code, got.Header().Get("Content-Type"), got.Body)
				}
			}
			head := w.Request("HEAD", npmAttestationsPath("remote", c.name, "1.0.0"), "reader", "")
			if head.Code != 200 || head.Body.Len() != 0 {
				t.Fatalf("HEAD: %d %s", head.Code, head.Body)
			}
			if n := w.Upstream.Count("GET", upstream); n != 1 {
				t.Fatalf("%s: the upstream was asked %d times", c.name, n)
			}
		}

		harness.WantStatus(t, w.Request("GET", npmAttestationsPath("remote", "absent", "1.0.0"), "reader", ""), 404)
		w.Upstream.Set("/-/npm/v1/attestations/broken@1.0.0", fakeupstream.Resource{Status: 500})
		harness.WantStatus(t, w.Request("GET", npmAttestationsPath("remote", "broken", "1.0.0"), "reader", ""), 500)
		w.Upstream.Set("/-/npm/v1/attestations/malformed@1.0.0", attestationResource(`{"attestations":null}`))
		harness.WantStatus(t, w.Request("GET", npmAttestationsPath("remote", "malformed", "1.0.0"), "reader", ""), 502)

		virtualNPMConfig(t, w, "remote", func(c *repo.Config) { c.Offline = new(true) })
		before := len(w.Upstream.Requests())
		for _, name := range []string{"plain", "@acme/scoped"} {
			got := w.Request("GET", npmAttestationsPath("remote", name, "1.0.0"), "reader", "")
			if got.Code != 200 || got.Body.String() != doc {
				t.Fatalf("offline %s: %d %s", name, got.Code, got.Body)
			}
		}
		harness.WantStatus(t, w.Request("GET", npmAttestationsPath("remote", "cold", "1.0.0"), "reader", ""), 404)
		if n := len(w.Upstream.Requests()); n != before {
			t.Fatalf("an offline remote asked its upstream %d times", n-before)
		}
	})
}

// A virtual repository answers with the attestations of the member that
// supplies the version in its packument, and 404 when that member has none,
// though another member holding the version does.
func TestAccNPMVirtualAttestations(t *testing.T) {
	onBothDatabases(t, func(t *testing.T) {
		for _, name := range []string{"pkg", "@acme/pkg"} {
			w := attestedWorld{virtualNPMWorld(t, npmfmt.Settings{})}
			first := w.publish(t, "first", name, "1.0.0", "first")
			second := w.publish(t, "second", name, "1.0.0", "second")
			w.serves(t, "both members attest", "virtual", name, "1.0.0", first)
			// A caller who reads one member alone is supplied by it.
			virtualNPMGrant(t, w.RemoteWorld, "right", "second", api.ActionRead)
			got := w.Request("GET", npmAttestationsPath("virtual", name, "1.0.0"), "right", "")
			if got.Code != 200 || !strings.Contains(got.Body.String(), second) {
				t.Fatalf("the second member's reader: %d %s", got.Code, got.Body)
			}

			harness.WantStatus(t, w.Request("PUT", npmBase+"first/"+npmEscaped(name), "admin",
				npmPublishBody(name, "2.0.0")), 201)
			w.publish(t, "second", name, "2.0.0", "second")
			virtualNPMConfig(t, w.RemoteWorld, "virtual", func(c *repo.Config) { c.VirtualRetrievalCachePeriodSecs = new(-1) })
			w.serves(t, "the first member has none", "virtual", name, "2.0.0", "")

			for _, path := range []string{"absent@1.0.0", npmEscaped(name) + "@9.0.0", npmEscaped(name)} {
				harness.WantStatus(t, w.Request("GET", npmBase+"virtual/-/npm/v1/attestations/"+path, "admin", ""), 404)
			}
			w.refusedAsTarball(t, name)
			w.keepsAdvertisedTarball(t, name)
		}
		virtualRemoteAttestations(t)
	})
}

// refusedAsTarball compares the refusals of the virtual's attestations with
// those of its tarball.
func (w attestedWorld) refusedAsTarball(t *testing.T, name string) {
	t.Helper()
	same := func(what, user string) {
		t.Helper()
		got := w.Request("GET", npmAttestationsPath("virtual", name, "1.0.0"), user, "")
		tarball := w.Request("GET", npmBase+"virtual/"+npmfmt.CanonicalPath(name, "1.0.0"), user, "")
		if got.Code == 200 || got.Code != tarball.Code || got.Body.String() != tarball.Body.String() {
			t.Fatalf("%s: %d %s, the tarball %d %s", what, got.Code, got.Body, tarball.Code, tarball.Body)
		}
	}
	same("denied", "denied")
	same("no credentials", "")
	virtualNPMConfig(t, w.RemoteWorld, "virtual", func(c *repo.Config) { c.ExcludesPattern = new(name + "/**") })
	same("excluded", "admin")
	virtualNPMConfig(t, w.RemoteWorld, "virtual", func(c *repo.Config) { c.ExcludesPattern = new("") })
}

// keepsAdvertisedTarball replaces the supplying member's tarball and bundle
// while the merged packument still advertises the old tarball: the new
// bundle is not about that one, so none is served until the packument is
// merged again.
func (w attestedWorld) keepsAdvertisedTarball(t *testing.T, name string) {
	t.Helper()
	virtualNPMConfig(t, w.RemoteWorld, "virtual", func(c *repo.Config) { c.VirtualRetrievalCachePeriodSecs = new(7200) })
	harness.WantStatus(t, w.Request("GET", npmBase+"virtual/"+npmEscaped(name), "admin", ""), 200)
	replaced := virtualNPMLocal(t, w.RemoteWorld, "first", name, "1.0.0", "replaced")
	bundle := npmBundle(name, "1.0.0", replaced, "replaced")
	harness.WantStatus(t, w.Request("PUT", "/artifactory/first/"+npmfmt.AttestationPath(name, "1.0.0"), "admin", bundle), 201)
	harness.WantStatus(t, w.Request("GET", npmAttestationsPath("virtual", name, "1.0.0"), "admin", ""), 404)
	virtualNPMConfig(t, w.RemoteWorld, "virtual", func(c *repo.Config) { c.VirtualRetrievalCachePeriodSecs = new(-1) })
	w.serves(t, "merged again", "virtual", name, "1.0.0", bundle)
}

// virtualRemoteAttestations reads what a remote member supplies.
func virtualRemoteAttestations(t *testing.T) {
	t.Helper()
	w := virtualNPMWorld(t, npmfmt.Settings{})
	attested := func(doc map[string]any) {
		name := doc["name"].(string)
		for version, manifest := range doc["versions"].(map[string]any) {
			manifest.(map[string]any)["dist"].(map[string]any)["attestations"] = map[string]any{
				"url":        w.Upstream.URL + "/-/npm/v1/attestations/" + npmEscaped(name) + "@" + version,
				"provenance": map[string]string{"predicateType": npmSLSA},
			}
		}
	}
	for _, name := range []string{"relayed", "shadowed", "failing", "gone"} {
		virtualNPMRemote(t, w, name, map[string]string{"1.0.0": name}, map[string]string{"latest": "1.0.0"}, attested)
	}
	const doc = `{"attestations": [{"predicateType":"` + npmSLSA + `","bundle":{}}]}`
	for _, name := range []string{"relayed", "shadowed"} {
		w.Upstream.Set("/-/npm/v1/attestations/"+name+"@1.0.0", attestationResource(doc))
	}
	w.Upstream.Set("/-/npm/v1/attestations/failing@1.0.0", fakeupstream.Resource{Status: 503})
	// first holds shadowed 1.0.0 too, and comes before the remote.
	virtualNPMLocal(t, w, "first", "shadowed", "1.0.0", "local")

	for range 2 {
		got := w.Request("GET", npmAttestationsPath("virtual", "relayed", "1.0.0"), "reader", "")
		if got.Code != 200 || got.Body.String() != doc || got.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("relayed: %d %s", got.Code, got.Body)
		}
	}
	if n := w.Upstream.Count("GET", "/-/npm/v1/attestations/relayed@1.0.0"); n != 1 {
		t.Fatalf("the upstream was asked %d times", n)
	}
	harness.WantStatus(t, w.Request("GET", npmAttestationsPath("virtual", "shadowed", "1.0.0"), "admin", ""), 404)
	if n := w.Upstream.Count("", "/-/npm/v1/attestations/shadowed@1.0.0"); n != 0 {
		t.Fatalf("a member that does not supply the version was asked %d times", n)
	}
	harness.WantStatus(t, w.Request("GET", npmAttestationsPath("virtual", "failing", "1.0.0"), "reader", ""), 503)
	harness.WantStatus(t, w.Request("GET", npmAttestationsPath("virtual", "gone", "1.0.0"), "reader", ""), 404)
}

// A bundle published with its tarball follows it: it is served and
// advertised exactly while the tarball it attests is beside it.
func TestAccNPMLocalAttestationLifecycle(t *testing.T) {
	onBothDatabases(t, func(t *testing.T) {
		for _, name := range []string{"plain", "@acme/scoped"} {
			t.Run(name, func(t *testing.T) {
				w := attestedWorld{virtualNPMWorld(t, npmfmt.Settings{})}
				bundle := w.publish(t, "first", name, "1.0.0", "published")
				w.serves(t, "published", "first", name, "1.0.0", bundle)
				w.transfers(t, name, bundle)
				w.reindexes(t, name, bundle)
				w.overwrites(t, name, bundle)
				w.publishesConcurrently(t, name)
				w.mirrors(t, name)
			})
		}
	})
}

func (w attestedWorld) transfers(t *testing.T, name, bundle string) {
	t.Helper()
	tarball, sidecar := npmfmt.CanonicalPath(name, "1.0.0"), npmfmt.AttestationPath(name, "1.0.0")
	harness.WantStatus(t, w.Request("DELETE", "/artifactory/first/"+tarball, "admin", ""), 204)
	harness.WantStatus(t, w.Request("GET", "/artifactory/first/"+sidecar, "admin", ""), 404)
	w.serves(t, "deleted", "first", name, "1.0.0", "")
	harness.WantStatus(t, w.Request("POST", "/artifactory/api/trash/restore/first/"+tarball+"?to=first", "admin", ""), 202)
	w.serves(t, "restored", "first", name, "1.0.0", bundle)

	harness.WantStatus(t, w.Request("POST", "/artifactory/api/copy/first/"+tarball+"?to=/second/"+tarball, "admin", ""), 200)
	w.serves(t, "copied from", "first", name, "1.0.0", bundle)
	w.serves(t, "copied to", "second", name, "1.0.0", bundle)

	harness.WantStatus(t, w.Request("DELETE", "/artifactory/second/"+tarball, "admin", ""), 204)
	harness.WantStatus(t, w.Request("POST", "/artifactory/api/move/first/"+tarball+"?to=/second/"+tarball, "admin", ""), 200)
	w.serves(t, "moved from", "first", name, "1.0.0", "")
	harness.WantStatus(t, w.Request("GET", "/artifactory/first/"+sidecar, "admin", ""), 404)
	w.serves(t, "moved to", "second", name, "1.0.0", bundle)
	harness.WantStatus(t, w.Request("POST", "/artifactory/api/move/second/"+tarball+"?to=/first/"+tarball, "admin", ""), 200)
	w.serves(t, "moved back", "first", name, "1.0.0", bundle)
}

func (w attestedWorld) reindexes(t *testing.T, name, bundle string) {
	t.Helper()
	store := w.Runtime.Store
	c, err := store.Repos().Get(t.Context(), "first")
	if err != nil {
		t.Fatal(err)
	}
	// A version indexed before bundles were read has none recorded: the
	// reindex finds the one beside its tarball.
	p, err := store.Packages().Find(t.Context(), "first", name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := store.Packages().Version(t.Context(), p.ID, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	metadata := virtualNPMJSON(t, v.Metadata)
	dist, _ := metadata["dist"].(map[string]any)
	if dist["attestation"] != npmSLSA {
		t.Fatalf("no attestation recorded in %s", v.Metadata)
	}
	delete(dist, "attestation")
	if v.Metadata, err = json.Marshal(metadata); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Packages().PutVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	w.serves(t, "not recorded", "first", name, "1.0.0", "")
	items := &item.Service{Store: store, Blobs: w.Runtime.Blobs, Formats: ecosystem.For}
	if err := items.Reindex(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	w.serves(t, "reindexed", "first", name, "1.0.0", bundle)
}

func (w attestedWorld) overwrites(t *testing.T, name, bundle string) {
	t.Helper()
	virtualNPMLocal(t, w.RemoteWorld, "first", name, "1.0.0", "overwritten")
	harness.WantStatus(t, w.Request("GET", "/artifactory/first/"+npmfmt.AttestationPath(name, "1.0.0"), "admin", ""), 200)
	w.serves(t, "overwritten tarball", "first", name, "1.0.0", "")
	harness.WantStatus(t, w.Request("PUT", "/artifactory/first/"+npmfmt.CanonicalPath(name, "1.0.0"), "admin",
		string(npmTarballOf(name, "1.0.0"))), 201)
	w.serves(t, "the attested tarball again", "first", name, "1.0.0", bundle)
}

// publishesConcurrently publishes one version twice at once with different
// bundles. One publish wins whole: the bundle served is its own, not the
// refused one's.
func (w attestedWorld) publishesConcurrently(t *testing.T, name string) {
	t.Helper()
	const publishers = 2
	var bodies, bundles, answers [publishers]string
	var codes [publishers]int
	for i := range publishers {
		bodies[i], bundles[i] = npmAttestedBody(t, name, "3.0.0", fmt.Sprint("publisher ", i))
	}
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range publishers {
		group.Go(func() {
			<-start
			rec := w.Request("PUT", npmBase+"first/"+npmEscaped(name), "admin", bodies[i])
			codes[i], answers[i] = rec.Code, rec.Body.String()
		})
	}
	close(start)
	group.Wait()
	winner := 0
	if codes[1] == 201 {
		winner = 1
	}
	if codes[winner] != 201 || codes[1-winner] != 403 {
		t.Fatalf("answers %v %q, want one 201 and one 403", codes, answers)
	}
	w.serves(t, "concurrent publishes", "first", name, "3.0.0", bundles[winner])
}

// mirrors applies a version to the federated repository as another member's
// changes, in each order: one member's stream may carry the two files in
// separate transactions.
func (w attestedWorld) mirrors(t *testing.T, name string) {
	t.Helper()
	const version = "4.0.0"
	bundle := w.publish(t, "first", name, version, "mirrored")
	tarball, sidecar := npmfmt.CanonicalPath(name, version), npmfmt.AttestationPath(name, version)
	mirror := w.Runtime.Artifacts.API().FederatedItems
	apply := func(path string) {
		t.Helper()
		it, err := w.Runtime.Store.Items().Get(t.Context(), "first", false, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := mirror.Put(t.Context(), artapi.ItemChange{
			Repository: "second", Path: path, Size: it.Size, Actual: it.Actual, Original: it.Original,
			Created: it.Created, CreatedBy: it.CreatedBy, Modified: it.Modified, ModifiedBy: it.ModifiedBy,
		}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(path string) {
		t.Helper()
		if err := mirror.Delete(t.Context(), "second", path, false, false); err != nil {
			t.Fatal(err)
		}
	}
	apply(tarball)
	w.serves(t, "mirrored tarball", "second", name, version, "")
	apply(sidecar)
	w.serves(t, "mirrored bundle", "second", name, version, bundle)
	remove(sidecar)
	w.serves(t, "mirrored delete of the bundle", "second", name, version, "")
	remove(tarball)
	apply(sidecar)
	apply(tarball)
	w.serves(t, "mirrored bundle first", "second", name, version, bundle)
}
