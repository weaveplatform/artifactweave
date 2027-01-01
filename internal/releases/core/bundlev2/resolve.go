package bundlev2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// The source types of a request, as source_type spells them.
const (
	TypeArtifacts      = "artifacts"
	TypeAQL            = "aql"
	TypeBuilds         = "builds"
	TypeReleaseBundles = "release_bundles"
	TypePackages       = "packages"
)

// SourceRequest is what a create or a draft update asks to resolve.
type SourceRequest struct {
	Key model.VersionKey
	// Items holds one item for the source_type form.
	Items []SourceItem
	// FailFast ends the request at the first source that fails; without it
	// every source is checked and every failure reported.
	FailFast bool
	// Manual is conflict_resolution=manual: a path two repositories supply
	// is refused, where the default keeps the file created later.
	Manual bool
	// FirstID is the first sourceId to give: 1 on create.
	FirstID int
	// Project is the request's project, "" for none: where a build that
	// names no build-info repository is read.
	Project string
	// Filters narrow the files of all the sources together, before
	// collisions among them are settled. When they leave none the request
	// fails as one whose sources name nothing.
	Filters Filters
}

// SourceItem is one source of a request.
type SourceItem struct {
	// Type is one of the five source types; the list of that type is read.
	Type           string
	Artifacts      []SourceArtifact
	AQL            string
	Builds         []SourceBuildRef
	ReleaseBundles []SourceBundleRef
	Packages       []SourcePackageRef
	// SkipManifestResolution takes every registry manifest of the source
	// alone, Docker or OCI, without the files it links. A source of
	// packages ignores it, as captured.
	SkipManifestResolution bool
}

// SourceBuildRef names one run of a build. Repository is the request's
// build_repository, "" when it gave none; the zero Started is the latest
// run of the number.
type SourceBuildRef struct {
	Repository, Name, Number string
	Started                  time.Time
	Dependencies             bool
}

// SourceBundleRef names one release bundle version. Repository is its
// storing repository, which the handler resolved from the entry's project
// and repository key as it resolves a request's.
type SourceBundleRef struct{ Repository, Name, Version string }

// SourcePackageRef names one package version of a repository.
type SourcePackageRef struct{ Repository, Type, Name, Version string }

// SourceArtifact names one file of an artifacts source: Path is
// "<repository>/<path>", SHA256 "" when the request gave none.
type SourceArtifact struct{ Path, SHA256 string }

// SourceFailure is a request whose sources cannot make a version: a source
// that names nothing usable, or two that supply one path when the request
// asked to be told. Messages is what a failed create keeps on its version:
// one text, the failure's own when there is one and otherwise each with its
// status before it, "[404] …; [400] …", as captured. The error itself
// answers with the first failure's status and one entry for each failure.
type SourceFailure struct {
	Messages []string
	refusal  *apierror.Error
}

func (f *SourceFailure) Error() string { return f.refusal.Error() }

// Unwrap gives the answer a client gets, so a handler needs no case for it.
func (f *SourceFailure) Unwrap() error { return f.refusal }

// failures collects the failing sources of one request.
type failures struct {
	found []*apierror.Error
	// ended is set by a failure that is answered alone.
	ended bool
}

func (f *failures) add(status int, text string) {
	if !f.ended {
		f.found = append(f.found, apierror.New(status, text))
	}
}

// alone records a failure that ends the request and is answered without
// any other, whatever fail_fast says: a named file or a build that is not
// there, as captured. Failures collected before it are dropped, and none
// is taken after it.
func (f *failures) alone(status int, text string) {
	if !f.ended {
		f.found, f.ended = []*apierror.Error{apierror.New(status, text)}, true
	}
}

// count is how many failures there are.
func (f *failures) count() int { return len(f.found) }

// done reports whether no more sources are to be read: after a failure
// that is answered alone, and after any failure when failFast is set.
func (f *failures) done(failFast bool) bool {
	return f.ended || failFast && len(f.found) > 0
}

