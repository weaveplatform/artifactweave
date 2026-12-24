package acceptance

import (
	"fmt"
	"net/http"

	"github.com/cucumber/godog"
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
