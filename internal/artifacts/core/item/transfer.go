package item

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// Levels of a copy or move message (the CopyOrMoveMessage enum).
const (
	LevelInfo    = "INFO"
	LevelWarning = "WARNING"
	LevelError   = "ERROR"
)

// ErrInvalidTransfer is a copy or move that cannot run at all: onto itself,
// into its own subtree, or below a file at the target (400).
var ErrInvalidTransfer = errors.New("item: invalid copy or move")

// ReleaseBundlesTransfer is 7.161.26's refusal of a copy or move from or
// to a release bundles repository, for every caller but its own system
// user (BaseRepoPathMover, ReleaseBundlesRepo.RELEASE_BUNDLE_REPO_COPY_MOVE_ERROR_MSG),
// which the copy and move API answers with 400.
const ReleaseBundlesTransfer = "Moving or Copying from and to a Release Bundles repositories are not allowed."

// ErrNoSource is a copy or move whose source does not exist (400 with a
// report). It wraps kernel.ErrNotFound, so a caller that tests for that,
// such as a promotion whose file went in the meantime, still sees a miss.
var ErrNoSource = fmt.Errorf("item: no source: %w", kernel.ErrNotFound)

// Message is one line of a copy or move report.
type Message struct {
	Level string
	Text  string
}

// Transfer is a copy or a move of the item at From.Path (a file, a folder
// and everything below it, or "" for the whole repository) to To.
type Transfer struct {
	From Target
	To   Target
	// IntoFolder is a target given with a trailing slash: the source lands
	// inside it under its own name, as it does inside an existing folder.
	IntoFolder bool
	Move       bool
	Dry        bool
	FailFast   bool
	// TranslateLayouts converts file paths from the source repository's
	// layout to the target's (suppressLayouts=0).
	TranslateLayouts bool
	// CanOverwrite is the caller's right to replace files at the target.
	CanOverwrite bool
	// CanOverwritePath is set only for a copy or move a client asked for
	// through the copy and move API, and reports whether the caller may
	// replace the item at a path of the target. It takes the place of
	// CanOverwrite, and turns on what JFrog 7.184.0 does there alone: the
	// right is asked for a folder that exists too, the target's patterns
	// are asked for folders, and TransferResult.Refused tells what either
	// refused (#2883).
	CanOverwritePath func(path string) bool
	// IfAbsent requires a new destination file, including when another
	// writer creates it after planning. A collision rolls back the transfer.
	IfAbsent bool
	// ResetStats leaves a moved file without its download statistics, as
	// 7.161.26's generic mover does for the move API and build promotion
	// (#2496). A format's own moves (CRAN's archive migration, npm's work
	// folders, Docker's retained tags and promotions) run on 7.x code that
	// is closed, so they keep the statistics, as they did before.
	ResetStats bool
	By         string
}

// TransferResult reports a copy or move. Files and Folders count what was
// (or, in a dry run, would be) transferred; Failed counts the items that
// were not.
type TransferResult struct {
	Messages []Message
	Files    int
	Folders  int
	Failed   int
	// Refused is the last refusal of a transfer with CanOverwritePath. The
	// report then has no closing summary, as JFrog 7.184.0's has none.
	Refused TransferRefusal
	// held are the files that do not go, each with the path it would have
	// landed at (withhold).
	held []step
	// closed are the target's folders that do not go and that the caller may
	// not replace, so nothing below one is replaced either.
	closed map[string]bool
	// refused are the sources whose folders are not created for them alone
	// (withoutHollow).
	refused []model.Item
}

// step is one planned item: the source and its target path, and the file a
// copied file replaces. A file also carries the properties it lands with,
// as the target's format admitted them, and what that format inspected.
type step struct {
	existed bool
	// kept says of an item that does not go that the caller may not replace
	// what its target holds (withhold).
	kept bool
	// refused is set beside the problem planning a step returns.
	refused    TransferRefusal
	src        model.Item
	dst        string
	replace    model.Item
	props      model.Properties
	inspection any
}

