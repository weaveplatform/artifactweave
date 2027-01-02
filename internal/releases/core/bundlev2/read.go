package bundlev2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// DefaultProject is the key the Lifecycle answers give a bundle that
// belongs to no project, and DefaultProjectName the name they give it.
const (
	DefaultProject     = "default"
	DefaultProjectName = "Default"
)

// PathNotFound is the captured answer of a read for a version whose signed
// statement is not stored (research 47, "Reads").
func PathNotFound(k model.VersionKey) error {
	return apierror.New(http.StatusNotFound, "Path not found: "+k.Repository+"/"+k.ManifestPath())
}

// Described returns the record of a version that has its signed statement:
// one that is recorded and not FAILED. A FAILED version never stored one or
// lost it with its folder, so it answers as a version that is not there.
func (s Service) Described(ctx context.Context, k model.VersionKey) (model.Version, error) {
	v, err := s.Store.Versions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Version{}, PathNotFound(k)
	case err != nil:
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	case v.Status == model.VersionFailed:
		return model.Version{}, PathNotFound(k)
	}
	return v, nil
}

// Files returns one window of a version's files in subject order, and how
// many it has.
func (s Service) Files(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	files, total, err := s.Store.VersionFiles().List(ctx, k, w)
	if err != nil {
		return nil, 0, fmt.Errorf("files of release bundle %s: %w", k, err)
	}
	return files, total, nil
}

// Visible returns the record of a version the caller may read, a draft too:
// what the GraphQL reads show. kernel.ErrForbidden without Read, asked
// before anything is looked up, so the refusal is the same whether or not
// the version exists.
//
// kernel.ErrNotFound for a version that is not recorded and for one that is
// not whole: still being created, FAILED or being deleted [I]. It is
// releasesapi.ErrNoRepository when the storing repository does not exist
// either, as captured. The default one is made by the first create, so that
// it is missing only says that there is no version yet.
func (s Service) Visible(ctx context.Context, k model.VersionKey) (model.Version, error) {
	if err := s.Authority.Allow(ctx, k, authority.Read); err != nil {
		return model.Version{}, err //nolint:wrapcheck // the kernel's sentinel
	}
	v, err := s.Store.Versions().Get(ctx, k)
	switch {
	case err == nil && (v.Status == model.VersionCompleted || v.Status == model.VersionDraft):
		return v, nil
	case err == nil:
		return model.Version{}, fmt.Errorf("release bundle %s is %s: %w", k, v.Status, kernel.ErrNotFound)
	case !errors.Is(err, kernel.ErrNotFound), s.Repositories == nil, k.Repository == model.DefaultRepository:
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	switch _, found := s.Repositories.Get(ctx, k.Repository); {
	case errors.Is(found, kernel.ErrNotFound):
		return model.Version{}, fmt.Errorf("%s: %w", k.Repository, releasesapi.ErrNoRepository)
	case found != nil:
		return model.Version{}, fmt.Errorf("storing repository %s: %w", k.Repository, found)
	}
	return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
}

// FilesByPath returns one window of the files of a version the caller may
// read, by path and then source repository, and how many it has.
func (s Service) FilesByPath(ctx context.Context, k model.VersionKey, w port.Window) ([]model.VersionFile, int, error) {
	if err := s.Authority.Allow(ctx, k, authority.Read); err != nil {
		return nil, 0, err //nolint:wrapcheck // the kernel's sentinel
	}
	files, total, err := s.Store.VersionFiles().ListByPath(ctx, k, w)
	if err != nil {
		return nil, 0, fmt.Errorf("files of release bundle %s: %w", k, err)
	}
	return files, total, nil
}

// BuiltFrom returns the runs the BUILDS sources of a version the caller may
// read name, in the statement's order. The statement is the only durable
// list of them; a draft's is in its unsigned document.
func (s Service) BuiltFrom(ctx context.Context, k model.VersionKey) ([]SourceBuild, error) {
	v, err := s.Visible(ctx, k)
	if err != nil {
		return nil, err
	}
	var st Statement
	if v.Draft() {
		st, err = readDraft(ctx, s.Items, k)
	} else {
		st, _, err = storedStatement(ctx, s.Items, k)
	}
	if err != nil {
		return nil, err
	}
	var out []SourceBuild
	for _, source := range st.Predicate.Sources {
		if source.Type == SourceBuilds {
			out = append(out, source.Builds...)
		}
	}
	return out, nil
}

// Exists reports whether a version is recorded and not FAILED: a draft is
// there, and a version whose creation failed is not, as captured.
func (s Service) Exists(ctx context.Context, k model.VersionKey) (bool, error) {
	switch v, err := s.Store.Versions().Get(ctx, k); {
	case err == nil:
		return v.Status != model.VersionFailed, nil
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	default:
		return false, fmt.Errorf("read release bundle %s: %w", k, err)
	}
}

// readable is the predicate a list hands its store: the versions the
// request's caller may read.
func (s Service) readable(ctx context.Context) func(model.VersionKey) bool {
	return func(k model.VersionKey) bool { return s.Authority.Allow(ctx, k, authority.Read) == nil }
}

// readableName is the same for a list of names.
func (s Service) readableName(ctx context.Context, repository string) func(string) bool {
	return func(name string) bool { return s.Authority.AllowName(ctx, repository, name, authority.Read) == nil }
}

// List returns one window of the versions q selects that the caller may
// read, and how many of those there are.
func (s Service) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	q.Allowed = s.readable(ctx)
	versions, total, err := s.Store.Versions().List(ctx, q)
	if err != nil {
		return nil, 0, fmt.Errorf("list release bundles of %s: %w", q.Repository, err)
	}
	return versions, total, nil
}