// err is nil when no source failed. The answer has the first failure's
// status and one entry for each failure, as captured for failures of one
// status.
func (f *failures) err() error {
	if len(f.found) == 0 {
		return nil
	}
	first := *f.found[0]
	if len(f.found) == 1 {
		return &SourceFailure{Messages: []string{first.Message}, refusal: &first}
	}
	first.More = f.found[1:]
	texts := make([]string, 0, len(f.found))
	for _, e := range f.found {
		texts = append(texts, "["+strconv.Itoa(e.Status)+"] "+e.Message)
	}
	return &SourceFailure{Messages: []string{strings.Join(texts, "; ")}, refusal: &first}
}

const textNoArtifacts = "Source artifacts not found"

// textBadQuery answers every query the AQL engine refuses, as captured: the
// engine's own message, which the AQL endpoint gives, is not in it.
const textBadQuery = "Invalid AQL query for Release Bundle creation"

func textNotFound(repository, path string) string {
	return "Release Bundle source artifact not found: " + repository + ":" + path
}

func textNotSource(repository, path string) string {
	return "Invalid source artifact: " + repository + "/" + path +
		"; only local and federated repositories can be a source"
}

// candidate is a file a source supplied, before collisions are settled.
type candidate struct {
	file artifactsapi.BundleSource
	// packageName and packageVersion are set for a file of a package
	// source, and for one a source bundle recorded them for.
	packageName, packageVersion string
	// taken marks a file of a source bundle: it is what that version
	// recorded, whatever its repository holds now, so nothing is read for
	// it again.
	taken bool
	// stored is, for a file of a source bundle, "<storing repository>/<its
	// path in that version's folder>": the address a filter's path is
	// matched against, as captured.
	stored string
	ids    []int
}

// address is what a filter's path pattern is matched against:
// "<source repository>/<path>", or for a file of a source bundle where that
// bundle stores it.
func (c candidate) address() string {
	if c.stored != "" {
		return c.stored
	}
	return c.file.Repository + "/" + c.file.Path
}

// Resolve turns a request's sources into the version's files in subject
// order and the statement's sources. It reads as the caller in ctx, applies
// fail_fast and conflict_resolution, and writes nothing. A request whose
// sources cannot make a version is a *SourceFailure; any other error is a
// fault, or the refusal of a caller who is no user.
func (s Service) Resolve(ctx context.Context, in SourceRequest) ([]model.VersionFile, []Source, error) {
	var (
		found   []candidate
		sources []Source
		failed  failures
	)
	for i, item := range in.Items {
		id := in.FirstID + i
		files, source, err := s.resolveItem(ctx, id, item, in, &failed)
		if err == nil {
			files, err = s.withLinked(ctx, files, item, in, &failed)
		}
		if err != nil {
			return nil, nil, err
		}
		if failed.done(in.FailFast) {
			return nil, nil, failed.err()
		}
		sources = append(sources, source)
		for _, c := range files {
			c.ids = []int{id}
			found = append(found, c)
		}
	}
	if err := failed.err(); err != nil {
		return nil, nil, err
	}
	if !in.Filters.Empty() {
		found = slices.DeleteFunc(found, func(c candidate) bool { return !in.Filters.keeps(c) })
		if len(found) == 0 {
			failed.add(http.StatusNotFound, textNoArtifacts)
			return nil, nil, failed.err()
		}
	}
	kept := settle(found, in.Manual, in.FailFast, &failed)
	if err := failed.err(); err != nil {
		return nil, nil, err
	}
	files := make([]model.VersionFile, 0, len(kept))
	for position, c := range kept {
		files = append(files, model.VersionFile{
			PackageType: string(c.file.PackageType), Path: c.file.Path, SourceRepository: c.file.Repository,
			SHA256: c.file.Checksums.SHA256, Size: c.file.Size, Role: RoleStandalone,
			PackageName: c.packageName, PackageVersion: c.packageVersion,
			SourceIDs: c.ids, Position: position, Properties: fileProperties(c.file.Properties),
			SourceCreated: model.Millis(c.file.Created),
		})
	}
	return files, sources, nil
}

