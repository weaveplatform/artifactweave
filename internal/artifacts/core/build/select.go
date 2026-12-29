package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// artifactMatch is a run's artifact entry and the file it was found as.
type artifactMatch struct {
	bf    model.BuildFile
	file  located
	found bool
}

// artifactFiles finds the files run's artifacts are, one match per entry in
// module and artifact order, as 7.161.26's
// BuildArtifactService.getBuildArtifactsFileInfos does. With no in (nil
// passes all, as Artifactory's empty sourceRepos), every artifact naming
// the repository it was deployed to and its path is the file there
// (byManifest); otherwise, or when one of them is not, the files carry the
// run's build properties (byProperties). An entry without checksums is
// never found.
func (s *Service) artifactFiles(
	ctx context.Context,
	run model.Build,
	in func(model.Item) bool,
) ([]artifactMatch, error) {
	var ms []artifactMatch
	for _, m := range run.Modules {
		for _, bf := range m.Artifacts {
			ms = append(ms, artifactMatch{bf: bf})
		}
	}
	repos := &repoCache{s: s, configs: map[string]repoLookup{}}
	if in == nil {
		ok, err := s.byManifest(ctx, run, ms, repos)
		if err != nil || ok {
			return ms, err
		}
		for i := range ms {
			ms[i].file, ms[i].found = located{}, false
		}
	}
	return ms, s.byProperties(ctx, run, in, ms, repos)
}

// manifestEntry is what the manifest route reads of an artifact entry
// beyond what Parse keeps: the repository the client deployed it to.
type manifestEntry struct {
	Modules []struct {
		Artifacts []struct {
			OriginalDeploymentRepo string `json:"originalDeploymentRepo"` //nolint:tagliatelle // build-info's own name
		} `json:"artifacts"`
	} `json:"modules"`
}

// byManifest places every entry at the path it names in the repository it
// was deployed to, a virtual one standing for its default deployment
// repository (BuildArtifactService.collectBuildArtifactFileInfosByManifest,
// populateDefaultDeploymentRepoKeys), and reports false, placing nothing
// for certain, when any entry names no such repository or path, or the
// file there is missing or has another SHA-1. Artifactory then searches
// again by properties; its deduplication setting, off by default, is not
// offered.
func (s *Service) byManifest(
	ctx context.Context,
	run model.Build,
	ms []artifactMatch,
	repos *repoCache,
) (bool, error) {
	var doc manifestEntry
	if json.Unmarshal(run.Document, &doc) != nil {
		return false, nil
	}
	var deployedTo []string
	for _, m := range doc.Modules {
		for _, a := range m.Artifacts {
			deployedTo = append(deployedTo, a.OriginalDeploymentRepo)
		}
	}
	if len(deployedTo) != len(ms) {
		return false, nil
	}
	for i, m := range ms {
		if strings.TrimSpace(deployedTo[i]) == "" || strings.TrimSpace(m.bf.Path) == "" ||
			m.bf.Checksums.SHA1 == "" {
			return false, nil
		}
	}
	for i := range ms {
		c, ok, err := repos.deployment(ctx, deployedTo[i])
		if err != nil || !ok {
			return false, err
		}
		it, err := s.Store.Items().Get(ctx, c.Key, false, ms[i].bf.Path)
		switch {
		case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalidItemPath):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("build: find %s: %w", ms[i].bf.Name, err)
		case it.Folder || !strings.EqualFold(it.Actual.SHA1, ms[i].bf.Checksums.SHA1):
			return false, nil
		case item.InEvidenceFolder(c, false, it):
			// A manifest is the client's: one that names an evidence
			// file does not make it the build's artifact.
			return false, nil
		}
		ms[i].file, ms[i].found = located{repo: c, it: it}, true
	}
	return true, nil
}

// byProperties finds the entries among the files that in passes and that
// carry run's build.name, build.number and build.timestamp, or, when none
// carries the timestamp, its build.name and build.number
// (BuildAqlService.getDistinctBuildArtifactsByAQL). Each file, in the order
// the store holds them, takes the entry left with its checksum whose path
// and name are its own, else the first entry left with its checksum
// (matchExactArtifact, matchAnyArtifactToFileInfo); an entry taken is taken
// by no other file.
func (s *Service) byProperties(
	ctx context.Context,
	run model.Build,
	in func(model.Item) bool,
	ms []artifactMatch,
	repos *repoCache,
) error {
	files, err := s.runFiles(ctx, run, in, true, repos)
	if err == nil && len(files) == 0 {
		files, err = s.runFiles(ctx, run, in, false, repos)
	}
	if err != nil {
		return err
	}
	var left []int
	for i, m := range ms {
		if m.bf.Checksums != (kernel.Checksums{}) {
			left = append(left, i)
		}
	}
	for _, f := range files {
		if f.repo.PackageType == repo.ReleaseBundles {
			continue
		}
		pick := -1
		for j, i := range left {
			bf := ms[i].bf
			if !sameContent(bf.Checksums, f.it) {
				continue
			}
			if pick < 0 {
				pick = j
			}
			if bf.Path == f.it.FullPath() && bf.Name == f.it.Name {
				pick = j
				break
			}
		}
		if pick < 0 {
			continue
		}
		ms[left[pick]].file, ms[left[pick]].found = f, true
		left = slices.Delete(left, pick, pick+1)
	}
	return nil
}

