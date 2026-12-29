package pypi_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	platsqltest "github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	integrityType = "application/vnd.pypi.integrity.v1+json"
	simpleJSON    = "application/vnd.pypi.simple.v1+json"
)

// onBothDatabases runs test with a virtualPythonWorld mutator that selects
// SQLite, then PostgreSQL. Each world gets a PostgreSQL database of its own.
func onBothDatabases(t *testing.T, test func(t *testing.T, database func(*config.Config))) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { test(t, func(*config.Config) {}) })
	t.Run("postgres", func(t *testing.T) {
		dsn := platsqltest.PostgresDSN(t)
		test(t, func(c *config.Config) {
			c.Database.Driver, c.Database.DSN = "postgres", platsqltest.ScratchDSN(t, dsn)
		})
	})
}

// provenanceDoc is a provenance document whose spacing, number form and
// unknown field show that its bytes are not encoded again; note tells two
// documents apart.
func provenanceDoc(note string) string {
	return `{"version": 1, "attestation_bundles": [ {"note":"` + note + `","kept":1.50} ], "future":true}` + "\n"
}

func provenanceResource(body, media string) fakeupstream.Resource {
	return fakeupstream.Resource{Body: []byte(body), Header: http.Header{"Content-Type": {media}}}
}

func provenanceWheel(version string) string {
	return "demo/" + version + "/demo-" + version + "-py3-none-any.whl"
}

func pypiProvenancePath(key, version string) string {
	return pypiBase + key + "/integrity/" + provenanceWheel(version) + "/provenance"
}