// Transfer copies or moves t.From to t.To. Every item is planned first:
// an item that cannot land (a file where a folder must go, or the reverse,
// an overwrite the caller may not make, or a file the target's format
// refuses) is reported and skipped with its subtree, or ends the plan when
// t.FailFast, which keeps what was planned before it. A file's sidecars
// that its format keeps with it go with it (format.SidecarKeeper). The
// planned items are then written in one transaction; a dry run stops after
// the plan.
func (s *Service) Transfer(ctx context.Context, t Transfer) (TransferResult, error) {
	var res TransferResult
	if err := s.transferGates(ctx, t); err != nil {
		return res, err
	}
	steps, err := s.plan(ctx, t, &res)
	if err != nil {
		return res, err
	}
	for _, st := range steps {
		if st.src.Folder {
			res.Folders++
		} else {
			res.Files++
		}
	}
	if t.Dry {
		// A dry run reports what the transfer would answer.
		if err := s.protectSource(ctx, t, steps, res.held); err != nil {
			return TransferResult{}, err
		}
		if err := s.protectTarget(ctx, t, steps, res.held); err != nil {
			return TransferResult{}, err
		}
	}
	if !t.Dry && len(steps)+len(res.held) > 0 {
		if err := s.Store.Tx(ctx, func(ctx context.Context) error {
			want := accessapi.ActionRead
			if t.Move {
				want |= accessapi.ActionDelete
			}
			if err := t.From.checkCurrent(ctx, t.From.Path, false, want); err != nil {
				return err
			}
			for _, st := range steps {
				if err := t.From.checkCurrent(ctx, st.src.FullPath(), st.src.Folder, want); err != nil {
					return err
				}
			}
			// A promoted source refuses a move before the rights on the
			// target are asked, a promoted target only a caller who may
			// replace it, as captured on JFrog 7.184.0.
			if err := s.protectSource(ctx, t, steps, res.held); err != nil {
				return err
			}
			for i := range steps {
				if err := s.admitCurrent(ctx, t, &steps[i]); err != nil {
					return err
				}
			}
			if err := s.protectTarget(ctx, t, steps, res.held); err != nil {
				return err
			}
			if len(steps) == 0 {
				return nil
			}
			return s.withTransferWork(ctx, func(ctx context.Context) error {
				return s.apply(ctx, t, steps, &res)
			})
		}); err != nil {
			return TransferResult{}, err //nolint:wrapcheck // the transaction returns ours
		}
	}
	if strings.Trim(t.From.Path, "/") == "" && !t.TranslateLayouts && len(steps) > 0 {
		// JFrog 7.184.0 counts the repository's root, which has no step,
		// among the folders a move of it moved; that a copy does too is
		// [I]. Counted here because apply counts the steps afresh.
		res.Folders++
	}
	if res.Refused == NothingRefused {
		res.Messages = append(res.Messages, summary(t, res))
	}
	return res, nil
}

// admitCurrent reads again, inside the transaction, what is where st lands,
// and asks the caller's rights on that. The plan was made before it: an item
// may have been put there since, which only a caller with the right may
// replace and whose content is then released, or taken away, whose content
// must not be released twice. The read takes no lock: every root transaction
// of the server's store holds the project guard until it commits, so what it
// finds stays until this one writes.
func (s *Service) admitCurrent(ctx context.Context, t Transfer, st *step) error {
	st.existed, st.replace = false, model.Item{}
	existing, err := s.Store.Items().Get(ctx, t.To.Repo.Key, false, st.dst)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("item: target %s: %w", st.dst, err)
	case t.IfAbsent && !st.src.Folder:
		// The write itself refuses an item that is there (Transfer.IfAbsent).
		st.existed = true
	case existing.Folder != st.src.Folder:
		return fmt.Errorf("%w: %s:%s was created meanwhile", ErrConflict, t.To.Repo.Key, st.dst)
	default:
		st.existed = true
		if !existing.Folder {
			st.replace = existing
		}
	}
	want := accessapi.ActionWrite
	if st.replace.ID != 0 {
		want |= accessapi.ActionDelete
	}
	if err := t.To.checkCurrent(ctx, st.dst, st.src.Folder, want); err != nil {
		return err
	}
	if !st.existed || t.IfAbsent {
		return nil
	}
	if st.src.Folder && t.CanOverwritePath != nil {
		// Asked as for a file: a folder passes with a right on any path
		// below it, which replaces nothing here.
		if err := t.To.checkCurrent(ctx, st.dst, false, accessapi.ActionDelete); err != nil {
			return err
		}
	}
	if t.keepExisting(st) != "" {
		return &OverwriteDeniedError{Repo: t.To.Repo.Key, Path: st.dst, User: t.By}
	}
	return nil
}

// transferGates refuses a transfer that no item of either repository could
// make, before anything is planned.
func (s *Service) transferGates(ctx context.Context, t Transfer) error {
	// A move removes what it carries from its source, so on an edge it is
	// a write of both repositories.
	if err := s.EdgeGate(ctx, t.To.Repo, t.To.Cached); err != nil {
		return err
	}
	if err := s.EvidenceGate(ctx, t.To.Repo, t.To.Cached, t.To.Path); err != nil {
		return err
	}
	if t.Move {
		if err := s.EdgeGate(ctx, t.From.Repo, t.From.Cached); err != nil {
			return err
		}
	}
	// An evidence file is no source, of a copy either: it goes where its
	// subject goes (carryEvidence), with the path of what it is about
	// rewritten, and a copy made by hand would be evidence of nothing.
	if err := s.EvidenceGate(ctx, t.From.Repo, t.From.Cached, t.From.Path); err != nil {
		return err
	}
	// Only signing and distribution place content in a release bundles
	// repository (decision 0023), and neither copies or moves, so the
	// marker is the one way a transfer could be theirs. A copy out is
	// refused too, though it only reads the repository, as 7.x refuses it.
	if (t.From.Repo.PackageType == repo.ReleaseBundles || t.To.Repo.PackageType == repo.ReleaseBundles) &&
		!artifactevents.IsBundleWrite(ctx) {
		// A v2 storing repository on either side gives its captured text,
		// a move out included: it is refused as a transfer, not as a delete.
		text := ReleaseBundlesTransfer
		if t.From.Repo.StoresBundlesV2() || t.To.Repo.StoresBundlesV2() {
			text = StoringTransfer
		}
		return fmt.Errorf("%w: %s", ErrInvalidTransfer, text)
	}
	return nil
}