// resolveItem reads one source. A failure of the source goes to failed; the
// error is for what is no failure of a source.
func (s Service) resolveItem(
	ctx context.Context, id int, item SourceItem, in SourceRequest, failed *failures,
) ([]candidate, Source, error) {
	switch item.Type {
	case TypeAQL:
		files, err := s.query(ctx, item.AQL, failed)
		return plain(files), Source{ID: id, Type: SourceAQL, AQL: item.AQL}, err
	case TypeBuilds:
		return s.builds(ctx, id, item, in, failed)
	case TypeReleaseBundles:
		return s.bundles(ctx, id, item, in.FailFast, failed)
	case TypePackages:
		return s.packages(ctx, id, item, in.FailFast, failed)
	default:
		source := Source{ID: id, Type: SourceArtifacts, Artifacts: make([]string, 0, len(item.Artifacts))}
		if len(item.Artifacts) == 0 {
			failed.add(http.StatusNotFound, textNoArtifacts)
			return nil, source, nil
		}
		files := make([]artifactsapi.BundleSource, 0, len(item.Artifacts))
		for _, a := range item.Artifacts {
			source.Artifacts = append(source.Artifacts, strings.TrimPrefix(a.Path, "/"))
			before := failed.count()
			f, err := s.file(ctx, a, failed)
			if err != nil {
				return nil, Source{}, err
			}
			if failed.done(in.FailFast) {
				return nil, source, nil
			}
			if failed.count() > before {
				continue
			}
			files = append(files, f)
		}
		return plain(files), source, nil
	}
}

func plain(files []artifactsapi.BundleSource) []candidate {
	out := make([]candidate, 0, len(files))
	for _, f := range files {
		out = append(out, candidate{file: f})
	}
	return out
}

// usable keeps the files of a source that names no repository itself when
// each is in a repository that can be a source, and fails the source by
// the first that is not, as a named artifact of that repository fails.
func usable(files []artifactsapi.BundleSource, failed *failures) bool {
	for _, f := range files {
		if !sourceRepository(f) {
			failed.add(http.StatusBadRequest, textNotSource(f.Repository, f.Path))
			return false
		}
	}
	return true
}

// builds reads the runs a builds source names: each run's artifacts, with
// its dependencies when asked for. A build that does not exist, one in a
// project the repository does not name and one the caller may not read
// answer alike. A run with an entry found as no file fails the source: an
// immutable release is not made from a build with a hole in it.
func (s Service) builds(
	ctx context.Context, id int, item SourceItem, in SourceRequest, failed *failures,
) ([]candidate, Source, error) {
	source := Source{ID: id, Type: SourceBuilds, Builds: make([]SourceBuild, 0, len(item.Builds))}
	if len(item.Builds) == 0 {
		failed.add(http.StatusNotFound, textNoArtifacts)
		return nil, source, nil
	}
	var files []artifactsapi.BundleSource
	for _, ref := range item.Builds {
		b, err := s.Sources.Build(ctx, in.Project, ref.Repository, ref.Name, ref.Number, ref.Started, ref.Dependencies)
		run := ref.Name + "/" + ref.Number
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			failed.alone(http.StatusNotFound, textNoBuild(in.Project, ref))
		case err != nil:
			return nil, Source{}, err //nolint:wrapcheck // the port names the build
		case len(b.Missing) > 0:
			for _, entry := range b.Missing {
				failed.add(http.StatusNotFound, textNotFound(run, entry))
				if in.FailFast {
					break
				}
			}
		case len(b.Files) == 0:
			failed.add(http.StatusNotFound, textNoArtifacts)
		case usable(b.Files, failed):
			source.Builds = append(source.Builds, SourceBuild{
				Name: ref.Name, Number: ref.Number, Repository: b.Repository, SHA256: b.SHA256, Started: b.Started,
			})
			files = append(files, b.Files...)
		}
		if failed.done(in.FailFast) {
			return nil, source, nil
		}
	}
	return plain(files), source, nil
}

// textNoBuild is the captured answer for a build that is not there. The
// repository is the one the request named or the one its project implies,
// and started reads "null" for the latest run, as captured; a named start
// is told in the build-info form, which was not observed.
func textNoBuild(project string, ref SourceBuildRef) string {
	repository := ref.Repository
	switch {
	case repository != "":
	case project == "" || project == DefaultProject:
		repository = "artifactory-build-info"
	default:
		repository = project + "-build-info"
	}
	started := "null"
	if !ref.Started.IsZero() {
		started = ref.Started.UTC().Format("2006-01-02T15:04:05.000-0700")
	}
	return "Build not found, name: " + ref.Name + ", number: " + ref.Number + ", repository: " + repository + ", started: " + started
}

