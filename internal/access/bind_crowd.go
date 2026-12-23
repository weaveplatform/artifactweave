package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
)

var _ accessapi.CrowdSettings = crowdSettings{}

// crowdSettings binds the descriptor's view of the Crowd settings to the same
// core service the Access Crowd API writes through, so both surfaces store
// one document. The descriptor holds the transaction and the administration
// guard, so the calls only join ctx's; an enabling write there turns the
// internal password switch off as the Access API's does.
type crowdSettings struct {
	st Store
}

func (b crowdSettings) svc() crowd.Service {
	return crowd.Service{Configs: b.st.Configs(), Settings: b.st.Settings()}
}

func (b crowdSettings) Settings(ctx context.Context) (accessapi.CrowdConfig, error) {
	return b.svc().Get(ctx) //nolint:wrapcheck // the service's errors are the contract's
}

func (b crowdSettings) Plan(ctx context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	return b.svc().Plan(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}

func (b crowdSettings) Apply(ctx context.Context, ch accessapi.CrowdChange) (accessapi.CrowdOutcome, error) {
	return b.svc().Apply(ctx, ch) //nolint:wrapcheck // the service's errors are the contract's
}