// summary is the closing message, in the wording Artifactory's copy and move
// reports use for a completed operation.
func summary(t Transfer, res TransferResult) Message {
	verb, done := "copying", "copied"
	if t.Move {
		verb, done = "moving", "moved"
	}
	text := fmt.Sprintf("%s %s:%s to %s:%s", verb, t.From.Repo.Key, t.From.Path,
		t.To.Repo.Key, t.To.Path)
	if t.Dry {
		text = "Dry run for " + text
	}
	if res.Failed == 0 {
		return Message{
			LevelInfo,
			fmt.Sprintf("%s completed successfully, %d artifacts and %d folders were %s",
				text, res.Files, res.Folders, done),
		}
	}
	return Message{LevelWarning, fmt.Sprintf(
		"%s completed with errors, %d artifacts and %d folders were %s, %d items failed",
		text, res.Files, res.Folders, done, res.Failed)}
}

func (s *Service) plan(ctx context.Context, t Transfer, res *TransferResult) ([]step, error) {
	items := s.Store.Items()
	srcFull := strings.Trim(t.From.Path, "/")
	toFull := strings.Trim(t.To.Path, "/")
	root := model.Item{RepoKey: t.From.Repo.Key, Cached: t.From.Cached, Folder: true}
	if srcFull != "" {
		var err error
		root, err = items.Get(ctx, t.From.Repo.Key, t.From.Cached, srcFull)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil, fmt.Errorf("%w: %s:%s", ErrNoSource, t.From.Repo.Key, srcFull)
		case err != nil:
			return nil, fmt.Errorf("item: source %s: %w", srcFull, err)
		}
	}
	dstRoot := toFull
	if srcFull != "" {
		into := t.IntoFolder || toFull == ""
		if !into {
			existing, err := items.Get(ctx, t.To.Repo.Key, false, toFull)
			switch {
			case err == nil:
				into = existing.Folder
			case !errors.Is(err, kernel.ErrNotFound):
				return nil, fmt.Errorf("item: target %s: %w", toFull, err)
			}
		}
		if into {
			dstRoot = join(toFull, path.Base(srcFull))
		}
	}
	sameRepo := t.From.Repo.Key == t.To.Repo.Key && !t.From.Cached
	switch {
	case sameRepo && dstRoot == srcFull:
		return nil, fmt.Errorf("%w: the source and the target are the same", ErrInvalidTransfer)
	case sameRepo && root.Folder && (srcFull == "" || strings.HasPrefix(dstRoot, srcFull+"/")):
		return nil, fmt.Errorf(
			"%w: a folder cannot be copied or moved into itself",
			ErrInvalidTransfer,
		)
	}
	if err := s.checkAncestors(ctx, t.To, dstRoot); err != nil {
		return nil, err
	}
	// The source and everything below it, parents before their children.
	sources, err := s.affected(ctx, t.From, srcFull)
	if err != nil {
		return nil, err
	}
	if srcFull == "" {
		// A copy or move of a whole repository leaves its evidence folder
		// where it is: it is neither copied nor moved.
		sources = withoutEvidence(ctx, t.From.Repo, t.From.Cached, sources)
	}
	tr, err := s.translator(ctx, t, toFull, res)
	if err != nil {
		return nil, err
	}
	steps, err := s.planItems(ctx, t, res, sources, srcFull, dstRoot, tr)
	if err != nil {
		return nil, err
	}
	if steps, err = s.planSidecars(ctx, t, res, sources, steps); err != nil {
		return nil, err
	}
	return withoutHollow(steps, res.refused), nil
}

// planItems plans each of sources, the source at srcFull and everything
// below it, under dstRoot or, with tr, where tr translates each file.
func (s *Service) planItems(
	ctx context.Context,
	t Transfer,
	res *TransferResult,
	sources []model.Item,
	srcFull, dstRoot string,
	tr *translation,
) ([]step, error) {
	hooks, env := s.format(t.To.Repo.PackageType), s.env()
	gate := s.transferGate(ctx, t)
	var steps []step
	skipped := map[string]bool{}
	for i, src := range sources {
		full := src.FullPath()
		if tr != nil && src.Folder {
			continue
		}
		dst, problem, warning := planned(tr, full, srcFull, dstRoot)
		if below(skipped, full) {
			res.Failed++
			res.withhold(t, step{src: src, dst: dst})
			continue
		}
		var st step
		if problem == "" {
			var err error
			if st, problem, err = s.planStep(ctx, hooks, env, t, src, dst); err != nil {
				return nil, err
			}
		}
		if problem == "" && tr != nil {
			problem = tr.claim(st.dst, full)
		}
		var warned string
		if problem == "" && gate != nil {
			var err error
			if problem, warned, err = gate.check(ctx, st); err != nil {
				return nil, err
			}
		}
		if problem != "" {
			res.fail(t, st, problem)
			res.withhold(t, step{src: src, dst: cmp.Or(st.dst, dst)})
			if src.Folder {
				skipped[full] = true
			}
			switch {
			case st.refused == NothingRefused:
			case t.FailFast:
				// What was not reached does not go either.
				res.refused = append(res.refused, sources[i:]...)
			default:
				res.refused = append(res.refused, src)
			}
			if t.FailFast {
				for _, rest := range sources[i+1:] {
					if tr != nil && rest.Folder {
						continue
					}
					to, _, _ := planned(tr, rest.FullPath(), srcFull, dstRoot)
					res.withhold(t, step{src: rest, dst: to})
				}
				break
			}
			continue
		}
		// Only a file that lands is reported as kept: one refused for
		// another reason has its error instead.
		if warning != "" {
			res.Messages = append(res.Messages, Message{LevelWarning, warning})
		}
		if warned != "" {
			res.Messages = append(res.Messages, Message{LevelWarning, warned})
		}
		steps = append(steps, st)
	}
	return steps, nil
}

