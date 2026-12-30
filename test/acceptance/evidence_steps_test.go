package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"
)

func (w *world) registerEvidence(sc *godog.ScenarioContext) {
	sc.Step(`^I read the JSON file "([^"]*)"$`, w.readJSONFile)
	sc.Step(
		`^I POST the evidence kept as "([^"]*)" to "([^"]*)" as admin with "([^"]*)" of its predicate changed to "([^"]*)"$`,
		w.postChangedEvidence,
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
