package itemkit

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nuget"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// CheckCached refuses it, a file a download found in c, where c is a NuGet,
// PyPI or VCS remote whose excludes name it at a path its package route
// judges it by. Those routes take the patterns at the path 7.184.0 caches a
// file at, which for these three is not the path it is kept at here, so a
// route that reads the item tree by path would otherwise serve what they
// refuse. An include is not asked: the item route names no 7.x path for it
// to admit [I].
func CheckCached(ctx context.Context, st Store, c repo.Config, it model.Item) error {
	return checkCached(ctx, st, c, it, c)
}

// checkCached is CheckCached of the excludes of by: c, or the virtual
// repository that reads the file through it, whose patterns its package
// route takes at the same paths.
func checkCached(ctx context.Context, st Store, c repo.Config, it model.Item, by repo.Config) error {
	if c.Class != repo.Remote || it.Folder || by.ExcludesPattern == nil || *by.ExcludesPattern == "" {
		return nil
	}
	var derived []string
	switch c.PackageType {
	case repo.NuGet:
		var err error
		if derived, err = nugetNames(ctx, st, it); err != nil {
			return err
		}
	case repo.PyPI:
		derived = pypi.CachePaths(it.RemoteURL)
	case repo.VCS:
		derived = vcsCachedPaths(it.FullPath())
	default:
		return nil
	}
	recorded, err := recordedPaths(ctx, st, c, it)
	if err != nil {
		return err
	}
	for _, p := range append(recorded, derived...) {
		if err := generic.CheckExcluded(by, p); err != nil {
			return err //nolint:wrapcheck // the refusal is the answer
		}
	}
	return nil
}

// coldPaths are CheckCached's paths for the file at p that the item route
// reads from c's upstream, which the cache does not hold yet, without p.
func coldPaths(c repo.Config, p string) []string {
	var paths []string
	switch c.PackageType {
	case repo.NuGet:
		if strings.HasSuffix(strings.ToLower(p), ".nupkg") {
			paths = []string{path.Base(p)}
		}
	case repo.PyPI:
		paths = pypi.CachePaths(strings.TrimRight(c.URL, "/") + "/" + (&url.URL{Path: p}).EscapedPath())
	}
	return slices.DeleteFunc(paths, func(other string) bool { return other == p })
}

// recordedPaths are the paths it was judged by when it was cached. A file
// cached before they were recorded has none, which is why CheckCached derives
// what it can as well.
func recordedPaths(ctx context.Context, st Store, c repo.Config, it model.Item) ([]string, error) {
	var paths []string
	page := kernel.Page{}
	for {
		entries, next, err := st.RemoteCache().Exact(ctx, c.Key, it.FullPath(), page)
		if err != nil {
			return nil, fmt.Errorf("cached policy paths: %w", err)
		}
		for _, e := range entries {
			if e.ItemID == it.ID {
				paths = append(paths, e.PolicyPaths...)
			}
		}
		if next == "" {
			return paths, nil
		}
		page.After = next
	}
}

// nugetNames are the names 7.184.0 caches a .nupkg under at the root: with
// the id in lower case, as its path has it, and as its publisher wrote it.
func nugetNames(ctx context.Context, st Store, it model.Item) ([]string, error) {
	names := []string{it.Name}
	props, err := st.Items().Properties(ctx, it.ID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, fmt.Errorf("cached package id: %w", err)
	}
	for _, id := range props[nuget.PropID] {
		if n := len(id); n < len(it.Name) && strings.EqualFold(id, it.Name[:n]) {
			names = append(names, id+it.Name[n:])
		}
	}
	return names, nil
}

// vcsArchiveName is the name an archive is kept under, its commit in the
// second group.
var vcsArchiveName = regexp.MustCompile(`^(.+)-((?:[0-9a-f]{40}|[0-9a-f]{64}))(\.tar\.gz|\.zip)$`)

// vcsCachedPaths are the paths 7.184.0 caches the file at p at, where p is
// <owner>/<name>/refs/<kind>/<ref>/<file>. A release is read as the tag of
// its name and shares its copy, so a tag's archive has a release's path too.
func vcsCachedPaths(p string) []string {
	project, rest, ok := strings.Cut(p, "/refs/")
	if !ok {
		return nil
	}
	kind, file, ok := strings.Cut(rest, "/")
	if !ok {
		return nil
	}
	folder := kind
	if kind == "heads" {
		folder = "branches"
	}
	ref, name := path.Dir(file), path.Base(project)
	archive := vcsArchiveName.FindStringSubmatch(path.Base(file))
	if archive == nil || archive[1] != name || kind == "commits" {
		return []string{project + "/" + folder + "/" + file}
	}
	paths := []string{
		project + "/" + folder + "/" + ref + "/" + name + "-" + ref + "-" + archive[2] + archive[3],
	}
	if kind == "tags" {
		paths = append(paths, project+"/releases/"+ref+"/"+name+"-"+ref+archive[3])
	}
	return paths
}
