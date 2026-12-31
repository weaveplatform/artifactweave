package acceptance

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"

	"github.com/cucumber/godog"
)

// bundleStatement is what a scenario reads of a version's statement: its
// files and the sources they were asked for with.
type bundleStatement struct {
	Subject []struct {
		URI         string `json:"uri"`
		Annotations struct {
			SourceRepoKey string `json:"sourceRepoKey"`
		} `json:"annotations"`
	} `json:"subject"`
	Predicate struct {
		Sources []struct {
			Type string `json:"sourceType"`
		} `json:"sources"`
	} `json:"predicate"`
}

// registerReleaseBundlesV2 adds the steps release bundle v2 scenarios need:
// a signing key pair whose public half the scenario keeps, and checks of a
// version's signed statement made here, without the server's code.
func (w *world) registerReleaseBundlesV2(sc *godog.ScenarioContext) {
	sc.Step(`^I create the release bundle signing key pair "([^"]*)" as admin$`, w.createBundleKeyPair)
	sc.Step(`^the signed statement of release bundle "([^"]*)" version "([^"]*)" verifies against the key pair "([^"]*)"$`,
		w.bundleStatementVerifies)
	sc.Step(`^the statement lists (\d+) files$`, w.statementListsCount)
	sc.Step(`^the statement lists the file "([^"]*)" from "([^"]*)"$`, w.statementListsFile)
	sc.Step(`^the statement has a source of type "([^"]*)"$`, w.statementHasSource)
}

// bundleKeyVar names where a scenario keeps a pair's public key.
func bundleKeyVar(name string) string { return "release-bundle-key:" + name }

// createBundleKeyPair posts a freshly generated RSA pair under name and
// keeps its public key, so the scenario verifies a signature with the key
// it made and not with one the server hands back.
func (w *world) createBundleKeyPair(name string) error {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	pub, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return err
	}
	public := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}))
	body, err := json.Marshal(map[string]string{
		"pairName": name, "pairType": "RSA", "alias": name,
		"privateKey": string(pem.EncodeToMemory(&pem.Block{
			Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k),
		})),
		"publicKey": public,
	})
	if err != nil {
		return err
	}
	if err := w.send(http.MethodPost, "/artifactory/api/security/keypair", string(body),
		func(r *http.Request) { r.SetBasicAuth("admin", testAdminPassword) }); err != nil {
		return err
	}
	if err := w.statusIs(http.StatusCreated); err != nil {
		return err
	}
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars[bundleKeyVar(name)] = public
	return nil
}

// bundleStatementVerifies downloads a version's envelope from the storing
// repository, checks its one signature over DSSE's pre-authentication
// encoding with the public key kept for pair, and leaves the statement as
// the response body for the steps that read it.
func (w *world) bundleStatementVerifies(name, version, pair string) error {
	public, err := w.kept(bundleKeyVar(pair))
	if err != nil {
		return err
	}
	block, _ := pem.Decode([]byte(public))
	if block == nil {
		return fmt.Errorf("the key kept for %q is not PEM", pair)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return err
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return fmt.Errorf("the key kept for %q is a %T, want an RSA key", pair, parsed)
	}
	if err := w.getAsAdmin("/artifactory/release-bundles-v2/" + name + "/" + version + "/release-bundle.json.evd"); err != nil {
		return err
	}
	if err := w.statusIs(http.StatusOK); err != nil {
		return err
	}
	var env struct {
		Payload     string `json:"payload"`
		PayloadType string `json:"payloadType"`
		Signatures  []struct {
			KeyID string `json:"keyid"`
			Sig   string `json:"sig"`
		} `json:"signatures"`
	}
	if err := json.Unmarshal(w.body, &env); err != nil {
		return fmt.Errorf("the envelope is not JSON: %w", err)
	}
	if env.PayloadType != "application/vnd.in-toto+json" || len(env.Signatures) != 1 {
		return fmt.Errorf("the envelope has payload type %q and %d signatures", env.PayloadType, len(env.Signatures))
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return fmt.Errorf("the envelope's payload: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil {
		return fmt.Errorf("the envelope's signature: %w", err)
	}
	signed := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(env.PayloadType), env.PayloadType, len(payload), payload))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, signed[:], sig); err != nil {
		return fmt.Errorf("the statement's signature does not verify with the key pair %q: %w", pair, err)
	}
	w.body = payload
	return nil
}

func (w *world) statement() (bundleStatement, error) {
	var s bundleStatement
	if err := json.Unmarshal(w.body, &s); err != nil {
		return s, fmt.Errorf("the response is not a statement: %w", err)
	}
	return s, nil
}

func (w *world) statementListsCount(want int) error {
	s, err := w.statement()
	if err != nil {
		return err
	}
	if len(s.Subject) != want {
		return fmt.Errorf("the statement lists %d files, want %d: %s", len(s.Subject), want, w.body)
	}
	return nil
}

func (w *world) statementListsFile(uri, repository string) error {
	s, err := w.statement()
	if err != nil {
		return err
	}
	for _, f := range s.Subject {
		if f.URI == uri && f.Annotations.SourceRepoKey == repository {
			return nil
		}
	}
	return fmt.Errorf("the statement lists no file %q from %q: %s", uri, repository, w.body)
}

func (w *world) statementHasSource(sourceType string) error {
	s, err := w.statement()
	if err != nil {
		return err
	}
	for _, src := range s.Predicate.Sources {
		if src.Type == sourceType {
			return nil
		}
	}
	return fmt.Errorf("the statement has no source of type %q: %s", sourceType, w.body)
}
