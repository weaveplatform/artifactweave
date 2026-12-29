package pypihttp_test

import (
	"encoding/json"
	"fmt"
	stdhtml "html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	pypifmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
)

const (
	provenanceMedia = "application/vnd.pypi.integrity.v1+json"
	provenanceDoc   = `{"version": 1, "attestation_bundles": [ {"kept":1.50} ]}` + "\n"
)

// provenanceForms are the two forms of a page, by the Accept that asks for
// each.
var provenanceForms = map[string]string{"json": pipAccept, "html": "text/html"}

// provenancePage serves demo's page in form, declaring version unless it is
// "", with one wheel for each entry of links: its version, and the raw JSON
// value of its provenance, "" for none. A JSON string is the attribute's
// value in HTML, and any other value is written there as it is.
func (f *remoteFixture) provenancePage(form, version string, links map[string]string) {
	files, anchors := []map[string]any{}, ""
	for v, raw := range links {
		name := "demo-" + v + "-py3-none-any.whl"
		sum := strings.Repeat("a", 64)
		file := map[string]any{
			"filename": name, "url": "/files/" + name, "hashes": map[string]string{"sha256": sum},
		}
		attribute := ""
		if raw != "" {
			file["provenance"] = json.RawMessage(raw)
			value := raw
			_ = json.Unmarshal([]byte(raw), &value)
			attribute = ` data-provenance="` + stdhtml.EscapeString(value) + `"`
		}
		files = append(files, file)
		anchors += `<a href="/files/` + name + `#sha256=` + sum + `"` + attribute + `>` + name + "</a>\n"
	}
	if form == "json" {
		f.setJSON("/custom/simple/demo/", map[string]any{
			"meta": map[string]any{"api-version": version, "_last-serial": 7},
			"name": "demo", "files": files,
		})
		return
	}
	declared := ""
	if version != "" {
		declared = `<meta name="pypi:repository-version" content="` + version + `">`
	}
	f.up.Set("/custom/simple/demo/", fakeupstream.Resource{
		Body:   []byte("<!DOCTYPE html><html><head>" + declared + "</head><body>" + anchors + "</body></html>"),
		Header: http.Header{"Content-Type": {"text/html"}},
	})
}

var (
	anchorPattern     = regexp.MustCompile(`<a ([^>]*)>([^<]*)</a>`)
	provenancePattern = regexp.MustCompile(` data-provenance="([^"]*)"`)
	versionPattern    = regexp.MustCompile(`<meta name="pypi:repository-version" content="([^"]*)">`)
)

