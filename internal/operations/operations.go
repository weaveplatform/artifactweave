package operations

import (
	"log/slog"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	operationshttp "github.com/weaveplatform/artifactweave/internal/operations/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
)

// Deps binds the operations module to one runtime.
type Deps struct {
	Telemetry  *observe.Telemetry
	Authorizer accessapi.Authorizer
	Log        *slog.Logger
}

// Module serves instance operations.
type Module struct{ metrics *operationshttp.MetricsAPI }

// New binds instance operations to the runtime.
func New(d Deps) *Module {
	return &Module{metrics: operationshttp.NewMetrics(d.Telemetry, d.Authorizer, d.Log)}
}

// HTTP provides the partial embedded in the Artifactory strict server.
func (m *Module) HTTP() *operationshttp.MetricsAPI { return m.metrics }