// attestedUpstream serves demo's page below suffix, one of w.Upstream's
// index roots, with a wheel for each entry of links: its version and its
// provenance link, "" for none.
func attestedUpstream(t *testing.T, w *harness.RemoteWorld, suffix string, links map[string]string) {
	t.Helper()
	files := []map[string]any{}
	for version, link := range links {
		name := "demo-" + version + "-py3-none-any.whl"
		body := pypiWheel(t, "demo", version)
		sum := sha256.Sum256(body)
		w.Upstream.Set("/"+suffix+"-files/"+name, provenanceResource(string(body), "application/octet-stream"))
		file := map[string]any{
			"filename": name, "url": "/" + suffix + "-files/" + name,
			"hashes": map[string]string{"sha256": hex.EncodeToString(sum[:])},
		}
		if link != "" {
			file["provenance"] = link
		}
		files = append(files, file)
	}
	page, err := json.Marshal(map[string]any{
		"meta": map[string]string{"api-version": "1.3"}, "name": "demo", "files": files,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Upstream.Set("/"+suffix+"/demo/", provenanceResource(string(page), simpleJSON))
}

// advertisedProvenance is the path of the provenance link that key's page
// gives version's wheel, "" for none. A link is absolute.
func advertisedProvenance(t *testing.T, w *harness.RemoteWorld, key, version string) string {
	t.Helper()
	page := w.Request("GET", pypiBase+key+"/simple/demo/", "admin", "", "Accept", simpleJSON)
	harness.WantStatus(t, page, http.StatusOK)
	var doc struct {
		Files []struct{ Filename, Provenance string }
	}
	if err := json.Unmarshal(page.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	for _, file := range doc.Files {
		if file.Filename != "demo-"+version+"-py3-none-any.whl" || file.Provenance == "" {
			continue
		}
		link, err := url.Parse(file.Provenance)
		if err != nil || !link.IsAbs() || link.Host == "" {
			t.Fatalf("%s advertises %q, which is not absolute", key, file.Provenance)
		}
		return link.EscapedPath()
	}
	return ""
}

func wantProvenance(t *testing.T, w *harness.RemoteWorld, what, key, version, doc string) {
	t.Helper()
	got := w.Request("GET", pypiProvenancePath(key, version), "admin", "")
	if doc == "" {
		if got.Code != http.StatusNotFound {
			t.Fatalf("%s: %s serves %d %s, want 404", what, key, got.Code, got.Body)
		}
		return
	}
	if got.Code != http.StatusOK || got.Body.String() != doc || got.Header().Get("Content-Type") != integrityType {
		t.Fatalf("%s: %s serves %d %q %s, want %s", what, key, got.Code, got.Header().Get("Content-Type"), got.Body, doc)
	}
}

// A remote repository relays the document at the link its upstream's page
// gives, byte for byte and as PyPI's media type, keeps it for the retrieval
// cache period and while offline, and answers an upstream's 404 with 404
// and its failure with the failure. A document over the bound, or one that
// is no provenance, is refused and not kept.
func TestAccPypiProvenanceRemote(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, database func(*config.Config)) {
		w := virtualPythonWorld(t, database)
		links := map[string]string{"9.0": ""}
		for _, version := range []string{"1.0", "2.0", "3.0", "4.0", "5.0", "6.0", "7.0"} {
			links[version] = w.Upstream.URL + "/attested/" + version
		}
		attestedUpstream(t, w, "simple", links)
		doc := provenanceDoc("relayed")
		w.Upstream.Set("/attested/1.0", provenanceResource(doc, integrityType))
		w.Upstream.Set("/attested/2.0", provenanceResource(doc, "application/json"))
		w.Upstream.Set("/attested/3.0", provenanceResource(
			`{"attestation_bundles":[],"pad":"`+strings.Repeat("x", 16<<20)+`"}`, integrityType))
		w.Upstream.Set("/attested/4.0", provenanceResource(`{"attestation_bundles":null}`, integrityType))
		w.Upstream.Set("/attested/6.0", fakeupstream.Resource{Status: http.StatusInternalServerError})

		for _, version := range []string{"1.0", "2.0"} {
			if link := advertisedProvenance(t, w, "remote", version); link != pypiProvenancePath("remote", version) {
				t.Fatalf("the page advertises %q", link)
			}
			for range 2 {
				wantProvenance(t, w, "relayed", "remote", version, doc)
			}
			head := w.Request("HEAD", pypiProvenancePath("remote", version), "reader", "")
			if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Type") != integrityType {
				t.Fatalf("HEAD: %d %v %s", head.Code, head.Header(), head.Body)
			}
			// Its HEAD, which a remote sends before a download by default, is not
			// counted.
			if n := w.Upstream.Count("GET", "/attested/"+version); n != 1 {
				t.Fatalf("the upstream was asked for %s's document %d times", version, n)
			}
		}
		for _, q := range w.Upstream.Requests() {
			if q.Path == "/attested/1.0" && q.Header.Get("Accept") != integrityType {
				t.Fatalf("the upstream was asked with Accept %q", q.Header.Get("Accept"))
			}
		}
		if link := advertisedProvenance(t, w, "remote", "9.0"); link != "" {
			t.Fatalf("a file without provenance advertises %q", link)
		}
		wantProvenance(t, w, "no provenance", "remote", "9.0", "")
		wantProvenance(t, w, "no such file", "remote", "8.0", "")
		for _, version := range []string{"3.0", "4.0"} {
			harness.WantStatus(t, w.Request("GET", pypiProvenancePath("remote", version), "admin", ""), http.StatusBadGateway)
			w.Upstream.Set("/attested/"+version, provenanceResource(doc, integrityType))
			wantProvenance(t, w, "corrected", "remote", version, doc)
		}
		wantProvenance(t, w, "upstream 404", "remote", "5.0", "")
		harness.WantStatus(t, w.Request("GET", pypiProvenancePath("remote", "6.0"), "admin", ""),
			http.StatusInternalServerError)

		pythonConfig(t, w, "remote", func(c *repo.Config) { c.Offline = new(true) })
		before := len(w.Upstream.Requests())
		wantProvenance(t, w, "offline", "remote", "1.0", doc)
		wantProvenance(t, w, "offline and never read", "remote", "7.0", "")
		if n := len(w.Upstream.Requests()); n != before {
			t.Fatalf("an offline remote asked its upstream %d times", n-before)
		}
	})
}

