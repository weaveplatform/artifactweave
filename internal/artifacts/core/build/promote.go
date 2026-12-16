package build

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrNoTarget is a promotion to a repository that does not exist.
var ErrNoTarget = errors.New("build: the target repository does not exist")

// errAborted rolls a fail-fast promotion back once it meets an error or a
// warning.
var errAborted = errors.New("build: promotion aborted")

// Promotion promotes the latest run of a build number (decision 0014).
type Promotion struct {
	ProjectKey, Name, Number string
	// Status is recorded with the promotion. Without one no promotion is
	// recorded, as in Artifactory, though files still move and properties
	// are still set.
	Status, Comment string
	// CIUser is the CI server's user; empty records By.
	CIUser string
	// Timestamp is when the promotion was requested; zero records now.
	Timestamp time.Time
	// SourceRepo limits the artifacts, not the dependencies, to one
	// repository, as Artifactory does.
	SourceRepo string
	// TargetRepo receives the files, each at the path it had; empty moves
	// none. A virtual repository stands for its default deployment
	// repository.
	TargetRepo string
	Copy       bool
	// Artifacts and Dependencies select what is promoted; Scopes limits the
	// dependencies to those in any one of them, and none means every scope.
	Artifacts, Dependencies bool
	Scopes                  []string
	// Properties replace the values of their keys on every promoted file:
	// where it landed, or where it is without a target.
	Properties model.Properties
	DryRun     bool
	// FailFast aborts at the first error or warning, changing nothing.
	FailFast bool
	By       string
}

// PromotionResult is a promotion's report, in Artifactory's wording.
type PromotionResult struct {
	Messages []item.Message
	// Aborted is a fail-fast promotion that met an error or a warning.
	// Nothing was changed: what it had done was rolled back.
	Aborted bool
}

// Promote moves or copies the files of the latest run of a number to a
// target repository, sets properties on them and records the promotion, as
// one transaction. It needs deploy on the build. Each file needs what a
// copy or move of it needs, and one that lacks it is reported, not refused,
// as Artifactory reports it. ErrNotFound when there is no such run,
// ErrNoTarget when the target does not exist.
func (s *Service) Promote(ctx context.Context, p Promotion, a Access) (PromotionResult, error) {
	return s.promoteThen(ctx, p, a, nil)
}

// promoteThen is Promote, which runs then, when it is not nil, with the
// promoted run's ID and the report once a promotion that is not dry has
// done its work without aborting, in the promotion's own transaction, so
// that what then stores commits or rolls back with the promotion.
func (s *Service) promoteThen(
	ctx context.Context,
	p Promotion,
	a Access,
	then func(ctx context.Context, run int64, msgs []item.Message) error,
) (PromotionResult, error) {
	ctx = artifactevents.WithActor(ctx, p.By)
	b, err := s.Store.Builds().Get(ctx, ProjectKey(p.ProjectKey), p.Name, p.Number, time.Time{})
	if err != nil {
		return PromotionResult{}, fmt.Errorf("build: get run: %w", err)
	}
	repoKey, path := b.DocumentItem()
	if !a.Build(repoKey, path, false, api.ActionWrite) {
		return PromotionResult{}, ErrForbidden
	}
	pr := &promoter{s: s, p: p, a: a, run: b}
	if p.TargetRepo != "" {
		if pr.target, err = s.promotionTarget(ctx, p.TargetRepo); err != nil {
			return PromotionResult{}, err
		}
	}
	if p.DryRun {
		err = pr.promote(ctx)
	} else {
		err = s.tx(ctx, a, func(ctx context.Context, a Access) error {
			pr.a = a
			if !a.Build(repoKey, path, false, api.ActionWrite) {
				return ErrForbidden
			}
			if err := pr.promote(ctx); err != nil {
				return err
			}
			if pr.aborted() {
				return errAborted
			}
			if then != nil {
				if err := then(ctx, b.ID, pr.msgs); err != nil {
					return err
				}
			}
			return s.emitBuild(ctx, artapi.BuildPromoted, b.Run(), pr.target.Key, p.By, p.Copy)
		})
	}
	switch {
	case errors.Is(err, errAborted):
		// The lines that say what was done describe what the rollback
		// undid.
		kept := slices.DeleteFunc(pr.msgs, func(m item.Message) bool {
			return m.Level == item.LevelInfo
		})
		return PromotionResult{
			Messages: append(kept, item.Message{
				Level: item.LevelInfo,
				Text:  "Promotion aborted: nothing was moved, copied or changed.",
			}),
			Aborted: true,
		}, nil
	case err != nil:
		return PromotionResult{}, err //nolint:wrapcheck // the transaction returns ours
	}
	return PromotionResult{Messages: pr.msgs, Aborted: pr.aborted()}, nil
}

