package build

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// BundleFiles returns the files run's artifacts are, and its dependencies'
// when dependencies is set, each once, in module and entry order, with the
// names of the entries found as no file that a may read: an artifact by
// its name and a dependency by its id. They are found as a promotion finds
// them (artifactFiles and dependencyFile, decision 0014), so a release
// bundle made from a build holds what promoting the build would move. An
// entry without checksums is found nowhere and named nowhere, as there.
//
// A promotion gives one file to one artifact entry, so a second entry for
// the same file, as two modules that list one artifact are, is found as
// no file. It is not named here when a file of the run has its content:
// nothing the entry stands for is missing from the bundle.
func (s *Service) BundleFiles(
	ctx context.Context, run model.Build, dependencies bool, a Access,
) (files []model.Item, missing []string, err error) {
	artifacts, err := s.artifactFiles(ctx, run, nil)
	if err != nil {
		return nil, nil, err
	}
	readable := func(m artifactMatch) bool {
		return m.found && a.Item(m.file.repo, m.file.it.FullPath(), api.ActionRead)
	}
	var taken []model.Item
	for _, m := range artifacts {
		if readable(m) {
			taken = append(taken, m.file.it)
		}
	}
	held := func(bf model.BuildFile) bool {
		return slices.ContainsFunc(taken, func(it model.Item) bool { return sameContent(bf.Checksums, it) })
	}
	seen := map[int64]bool{}
	add := func(it model.Item) {
		if !seen[it.ID] {
			seen[it.ID] = true
			files = append(files, it)
		}
	}
	unsummed := func(bf model.BuildFile) bool { return bf.Checksums == (kernel.Checksums{}) }
	next := 0
	for _, m := range run.Modules {
		for range m.Artifacts {
			match := artifacts[next]
			next++
			switch {
			case unsummed(match.bf):
			case readable(match):
				add(match.file.it)
			case !held(match.bf):
				missing = append(missing, match.bf.Name)
			}
		}
		if !dependencies {
			continue
		}
		for _, bf := range m.Dependencies {
			if unsummed(bf) {
				continue
			}
			f, ok, err := s.dependencyFile(ctx, bf, a)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				missing = append(missing, bf.ID)
				continue
			}
			add(f.it)
		}
	}
	return files, missing, nil
}

// BundleRun is one run of a build as a release bundle takes it: the run,
// its stored document and its files.
type BundleRun struct {
	Run model.Build
	// Document is the run's document in its build-info repository.
	Document model.Item
	// Files and Missing are BundleFiles'.
	Files   []model.Item
	Missing []string
}

// BundleRun reads the run of a build number that started at started, or
// the latest when started is zero, with its document and files, as a may
// read them. A build or run that does not exist, one a may not read and
// one whose document is not stored are all kernel.ErrNotFound, so the
// answer does not tell which.
func (s *Service) BundleRun(
	ctx context.Context, projectKey, name, number string, started time.Time, dependencies bool, a Access,
) (BundleRun, error) {
	missing := fmt.Errorf("build: run %s/%s: %w", name, number, kernel.ErrNotFound)
	run, err := s.Run(ctx, projectKey, name, number, started, a)
	switch {
	case errors.Is(err, ErrForbidden), errors.Is(err, kernel.ErrNotFound):
		return BundleRun{}, missing
	case err != nil:
		return BundleRun{}, err
	}
	repoKey, path := run.DocumentItem()
	doc, err := s.Store.Items().Get(ctx, repoKey, false, path)
	if errors.Is(err, kernel.ErrNotFound) {
		return BundleRun{}, missing
	}
	if err != nil {
		return BundleRun{}, fmt.Errorf("build: document of %s/%s: %w", name, number, err)
	}
	out := BundleRun{Run: run, Document: doc}
	out.Files, out.Missing, err = s.BundleFiles(ctx, run, dependencies, a)
	return out, err
}