// provenanceLinks reads the link of each file of a page that has one.
func provenanceLinks(t *testing.T, form, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if form == "json" {
		var doc struct {
			Files []map[string]any `json:"files"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		for _, file := range doc.Files {
			if link, ok := file["provenance"]; ok {
				out[fmt.Sprint(file["filename"])] = fmt.Sprint(link)
			}
		}
		return out
	}
	for _, anchor := range anchorPattern.FindAllStringSubmatch(body, -1) {
		if link := provenancePattern.FindStringSubmatch(anchor[1]); link != nil {
			out[stdhtml.UnescapeString(anchor[2])] = stdhtml.UnescapeString(link[1])
		}
	}
	return out
}

// A remote's page gives an absolute link on this server for each file whose
// upstream names its provenance, whichever form either page takes. A link
// that is null, relative, malformed or refused is no link, and the page
// still lists its file. Every advertised link answers the document, and a
// file without one 404.
func TestAccProvenanceLinks(t *testing.T) {
	for upstreamForm := range provenanceForms {
		for form, accept := range provenanceForms {
			t.Run(upstreamForm+" as "+form, func(t *testing.T) {
				f := newRemoteFixture(t)
				document := func(v string) string { return `"` + f.up.URL + `/attested/` + v + `"` }
				links := map[string]string{
					"1.0": document("1.0"),
					// An epoch's "!" needs escaping in a URL.
					"1!2.0": document("epoch"),
					"3.0":   "",
					"3.1":   `null`,
					"3.2":   `"/integrity/demo/3.2/demo-3.2-py3-none-any.whl/provenance"`,
					"3.3":   `7`,
					"3.4":   `"http://%"`,
					"3.5":   `"http://user:secret@provenance.example/doc"`,
					"3.6":   `"file:///etc/passwd"`,
					"3.7":   `"mailto:owner"`,
					"3.8":   `"` + f.up.URL + `/%2e%2e/doc"`,
				}
				f.provenancePage(upstreamForm, "1.4", links)
				for _, path := range []string{"/attested/1.0", "/attested/epoch"} {
					f.up.Set(path, fakeupstream.Resource{
						Body: []byte(provenanceDoc), Header: http.Header{"Content-Type": {provenanceMedia}},
					})
				}
				page := f.do(http.MethodGet, remoteRegistry+"simple/demo/", "reader", "Accept", accept)
				wantStatus(t, page, http.StatusOK)
				body := page.Body.String()
				integrity := base + remoteRegistry + "integrity/demo/"
				want := map[string]string{
					"demo-1.0-py3-none-any.whl":   integrity + "1.0/demo-1.0-py3-none-any.whl/provenance",
					"demo-1!2.0-py3-none-any.whl": integrity + "1%212.0/demo-1%212.0-py3-none-any.whl/provenance",
				}
				got := provenanceLinks(t, form, body)
				if diff := cmp.Diff(want, got); diff != "" {
					t.Fatalf("links (-want +got):\n%s\n%s", diff, body)
				}
				if strings.Contains(body, f.up.URL) || strings.Contains(body, "secret") {
					t.Fatalf("the upstream's link is in the page:\n%s", body)
				}
				for v := range links {
					name := "demo-" + v + "-py3-none-any.whl"
					if !strings.Contains(body, name) {
						t.Errorf("the page lacks %s:\n%s", name, body)
					}
					if want[name] == "" {
						path := remoteRegistry + "integrity/demo/" + v + "/" + name + "/provenance"
						wantStatus(t, f.do(http.MethodGet, path, "reader"), http.StatusNotFound)
					}
				}
				for _, link := range got {
					doc := f.do(http.MethodGet, strings.TrimPrefix(link, base), "reader")
					wantAnswer(t, doc, http.StatusOK, strings.TrimSpace(provenanceDoc))
					if media := doc.Header().Get("Content-Type"); media != provenanceMedia {
						t.Errorf("%s: Content-Type %q", link, media)
					}
				}
			})
		}
	}
}

// A page with a provenance link declares the simple API's version 1.3, or
// the upstream's when that is higher, where its form keeps it. A page
// without one is byte for byte the page artifactweave served before it
// passed provenance on: the goldens were written by that code.
func TestAccProvenancePageVersion(t *testing.T) {
	const huge = "1.99999999999999999999"
	for upstreamForm := range provenanceForms {
		f := newRemoteFixture(t)
		link := `"` + f.up.URL + `/attested/1.0"`
		for _, c := range []struct{ upstream, want string }{
			{"", "1.3"}, {"1.0", "1.3"}, {"1.2", "1.3"}, {"1.3", "1.3"}, {"1.4", "1.4"}, {"1.10", "1.10"}, {huge, huge},
		} {
			if upstreamForm == "json" && c.upstream == "" {
				continue // PEP 691 requires a JSON page to declare one
			}
			f.clock.Advance(time.Minute)
			f.provenancePage(upstreamForm, c.upstream, map[string]string{"1.0": link, "2.0": ""})
			var doc struct {
				Meta map[string]any `json:"meta"`
			}
			body := f.do(http.MethodGet, remoteRegistry+"simple/demo/", "reader", "Accept", pipAccept).Body
			if err := json.Unmarshal(body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Meta["api-version"] != c.want {
				t.Errorf("%s %q as JSON: meta %v, want %s", upstreamForm, c.upstream, doc.Meta, c.want)
			}
			if upstreamForm == "json" && doc.Meta["_last-serial"] != 7.0 {
				t.Errorf("the upstream's other meta members are gone: %v", doc.Meta)
			}
			page := f.do(http.MethodGet, remoteRegistry+"simple/demo/", "reader").Body.String()
			head := `<meta name="api-version" value="2" /><meta name="pypi:repository-version" content="` +
				c.want + `"></head>`
			if !strings.Contains(page, head) || len(versionPattern.FindAllString(page, -1)) != 1 {
				t.Errorf("%s %q as HTML lacks %s:\n%s", upstreamForm, c.upstream, head, page)
			}
		}

		raw, err := os.ReadFile(filepath.Join("testdata", "remote-upstream."+upstreamForm))
		if err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(time.Minute)
		media := map[string]string{"json": "application/vnd.pypi.simple.v1+json", "html": "text/html"}[upstreamForm]
		f.up.Set("/custom/simple/demo/", fakeupstream.Resource{
			Body: raw, Header: http.Header{"Content-Type": {media}},
		})
		for form, accept := range provenanceForms {
			page := f.do(http.MethodGet, remoteRegistry+"simple/demo/", "reader", "Accept", accept)
			wantStatus(t, page, http.StatusOK)
			golden(t, "remote-from-"+upstreamForm+"."+form, page.Body.Bytes())
		}
	}
}