// bundles reads the versions a release bundles source names: each one's
// recorded files in their order, with the source repository, checksum and
// properties that version recorded. A version that does not exist, one
// that is not COMPLETED and one the caller may not read answer alike.
func (s Service) bundles(
	ctx context.Context, id int, item SourceItem, failFast bool, failed *failures,
) ([]candidate, Source, error) {
	source := Source{ID: id, Type: SourceReleaseBundles, ReleaseBundles: make([]SourceBundle, 0, len(item.ReleaseBundles))}
	if len(item.ReleaseBundles) == 0 {
		failed.add(http.StatusNotFound, textNoArtifacts)
		return nil, source, nil
	}
	var out []candidate
	for _, ref := range item.ReleaseBundles {
		key := model.VersionKey{Repository: ref.Repository, Name: ref.Name, Version: ref.Version}
		rows, status, err := s.bundleFiles(ctx, key)
		if err != nil {
			return nil, Source{}, err
		}
		if status != model.VersionCompleted {
			if status == model.VersionDraft {
				failed.add(http.StatusBadRequest, "Cannot use a draft Release Bundle as a source bundle: "+key.String())
			} else {
				failed.add(http.StatusNotFound, "Input source not found: "+key.String())
			}
			if failFast {
				return nil, source, nil
			}
			continue
		}
		source.ReleaseBundles = append(source.ReleaseBundles, SourceBundle{
			Name: ref.Name, Version: ref.Version, RepositoryKey: ref.Repository,
		})
		for _, row := range rows {
			props := make(map[string][]string, len(row.Properties))
			for _, p := range row.Properties {
				props[p.Key] = p.Values
			}
			out = append(out, candidate{
				file: artifactsapi.BundleSource{
					BundleItem: artifactsapi.BundleItem{
						Repository: row.SourceRepository, Path: row.Path,
						Checksums: kernel.Checksums{SHA256: row.SHA256}, Size: row.Size, Properties: props,
					},
					PackageType: repo.PackageType(row.PackageType), Class: repo.Local,
				},
				packageName: row.PackageName, packageVersion: row.PackageVersion, taken: true,
				stored: key.Repository + "/" + row.StoredPath(key),
			})
		}
	}
	return out, source, nil
}

// bundleFiles lists the files of the source version k, when the caller may
// read it and it is COMPLETED, and returns that status. Any other status
// comes without files: VersionDraft for a draft, which is refused in its
// own captured words, and "" for a version that does not exist, is in
// another status or may not be read. Read on the bundle is asked first, so
// the answer is the same for a version that exists and one that does not.
func (s Service) bundleFiles(ctx context.Context, k model.VersionKey) ([]model.VersionFile, model.VersionStatus, error) {
	if s.Authority.Allow(ctx, k, authority.Read) != nil {
		// Allow reads the request's decider and refuses or not; it has no
		// fault to tell apart.
		return nil, "", nil
	}
	v, err := s.Store.Versions().Get(ctx, k)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read source version %s: %w", k, err)
	}
	switch v.Status {
	case model.VersionCompleted:
	case model.VersionDraft:
		return nil, model.VersionDraft, nil
	default:
		return nil, "", nil
	}
	rows, err := s.files(ctx, k)
	if err != nil {
		return nil, "", fmt.Errorf("list the files of source version %s: %w", k, err)
	}
	return rows, model.VersionCompleted, nil
}

// files lists every file of the version k in subject order, a page of the
// store at a time.
func (s Service) files(ctx context.Context, k model.VersionKey) ([]model.VersionFile, error) {
	var rows []model.VersionFile
	for {
		page, total, err := s.Store.VersionFiles().List(ctx, k, port.Window{Offset: len(rows), Limit: bundleFilesPage})
		if err != nil {
			return nil, err //nolint:wrapcheck // the caller names the version
		}
		rows = append(rows, page...)
		if len(page) == 0 || len(rows) >= total {
			return rows, nil
		}
	}
}