// Latest returns the first COMPLETED version of q's name that q selects, in
// q's order, among those the caller may read: by default the one created
// last. None, for an unknown name too, is the captured 404, which names no
// version.
func (s Service) Latest(ctx context.Context, q port.VersionQuery) (model.Version, error) {
	q.Statuses, q.Window = []model.VersionStatus{model.VersionCompleted}, port.Window{Limit: 1}
	versions, _, err := s.List(ctx, q)
	if err != nil {
		return model.Version{}, err
	}
	if len(versions) == 0 {
		return model.Version{}, apierror.New(http.StatusNotFound,
			"Records not found, repository: "+q.Repository+", name: "+q.Name)
	}
	return versions[0], nil
}

// ScopeReadable is the rule of a read that names no bundle: nil when the
// repository has no bundle name at all, or one the caller may read, and
// kernel.ErrForbidden when it has names and the caller may read none. So a
// caller with nothing to read is told so, and an empty repository is an
// empty list to everyone.
func (s Service) ScopeReadable(ctx context.Context, repository string) error {
	names, err := s.Store.Versions().Names(ctx, repository, nil)
	if err != nil {
		return fmt.Errorf("names of release bundles of %s: %w", repository, err)
	}
	if len(names) == 0 || slices.ContainsFunc(names, s.readableName(ctx, repository)) {
		return nil
	}
	return kernel.ErrForbidden
}

// Project returns the key and the name the answers show for the project of
// a storing repository: the default ones for a repository of no project,
// one that is not known, or a service that reads no repositories. A project
// without a display name, or whose name cannot be told, shows its key.
func (s Service) Project(ctx context.Context, repository string) (key, name string, err error) {
	if s.Repositories == nil {
		return DefaultProject, DefaultProjectName, nil
	}
	c, err := s.Repositories.Get(ctx, repository)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && c.ProjectKey == "":
		return DefaultProject, DefaultProjectName, nil
	case err != nil:
		return "", "", fmt.Errorf("storing repository %s: %w", repository, err)
	}
	if s.Authority.Projects == nil {
		return c.ProjectKey, c.ProjectKey, nil
	}
	name, err = s.Authority.Projects.DisplayName(ctx, c.ProjectKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && name == "":
		return c.ProjectKey, c.ProjectKey, nil
	case err != nil:
		return "", "", fmt.Errorf("project %s: %w", c.ProjectKey, err)
	}
	return c.ProjectKey, name, nil
}

// Names returns, ordered, the bundle names of a repository the caller may
// read. A name is left out when all of its versions are FAILED or drafts,
// as captured: only a version that is or was being created for good, or is
// being deleted, makes its name one of the list.
func (s Service) Names(ctx context.Context, repository string) ([]string, error) {
	names, err := s.Store.Versions().Names(ctx, repository, []model.VersionStatus{
		model.VersionStarted, model.VersionCompleted, model.VersionDeleting,
	})
	if err != nil {
		return nil, fmt.Errorf("names of release bundles of %s: %w", repository, err)
	}
	allowed := s.readableName(ctx, repository)
	return slices.DeleteFunc(names, func(name string) bool { return !allowed(name) }), nil
}

