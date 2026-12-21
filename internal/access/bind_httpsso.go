package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
)

var _ accessapi.HTTPSSOSettings = (*httpSSOSettings)(nil)

// httpSSOSettings binds the descriptor's view of the HTTP SSO settings to the
// same core service the Access API writes through, so both surfaces store one
// document. The descriptor holds the transaction and the administration
// guard, so the calls only join ctx's.
type httpSSOSettings struct {
	st      Store
	trusted func() int
	changed func()
}

func (b *httpSSOSettings) svc() httpsso.Service {
	return httpsso.Service{Configs: b.st.Configs(), Settings: b.st.Settings(), TrustedProxies: b.trusted}
}

func (b *httpSSOSettings) Forget() {
	if b.changed != nil {
		b.changed()
	}
}

func (b *httpSSOSettings) Settings(ctx context.Context) (accessapi.HTTPSSOConfig, error) {
	return b.svc().Get(ctx) //nolint:wrapcheck // the service's errors are the contract's
}

func (b *httpSSOSettings) Plan(ctx context.Context, ch accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	return b.svc().Plan(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}

func (b *httpSSOSettings) Apply(ctx context.Context, ch accessapi.HTTPSSOChange) (accessapi.HTTPSSOOutcome, error) {
	return b.svc().Apply(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}
