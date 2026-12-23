package acceptance

import "github.com/cucumber/godog"

// registerSCIM binds scim.feature's own steps. The discovery scenario needs
// none: it creates its token, keeps it and sends it with the shared steps.
// The user and group scenarios add theirs here.
func (*world) registerSCIM(*godog.ScenarioContext) {}
