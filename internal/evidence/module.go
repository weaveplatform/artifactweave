package evidence

import (
	"errors"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidencehttp "github.com/weaveplatform/artifactweave/internal/evidence/adapters/http"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/reader"
)

// Store is the part of the metadata store the module is built over: its
// records and the module event stream, with the shared unit of work.
type Store interface {
	port.Store
}

// Deps supplies the module's store, the access module's contracts and the
// artifacts module's repositories.
type Deps struct {
	Store Store
	// Access gives the authority its current checks: the authenticator, the
	// authorizer and the project guard. A contract it lacks leaves
	// AllowCurrent refusing, as a server without that service does.
	Access accessapi.API
	// Repositories gives a subject's repository its class, by which a
	// permission target can cover it.
	Repositories artifactsapi.Repositories
	// TrustRoots are the Sigstore trust roots a certificate-signed bundle is
	// verified against, read by app from evidence.trusted_root_file at start.
	// Nil is no roots: no such bundle verifies.
	TrustRoots *attest.Roots
}

var (
	errNoStore        = errors.New("evidence: Deps.Store is required")
	errNoRepositories = errors.New("evidence: Deps.Repositories is required")
)

// Module owns evidence: the records, their verdicts and who may create,
// read or revoke them. Construction does no I/O.
type Module struct {
	deps Deps
	api  evidenceapi.API
	http evidencehttp.EvidenceAPI
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	switch {
	case d.Store == nil:
		return nil, errNoStore
	case d.Repositories == nil:
		return nil, errNoRepositories
	}
	m := &Module{deps: d}
	m.api.Reader = reader.Reader{Store: d.Store, Repositories: d.Repositories, Authority: m.Authority()}
	return m, nil
}

// API returns the module's published surface.
func (m *Module) API() evidenceapi.API { return m.api }

// Authority returns the module's permission checks, which its write
// operations ask inside their transaction.
func (m *Module) Authority() authority.Authority {
	return authority.Authority{
		Authenticator: m.deps.Access.Authenticator,
		Authorizer:    m.deps.Access.Authorizer,
		Projects:      m.deps.Access.Projects,
	}
}

// HTTP returns the module's part of the Evidence strict server, which app
// mounts over the generated stubs.
func (m *Module) HTTP() *evidencehttp.EvidenceAPI { return &m.http }