// runFiles returns the files that in passes carrying run's build name and
// number, and its timestamp too when stamped is set, in item order. Those
// in a release bundle repository count for the choice of query but are
// never matched (BuildAqlService.isValidBuildArtifact).
func (s *Service) runFiles(
	ctx context.Context,
	run model.Build,
	in func(model.Item) bool,
	stamped bool,
	repos *repoCache,
) ([]located, error) {
	criteria := aql.And{
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		&aql.PropertyCriterion{Part: aql.PartPair, Key: "build.name", Op: aql.OpEq, Value: run.Name},
		&aql.PropertyCriterion{
			Part: aql.PartPair, Key: "build.number", Op: aql.OpEq, Value: run.Number,
		},
	}
	if stamped {
		criteria = append(criteria, &aql.PropertyCriterion{
			Part: aql.PartPair, Key: "build.timestamp", Op: aql.OpEq,
			Value: strconv.FormatInt(run.Started.UnixMilli(), 10),
		})
	}
	hits, err := s.Store.Items().Search(ctx, &aql.Query{Criteria: criteria}, aql.Options{})
	if err != nil {
		return nil, fmt.Errorf("build: files of %s #%s: %w", run.Name, run.Number, err)
	}
	var out []located
	for _, h := range hits {
		if in != nil && !in(h.Item) {
			continue
		}
		c, ok, err := repos.of(ctx, h.Item.RepoKey)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, located{repo: c, it: h.Item})
		}
	}
	return out, nil
}

// sameContent reports whether it holds the content sums name, by the
// strongest digest sums sets, as FindByChecksum compares them.
func sameContent(sums kernel.Checksums, it model.Item) bool {
	switch {
	case sums.SHA256 != "":
		return strings.EqualFold(sums.SHA256, it.Actual.SHA256)
	case sums.SHA1 != "":
		return strings.EqualFold(sums.SHA1, it.Actual.SHA1)
	case sums.MD5 != "":
		return strings.EqualFold(sums.MD5, it.Actual.MD5)
	}
	return false
}

// dependencyFile returns the file a dependency is: of the files holding
// its checksum, in item order, outside release bundle repositories and
// that a may read, the one 7.161.26's
// BuildDependencyService.getDependencyFileInfoSelector settles on. The
// first is taken; a later one replaces it when it is in a local or
// federated repository and the current one is not; failing that, when the
// current one is not at the dependency's path ("<repo>/<path>") and the
// later one is; failing that, when the current one is not named as the
// dependency's id and the later one is. Several dependencies with one
// checksum may be the same file.
func (s *Service) dependencyFile(
	ctx context.Context,
	bf model.BuildFile,
	a Access,
) (located, bool, error) {
	found, err := collect(s.Page, func(pg kernel.Page) ([]model.Item, string, error) {
		return s.Store.Items().FindByChecksum(ctx, bf.Checksums, pg)
	})
	if err != nil {
		return located{}, false, fmt.Errorf("build: find %s: %w", bf.ID, err)
	}
	repos := &repoCache{s: s, configs: map[string]repoLookup{}}
	var current located
	have := false
	for _, it := range found {
		c, ok, err := repos.of(ctx, it.RepoKey)
		if err != nil {
			return located{}, false, err
		}
		// An evidence file is never a build's dependency, though it may
		// hold the same bytes as one.
		if !ok || c.PackageType == repo.ReleaseBundles || item.InEvidenceFolder(c, it.Cached, it) ||
			!a.Item(c, it.FullPath(), api.ActionRead) {
			continue
		}
		candidate := located{repo: c, it: it}
		if !have {
			current, have = candidate, true
			continue
		}
		if replacesDependency(bf, current, candidate) {
			current = candidate
		}
	}
	return current, have, nil
}

func replacesDependency(bf model.BuildFile, current, candidate located) bool {
	if preferredDependency(current) != preferredDependency(candidate) {
		return preferredDependency(candidate)
	}
	at := func(f located) bool { return f.it.ReportedRepoKey()+"/"+f.it.FullPath() == bf.Path }
	if at(current) != at(candidate) {
		return at(candidate)
	}
	return current.it.Name != bf.ID && candidate.it.Name == bf.ID
}

// preferredDependency is a file in a local or federated repository, not a
// remote repository's cache.
func preferredDependency(f located) bool {
	return !f.it.Cached && (f.repo.Class == repo.Local || f.repo.Class == repo.Federated)
}

// repoLookup is one repository lookup: the configuration, and whether the
// repository exists.
type repoLookup struct {
	c  repo.Config
	ok bool
}

// repoCache looks each repository up once per selection.
type repoCache struct {
	s       *Service
	configs map[string]repoLookup
}

func (r *repoCache) of(ctx context.Context, key string) (repo.Config, bool, error) {
	if l, ok := r.configs[key]; ok {
		return l.c, l.ok, nil
	}
	c, err := r.s.Store.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		r.configs[key] = repoLookup{}
		return repo.Config{}, false, nil
	case err != nil:
		return repo.Config{}, false, fmt.Errorf("build: repository %s: %w", key, err)
	}
	r.configs[key] = repoLookup{c: c, ok: true}
	return c, true, nil
}

// deployment returns the repository a client that deployed to key wrote
// to: key itself when it is local or federated, a virtual repository's
// default deployment repository, and nothing otherwise
// (RepositoryServiceImpl.getDefaultDeploymentRepoKey).
func (r *repoCache) deployment(ctx context.Context, key string) (repo.Config, bool, error) {
	c, ok, err := r.of(ctx, key)
	if err != nil || !ok {
		return c, ok, err
	}
	switch c.Class {
	case repo.Local, repo.Federated:
		return c, true, nil
	case repo.Virtual:
		if c.DefaultDeploymentRepo == "" {
			return repo.Config{}, false, nil
		}
		d, ok, err := r.of(ctx, c.DefaultDeploymentRepo)
		if err != nil || !ok || d.Class != repo.Local && d.Class != repo.Federated {
			return repo.Config{}, false, err
		}
		return d, true, nil
	}
	return repo.Config{}, false, nil
}
