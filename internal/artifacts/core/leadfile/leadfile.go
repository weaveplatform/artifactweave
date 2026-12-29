package leadfile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var (
	errNoDecider = errors.New("lead file: no permissions in the context")
	errNoFinder  = errors.New("lead file: format has no lead finder")
)

// Store is the part of the metadata store a lead file is found in.
type Store interface {
	pkgindex.IndexStore
	Items() port.ItemStore
}

// Resolver is artifacts/api.LeadFiles. Every field is required.
type Resolver struct {
	Store Store
	// Index classifies the linked files of a version (LeadIndexed).
	Index api.PackageIndex
	// Formats finds the LeadFinder of a type classified LeadFound.
	Formats format.Registry
	// Kinds classifies package types.
	Kinds func(repo.PackageType) format.LeadKind
	// Names spells a package name as the index of its type keeps it.
	Names func(repo.PackageType, string) string
	// Blobs opens the archives a LeadFinder reads.
	Blobs format.Blobs
}

// LeadFile implements artifacts/api.LeadFiles.
func (r Resolver) LeadFile(ctx context.Context, repository, name, version string) (api.LeadFile, error) {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return api.LeadFile{}, errNoDecider
	}
	// No package holds a NUL, and PostgreSQL refuses one in a parameter,
	// which would answer a name nobody has as a server fault.
	if strings.ContainsRune(repository+name+version, 0) {
		return api.LeadFile{}, fmt.Errorf("lead file name: %w", kernel.ErrNotFound)
	}
	key, cached := repo.ResolveKey(repository)
	c, err := r.Store.Repos().Get(ctx, key)
	if err != nil {
		return api.LeadFile{}, fmt.Errorf("lead file repository %s: %w", repository, err)
	}
	if cached && c.Class != repo.Remote {
		return api.LeadFile{}, fmt.Errorf("lead file repository %s: %w", repository, kernel.ErrNotFound)
	}
	switch r.Kinds(c.PackageType) {
	case format.LeadNone:
		return api.LeadFile{}, fmt.Errorf("lead file in %s: %w", repository, kernel.ErrNotFound)
	case format.LeadUnsupported:
		return api.LeadFile{}, fmt.Errorf("lead file in %s: %w", repository, api.ErrNoLeadFile)
	case format.LeadIndexed, format.LeadFound:
	}
	members := []virtual.Member{{Repo: c}}
	if c.Class == repo.Virtual {
		// A member's upstream is left out: only stored files are looked at.
		members, err = virtual.Members(ctx, r.Store.Repos(), c, virtual.Options{
			Order: virtual.Resolve, NoUpstream: true, NoPriority: c.PackageType == repo.Gems,
		})
		if err != nil {
			return api.LeadFile{}, fmt.Errorf("lead file members of %s: %w", c.Key, err)
		}
	}
	for _, m := range members {
		if !samePackages(c.PackageType, m.Repo.PackageType) {
			continue
		}
		path, err := r.stored(ctx, d, m.Repo, name, version)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return api.LeadFile{}, fmt.Errorf("lead file in %s: %w", m.Repo.Key, err)
		}
		return api.LeadFile{Repository: m.Repo.Key, PackageType: m.Repo.PackageType, Path: path}, nil
	}
	return api.LeadFile{}, fmt.Errorf("lead file of %s %s in %s: %w", name, version, repository, kernel.ErrNotFound)
}

// samePackages reports whether a repository of type asked serves the
// packages of a member of type member: its own type, or another of the
// Maven group or the OCI pair, which share one format each. A generic
// virtual repository aggregates any type, but serves an npm member's files
// as files, so that member's packages are not its own [I].
func samePackages(asked, member repo.PackageType) bool {
	return asked == member || asked != repo.Generic && asked != repo.P2 && repo.AcceptsMember(asked, member)
}

// stored finds the lead path in c, which is not virtual.
func (r Resolver) stored(
	ctx context.Context, d accessapi.Decider, c repo.Config, name, version string,
) (string, error) {
	target := accessapi.Repo{Key: c.Key, Class: string(c.Class)}
	// Nothing in the repository is readable, so nothing in it is read.
	if !d.AllowsFolder(accessapi.ResourceArtifact, target, "", accessapi.ActionRead) {
		return "", kernel.ErrNotFound
	}
	readable := func(path string) bool {
		// The server's own evidence files are no package's.
		if c.Class != repo.Remote && api.IsEvidencePath(path) {
			return false
		}
		return d.Allows(accessapi.ResourceArtifact, target, path, accessapi.ActionRead)
	}
	switch r.Kinds(c.PackageType) {
	case format.LeadIndexed:
		return r.indexed(ctx, c, name, version, readable)
	case format.LeadFound:
		finder, ok := r.Formats(c.PackageType).(format.LeadFinder)
		if !ok {
			return "", fmt.Errorf("%w: %s", errNoFinder, c.PackageType)
		}
		return finder.FindLead(ctx, format.LeadQuery{ //nolint:wrapcheck // the caller names the repository
			Items: r.Store.Items(), Blobs: r.Blobs, Repo: c.Key, Cached: c.Class == repo.Remote,
			Name: name, Version: version, Readable: readable,
		})
	case format.LeadNone, format.LeadUnsupported:
	}
	// An ivy or p2 member of a Maven virtual repository.
	return "", kernel.ErrNotFound
}

// indexed reduces the version's cleanup leads to one path. It reads the
// classification cleanup reads and changes none of it.
func (r Resolver) indexed(
	ctx context.Context, c repo.Config, name, version string, readable func(string) bool,
) (string, error) {
	p, err := r.Store.Packages().Find(ctx, c.Key, r.Names(c.PackageType, name))
	if err != nil {
		return "", fmt.Errorf("package %s: %w", name, err)
	}
	pv, err := r.Store.Packages().Version(ctx, p.ID, version)
	if err != nil {
		return "", fmt.Errorf("version %s of %s: %w", version, name, err)
	}
	pages, ok := r.Store.Repos().(port.RepositoryIndexPages)
	if !ok {
		return "", fmt.Errorf("repository index reader unavailable: %w", kernel.ErrStore)
	}
	indexed, err := pages.IndexRepository(ctx, c.Key)
	if err != nil {
		return "", fmt.Errorf("repository index: %w", err)
	}
	ref := api.IndexVersion{
		Package: api.IndexPackage{Repository: indexed, ID: p.ID, Name: p.Name}, ID: pv.ID, Version: pv.Version,
	}
	best, found := api.IndexFile{}, false
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		files, next, err := r.Index.Files(ctx, ref, nil, page)
		if err != nil {
			return "", fmt.Errorf("files of %s %s: %w", name, version, err)
		}
		for _, f := range files {
			if f.Lead == nil || !f.Lead.Found || !readable(f.Path) {
				continue
			}
			if !found || leads(f, best) {
				best, found = f, true
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	if !found {
		return "", kernel.ErrNotFound
	}
	return best.Path, nil
}

// leads reports whether f goes before best. A single lead is the one
// cleanup takes: the greatest Rank, then the greatest TieBreak. Of several
// leads, all of which cleanup takes, it is the bytewise smallest path [I].
func leads(f, best api.IndexFile) bool {
	if !f.Lead.Single {
		return f.Path < best.Path
	}
	if f.Lead.Rank != best.Lead.Rank {
		return f.Lead.Rank > best.Lead.Rank
	}
	return f.Lead.TieBreak > best.Lead.TieBreak
}