// planned is where the item at full lands, as tr translates it or, without
// one, at its place below dstRoot, before the target's format has its say.
// It is "" when tr gives it no place.
func planned(tr *translation, full, srcFull, dstRoot string) (dst, problem, warning string) {
	if tr != nil {
		if dst, problem, warning = tr.path(full); problem != "" {
			dst = ""
		}
		return dst, problem, warning
	}
	return join(dstRoot, strings.TrimPrefix(strings.TrimPrefix(full, srcFull), "/")), "", ""
}

// below reports whether full lies below one of folders. It looks up the
// folders above full, so a transfer that skips many costs no more per item.
func below(folders map[string]bool, full string) bool {
	if len(folders) == 0 {
		return false
	}
	for dir := path.Dir(full); dir != "."; dir = path.Dir(dir) {
		if folders[dir] {
			return true
		}
	}
	return false
}

// planStep plans one item at dst: what the target's format admits there,
// then what is in its way.
func (s *Service) planStep(
	ctx context.Context,
	hooks format.Handler,
	env format.Env,
	t Transfer,
	src model.Item,
	dst string,
) (step, string, error) {
	st, problem, err := s.admitStep(ctx, hooks, env, t, src, dst)
	if err != nil || problem != "" {
		return st, problem, err
	}
	// The path an item lands at is not the request's: a folder's name, a
	// layout translation or the target's format gives it. One that lands
	// below the evidence folder fails the whole transfer, not this item.
	if err := s.EvidenceGate(ctx, t.To.Repo, t.To.Cached, st.dst); err != nil {
		return st, "", err
	}
	return s.check(ctx, t, st)
}

// admitStep plans where a file lands as the target's format inspects and
// admits it, or says why the format refuses it. A folder lands as planned
// unless the target's patterns reject it (rejectFolder).
func (s *Service) admitStep(
	ctx context.Context,
	hooks format.Handler,
	env format.Env,
	t Transfer,
	src model.Item,
	dst string,
) (step, string, error) {
	st := step{src: src, dst: dst}
	if src.Folder {
		problem := t.rejectFolder(&st)
		return st, problem, nil
	}
	if guard, ok := s.format(t.From.Repo.PackageType).(format.TransferSourceGuard); ok {
		err := guard.GuardTransferSource(ctx, env, t.From.Repo, src)
		var refused *format.RejectionError
		if errors.As(err, &refused) {
			return st, fmt.Sprintf(
				"Cannot transfer %s:%s: %s",
				t.From.Repo.Key,
				src.FullPath(),
				refused.Message,
			), nil
		}
		if err != nil {
			return st, "", fmt.Errorf("item: transfer source %s: %w", src.FullPath(), err)
		}
	}
	props, err := s.Store.Items().Properties(ctx, src.ID)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return st, "", fmt.Errorf("item: properties of %s: %w", src.FullPath(), err)
	}
	op := format.OpCopy
	if t.Move {
		op = format.OpMove
	}
	w := format.Write{
		Op: op, Path: dst, Properties: props,
		Size: src.Size, Checksums: src.Actual, From: src,
	}
	if env, err = inspect(ctx, hooks, env, t.To.Repo, w); err == nil {
		w, err = admit(ctx, hooks, env, t.To.Repo, w)
	}
	var refused *format.RejectionError
	if errors.As(err, &refused) {
		problem := t.rejectFile(&st, dst, refused)
		return st, problem, nil
	}
	if err != nil {
		return st, "", err
	}
	st.dst, st.props, st.inspection = w.Path, w.Properties, env.Inspection
	return st, "", nil
}

// check plans one item, or says why it cannot land.
func (s *Service) check(ctx context.Context, t Transfer, st step) (step, string, error) {
	src, dst := st.src, st.dst
	existing, err := s.Store.Items().Get(ctx, t.To.Repo.Key, false, dst)
	if errors.Is(err, kernel.ErrNotFound) {
		return st, "", nil
	}
	if err != nil {
		return st, "", fmt.Errorf("item: target %s: %w", dst, err)
	}
	st.existed = true
	label := fmt.Sprintf("%s:%s to %s:%s", t.From.Repo.Key, src.FullPath(), t.To.Repo.Key, dst)
	switch {
	case src.Folder && !existing.Folder:
		return st, "Cannot transfer the folder " + label + ": a file is in the way", nil
	case !src.Folder && existing.Folder:
		return st, "Cannot transfer the file " + label + ": a folder is in the way", nil
	}
	problem := t.keepExisting(&st)
	if problem == "" && !src.Folder {
		st.replace = existing
	}
	return st, problem, nil
}