// A virtual repository advertises and serves the document of the member
// that supplies the file. Once a member has the file no later one is asked:
// its document may be about other bytes.
func TestAccPypiProvenanceVirtual(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, database func(*config.Config)) {
		w := virtualPythonWorld(t, database)
		early, late := provenanceDoc("early"), provenanceDoc("late")
		set := func(suffix string, versions map[string]string) {
			t.Helper()
			links := map[string]string{}
			for version, doc := range versions {
				links[version] = ""
				if doc != "" {
					links[version] = w.Upstream.URL + "/" + suffix + "-attested/" + version
					w.Upstream.Set("/"+suffix+"-attested/"+version, provenanceResource(doc, integrityType))
				}
			}
			attestedUpstream(t, w, suffix, links)
		}
		// remote's index is /simple/ and later's /later/, on one upstream.
		set("simple", map[string]string{"1.0": early, "2.0": early, "3.0": "", "4.0": early, "5.0": early, "6.0": early, "7.0": early})
		set("later", map[string]string{"3.0": late, "4.0": late, "5.0": late, "6.0": late, "8.0": late})
		later := *repo.Defaults(&repo.Config{
			Key: "later", Class: repo.Remote, PackageType: repo.PyPI, URL: w.Upstream.URL,
			PyPIRegistryURL: w.Upstream.URL, PyPIRepositorySuffix: "later",
		})
		if err := w.Runtime.Store.Repos().Create(t.Context(), later); err != nil {
			t.Fatal(err)
		}
		pythonConfig(t, w, "virtual", func(c *repo.Config) { c.Repositories = []string{"inner", "second", "later"} })
		pythonPut(t, w, "first", provenanceWheel("1.0"), "demo", "1.0")
		// Off the canonical path, the file is still first's on the merged page.
		pythonPut(t, w, "first", "other/demo-7.0-py3-none-any.whl", "demo", "7.0")
		w.Upstream.Delete("/simple-attested/4.0")
		w.Upstream.Set("/simple-attested/5.0", fakeupstream.Resource{Status: http.StatusInternalServerError})

		serves := func(what, version, doc string) {
			t.Helper()
			link := ""
			if doc != "" {
				link = pypiProvenancePath("virtual", version)
			}
			if got := advertisedProvenance(t, w, "virtual", version); got != link {
				t.Fatalf("%s: the page advertises %q, want %q", what, got, link)
			}
			wantProvenance(t, w, what, "virtual", version, doc)
		}
		serves("a local member's file", "1.0", "")
		serves("a local member's file off its canonical path", "7.0", "")
		serves("a remote member's file", "2.0", early)
		serves("the first remote has none", "3.0", "")
		serves("only the later remote has the file", "8.0", late)
		wantProvenance(t, w, "the first remote's document is gone", "virtual", "4.0", "")
		harness.WantStatus(t, w.Request("GET", pypiProvenancePath("virtual", "5.0"), "admin", ""),
			http.StatusInternalServerError)
		wantProvenance(t, w, "no member has the file", "virtual", "9.0", "")
		for _, path := range []string{
			"/simple-attested/1.0", "/simple-attested/7.0",
			"/later-attested/3.0", "/later-attested/4.0", "/later-attested/5.0",
		} {
			if n := w.Upstream.Count("", path); n != 0 {
				t.Fatalf("%s was asked for %d times", path, n)
			}
		}

		// The first remote's patterns refuse the file, so its download and its
		// document both come from the later one.
		pythonConfig(t, w, "remote", func(c *repo.Config) { c.ExcludesPattern = new("**/demo-6.0-*") })
		wantProvenance(t, w, "the first remote refuses the file", "virtual", "6.0", late)
		pythonConfig(t, w, "remote", func(c *repo.Config) { c.ExcludesPattern = new("") })

		// With priority the remote comes before the local that holds 1.0 too.
		pythonConfig(t, w, "remote", func(c *repo.Config) { c.PriorityResolution = repo.Flex(true) })
		serves("the remote member comes first", "1.0", early)

		// An unreachable index is passed over, as it is for the file.
		pythonConfig(t, w, "remote", func(c *repo.Config) { c.PyPIRepositorySuffix = "absent" })
		wantProvenance(t, w, "the first remote has no index", "virtual", "6.0", late)
	})
}