// Groups returns one window of the bundle names q selects that the caller
// may read, each with its summary, and how many of those there are.
func (s Service) Groups(ctx context.Context, q port.GroupQuery) ([]model.VersionGroup, int, error) {
	q.Allowed = s.readableName(ctx, q.Repository)
	groups, total, err := s.Store.Versions().Groups(ctx, q)
	if err != nil {
		return nil, 0, fmt.Errorf("groups of release bundles of %s: %w", q.Repository, err)
	}
	return groups, total, nil
}

// The members a search by artifact orders by.
const (
	SortName    = port.OrderName
	SortVersion = port.OrderVersion
)

// Ordering is one member a search by artifact orders by, and its direction.
type Ordering struct {
	By  string
	Asc bool
}

// DefaultSearchOrder is the order of a search by artifact that asks for
// none, as JFrog documents it: by name, and a name's versions downwards.
func DefaultSearchOrder() []Ordering {
	return []Ordering{{By: SortName, Asc: true}, {By: SortVersion}}
}

// ArtifactQuery asks which versions of a storing repository hold a file.
// One of ArtifactPath and SHA256 is given.
type ArtifactQuery struct {
	Repository string
	// ArtifactPath is the file's path inside the repository a version took
	// it from, without that repository's key.
	ArtifactPath string
	SHA256       string
	// Name keeps the versions of one bundle; Origin those created here
	// (model.BundleSource) or received (model.BundleReceived).
	Name   string
	Origin model.BundleOrigin
	Order  []Ordering
	port.Window
}

// ByArtifact returns one window of the versions that hold the file q names
// and that the caller may read, drafts among them. As captured, a path is
// matched whole and with regard to case against the path a file had in its
// source repository, whichever that was; a SHA-256 matches a version that
// holds that content; and given both, one file must have both. Where a
// promotion put the file is not looked at. A FAILED version is left out.
func (s Service) ByArtifact(ctx context.Context, q ArtifactQuery) ([]model.Version, error) {
	keys, err := s.Store.VersionFiles().Containing(ctx, q.Repository, q.SHA256, "", q.ArtifactPath)
	if err != nil {
		return nil, fmt.Errorf("release bundles holding %s %s: %w", q.ArtifactPath, q.SHA256, err)
	}
	allowed := s.readable(ctx)
	var out []model.Version
	for _, k := range keys {
		if q.Name != "" && k.Name != q.Name || !allowed(k) {
			continue
		}
		v, err := s.Store.Versions().Get(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			// Deleted since its files were listed.
			continue
		case err != nil:
			return nil, fmt.Errorf("read release bundle %s: %w", k, err)
		case v.Status == model.VersionFailed || q.Origin != "" && v.Origin != q.Origin:
			continue
		}
		out = append(out, v)
	}
	order := q.Order
	if len(order) == 0 {
		order = DefaultSearchOrder()
	}
	slices.SortFunc(out, func(a, b model.Version) int {
		for _, o := range order {
			c := strings.Compare(a.Key.Name, b.Key.Name)
			if o.By == SortVersion {
				c = strings.Compare(a.Key.Version, b.Key.Version)
			}
			if !o.Asc {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Or(strings.Compare(a.Key.Name, b.Key.Name), strings.Compare(a.Key.Version, b.Key.Version))
	})
	from := min(q.Offset, len(out))
	return out[from:min(from+q.Limit, len(out))], nil
}

// SetTag sets the tag of a version, or removes it when tag is empty, and
// returns the version. The caller has asked Read; an unknown version is
// kernel.ErrNotFound, which the set and the removal each answer in their
// own captured words, and then Annotate is asked of the caller's authority as
// it is now, inside the transaction that writes. The signed statement does
// not hold the tag and is not touched.
func (s Service) SetTag(ctx context.Context, k model.VersionKey, tag string) (model.Version, error) {
	// Read before the transaction, so that the 404 comes before the 403 of
	// a caller who may read and not annotate, and the authority guard is
	// taken before the version's lock as its contract asks.
	if _, err := s.Store.Versions().Get(ctx, k); err != nil {
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	var out model.Version
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Authority.AllowCurrent(ctx, k, authority.Annotate); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		v, err := s.Store.Versions().GetForUpdate(ctx, k)
		if err != nil {
			return err //nolint:wrapcheck // matched below
		}
		v.Tag = tag
		out = v
		return s.Store.Versions().Update(ctx, v) //nolint:wrapcheck // named below
	})
	var typed *apierror.Error
	switch {
	case err == nil:
		return out, nil
	case errors.As(err, &typed):
		return model.Version{}, err //nolint:wrapcheck // the typed refusal carries its status
	default:
		return model.Version{}, fmt.Errorf("tag release bundle %s: %w", k, err)
	}
}