// checkAncestors refuses a target below an existing file.
func (s *Service) checkAncestors(ctx context.Context, t Target, dst string) error {
	segments := strings.Split(dst, "/")
	for i := 1; i < len(segments); i++ {
		p := strings.Join(segments[:i], "/")
		it, err := s.Store.Items().Get(ctx, t.Repo.Key, false, p)
		switch {
		case err == nil && !it.Folder:
			return fmt.Errorf("%w: the target %s is below the file %s", ErrInvalidTransfer, dst, p)
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("item: target %s: %w", p, err)
		}
	}
	return nil
}

// translator returns the path conversion between the repositories' layouts,
// or nil when there is none to make. Layout patterns describe a path from
// the repository root, so a translation needs the target to be that root;
// otherwise the paths are kept, with a warning.
func (s *Service) translator(
	ctx context.Context,
	t Transfer,
	toFull string,
	res *TransferResult,
) (*translation, error) {
	from, to := t.From.Repo.RepoLayoutRef, t.To.Repo.RepoLayoutRef
	if !t.TranslateLayouts || from == "" || to == "" || from == to {
		return nil, nil //nolint:nilnil // no translation to make
	}
	if toFull != "" {
		res.Messages = append(res.Messages, Message{
			LevelWarning,
			"Layout translation needs the target repository's root as the target; paths are kept",
		})
		return nil, nil //nolint:nilnil // no translation to make
	}
	src, err := s.Layout(ctx, from)
	if err != nil {
		return nil, err
	}
	dst, err := s.Layout(ctx, to)
	if err != nil {
		return nil, err
	}
	return &translation{t: t, from: src, to: dst, landed: map[string]string{}}, nil
}

// translation converts one transfer's file paths between two layouts. It
// never lands two source paths on one target path, which would write one
// version over another (#496).
type translation struct {
	t        Transfer
	from, to *layout.Layout
	// landed maps each planned target path to its source.
	landed map[string]string
}

// path is where the file at p lands, or the problem why it may not: a path
// the target layout would give another source path too
// (layout.Translate). A path the source layout does not read, or the
// target cannot build, is kept, with a warning that says so (#505), as
// Artifactory notes conversion failures among a copy's warnings
// (RTFACT-3944); without one a client could not tell a kept path from a
// translated one.
func (tr *translation) path(p string) (dst, problem, warning string) {
	out, err := layout.Translate(tr.from, tr.to, p)
	var lossy *layout.LossError
	switch {
	case errors.As(err, &lossy):
		return p, fmt.Sprintf("Cannot transfer %s:%s to %s:%s: %v",
			tr.t.From.Repo.Key, p, tr.t.To.Repo.Key, lossy.Target, lossy), ""
	case err != nil:
		return p, "", tr.untranslated(p, err)
	}
	return out, "", ""
}

// untranslated is the warning for the file at p, which the translation
// keeps at its own path because of err.
func (tr *translation) untranslated(p string, err error) string {
	from, to := tr.from.Definition().Name, tr.to.Definition().Name
	why := fmt.Sprintf("layout %s cannot build a path from what layout %s reads in it", to, from)
	switch {
	case errors.Is(err, layout.ErrNoMatch):
		why = fmt.Sprintf("layout %s does not read it", from)
	case errors.Is(err, layout.ErrUnbuildable):
		why = fmt.Sprintf("layout %s cannot build a path", to)
	}
	done := "copied"
	if tr.t.Move {
		done = "moved"
	}
	return fmt.Sprintf("Cannot translate %s:%s from layout %s to layout %s: %s; it is %s to %s:%s",
		tr.t.From.Repo.Key, p, from, to, why, done, tr.t.To.Repo.Key, p)
}

// claim plans the file at src to land at dst, or says why it may not. A
// kept path and a translated one can meet, which layout.Translate cannot
// see: the second of them is refused.
func (tr *translation) claim(dst, src string) string {
	if other, taken := tr.landed[dst]; taken {
		return fmt.Sprintf("Cannot transfer %s:%s to %s:%s: %s:%s lands there too",
			tr.t.From.Repo.Key, src, tr.t.To.Repo.Key, dst, tr.t.From.Repo.Key, other)
	}
	tr.landed[dst] = src
	return ""
}

// Layout compiles a repository layout: one the descriptor stored, else a
// bundled one.
func (s *Service) Layout(ctx context.Context, name string) (*layout.Layout, error) {
	if s.readLayouts == nil {
		return s.loadLayout(ctx, name)
	}
	if loaded, ok := s.readLayouts[name]; ok {
		return loaded.layout, loaded.err
	}
	l, err := s.loadLayout(ctx, name)
	s.readLayouts[name] = readLayout{layout: l, err: err}
	return l, err
}