// Read on the file is all its document needs, so a grant that names wheels
// alone reads it from a remote and a virtual. A caller without it gets the
// answer the file gives, and nothing is fetched for them.
func TestAccPypiProvenanceRead(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, database func(*config.Config)) {
		w := virtualPythonWorld(t, database)
		doc := provenanceDoc("read")
		attestedUpstream(t, w, "simple", map[string]string{"1.0": w.Upstream.URL + "/attested/1.0"})
		w.Upstream.Set("/attested/1.0", provenanceResource(doc, integrityType))
		ctx := t.Context()
		if err := w.Runtime.Store.Users().
			Create(ctx, accesstest.User{Name: "wheels", PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
		if err := w.Runtime.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: "wheels",
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{"wheels": api.ActionRead}},
				Targets: map[string]accesstest.Target{"remote": {Include: []string{"**/*.whl"}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		same := func(user string) {
			t.Helper()
			for _, key := range []string{"remote", "virtual"} {
				got := w.Request("GET", pypiProvenancePath(key, "1.0"), user, "")
				file := w.Request("GET", pypiBase+key+"/"+provenanceWheel("1.0"), user, "")
				if got.Code == http.StatusOK || got.Code != file.Code {
					t.Fatalf("%q in %s: %d %s, the file %d %s", user, key, got.Code, got.Body, file.Code, file.Body)
				}
			}
		}
		same("denied")
		same("")
		if n := w.Upstream.Count("", ""); n != 0 {
			t.Fatalf("a refused read asked the upstream %d times", n)
		}
		// Deploy/Cache fills the cache, for a document as for a file (#1587).
		same("wheels")
		if n := w.Upstream.Count("GET", "/attested/1.0"); n != 0 {
			t.Fatalf("a caller who may not fill the cache downloaded the document %d times", n)
		}
		harness.WantStatus(t, w.Request("GET", pypiProvenancePath("remote", "1.0"), "reader", ""), http.StatusOK)
		for _, key := range []string{"remote", "virtual"} {
			got := w.Request("GET", pypiProvenancePath(key, "1.0"), "wheels", "")
			if got.Code != http.StatusOK || got.Body.String() != doc {
				t.Fatalf("a wheel reader in %s: %d %s", key, got.Code, got.Body)
			}
		}
	})
}

// The remote's credentials stay on its own origin: a document on another
// host is asked for without them, and a link that is refused is never
// asked for at all.
func TestAccPypiProvenanceCredentials(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, database func(*config.Config)) {
		other := fakeupstream.New(t, fakeupstream.Options{})
		private := fakeupstream.New(t, fakeupstream.Options{})
		w := virtualPythonWorld(t, database, func(c *config.Config) {
			c.Remote.AllowedPrivateOrigins = []string{other.URL}
		})
		pythonConfig(t, w, "remote", func(c *repo.Config) { c.Username, c.Password = "source-user", "source-secret" })
		doc := provenanceDoc("other host")
		attestedUpstream(t, w, "simple", map[string]string{
			"1.0": other.URL + "/doc",
			"2.0": w.Upstream.URL + "/attested/2.0",
			"3.0": private.URL + "/doc",
			"4.0": strings.Replace(other.URL, "://", "://user:secret@", 1) + "/refused",
		})
		for _, up := range []*fakeupstream.Server{other, private} {
			up.Set("/doc", provenanceResource(doc, integrityType))
			up.Set("/refused", provenanceResource(doc, integrityType))
		}
		w.Upstream.Set("/attested/2.0", provenanceResource(doc, integrityType))

		wantProvenance(t, w, "another host", "remote", "1.0", doc)
		wantProvenance(t, w, "the remote's host", "remote", "2.0", doc)
		// The page cannot tell that the address is private: the request is
		// refused before a connection.
		harness.WantStatus(t, w.Request("GET", pypiProvenancePath("remote", "3.0"), "admin", ""), http.StatusBadGateway)
		if link := advertisedProvenance(t, w, "remote", "4.0"); link != "" {
			t.Fatalf("a refused link is advertised as %q", link)
		}
		wantProvenance(t, w, "a refused link", "remote", "4.0", "")

		requests := other.Requests()
		if other.Count("GET", "/doc") != 1 || other.Count("", "/doc") != len(requests) || len(private.Requests()) != 0 {
			t.Fatalf("the other host was asked %v, the private one %v", requests, private.Requests())
		}
		for _, q := range requests {
			for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
				if q.Header.Get(header) != "" {
					t.Fatalf("the remote's %s reached another host", header)
				}
			}
		}
		sent := false
		for _, q := range w.Upstream.Requests() {
			sent = sent || q.Path == "/attested/2.0" && q.Header.Get("Authorization") != ""
		}
		if !sent {
			t.Fatal("the remote's own host was asked without its credentials")
		}
	})
}
