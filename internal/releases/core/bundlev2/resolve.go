package bundlev2

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The source types of a request, as source_type spells them.
const (
	TypeArtifacts = "artifacts"
	TypeAQL       = "aql"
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
	// is refused, where the default keeps the file deployed later.
	Manual bool
	// FirstID is the first sourceId to give: 1 on create.
	FirstID int
}

// SourceItem is one source of a request.
type SourceItem struct {
	// Type is TypeArtifacts or TypeAQL.
	Type      string
	Artifacts []SourceArtifact
	AQL       string
}

// SourceArtifact names one file of an artifacts source: Path is
// "<repository>/<path>", SHA256 "" when the request gave none.
type SourceArtifact struct{ Path, SHA256 string }

// SourceFailure is a request whose sources cannot make a version: a source
// that names nothing usable, or two that supply one path when the request
// asked to be told. Messages holds one text for each failure, which a failed
// create keeps on its version; the error itself answers with the
// first failure's status and every text.
type SourceFailure struct {
	Messages []string
	refusal  *apierror.Error
}

func (f *SourceFailure) Error() string { return f.refusal.Error() }

// Unwrap gives the answer a client gets, so a handler needs no case for it.
func (f *SourceFailure) Unwrap() error { return f.refusal }

// failures collects the failing sources of one request.
type failures struct {
	status int
	texts  []string
}

func (f *failures) add(status int, text string) {
	if len(f.texts) == 0 {
		f.status = status
	}
	f.texts = append(f.texts, text)
}

// err is nil when no source failed. The texts are joined by "; " under the
// first failure's status: JFrog documents only that they are collected.
func (f *failures) err() error {
	if len(f.texts) == 0 {
		return nil
	}
	return &SourceFailure{Messages: f.texts, refusal: apierror.New(f.status, strings.Join(f.texts, "; "))}
}

const textNoArtifacts = "Source artifacts not found"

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
	ids  []int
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
		files, source, err := s.resolveItem(ctx, id, item, in.FailFast, &failed)
		if err != nil {
			return nil, nil, err
		}
		if in.FailFast && len(failed.texts) > 0 {
			return nil, nil, failed.err()
		}
		sources = append(sources, source)
		for _, f := range files {
			found = append(found, candidate{file: f, ids: []int{id}})
		}
	}
	if err := failed.err(); err != nil {
		return nil, nil, err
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
			SourceIDs: c.ids, Position: position, Properties: fileProperties(c.file.Properties),
		})
	}
	return files, sources, nil
}

// resolveItem reads one source. A failure of the source goes to failed; the
// error is for what is no failure of a source.
func (s Service) resolveItem(
	ctx context.Context, id int, item SourceItem, failFast bool, failed *failures,
) ([]artifactsapi.BundleSource, Source, error) {
	switch item.Type {
	case TypeAQL:
		files, err := s.query(ctx, item.AQL, failed)
		return files, Source{ID: id, Type: SourceAQL, AQL: item.AQL}, err
	default:
		source := Source{ID: id, Type: SourceArtifacts, Artifacts: make([]string, 0, len(item.Artifacts))}
		if len(item.Artifacts) == 0 {
			failed.add(http.StatusNotFound, textNoArtifacts)
			return nil, source, nil
		}
		files := make([]artifactsapi.BundleSource, 0, len(item.Artifacts))
		for _, a := range item.Artifacts {
			source.Artifacts = append(source.Artifacts, strings.TrimPrefix(a.Path, "/"))
			before := len(failed.texts)
			f, err := s.file(ctx, a, failed)
			if err != nil {
				return nil, Source{}, err
			}
			if len(failed.texts) > before {
				if failFast {
					return nil, source, nil
				}
				continue
			}
			files = append(files, f)
		}
		return files, source, nil
	}
}

// file reads one named artifact as the caller.
func (s Service) file(ctx context.Context, a SourceArtifact, failed *failures) (artifactsapi.BundleSource, error) {
	repository, path, _ := strings.Cut(strings.TrimPrefix(a.Path, "/"), "/")
	f, err := s.Sources.File(ctx, repository, path)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		// Also a file the caller may not read: it answers as a missing one.
		failed.add(http.StatusNotFound, textNotFound(repository, path))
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
		// The engine's message is the client's, as on the AQL endpoint.
		failed.add(http.StatusBadRequest, err.Error())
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
// repository is one file, of every source that named it. Two files of one
// package type and path from two repositories collide: the one deployed
// later is kept where it was named and the other left out, and of two
// deployed at the same instant the one named later is kept. With manual the
// collision is a failure that names the kept repository first, whether or
// not the two files have the same content.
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
		case held.file.Repository == c.file.Repository:
			held.ids = mergeIDs(held.ids, c.ids)
			left[i] = true
		case manual:
			winner, loser := c, held
			if held.file.Modified.After(c.file.Modified) {
				winner, loser = held, c
			}
			if !failFast || len(failed.texts) == 0 {
				failed.add(http.StatusBadRequest,
					"Conflicting source artifacts: multiple source repositories for the same package type and path: "+
						winner.file.Repository+"/"+p.path+" vs "+loser.file.Repository+"/"+p.path)
			}
			left[i] = true
		case held.file.Modified.After(c.file.Modified):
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