func (s *Service) loadLayout(ctx context.Context, name string) (*layout.Layout, error) {
	doc, err := s.Store.Configs().Get(ctx, configdoc.ConfigLayout, name)
	if errors.Is(err, kernel.ErrNotFound) {
		l, err := layout.Lookup(name)
		if err != nil {
			return nil, fmt.Errorf("item: layout %s: %w", name, err)
		}
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("item: layout %s: %w", name, err)
	}
	// The stored document carries the descriptor's camelCase keys, which
	// internal/configuration/core/descriptor validated; read them as it
	// does, through a map.
	var m map[string]any
	if err := json.Unmarshal(doc.Document, &m); err != nil {
		return nil, fmt.Errorf("item: layout %s: %w", name, err)
	}
	str := func(k string) string { v, _ := m[k].(string); return v }
	distinct, _ := m["distinctiveDescriptorPathPattern"].(bool)
	def := layout.Definition{
		Name: name, ArtifactPathPattern: str("artifactPathPattern"),
		DistinctiveDescriptorPathPattern: distinct,
		DescriptorPathPattern:            str("descriptorPathPattern"),
		FolderIntegrationRevisionRegExp:  str("folderIntegrationRevisionRegExp"),
		FileIntegrationRevisionRegExp:    str("fileIntegrationRevisionRegExp"),
	}
	l, err := layout.Compile(def)
	if err != nil {
		return nil, fmt.Errorf("item: layout %s: %w", name, err)
	}
	return l, nil
}

// apply writes the planned items, each followed by its format's hooks,
// then, for a move, removes the sources.
func (s *Service) apply(ctx context.Context, t Transfer, steps []step, res *TransferResult) error {
	now := s.now()
	var sourceRepo artapi.EventRepository
	items := s.Store.Items()
	hooks, env := s.format(t.To.Repo.PackageType), s.env()
	var applied []step
	res.Files, res.Folders = 0, 0
	// One read for the whole transfer: a source without an evidence folder
	// has nothing to send along with any file. A move reads it once its
	// sources are deleted (carryMovedEvidence).
	holds := false
	if !t.Move {
		var err error
		if holds, err = s.holdsEvidence(ctx, t.From.Repo, t.From.Cached); err != nil {
			return err
		}
	}
	for _, st := range steps {
		props := st.props
		if st.src.Folder {
			var err error
			props, err = items.Properties(ctx, st.src.ID)
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("item: properties of %s: %w", st.src.FullPath(), err)
			}
		}
		if err := guardStep(ctx, hooks, env, t, st, props); err != nil {
			var refused *format.RejectionError
			if !errors.As(err, &refused) {
				return err
			}
			res.Failed++
			res.Messages = append(res.Messages, Message{LevelError, fmt.Sprintf(
				"Cannot transfer %s:%s to %s:%s: %s", t.From.Repo.Key,
				st.src.FullPath(), t.To.Repo.Key, st.dst, refused.Message)})
			if t.FailFast {
				break
			}
			continue
		}
		if sourceRepo.Key == "" {
			var err error
			sourceRepo, err = artifactevents.Repository(ctx, s.Store, t.From.Repo.Key)
			if err != nil {
				return fmt.Errorf("item: source event context: %w", err)
			}
		}
		landed, err := s.land(ctx, t, st, now)
		if err != nil {
			return err
		}
		before, err := s.propertySnapshot(ctx, landed)
		if err != nil {
			return err
		}
		if err := s.carry(ctx, t, st, landed, props, now); err != nil {
			return err
		}
		if err := s.landed(ownPropertyEvents(ctx, landed.ID, t.By), hooks, env, t.To.Repo, st, landed, props, now); err != nil {
			return err
		}
		topic := artapi.ArtifactCopied
		if t.Move {
			topic = artapi.ArtifactMoved
		}
		source := artifactevents.Artifact(sourceRepo, st.src)
		if err := s.emitArtifact(ctx, topic, landed, &source, t.By, now); err != nil {
			return err
		}
		if err := s.emitPropertyChanges(ctx, landed, before, t.By, now); err != nil {
			return err
		}
		if err := s.feed(ctx, landed, writeOperation(st.existed)); err != nil {
			return err
		}
		if st.src.Folder {
			res.Folders++
		} else {
			res.Files++
		}
		applied = append(applied, st)
		if holds && carriesEvidence(t, st) {
			if err := s.carryEvidence(ctx, t, st, false, now); err != nil {
				return err
			}
		}
	}
	if t.Move {
		return s.removeSources(ctx, t, applied, now)
	}
	return nil
}

