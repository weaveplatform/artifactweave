package lifecycle

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// filesPage is how many files of a version one read lists.
const filesPage = 1000

// placement is one file of a version at one target: the file goes to
// <target>/<file.Path>.
type placement struct {
	file   model.VersionFile
	target accessapi.Repo
}

// versionFiles reads every file of k, in the order of its statement.
func versionFiles(ctx context.Context, store port.Store, k model.VersionKey) ([]model.VersionFile, error) {
	var rows []model.VersionFile
	for {
		page, total, err := store.VersionFiles().List(ctx, k, port.Window{Offset: len(rows), Limit: filesPage})
		if err != nil {
			return nil, fmt.Errorf("files of release bundle %s: %w", k, err)
		}
		rows = append(rows, page...)
		if len(page) == 0 || len(rows) >= total {
			return rows, nil
		}
	}
}

// candidate reports whether c can be a target of stage for a bundle of
// project: a local or federated repository assigned to the stage, whose
// project is the bundle's (none for a bundle of no project), and that does
// not store release bundles or build-info. The stage is compared with
// regard to case, as captured.
func candidate(c repo.Config, project, stage string) bool {
	return (c.Class == repo.Local || c.Class == repo.Federated) &&
		c.PackageType != repo.ReleaseBundles && c.PackageType != repo.BuildInfo &&
		c.ProjectKey == project && slices.Contains(c.Environments, stage)
}

// selected returns the files the source path patterns keep: those one of
// included matches, every file when there is none, without those one of
// excluded matches. A pattern is matched against the file's path inside its
// repository, as captured.
func selected(files []model.VersionFile, included, excluded []string) []model.VersionFile {
	compile := func(patterns []string) []antpath.Pattern {
		out := make([]antpath.Pattern, 0, len(patterns))
		for _, p := range patterns {
			out = append(out, antpath.CompilePattern(p))
		}
		return out
	}
	matches := func(patterns []antpath.Pattern, path string) bool {
		return slices.ContainsFunc(patterns, func(p antpath.Pattern) bool { return p.Match(path) })
	}
	in, out := compile(included), compile(excluded)
	var kept []model.VersionFile
	for _, f := range files {
		if (len(in) == 0 || matches(in, f.Path)) && !matches(out, f.Path) {
			kept = append(kept, f)
		}
	}
	return kept
}

// place pairs each file with every target of its package type, file by
// file in the order given and target by target in the order of targets. It
// also returns the keys of the targets that receive a file, in that order,
// and whether every file has one.
func place(files []model.VersionFile, targets []repo.Config) (placements []placement, used []string, complete bool) {
	complete = true
	for _, f := range files {
		found := false
		for _, t := range targets {
			if string(t.PackageType) != f.PackageType {
				continue
			}
			found = true
			placements = append(placements, placement{file: f, target: accessapi.Repo{Key: t.Key, Class: string(t.Class)}})
			if !slices.Contains(used, t.Key) {
				used = append(used, t.Key)
			}
		}
		complete = complete && found
	}
	slices.Sort(used)
	return placements, used, complete
}

// plan chooses the targets and the files of a request and pairs them, with
// the captured refusal of each thing that leaves nothing to place. It
// returns the placements and the keys of the targets that receive a file.
func (s Service) plan(ctx context.Context, v model.Version, r PromoteRequest) ([]placement, []string, error) {
	all, err := s.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, nil, fmt.Errorf("repositories of stage %s: %w", r.Stage, err)
	}
	var targets []repo.Config
	for _, c := range all {
		if candidate(c, v.ProjectKey, r.Stage) {
			targets = append(targets, c)
		}
	}
	isTarget := func(key string) bool {
		return slices.ContainsFunc(targets, func(c repo.Config) bool { return c.Key == key })
	}
	for _, key := range r.IncludedRepositories {
		// A key that is also excluded is told it is no target, as captured.
		if !isTarget(key) || slices.Contains(r.ExcludedRepositories, key) {
			return nil, nil, badRequest("Invalid included repository key: " + key + "; not assigned to stage: " + r.Stage)
		}
	}
	targets = slices.DeleteFunc(targets, func(c repo.Config) bool {
		return slices.Contains(r.ExcludedRepositories, c.Key) ||
			len(r.IncludedRepositories) > 0 && !slices.Contains(r.IncludedRepositories, c.Key)
	})
	// The promoter walks the recorded keys, which are sorted: in the same
	// order here, the first refusal a waiting request is answered is the
	// one the work would record.
	slices.SortFunc(targets, func(a, b repo.Config) int { return cmp.Compare(a.Key, b.Key) })
	files, err := versionFiles(ctx, s.Store, v.Key)
	if err != nil {
		return nil, nil, err
	}
	files = selected(files, r.IncludedSourcePaths, r.ExcludedSourcePaths)
	if len(files) == 0 {
		return nil, nil, badRequest("Promotion needs at least 1 artifact to start -> Cannot promote with all contents excluded")
	}
	placements, used, complete := place(files, targets)
	if !complete {
		return nil, nil, badRequest("Invalid target stage: " + r.Stage + "; no repositories assigned")
	}
	return placements, used, nil
}
