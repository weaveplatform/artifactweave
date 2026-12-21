package federated

import (
	"context"
	"errors"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.ExternalIdentities = Publisher{}

// errNoAuthenticator answers Publish on a Publisher built without one, as
// the configuration binding is: it only counts providers.
var errNoAuthenticator = errors.New("federated: Publisher has no authenticator")

// Publisher implements accessapi.ExternalIdentities. It is separate from
// Logins to break the construction cycle: the authenticator takes Logins as
// authn.Options.External, and Publisher is built after it.
type Publisher struct {
	Logins *Logins
	// Auth publishes; nil leaves a publisher that only answers Enabled.
	Auth *authn.Authenticator
}

// Publish checks the assertion outside any transaction (Logins.Login), then
// publishes it in the authenticator's one guarded transaction
// (authn.Authenticator.PublishExternal). It performs no I/O on the
// provider's behalf.
func (p Publisher) Publish(ctx context.Context, a accessapi.ExternalAssertion) (kernel.Principal, error) {
	if p.Auth == nil {
		return kernel.Principal{}, errNoAuthenticator
	}
	name, login, err := p.Logins.Login(ctx, a)
	if err != nil {
		return kernel.Principal{}, err
	}
	return p.Auth.PublishExternal(ctx, name, login) //nolint:wrapcheck // the authenticator's sentinels
}

// Enabled delegates to Logins.Enabled.
func (p Publisher) Enabled(ctx context.Context) (bool, error) { return p.Logins.Enabled(ctx) }