// promotionTarget resolves where promoted files land: a local or federated
// repository, or a virtual repository's default deployment repository.
func (s *Service) promotionTarget(ctx context.Context, key string) (repo.Config, error) {
	c, err := s.Store.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return c, fmt.Errorf("%w: %s", ErrNoTarget, key)
	case err != nil:
		return c, fmt.Errorf("build: repository %s: %w", key, err)
	case c.Class == repo.Virtual && c.DefaultDeploymentRepo == "":
		return c, fmt.Errorf("%w: the virtual repository '%s' has no default deployment repository",
			ErrInvalid, key)
	case c.Class == repo.Virtual:
		return s.promotionTarget(ctx, c.DefaultDeploymentRepo)
	case c.Class != repo.Local && c.Class != repo.Federated:
		return c, fmt.Errorf(
			"%w: the target repository '%s' is not a local repository",
			ErrInvalid,
			key,
		)
	}
	return c, nil
}

type promoter struct {
	s      *Service
	p      Promotion
	a      Access
	run    model.Build
	target repo.Config
	msgs   []item.Message
}

// located is an item a promotion acts on, with its repository.
type located struct {
	repo repo.Config
	it   model.Item
}

func (pr *promoter) sayf(level, format string, args ...any) {
	pr.msgs = append(pr.msgs, item.Message{Level: level, Text: fmt.Sprintf(format, args...)})
}

// aborted reports a fail-fast promotion that has met an error or a warning.
func (pr *promoter) aborted() bool {
	return pr.p.FailFast && slices.ContainsFunc(pr.msgs, func(m item.Message) bool {
		return m.Level != item.LevelInfo
	})
}

func (pr *promoter) promote(ctx context.Context) error {
	files, err := pr.collect(ctx)
	if err != nil || pr.aborted() {
		return err
	}
	tag := files
	if pr.target.Key == "" {
		pr.sayf(item.LevelInfo, "Skipping build item relocation: no target repository selected.")
	} else if tag, err = pr.relocate(ctx, files); err != nil || pr.aborted() {
		return err
	}
	if len(pr.p.Properties) > 0 {
		if err := pr.tag(ctx, tag); err != nil || pr.aborted() {
			return err
		}
	}
	return pr.record(ctx)
}