// bundleFilesPage is how many files of a source version one read lists.
const bundleFilesPage = 1000

// packages reads the package versions a packages source names: every file
// of each, with the name and version the package index gives them.
func (s Service) packages(
	ctx context.Context, id int, item SourceItem, failFast bool, failed *failures,
) ([]candidate, Source, error) {
	source := Source{ID: id, Type: SourcePackages, Packages: make([]SourcePackage, 0, len(item.Packages))}
	if len(item.Packages) == 0 {
		failed.add(http.StatusNotFound, textNoArtifacts)
		return nil, source, nil
	}
	var out []candidate
	for _, ref := range item.Packages {
		named := ref.Repository + ":" + ref.Name + "/" + ref.Version
		p, err := s.Sources.Package(ctx, ref.Repository, ref.Type, ref.Name, ref.Version)
		var wrongType *artifactsapi.PackageTypeError
		switch {
		case errors.As(err, &wrongType):
			failed.add(http.StatusBadRequest,
				"Invalid source package: "+named+"; repository package type is "+string(wrongType.Type))
		case errors.Is(err, artifactsapi.ErrNoLeadFile):
			failed.add(http.StatusBadRequest,
				"Invalid source package: "+named+"; package type "+ref.Type+" cannot be a source")
		case errors.Is(err, kernel.ErrNotFound):
			failed.add(http.StatusNotFound, "Release Bundle source package not found: "+named)
		case err != nil:
			return nil, Source{}, err //nolint:wrapcheck // the port names the package
		case len(p.Files) == 0:
			failed.add(http.StatusNotFound, "Release Bundle source package not found: "+named)
		case usable(p.Files, failed):
			source.Packages = append(source.Packages, SourcePackage{
				Name: ref.Name, Version: ref.Version, Type: ref.Type, RepositoryKey: ref.Repository,
			})
			for _, f := range p.Files {
				out = append(out, candidate{file: f, packageName: p.Name, packageVersion: p.Version})
			}
		}
		if failed.done(failFast) {
			return nil, source, nil
		}
	}
	return out, source, nil
}

// withLinked adds, after each registry manifest among files, the files the
// manifest links: an image's config and layers, and a list's platform
// manifests with theirs. The item's skip flag turns it off, except for a
// source of packages. A file of a source bundle is left as that version
// recorded it. A linked file that is missing fails the source as a missing
// artifact does, by the path it would have.
func (s Service) withLinked(
	ctx context.Context, files []candidate, item SourceItem, in SourceRequest, failed *failures,
) ([]candidate, error) {
	skip := item.SkipManifestResolution && item.Type != TypePackages
	out := make([]candidate, 0, len(files))
	for _, c := range files {
		out = append(out, c)
		if skip || c.taken || !c.file.IsManifest() {
			continue
		}
		linked, err := s.Sources.ManifestFiles(ctx, c.file)
		var missing *artifactsapi.MissingLinkedFileError
		switch {
		case errors.As(err, &missing):
			failed.add(http.StatusNotFound, textNotFound(missing.Repository, missing.Path))
			if in.FailFast {
				return out, nil
			}
		case err != nil:
			return nil, err //nolint:wrapcheck // the port names the manifest
		case usable(linked, failed):
			out = append(out, plain(linked)...)
		}
	}
	return out, nil
}

// file reads one named artifact as the caller.
func (s Service) file(ctx context.Context, a SourceArtifact, failed *failures) (artifactsapi.BundleSource, error) {
	repository, path, _ := strings.Cut(strings.TrimPrefix(a.Path, "/"), "/")
	f, err := s.Sources.File(ctx, repository, path)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		// Also a file the caller may not read: it answers as a missing one.
		failed.alone(http.StatusNotFound, textNotFound(repository, path))
		return artifactsapi.BundleSource{}, nil
	case errors.Is(err, kernel.ErrInvalid):
		failed.add(http.StatusBadRequest, textNotSource(repository, path))
		return artifactsapi.BundleSource{}, nil
	case err != nil:
		return artifactsapi.BundleSource{}, err //nolint:wrapcheck // the port names the file
	}
	if a.SHA256 != "" && !strings.EqualFold(a.SHA256, f.Checksums.SHA256) {
		failed.add(http.StatusBadRequest, "Invalid source artifact: "+repository+"/"+path+"; mismatched checksums")
		return artifactsapi.BundleSource{}, nil
	}
	return f, nil
}