// carry gives landed, the item st wrote, the source's properties, and a
// move the source's statistics too unless t.ResetStats, as a move through
// 7.161.26's generic mover carries none: it copies a file's info and
// properties alone (BaseRepoPathMover.copyVfsFile). A file
// landing on another replaces it whole, as the mover deletes the target
// before it writes the source (MoveCopyHelper.overrideTargetFileIfExist),
// so none of the replaced file's properties or statistics are left. A
// folder landing on another keeps the properties the source does not set.
func (s *Service) carry(
	ctx context.Context,
	t Transfer,
	st step,
	landed model.Item,
	props model.Properties,
	now time.Time,
) error {
	items := s.Store.Items()
	replaced := st.replace.ID != 0
	switch {
	case replaced:
		if err := items.SetProperties(ctx, landed.ID, props, now); err != nil {
			return fmt.Errorf("item: properties of %s: %w", st.dst, err)
		}
	case len(props) > 0:
		if err := items.PatchProperties(ctx, landed.ID, props, nil, now); err != nil {
			return fmt.Errorf("item: properties of %s: %w", st.dst, err)
		}
	}
	var stats model.ItemStats
	if t.Move && !t.ResetStats && st.src.ID != 0 {
		var err error
		if stats, err = items.Stats(ctx, st.src.ID); err != nil {
			return fmt.Errorf("item: statistics of %s: %w", st.src.FullPath(), err)
		}
	}
	if stats == (model.ItemStats{}) && !replaced {
		return nil
	}
	if err := items.PutStats(ctx, landed.ID, stats); err != nil {
		return fmt.Errorf("item: statistics of %s: %w", st.dst, err)
	}
	return nil
}

// landed runs the target format's hooks for an item a copy or move wrote,
// once its properties are in place: Deployed for a file, and Annotated for
// the properties it carried over.
func (s *Service) landed(
	ctx context.Context,
	hooks format.Handler,
	env format.Env,
	c repo.Config,
	st step,
	it model.Item,
	props model.Properties,
	now time.Time,
) error {
	if !it.Folder {
		env.Inspection = st.inspection
		if err := hooks.Deployed(ctx, env, c, it); err != nil {
			return err //nolint:wrapcheck // the format's own error
		}
	}
	return s.annotated(ctx, hooks, env, c, it, format.Annotation{Set: props, At: now})
}

// land writes one planned item at its target, without hooks. A file keeps
// its own history either way: Artifactory 7.x keeps a copied or moved
// item's creation and last-modified times unless a feature flag, off by
// default, says otherwise (7.125.4 release notes); who created and last
// modified it, and when it was last updated, follow 6.20, whose mover copies
// the whole ItemInfo (DbMutableItem.fillInfo). A folder a copy creates is
// new, created now by the caller; one a move creates keeps its history.
func (s *Service) land(
	ctx context.Context,
	t Transfer,
	st step,
	now time.Time,
) (model.Item, error) {
	items := s.Store.Items()
	if st.src.Folder {
		if err := s.ensureFolders(ctx, t.To, path.Dir(st.dst), t.By, now); err != nil {
			return model.Item{}, err
		}
		folder, err := items.Get(ctx, t.To.Repo.Key, false, st.dst)
		if err == nil {
			return folder, nil
		}
		if !errors.Is(err, kernel.ErrNotFound) {
			return model.Item{}, fmt.Errorf("item: get %s: %w", st.dst, err)
		}
		f := model.Item{
			RepoKey: t.To.Repo.Key, Name: st.dst, Folder: true,
			Created: now, CreatedBy: t.By, Modified: now, ModifiedBy: t.By, Updated: now,
		}
		if t.Move {
			f.Created, f.CreatedBy = st.src.Created, st.src.CreatedBy
			f.Modified, f.ModifiedBy = st.src.Modified, st.src.ModifiedBy
		}
		out, err := items.Put(ctx, f)
		if err != nil {
			return model.Item{}, fmt.Errorf("item: create folder %s: %w", st.dst, err)
		}
		return out, nil
	}
	if err := s.ensureFolders(ctx, t.To, path.Dir(st.dst), t.By, now); err != nil {
		return model.Item{}, err
	}
	// 7.x types a file by its path each time it is asked
	// (FileResource.getMimeType), so a copy is typed by its new name.
	it := model.Item{
		RepoKey: t.To.Repo.Key, Name: st.dst,
		Size: st.src.Size, Actual: st.src.Actual, Original: st.src.Original,
		MimeType: MimeType(st.dst),
		Created:  st.src.Created, CreatedBy: st.src.CreatedBy,
		Modified: st.src.Modified, ModifiedBy: st.src.ModifiedBy,
		Updated: st.src.Updated,
	}
	write := items.Put
	if t.IfAbsent {
		write = items.Create
	}
	out, err := write(ctx, it)
	if err != nil {
		return model.Item{}, fmt.Errorf("item: put %s: %w", st.dst, err)
	}
	// The copy shares the content: one more reference, no new blob.
	if _, err := s.Store.Blobs().Ref(ctx, blob.Blob{
		Checksums: st.src.Actual, Size: st.src.Size, Created: now,
	}, 1); err != nil {
		return model.Item{}, fmt.Errorf("item: reference blob: %w", err)
	}
	if st.replace.ID != 0 && st.replace.Actual.SHA256 != "" {
		if _, err := s.Store.Blobs().Unref(ctx, st.replace.Actual.SHA256, 1); err != nil {
			return model.Item{}, fmt.Errorf("item: release overwritten blob: %w", err)
		}
	}
	return out, nil
}