// The provenance of a file follows the file's own rules: a caller who may
// not read it, a pattern on its upstream path and a blackout refuse both
// alike, before the document's URL is asked. A path that names no file of
// the project is a miss.
func TestAccProvenanceFollowsItsFile(t *testing.T) {
	f := newRemoteFixture(t)
	f.provenancePage("json", "1.3", map[string]string{
		"1.0": `"` + f.up.URL + `/attested/1.0"`, "2.0": `"` + f.up.URL + `/attested/2.0"`,
	})
	const (
		file1 = "demo/1.0/demo-1.0-py3-none-any.whl"
		file2 = "demo/2.0/demo-2.0-py3-none-any.whl"
	)
	get := func(path, user string) string {
		rec := f.do(http.MethodGet, remoteRegistry+path, user)
		return fmt.Sprint(rec.Code, " ", rec.Body)
	}
	for _, user := range []string{"partial", "nobody", "anonymous"} {
		if doc, file := get("integrity/"+file2+"/provenance", user), get(file2, user); doc != file {
			t.Errorf("%s: the document answers %s, the file %s", user, doc, file)
		}
	}
	f.setPolicy(t, "pypi-remote", false, "", "files/**")
	wantAnswer(t, f.do(http.MethodGet, remoteRegistry+"integrity/"+file1+"/provenance", "reader"),
		http.StatusNotFound, rejected("pypi-remote", "files/demo-1.0-py3-none-any.whl"))
	f.setPolicy(t, "pypi-remote", true, "", "")
	wantAnswer(t, f.do(http.MethodGet, remoteRegistry+"integrity/"+file1+"/provenance", "reader"),
		http.StatusNotFound, blackedOut("pypi-remote", file1))
	f.setPolicy(t, "pypi-remote", false, "", "")
	if n := f.up.Count("", "/attested/1.0") + f.up.Count("", "/attested/2.0"); n != 0 {
		t.Fatalf("a refused read asked for the document %d times", n)
	}

	f.up.Set("/attested/1.0", fakeupstream.Resource{
		Body: []byte(provenanceDoc), Header: http.Header{"Content-Type": {provenanceMedia}},
	})
	// The project's name and the version in other spellings name the file.
	for _, path := range []string{file1, "Demo/v1.0/demo-1.0-py3-none-any.whl"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			wantStatus(t, f.do(method, remoteRegistry+"integrity/"+path+"/provenance", "partial"), http.StatusOK)
		}
	}
	for _, path := range []string{
		"integrity/demo/2.0/demo-1.0-py3-none-any.whl/provenance",
		"integrity/other/1.0/demo-1.0-py3-none-any.whl/provenance",
		"integrity/-demo-/1.0/demo-1.0-py3-none-any.whl/provenance",
		"integrity/demo/1.0/demo-1.0.txt/provenance",
		"integrity/demo/1.0/demo-1.0.tar.gz/provenance",
		"integrity/" + file1 + "/provenance/",
		"integrity/" + file1,
		file1 + "/provenance",
	} {
		wantStatus(t, f.do(http.MethodGet, remoteRegistry+path, "reader"), http.StatusNotFound)
	}
}

// A local or federated repository keeps no provenance: its page names none
// and every file answers 404, after the file's own refusals.
func TestAccProvenanceLocal(t *testing.T) {
	f := newFixture(t, pypifmt.Settings{SimpleJSON: true})
	for _, key := range []string{"pypi-local", "pypi-fed"} {
		f.deploy(t, key, "demo/1.0/demo-1.0-py3-none-any.whl",
			wheel(t, "demo", "1.0", metadata("demo", "1.0", "")), nil)
		repository := "/artifactory/api/pypi/" + key + "/"
		path := repository + "integrity/demo/1.0/demo-1.0-py3-none-any.whl/provenance"
		wantStatus(t, f.do(http.MethodGet, path, "reader"), http.StatusNotFound)
		wantStatus(t, f.do(http.MethodHead, path, "reader"), http.StatusNotFound)
		wantStatus(t, f.do(http.MethodGet, path, "nobody"), http.StatusForbidden)
		wantStatus(t, f.do(http.MethodGet, path, "anonymous"), http.StatusUnauthorized)
		for _, accept := range provenanceForms {
			page := f.do(http.MethodGet, repository+"simple/demo/", "reader", "Accept", accept)
			wantStatus(t, page, http.StatusOK)
			if strings.Contains(page.Body.String(), "provenance") {
				t.Errorf("%s advertises provenance:\n%s", key, page.Body)
			}
		}
		f.setPolicy(t, key, true, "", "")
		wantAnswer(t, f.do(http.MethodGet, path, "reader"), http.StatusNotFound,
			blackedOut(key, "demo/1.0/demo-1.0-py3-none-any.whl"))
	}
}

// A store that fails while a virtual looks for the member holding a file
// answers 500: passing over that member could serve another's document.
func TestAccProvenanceVirtualFaults(t *testing.T) {
	for _, fail := range []string{"Get", "Find"} {
		f := newFixture(t, pypifmt.Settings{}, func(s pkgroute.Store) pkgroute.Store {
			return faulty{Store: s, fail: fail}
		})
		publishVirtual(t, f, "", false, "pypi-local")
		rec := f.do(http.MethodGet,
			virtualPublishBase+"integrity/demo/1.0/demo-1.0-py3-none-any.whl/provenance", "reader")
		if rec.Code != http.StatusInternalServerError || len(f.faults) != 1 {
			t.Errorf("%s: %d %s, faults %v", fail, rec.Code, rec.Body, f.faults)
		}
	}
}
