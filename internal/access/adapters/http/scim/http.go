package scim

import (
	"log/slog"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// Deps is what the SCIM operations need.
type Deps struct {
	// API is the access module's contract; its SCIM member is nil in a
	// router built without an authenticator, and the operations then answer
	// as unimplemented.
	API accessapi.API
	// Log receives the errors a 500 hides; nil uses slog's default.
	Log *slog.Logger
}

// ProvisioningAPI serves the SCIM 2.0 operations of the Access
// specification. It holds the generated strict-server methods it
// implements; the rest stay the generated 501 stubs.
type ProvisioningAPI struct {
	deps Deps
}

// New returns the SCIM operations over d.
func New(d Deps) *ProvisioningAPI { return &ProvisioningAPI{deps: d} }

func (a *ProvisioningAPI) log() *slog.Logger {
	if a.deps.Log == nil {
		return slog.Default()
	}
	return a.deps.Log
}
