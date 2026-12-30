package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest/attesttest"
)

func (w *world) registerEvidence(sc *godog.ScenarioContext) {
	sc.Step(`^I read the JSON file "([^"]*)"$`, w.readJSONFile)
	sc.Step(
		`^I POST the evidence kept as "([^"]*)" to "([^"]*)" as admin with "([^"]*)" of its predicate changed to "([^"]*)"$`,
		w.postChangedEvidence,
	)
	sc.Step(`^the evidence setup is on "(sqlite|postgres)"$`, w.evidenceSetupOn)
	sc.Step(`^I GET "([^"]*)" as admin until the JSON field "([^"]*)" has (\d+) entries$`, w.getAsAdminUntilLen)
	sc.Step(`^every entry of the JSON field "([^"]*)" has "([^"]*)" equal to "([^"]*)"$`, w.everyEntryHas)
	sc.Step(
		`^I POST the evidence kept as "([^"]*)" to "([^"]*)" with the kept token "([^"]*)"$`,
		w.postEvidenceWithToken,
	)
	sc.Step(
		`^the registry is running on "(sqlite|postgres)" and trusts the Sigstore signer "([^"]*)"$`,
		w.startTrustingSigner,
	)
	sc.Step(
		`^a Sigstore bundle "([^"]*)" about a file of content "([^"]*)", signed by "([^"]*)"$`,
		w.writeSigstoreBundle,
	)
}

// readJSONFile puts a file a command wrote where the JSON steps read. A
// command's own output also holds what it logs, which is not JSON.
func (w *world) readJSONFile(name string) error {
	content, err := os.ReadFile(filepath.Join(w.dir, name))
	if err != nil {
		return err
	}
	if !json.Valid(content) {
		return fmt.Errorf("%s is not JSON:\n%s", name, content)
	}
	w.body = content
	return nil
}

// postChangedEvidence posts a stored DSSE document again after changing one
// member of its predicate, under the signature of the original. Nobody can
// change a stored document, so this is how a scenario gets one whose
// signature does not cover its payload.
func (w *world) postChangedEvidence(name, path, member, value string) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(w.vars[name]), &envelope); err != nil {
		return fmt.Errorf("the evidence kept as %q: %w", name, err)
	}
	// encoding/json reads and writes a []byte as base64, as DSSE does.
	var payload []byte
	if err := json.Unmarshal(envelope["payload"], &payload); err != nil {
		return fmt.Errorf("the payload of %q: %w", name, err)
	}
	var statement map[string]any
	if err := json.Unmarshal(payload, &statement); err != nil {
		return fmt.Errorf("the statement of %q: %w", name, err)
	}
	predicate, ok := statement["predicate"].(map[string]any)
	if !ok {
		return fmt.Errorf("the statement of %q has no predicate: %s", name, payload)
	}
	if was, ok := predicate[member]; !ok || was == value {
		return errors.New("the change must replace a member with another value: " + member)
	}
	predicate[member] = value
	changed, err := json.Marshal(statement)
	if err != nil {
		return err
	}
	if envelope["payload"], err = json.Marshal(changed); err != nil {
		return err
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	return w.send(http.MethodPost, path, string(body), func(r *http.Request) {
		r.SetBasicAuth("admin", w.adminPassword())
	})
}

// evidenceSigning is the certificate authority and transparency log a
// scenario's registry trusts, which sign its Sigstore bundles.
type evidenceSigning struct {
	services  *attesttest.Services
	authority *attesttest.Authority
}

// evidenceSetupOn gives a scenario of evidence_jf.feature its Background on
// backend. The Background's registry runs on SQLite, so that needs nothing.
// PostgreSQL needs another registry, which knows nothing the Background
// stored: it gets a token, the trusted key and the repository again, and
// the CLI's server entry is pointed at it. The key pair is the one the CLI
// generated, whose files it refuses to write a second time.
func (w *world) evidenceSetupOn(backend string) error {
	if backend == "sqlite" {
		return nil
	}
	if err := w.startOn(backend); err != nil {
		return err
	}
	asAdmin := func(r *http.Request) { r.SetBasicAuth("admin", w.adminPassword()) }
	answered := func(method, path, body string, want int) error {
		if err := w.send(method, path, body, asAdmin); err != nil {
			return err
		}
		return w.statusIs(want)
	}
	if err := answered(http.MethodPost, "/access/api/v1/tokens", `{"expires_in":3600}`, http.StatusOK); err != nil {
		return err
	}
	if err := w.keepOutputField("access_token", "admin-token"); err != nil {
		return err
	}
	if err := w.runJF("config add evd --url {platform} --artifactory-url {url} --access-token {admin-token} --interactive=false --overwrite"); err != nil {
		return err
	}
	if err := w.commandSucceeds(); err != nil {
		return err
	}
	public, err := os.ReadFile(filepath.Join(w.dir, "keys", "evidence.pub"))
	if err != nil {
		return err
	}
	key, err := json.Marshal(map[string]string{"alias": "evidence-signer", "key": string(public)})
	if err != nil {
		return err
	}
	if err := answered(http.MethodPost, "/artifactory/api/security/keys/trusted", string(key), http.StatusCreated); err != nil {
		return err
	}
	return answered(http.MethodPut, "/artifactory/api/repositories/evd-client",
		`{"rclass":"local","packageType":"generic"}`, http.StatusOK)
}