// collect finds the run's files: its artifacts' files as artifactFiles
// finds them, in SourceRepo when one is named, and each dependency's file,
// wherever it is, as dependencyFile chooses it. An entry found as no file
// is reported as an error. Each file is collected once, however many
// entries name it.
func (pr *promoter) collect(ctx context.Context) ([]located, error) {
	var out []located
	seen := map[int64]bool{}
	add := func(f located) {
		if !seen[f.it.ID] {
			seen[f.it.ID] = true
			out = append(out, f)
		}
	}
	var artifacts []artifactMatch
	if pr.p.Artifacts {
		var in func(model.Item) bool
		if pr.p.SourceRepo != "" {
			in = pr.fromSource
		}
		var err error
		if artifacts, err = pr.s.artifactFiles(ctx, pr.run, in); err != nil {
			return nil, err
		}
	}
	label := fmt.Sprintf("of build '%s' #%s", pr.run.Name, pr.run.Number)
	// A file without a checksum is found nowhere and reported nowhere, as
	// Artifactory leaves it out.
	unsummed := func(bf model.BuildFile) bool { return bf.Checksums == (kernel.Checksums{}) }
	next := 0
	for _, m := range pr.run.Modules {
		if pr.p.Artifacts {
			for range m.Artifacts {
				a := artifacts[next]
				next++
				switch {
				case unsummed(a.bf):
				case !a.found:
					pr.sayf(item.LevelError, "Unable to find artifact '%s' %s", a.bf.Name, label)
					if pr.aborted() {
						return nil, nil
					}
				default:
					add(a.file)
				}
			}
		}
		if !pr.p.Dependencies {
			continue
		}
		for _, bf := range slices.DeleteFunc(slices.Clone(m.Dependencies), unsummed) {
			if len(pr.p.Scopes) > 0 &&
				!slices.ContainsFunc(bf.Scopes, func(s string) bool {
					return slices.Contains(pr.p.Scopes, s)
				}) {
				continue
			}
			f, ok, err := pr.s.dependencyFile(ctx, bf, pr.a)
			if err != nil {
				return nil, err
			}
			if !ok {
				pr.sayf(item.LevelError, "Unable to find dependency '%s' %s", bf.ID, label)
				if pr.aborted() {
					return nil, nil
				}
				continue
			}
			add(f)
		}
	}
	return out, nil
}

// fromSource accepts the items in the promotion's source repository.
func (pr *promoter) fromSource(it model.Item) bool {
	return it.ReportedRepoKey() == pr.p.SourceRepo
}

// relocate copies or moves each file to the target, at its own path, and
// returns the files that landed there, or would in a dry run.
func (pr *promoter) relocate(ctx context.Context, files []located) ([]located, error) {
	verb := "move"
	if pr.p.Copy {
		verb = "copy"
	}
	var landed []located
	for _, f := range files {
		full := f.it.FullPath()
		label := fmt.Sprintf("%s:%s", f.it.ReportedRepoKey(), full)
		switch {
		case f.repo.Key == pr.target.Key && !f.it.Cached:
			pr.sayf(item.LevelInfo, "%s is already in %s", label, pr.target.Key)
			landed = append(landed, f)
		case !pr.a.Item(f.repo, full, api.ActionRead) ||
			(!pr.p.Copy && !pr.a.Item(f.repo, full, api.ActionDelete)):
			pr.sayf(item.LevelError, "Cannot %s %s: no permission to %s it", verb, label, verb)
		case !pr.p.Copy && f.it.Cached:
			pr.sayf(
				item.LevelError,
				"Cannot %s %s: files cannot be moved out of a remote repository's cache",
				verb,
				label,
			)
		case !pr.a.Item(pr.target, full, api.ActionWrite):
			pr.sayf(item.LevelError, "Cannot %s %s: no permission to deploy to %s:%s",
				verb, label, pr.target.Key, full)
		default:
			problem, overwrite, err := pr.sidecars(ctx, f, full, verb)
			if err != nil {
				return nil, err
			}
			if problem != "" {
				pr.sayf(item.LevelError, "Cannot %s %s: %s", verb, label, problem)
				break
			}
			res, err := pr.s.items().Transfer(ctx, item.Transfer{
				From: item.Target{Repo: f.repo, Cached: f.it.Cached, Path: full},
				To:   item.Target{Repo: pr.target, Path: full},
				Move: !pr.p.Copy, Dry: pr.p.DryRun, FailFast: pr.p.FailFast,
				CanOverwrite: overwrite && pr.a.Item(pr.target, full, api.ActionDelete),
				ResetStats:   true,
				By:           pr.p.By,
			})
			if errors.Is(err, item.ErrInvalidTransfer) {
				pr.sayf(item.LevelError, "Cannot %s %s: %s", verb, label,
					strings.TrimPrefix(err.Error(), item.ErrInvalidTransfer.Error()+": "))
				break
			}
			if err != nil {
				return nil, fmt.Errorf("build: %s %s: %w", verb, label, err)
			}
			pr.msgs = append(pr.msgs, res.Messages...)
			if res.Failed == 0 {
				landed = append(landed, located{repo: pr.target, it: model.Item{
					RepoKey: pr.target.Key, Path: f.it.Path, Name: f.it.Name,
				}})
			}
		}
		if pr.aborted() {
			return nil, nil
		}
	}
	return landed, nil
}

