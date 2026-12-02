package releases

import (
	"errors"
	"log/slog"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	releaseshttp "github.com/weaveplatform/artifactweave/internal/releases/adapters/http"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Store is the releases metadata plus the instance settings that hold the
// Distribution settings. All methods share one unit of work.
type Store interface {
	port.Store
	Settings() settings.SettingsStore
}

// Deps supplies the module's store, current access and the instance's
// identity. Access's DestinationPermissions and Tokens serve the
// Distribution permissions and tokens; without them those operations
// answer 501 and distribution stays an administrator's.
type Deps struct {
	Store  Store
	Access accessapi.API
	// InstanceID is the instance's jfrt@<uuid> identity, from which the
	// Distribution service id is derived.
	InstanceID string
	Log        *slog.Logger
}

var errNoStore = errors.New("releases: Deps.Store is required")

// Module owns release bundles v1 and their distribution. Construction does no
// I/O and starts no worker.
type Module struct {
	deps Deps
	api  releasesapi.API
}

// Authoriser is the destination check distribution and its deletion run on
// the edges they selected: an administrator always, anyone else only on
// edges a Distribution permission covers.
func (m *Module) Authoriser() distribution.Authoriser {
	return distribution.Authoriser{Permissions: m.deps.Access.DestinationPermissions}
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	return &Module{deps: d}, nil
}

// API returns the module's published contracts.
func (m *Module) API() releasesapi.API { return m.api }

// HTTP returns the module's partial strict servers: the Distribution spec's
// and the Artifactory spec's release bundle operations.
func (m *Module) HTTP() (*releaseshttp.DistributionAPI, *releaseshttp.ReleaseBundlesAPI) {
	system := &distribution.System{Store: m.deps.Store, InstanceID: m.deps.InstanceID}
	security := releaseshttp.Security{
		Permissions: m.deps.Access.DestinationPermissions,
		Tokens:      m.deps.Access.Tokens,
		Identity:    m.deps.Access.Identity,
	}
	return &releaseshttp.DistributionAPI{System: system, Security: security}, &releaseshttp.ReleaseBundlesAPI{}
}
