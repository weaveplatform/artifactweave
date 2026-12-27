package acceptance

import (
	"fmt"
	"net/http"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
)

// registerSCIM binds scim.feature's own steps: a write sent as the
// provisioning token the scenario kept, in SCIM's media type. The discovery
// scenario needs none of them; it reads with the shared steps.
func (w *world) registerSCIM(sc *godog.ScenarioContext) {
	sc.Step(`^I (POST|PUT|PATCH) "([^"]*)" with the kept token "([^"]*)" and body:$`,
		func(method, path, token string, body *godog.DocString) error {
			return w.scimSend(method, path, token, w.expand(body.Content))
		})
	sc.Step(`^I DELETE "([^"]*)" with the kept token "([^"]*)"$`, func(path, token string) error {
		return w.scimSend(http.MethodDelete, path, token, "")
	})
	sc.Step(`^the scripted (Okta|Entra) client sends the (user|group) step "([^"]*)" with the kept token "([^"]*)" and variables:$`,
		w.scimScripted)
}

// scimScripted sends one step of a scripted provisioning client's documented
// sequence (accesstest.OktaUserSteps and its three siblings): a replay of the
// requests Okta or Microsoft publishes, not Okta and not Microsoft Entra ID.
// The table holds the step's placeholders, one name and value to a row. The
// answer is kept as the response, for the steps that read it, as scimSend
// keeps its own.
func (w *world) scimScripted(provider, kind, step, token string, vars *godog.Table) error {
	tok, ok := w.vars[token]
	if !ok {
		return fmt.Errorf("no token kept as %q", token)
	}
	values := map[string]string{}
	for _, row := range vars.Rows {
		if len(row.Cells) != 2 {
			return fmt.Errorf("a variable row needs a name and a value, not %d cells", len(row.Cells))
		}
		values[row.Cells[0].Value] = row.Cells[1].Value
	}
	client, users, groups := accesstest.NewOktaSCIM(w.t, w.url, tok, http.DefaultClient), accesstest.OktaUserSteps(), accesstest.OktaGroupSteps()
	if provider == "Entra" {
		client, users, groups = accesstest.NewEntraSCIM(w.t, w.url, tok, http.DefaultClient), accesstest.EntraUserSteps(), accesstest.EntraGroupSteps()
	}
	steps := users
	if kind == "group" {
		steps = groups
	}
	found, ok := accesstest.SCIMStepNamed(steps, step)
	if !ok {
		return fmt.Errorf("%s documents no %s step %q", provider, kind, step)
	}
	answer := client.Do(found, values)
	w.status, w.header, w.body = answer.Status, answer.Header, answer.Body
	return nil
}

func (w *world) scimSend(method, path, token, body string) error {
	tok, ok := w.vars[token]
	if !ok {
		return fmt.Errorf("no token kept as %q", token)
	}
	return w.send(method, w.expand(path), body, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			r.Header.Set("Content-Type", "application/scim+json")
		}
	})
}