// getAsAdminUntilLen asks again until the list at field has want entries.
// Evidence follows its file in work the server queues, so a read just
// after a copy, a move or a restore can still be the earlier state.
func (w *world) getAsAdminUntilLen(path, field string, want int) error {
	deadline := time.Now().Add(queuedWait)
	for {
		if err := w.getAsAdmin(path); err != nil {
			return err
		}
		err := w.jsonFieldLen(field, want)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// everyEntryHas checks one member of each entry of the list at field. It
// holds for an empty list, whose length the scenario checks beside it.
func (w *world) everyEntryHas(field, member, want string) error {
	v, err := w.jsonField(field)
	if err != nil {
		return err
	}
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("field %q is not an array: %v", field, v)
	}
	for i, entry := range list {
		object, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("entry %d of %q is not an object: %v", i, field, entry)
		}
		got, ok := object[member]
		if !ok || fmt.Sprint(got) != want {
			return fmt.Errorf("entry %d of %q has %q %v, want %q", i, field, member, got, want)
		}
	}
	return nil
}

// postEvidenceWithToken posts a stored document again, unchanged, as the
// user of a kept token: what that user may do is then all the answer can
// turn on.
func (w *world) postEvidenceWithToken(name, path, token string) error {
	document, ok := w.vars[name]
	if !ok {
		return fmt.Errorf("no evidence kept as %q", name)
	}
	bearer, ok := w.vars[token]
	if !ok {
		return fmt.Errorf("no token kept as %q", token)
	}
	return w.send(http.MethodPost, w.expand(path), document, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+bearer)
	})
}

// startTrustingSigner starts the registry on backend with a trust root of
// the scenario's own and one rule, for signer. The server reads the root
// file once, at start, so the file is written first and the registry
// starts here and nowhere else in the scenario.
func (w *world) startTrustingSigner(backend, signer string) error {
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	signing := &evidenceSigning{services: attesttest.NewServices(), authority: attesttest.NewAuthority("acceptance", true)}
	root := filepath.Join(dir, "trusted-root.json")
	if err := os.WriteFile(root, signing.authority.RootJSON(signing.services.Log(), nil), 0o600); err != nil {
		return err
	}
	rules, err := json.Marshal([]map[string]string{{"name": "acceptance", "issuer": attesttest.Issuer, "subject": signer}})
	if err != nil {
		return err
	}
	w.env = append(w.env,
		"ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE="+root,
		"ARTIFACTWEAVE_EVIDENCE_TRUSTED_SIGNERS="+string(rules))
	w.evidenceSigning = signing
	return w.startOn(backend)
}

// writeSigstoreBundle writes a bundle whose certificate the scenario's
// authority issued to signer, about a file that holds content: the server
// refuses a statement that does not name the file's SHA-256. The bundle
// has an entry of the scenario's transparency log, which its root demands.
func (w *world) writeSigstoreBundle(name, content, signer string) error {
	if w.evidenceSigning == nil {
		return errors.New("no step started a registry that trusts a Sigstore signer")
	}
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(content))
	statement, err := json.Marshal(map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"subject":       []map[string]any{{"digest": map[string]string{"sha256": hex.EncodeToString(digest[:])}}},
		"predicateType": "https://example.test/approval/v1",
		"predicate":     map[string]string{"decision": "approved"},
	})
	if err != nil {
		return err
	}
	bundle := w.evidenceSigning.services.BundleJSON(attesttest.Spec{
		From: w.evidenceSigning.authority, Logged: true, Payload: statement, Signer: signer,
	})
	return os.WriteFile(filepath.Join(dir, name), bundle, 0o600)
}
