package acceptance

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
)

const (
	// npmAttestedDir holds a genuine attested package: npm trusts only
	// Sigstore's public roots, so no bundle made here would verify.
	npmAttestedDir     = "testdata/npm-attested"
	npmAttestedTarball = "abbrev-3.0.0.tgz"
	npmSLSAPredicate   = "https://slsa.dev/provenance/v1"
)

// registerNPMAttestations registers the steps of npm_attestations.feature.
func (w *world) registerNPMAttestations(sc *godog.ScenarioContext) {
	sc.Step(`^an npm upstream serves the genuine attested package$`, w.npmAttestedUpstream)
	sc.Step(`^the genuine attested package and its provenance bundle are saved as "([^"]*)" and "([^"]*)"$`,
		w.saveNPMAttested)
	sc.Step(`^I publish the genuine attested package to "([^"]*)" with a broken bundle signature as admin$`,
		w.publishBrokenAttestation)
}

// npmAttestedUpstream serves the package as registry.npmjs.org does: its
// packument, tarball, attestations document and signing keys. Only the
// registry's address changes, which no signature covers.
func (w *world) npmAttestedUpstream() error {
	if err := w.remoteUpstream("/ready", "ready"); err != nil {
		return err
	}
	for path, file := range map[string]string{
		"/abbrev":                             "packument.json",
		"/abbrev/-/" + npmAttestedTarball:     npmAttestedTarball,
		"/-/npm/v1/attestations/abbrev@3.0.0": "attestations.json",
		"/-/npm/v1/keys":                      "keys.json",
	} {
		body, err := os.ReadFile(filepath.Join(npmAttestedDir, file))
		if err != nil {
			return err
		}
		mediaType := "application/octet-stream"
		if filepath.Ext(file) == ".json" {
			mediaType = "application/json"
		}
		if file == "packument.json" {
			body = bytes.ReplaceAll(body, []byte("https://registry.npmjs.org"), []byte(w.remote.URL))
		}
		w.remote.Set(path, fakeupstream.Resource{
			Body: body, Header: map[string][]string{"Content-Type": {mediaType}},
		})
	}
	return nil
}

// npmProvenance is the package's SLSA provenance bundle, the kind npm
// publish --provenance sends.
func npmProvenance() (json.RawMessage, error) {
	raw, err := os.ReadFile(filepath.Join(npmAttestedDir, "attestations.json"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Attestations []struct {
			PredicateType string          `json:"predicateType"`
			Bundle        json.RawMessage `json:"bundle"`
		} `json:"attestations"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	for _, a := range doc.Attestations {
		if a.PredicateType == npmSLSAPredicate {
			return a.Bundle, nil
		}
	}
	return nil, fmt.Errorf("attestations.json has no %s bundle", npmSLSAPredicate)
}

// saveNPMAttested writes the tarball and the bundle for npm publish
// --provenance-file.
func (w *world) saveNPMAttested(tarball, bundle string) error {
	raw, err := os.ReadFile(filepath.Join(npmAttestedDir, npmAttestedTarball))
	if err != nil {
		return err
	}
	provenance, err := npmProvenance()
	if err != nil {
		return err
	}
	if err := w.writeFile(tarball, &godog.DocString{Content: string(raw)}); err != nil {
		return err
	}
	return w.writeFile(bundle, &godog.DocString{Content: string(provenance)})
}

// publishBrokenAttestation puts the body npm publish --provenance-file
// sends, with one bit of the bundle's signature changed. npm verifies a
// bundle before it sends one, so npm cannot publish this. The subject and
// the digest stay true, so the server, which leaves signatures to the
// client, stores it, and only the audit can tell.
func (w *world) publishBrokenAttestation(repo string) error {
	provenance, err := npmProvenance()
	if err != nil {
		return err
	}
	bundle, err := breakSignature(provenance)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(npmAttestedDir, "packument.json"))
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	versions, _ := doc["versions"].(map[string]any)
	version, _ := versions["3.0.0"].(map[string]any)
	dist, ok := version["dist"].(map[string]any)
	if !ok {
		return errors.New("packument.json has no dist for 3.0.0")
	}
	// The registry adds these: a publisher sends neither.
	delete(dist, "signatures")
	delete(dist, "attestations")
	delete(doc, "time")
	tarball, err := os.ReadFile(filepath.Join(npmAttestedDir, npmAttestedTarball))
	if err != nil {
		return err
	}
	doc["_attachments"] = map[string]any{
		npmAttestedTarball: map[string]any{
			"content_type": "application/octet-stream",
			"data":         base64.StdEncoding.EncodeToString(tarball), "length": len(tarball),
		},
		"abbrev-3.0.0.sigstore": map[string]any{
			"content_type": "application/vnd.dev.sigstore.bundle+json;version=0.2",
			"data":         string(bundle), "length": len(bundle),
		},
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return w.send(http.MethodPut, "/artifactory/api/npm/"+repo+"/abbrev", string(body),
		func(r *http.Request) {
			r.SetBasicAuth("admin", testAdminPassword)
			r.Header.Set("Content-Type", "application/json")
		})
}

// breakSignature flips the last bit of the envelope's signature. The bytes
// stay a well-formed ECDSA signature, so the audit fails on what was signed
// and not on a parse.
func breakSignature(bundle json.RawMessage) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(bundle, &doc); err != nil {
		return nil, err
	}
	envelope, _ := doc["dsseEnvelope"].(map[string]any)
	signatures, _ := envelope["signatures"].([]any)
	if len(signatures) != 1 {
		return nil, fmt.Errorf("the bundle has %d signatures, want 1", len(signatures))
	}
	signature, _ := signatures[0].(map[string]any)
	text, _ := signature["sig"].(string)
	sig, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, errors.New("the bundle's signature is empty")
	}
	sig[len(sig)-1] ^= 1
	signature["sig"] = base64.StdEncoding.EncodeToString(sig)
	return json.Marshal(doc)
}