// removeSources deletes what a move transferred: each file (releasing the
// reference the target now holds a new one of), then each moved folder left
// empty, deepest first. Items that failed to move stay, with their folders.
func (s *Service) removeSources(ctx context.Context, t Transfer, steps []step, now time.Time) error {
	ctx = artifactevents.WithActor(ctx, t.By)
	items := s.Store.Items()
	hooks, env := s.format(t.From.Repo.PackageType), s.env()
	var versions []model.PackageVersion
	var folders, files, removed []model.Item
	for _, st := range steps {
		if st.src.Folder {
			folders = append(folders, st.src)
			continue
		}
		files = append(files, st.src)
		if err := hooks.Deleting(ctx, env, t.From.Repo, st.src); err != nil {
			return err //nolint:wrapcheck // the format's own error
		}
		pv, ok, err := pkgindex.VersionOf(ctx, s.Store, st.src.ID)
		if err != nil {
			return err //nolint:wrapcheck // pkgindex wraps its own
		}
		if ok {
			versions = append(versions, pv)
		}
		res, err := items.Delete(ctx, t.From.Repo.Key, false, st.src.FullPath())
		if err != nil {
			return fmt.Errorf("item: delete %s: %w", st.src.FullPath(), err)
		}
		removed = append(removed, res.Removed...)
		for sha, n := range res.BlobRefs {
			if _, err := s.Store.Blobs().Unref(ctx, sha, n); err != nil {
				return fmt.Errorf("item: release blob %s: %w", sha, err)
			}
		}
	}
	holds, err := s.carryMovedEvidence(ctx, t, steps, now)
	if err != nil {
		return err
	}
	for _, f := range slices.Backward(folders) {
		children, _, err := items.Children(ctx, t.From.Repo.Key, false, f.FullPath(),
			kernel.Page{Limit: 1})
		if err != nil {
			return fmt.Errorf("item: list %s: %w", f.FullPath(), err)
		}
		if len(children) > 0 {
			continue
		}
		res, err := items.Delete(ctx, t.From.Repo.Key, false, f.FullPath())
		if err != nil {
			return fmt.Errorf("item: delete %s: %w", f.FullPath(), err)
		}
		removed = append(removed, res.Removed...)
	}
	if err := pkgindex.Prune(ctx, s.Store, versions); err != nil {
		return err //nolint:wrapcheck // pkgindex wraps its own
	}
	if err := hooks.Deleted(ctx, env, t.From.Repo, files); err != nil {
		return err //nolint:wrapcheck // the format's own error
	}
	// A move reaches a federated source's members as the deletes it made
	// there (decision 0022); the landing was reported as it happened. The
	// evidence the moved files left behind goes after them, as a delete's
	// does (feedRemoved).
	if err := s.feedRemoved(ctx, removed, t.From.KeepEvidence); err != nil {
		return err
	}
	if !holds {
		return nil
	}
	if err := s.dropMovedEvidence(ctx, t, steps, now); err != nil {
		return err
	}
	return s.moveEvidenceBelow(ctx, t, steps, now)
}

// moveFile is Env.Move: a move of the file at from to to within c, as
// Transfer makes it, that never lands over an item at to. Transfer would
// move a file into a folder in the way, so anything at to is refused here.
func (s *Service) moveFile(
	ctx context.Context,
	c repo.Config,
	from, to, by string,
) (string, error) {
	_, err := s.Store.Items().Get(ctx, c.Key, false, to)
	switch {
	case err == nil:
		return fmt.Sprintf("%s:%s is taken", c.Key, to), nil
	case !errors.Is(err, kernel.ErrNotFound):
		return "", fmt.Errorf("item: get %s: %w", to, err)
	}
	// A promoted file stays where it is, and the format's work goes on:
	// the refusal is the reason the file did not move. Asked before the
	// transfer, so that no transaction of it fails inside the format's.
	refusal, err := s.protectedFile(ctx, c.Key, false, strings.Trim(from, "/"))
	if err != nil {
		return "", err
	}
	if refusal != nil {
		return refusal.Error(), nil
	}
	// A format moves its own files (npm's work, a Terraform state's
	// history): the server's move, which no BEFORE_MOVE worker guards, and
	// often inside the format's transaction (HOOK-04).
	res, err := s.Transfer(artifactevents.WithServerWrite(ctx), Transfer{
		From: Target{Repo: c, Path: from}, To: Target{Repo: c, Path: to}, Move: true, By: by,
	})
	// A file that became protected since the check above.
	var protected *artapi.ProtectedError
	if errors.As(err, &protected) {
		return protected.Error(), nil
	}
	// An item put at to since the check above.
	if errors.Is(err, ErrOverwriteDenied) {
		return fmt.Sprintf("%s:%s is taken", c.Key, to), nil
	}
	if err != nil {
		return "", err
	}
	for _, m := range res.Messages {
		if m.Level == LevelError {
			return m.Text, nil
		}
	}
	return "", nil
}

// join joins repository-relative paths, either of which may be empty.
func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "/" + b
}

// guardStep rechecks a planned file after entering the write transaction.
func guardStep(
	ctx context.Context,
	h format.Handler,
	env format.Env,
	t Transfer,
	st step,
	props model.Properties,
) error {
	if st.src.Folder {
		return nil
	}
	op := format.OpCopy
	if t.Move {
		op = format.OpMove
	}
	env.Inspection = st.inspection
	return guardWrite(ctx, h, env, t.To.Repo, format.Write{
		Op: op, Path: st.dst, Properties: props,
		Size: st.src.Size, Checksums: st.src.Actual, From: st.src,
	})
}