// query runs an AQL source as the caller. The query fails as one source,
// whatever it selected: when it selects nothing, and when it selects a file
// of a repository that cannot be a source, a remote's cache for one, which
// is refused by name as a named artifact is.
func (s Service) query(ctx context.Context, aql string, failed *failures) ([]artifactsapi.BundleSource, error) {
	files, err := s.Sources.Query(ctx, aql)
	switch {
	case errors.Is(err, kernel.ErrInvalid):
		failed.add(http.StatusBadRequest, textBadQuery)
		return nil, nil
	case err != nil:
		return nil, err //nolint:wrapcheck // the port names the query's fault
	case len(files) == 0:
		failed.add(http.StatusNotFound, textNoArtifacts)
		return nil, nil
	}
	for _, f := range files {
		if !sourceRepository(f) {
			failed.add(http.StatusBadRequest, textNotSource(f.Repository, f.Path))
			return nil, nil
		}
	}
	return files, nil
}

// sourceRepository reports whether f's repository can be a source: local
// or federated, and no storing repository of release bundles.
func sourceRepository(f artifactsapi.BundleSource) bool {
	return (f.Class == repo.Local || f.Class == repo.Federated) && f.PackageType != repo.ReleaseBundles
}

// settle reduces the files the sources supplied to the version's, in the
// order they were supplied (decision 78). A file named twice from one
// repository is one file, of every source that named it. Its content must be
// the same: a release bundle source holds what the file was when that version
// was made, so one path of one repository can be supplied with two contents,
// and taking those for one file would drop one without a word. They collide,
// as two files of one package type and path from two repositories do: the one created
// later is kept where it was named and the other left out, and of two
// created at the same instant the one named later is kept. The time is the
// file's creation at its path, which a redeploy does not move, as captured;
// a file of a release bundle source has none and loses to a repository's.
// With manual the collision is a failure that names the kept repository
// first, whether or not the two files have the same content.
func settle(found []candidate, manual, failFast bool, failed *failures) []candidate {
	type place struct{ packageType, path string }
	// at is where the file now kept for a place stands in found.
	at := map[place]int{}
	left := make([]bool, len(found))
	for i := range found {
		c := &found[i]
		p := place{string(c.file.PackageType), c.file.Path}
		h, taken := at[p]
		if !taken {
			at[p] = i
			continue
		}
		held := &found[h]
		switch {
		case held.file.Repository == c.file.Repository && held.file.Checksums.SHA256 == c.file.Checksums.SHA256:
			held.ids = mergeIDs(held.ids, c.ids)
			if held.packageName == "" {
				held.packageName, held.packageVersion = c.packageName, c.packageVersion
			}
			left[i] = true
		case manual:
			winner, loser := c, held
			if held.file.Created.After(c.file.Created) {
				winner, loser = held, c
			}
			if !failed.done(failFast) {
				failed.add(http.StatusBadRequest,
					"Conflicting source artifacts: multiple source repositories for the same package type and path: "+
						winner.file.Repository+"/"+p.path+" vs "+loser.file.Repository+"/"+p.path)
			}
			left[i] = true
		case held.file.Created.After(c.file.Created):
			left[i] = true
		default:
			left[h] = true
			at[p] = i
		}
	}
	kept := make([]candidate, 0, len(found))
	for i, c := range found {
		if !left[i] {
			kept = append(kept, c)
		}
	}
	return kept
}

func mergeIDs(a, b []int) []int {
	out := slices.Clone(a)
	for _, id := range b {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// fileProperties are a source file's properties as a version keeps them,
// ordered by key.
func fileProperties(props map[string][]string) []model.Property {
	out := make([]model.Property, 0, len(props))
	for k, values := range props {
		out = append(out, model.Property{Key: k, Values: slices.Clone(values)})
	}
	slices.SortFunc(out, func(a, b model.Property) int { return cmp.Compare(a.Key, b.Key) })
	return out
}
