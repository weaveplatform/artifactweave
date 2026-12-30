package evidence

import (
	"errors"
	"log/slog"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidencehttp "github.com/weaveplatform/artifactweave/internal/evidence/adapters/http"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/reader"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/resolve"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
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
	// Files are the artifacts module's evidence files: the subjects evidence
	// is about, and the documents and attachments below a repository's
	// evidence folder. Nil is a module without evidence files: its
	// operations answer 501, and its Reader returns no record, since none
	// can be shown to be about a file's present content.
	Files artifactsapi.EvidenceFiles
	// Packages names the package version a subject's file belongs to, for
	// a read by id and for the type a create records. Nil leaves a file's
	// name and version empty and records it as an artifact.
	Packages artifactsapi.PackageIndex
	// Leads and Builds find the file that stands for a package version and
	// for a build run, for a prepared statement and for the entity routes.
	// Nil answers 501 for that kind of subject.
	Leads  artifactsapi.LeadFiles
	Builds artifactsapi.BuildSubjects
	// EdgeRole is distribution.edge_role. The files port has no edge gate,
	// since it makes the server's own writes, so every evidence write
	// refuses an edge node itself.
	EdgeRole bool
	// Now is the clock of a write; nil is time.Now.
	Now func() time.Time
	// Log takes what the consumer of evidence file events cannot index;
	// nil is slog.Default.
	Log *slog.Logger
	// TrustRoots are the Sigstore trust roots a certificate-signed bundle is
	// verified against, read by app from evidence.trusted_root_file at start.
	// Nil is no roots: no such bundle verifies.
	TrustRoots *attest.Roots
	// TrustedSigners are the rules of evidence.trusted_signers, which app
	// checked at start. A bundle the roots verify counts as verified only
	// when one of them names its signer; the zero value names none.
	TrustedSigners verify.Signers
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
	read := reader.Reader{Store: d.Store, Repositories: d.Repositories, Authority: m.Authority()}
	// Only when set: a nil contract in an interface would not be nil to
	// the reader.
	if d.Packages != nil {
		read.Packages = d.Packages
	}
	if d.Files != nil {
		read.Files = d.Files
		read.Names = resolve.Subjects{Files: d.Files, Leads: d.Leads, Builds: d.Builds}
	}
	m.api.Reader = read
	if d.Files != nil {
		svc := &service.Service{
			Store: d.Store, Files: d.Files, Repositories: d.Repositories, Authority: m.Authority(),
			Reader: m.api.Reader, EdgeRole: d.EdgeRole, Now: d.Now,
			Judge: verify.Judge{Roots: d.TrustRoots, Signers: d.TrustedSigners},
		}
		// Only when set: a nil contract in the interface would not be nil
		// to the judge.
		if d.Access.TrustedKeys != nil {
			svc.Judge.Keys = d.Access.TrustedKeys
		}
		svc.Leads, svc.Builds = d.Leads, d.Builds
		if d.Packages != nil {
			svc.Packages = d.Packages
		}
		m.http.Service = svc
	}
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

// Subscribe registers the module's consumer of the artifacts module's
// evidence file events, which keeps the records in step with the files a
// copy, move, delete or restore of a subject wrote or removed. Call it
// before the bus registers its work. A module without evidence files has
// no record a file could lead, and subscribes nothing.
func (m *Module) Subscribe(bus lifecycle.Subscriber) error {
	if m.deps.Files == nil {
		return nil
	}
	return lifecycle.Reconciler{Store: m.deps.Store, Files: m.deps.Files, Log: m.deps.Log}.Subscribe(bus) //nolint:wrapcheck // the reconciler names the topic
}