// sidecars checks the rights a copy or move of f, at full, needs on the
// stored sidecars its format keeps with it (format.SidecarKeeper), such as
// a Helm chart's .prov: those it needs on f (decision 0039). problem says
// which it lacks. overwrite is false when one would replace a file in the
// target that the caller may not delete, so the transfer replaces nothing:
// a sidecar that cannot land holds its file back.
func (pr *promoter) sidecars(
	ctx context.Context,
	f located,
	full, verb string,
) (problem string, overwrite bool, err error) {
	moves, err := pr.s.items().SidecarsBeside(
		ctx, item.Target{Repo: f.repo, Cached: f.it.Cached, Path: full}, full)
	if err != nil {
		return "", false, fmt.Errorf("build: sidecars of %s: %w", full, err)
	}
	overwrite = true
	for _, m := range moves {
		switch {
		case !pr.a.Item(f.repo, m.From, api.ActionRead) ||
			(!pr.p.Copy && !pr.a.Item(f.repo, m.From, api.ActionDelete)):
			return fmt.Sprintf("no permission to %s its sidecar %s", verb, m.From), false, nil
		case !pr.a.Item(pr.target, m.To, api.ActionWrite):
			return fmt.Sprintf("no permission to deploy its sidecar to %s:%s", pr.target.Key, m.To),
				false, nil
		case pr.a.Item(pr.target, m.To, api.ActionDelete):
			continue
		}
		_, err := pr.s.Store.Items().Get(ctx, pr.target.Key, false, m.To)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return "", false, fmt.Errorf("build: get %s: %w", m.To, err)
		default:
			overwrite = false
		}
	}
	return "", overwrite, nil
}

// tag sets the promotion's properties on files, through the item service so
// their formats' Annotated hooks run. A file the caller may not annotate is
// a warning, as in Artifactory; a dry run only checks.
func (pr *promoter) tag(ctx context.Context, files []located) error {
	items := pr.s.items()
	for _, f := range files {
		full := f.it.FullPath()
		if !pr.a.Item(f.repo, full, api.ActionAnnotate) {
			pr.sayf(item.LevelWarning, "User doesn't have permissions to annotate '%s:%s'",
				f.it.ReportedRepoKey(), full)
			if pr.aborted() {
				return nil
			}
			continue
		}
		if pr.p.DryRun {
			continue
		}
		it, err := pr.s.Store.Items().Get(ctx, f.repo.Key, f.it.Cached, full)
		if err != nil {
			return fmt.Errorf("build: get %s: %w", full, err)
		}
		if err := items.Annotate(ctx, f.repo, it, pr.p.Properties, nil); err != nil {
			return fmt.Errorf("build: properties of %s: %w", full, err)
		}
	}
	return nil
}

// record adds the promotion to the run, unless there is no status to
// record or the run is dry.
func (pr *promoter) record(ctx context.Context) error {
	if pr.p.Status == "" {
		pr.sayf(item.LevelInfo, "Skipping promotion status update: no status received.")
		return nil
	}
	if pr.p.DryRun {
		return nil
	}
	created := pr.p.Timestamp
	if created.IsZero() {
		created = pr.s.now()
	}
	ci := pr.p.CIUser
	if ci == "" {
		ci = pr.p.By
	}
	if _, err := pr.s.Store.Builds().AddPromotion(ctx, model.BuildPromotion{
		BuildID: pr.run.ID, Created: created.UTC(), CreatedBy: pr.p.By, Status: pr.p.Status,
		Comment: pr.p.Comment, CIUser: ci, SourceRepo: pr.p.SourceRepo, Repo: pr.target.Key,
	}); err != nil {
		return fmt.Errorf("build: record promotion: %w", err)
	}
	return nil
}
