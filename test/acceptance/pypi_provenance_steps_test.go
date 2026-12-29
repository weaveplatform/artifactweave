package acceptance

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
)

const (
	// pypiAttestedDir holds a genuine attested package: pypi-attestations
	// trusts only Sigstore's public roots, so no document made here would
	// verify.
	pypiAttestedDir   = "testdata/pypi-attested"
	pypiAttestedWheel = "sampleproject-4.0.0-py3-none-any.whl"
	pypiAttestedSdist = "sampleproject-4.0.0.tar.gz"
	pypiIntegrityType = "application/vnd.pypi.integrity.v1+json"
	pypiSimpleType    = "application/vnd.pypi.simple.v1+json"
)

// registerPyPIProvenance registers the steps of pypi_remote.feature's
// provenance scenario.
func (w *world) registerPyPIProvenance(sc *godog.ScenarioContext) {
	sc.Step(`^a Python upstream serves the genuine attested package$`, w.pypiAttestedUpstream)
	sc.Step(
		`^I save the genuine attested package and the provenance "([^"]*)" links it to as "([^"]*)"$`,
		w.savePyPIAttested,
	)
}

// pypiAttestedUpstream serves the package's wheel, with its provenance, and
// its source archive, without. The document is at a path unlike PyPI's, so
// only a reader of the page's link finds it.
func (w *world) pypiAttestedUpstream() error {
	if err := w.remoteUpstream("/ready", "ready"); err != nil {
		return err
	}
	document := "/attested/" + pypiAttestedWheel + "/provenance"
	files := []map[string]any{}
	for _, name := range []string{pypiAttestedWheel, pypiAttestedSdist} {
		body, err := os.ReadFile(filepath.Join(pypiAttestedDir, name))
		if err != nil {
			return err
		}
		w.remote.Set("/files/"+name, fakeupstream.Resource{
			Body: body, Header: http.Header{"Content-Type": {"application/octet-stream"}},
		})
		file := map[string]any{
			"filename": name, "url": w.remote.URL + "/files/" + name,
			"hashes": map[string]string{"sha256": fmt.Sprintf("%x", sha256.Sum256(body))},
		}
		if name == pypiAttestedWheel {
			file["provenance"] = w.remote.URL + document
		}
		files = append(files, file)
	}
	provenance, err := os.ReadFile(filepath.Join(pypiAttestedDir, "provenance.json"))
	if err != nil {
		return err
	}
	w.remote.Set(document, fakeupstream.Resource{
		Body: provenance, Header: http.Header{"Content-Type": {pypiIntegrityType}},
	})
	page, err := json.Marshal(map[string]any{
		"meta": map[string]string{"api-version": "1.3"}, "name": "sampleproject", "files": files,
	})
	if err != nil {
		return err
	}
	w.remote.Set("/simple/sampleproject/", fakeupstream.Resource{
		Body: page, Header: http.Header{"Content-Type": {pypiSimpleType}},
	})
	return nil
}

// savePyPIAttested reads the project's page in repo and follows its links
// to the files, saved under their own names, and to the wheel's provenance,
// saved as provenance.
func (w *world) savePyPIAttested(repo, provenance string) error {
	page := "/artifactory/api/pypi/" + repo + "/simple/sampleproject/"
	if err := w.savePyPILink(page, "", pypiSimpleType); err != nil {
		return err
	}
	var doc struct {
		Files []struct {
			Filename   string `json:"filename"`
			URL        string `json:"url"`
			Provenance string `json:"provenance"`
		} `json:"files"`
	}
	if err := json.Unmarshal(w.body, &doc); err != nil {
		return err
	}
	if len(doc.Files) != 2 {
		return fmt.Errorf("the page lists %d files, want 2", len(doc.Files))
	}
	for _, file := range doc.Files {
		// A virtual's file links are relative to the page.
		base, err := url.Parse(w.url + page)
		if err != nil {
			return err
		}
		link, err := base.Parse(file.URL)
		if err != nil {
			return err
		}
		if err := w.savePyPILink(link.EscapedPath(), file.Filename, ""); err != nil {
			return err
		}
		if (file.Provenance != "") != (file.Filename == pypiAttestedWheel) {
			return fmt.Errorf("%s has the provenance link %q", file.Filename, file.Provenance)
		}
		if file.Provenance == "" {
			continue
		}
		document, err := url.Parse(file.Provenance)
		if err != nil {
			return err
		}
		if !document.IsAbs() || document.Host != base.Host {
			return fmt.Errorf("the provenance link %q is no absolute URL of this server", file.Provenance)
		}
		if err := w.savePyPILink(document.EscapedPath(), provenance, pypiIntegrityType); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(w.dir, provenance)); err != nil {
		return errors.New("the page links the wheel to no provenance")
	}
	return nil
}

// savePyPILink gets path as admin, checks that its media type is want when
// that is set, and writes the answer to the scenario's file name, if any.
func (w *world) savePyPILink(path, name, want string) error {
	if err := w.send(http.MethodGet, path, "", func(r *http.Request) {
		r.SetBasicAuth("admin", testAdminPassword)
		if want != "" {
			r.Header.Set("Accept", want)
		}
	}); err != nil {
		return err
	}
	if err := w.statusIs(http.StatusOK); err != nil {
		return err
	}
	if got := w.header.Get("Content-Type"); want != "" && got != want {
		return fmt.Errorf("%s has the media type %q, want %q", path, got, want)
	}
	if name == "" {
		return nil
	}
	return w.writeFile(name, &godog.DocString{Content: string(w.body)})
}
