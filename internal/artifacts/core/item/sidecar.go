package item

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Sidecars returns the paths in c of the sidecars that the file at p owns
// and that c's format keeps with it (format.SidecarKeeper), whether or not
// any exists; none when the format keeps none.
func (s *Service) Sidecars(c repo.Config, p string) []string {
	if k, ok := s.format(c.PackageType).(format.SidecarKeeper); ok {
		return k.Sidecars(c, p)
	}
	return nil
}

// SidecarMove is a stored sidecar of a file, at From, and the path To
// beside the file's target where a copy or move of the file takes it.
type SidecarMove struct {
	From, To string
}

// SidecarsBeside returns the stored sidecars that the file at t.Path keeps
// (format.SidecarKeeper), each with its path beside to, the file's target;
// to is t.Path for a delete. None for a folder, a path with nothing at it,
// a format that keeps none, or a target the format gives no such sidecar,
// which a transfer leaves behind (planFollowers). Those are the paths a
// delete, copy or move of the file changes besides its own, which a caller
// must hold the same rights on (decision 0039).
func (s *Service) SidecarsBeside(ctx context.Context, t Target, to string) ([]SidecarMove, error) {
	k, ok := s.format(t.Repo.PackageType).(format.SidecarKeeper)
	if !ok {
		return nil, nil
	}
	full := strings.Trim(t.Path, "/")
	if _, file, err := s.sidecar(ctx, t.Repo, t.Cached, full); err != nil || !file {
		return nil, err
	}
	owned, beside := k.Sidecars(t.Repo, full), k.Sidecars(t.Repo, strings.Trim(to, "/"))
	var out []SidecarMove
	for i, p := range owned {
		if i >= len(beside) {
			break
		}
		_, stored, err := s.sidecar(ctx, t.Repo, t.Cached, p)
		if err != nil {
			return nil, err
		}
		if stored {
			out = append(out, SidecarMove{From: p, To: beside[i]})
		}
	}
	return out, nil
}

// sidecarsOf returns the stored sidecars of the files among items, in c's
// own content or its cache, that items does not hold already. A folder at
// a sidecar's path is no sidecar.
func (s *Service) sidecarsOf(
	ctx context.Context,
	c repo.Config,
	cached bool,
	items []model.Item,
) ([]model.Item, error) {
	k, ok := s.format(c.PackageType).(format.SidecarKeeper)
	if !ok {
		return nil, nil
	}
	have := make(map[string]bool, len(items))
	for _, it := range items {
		have[it.FullPath()] = true
	}
	var out []model.Item
	for _, it := range items {
		if it.Folder {
			continue
		}
		for _, p := range k.Sidecars(c, it.FullPath()) {
			if have[p] {
				continue
			}
			have[p] = true
			sc, ok, err := s.sidecar(ctx, c, cached, p)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, sc)
			}
		}
	}
	return out, nil
}

func (s *Service) sidecar(
	ctx context.Context,
	c repo.Config,
	cached bool,
	p string,
) (model.Item, bool, error) {
	it, err := s.Store.Items().Get(ctx, c.Key, cached, p)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return it, false, nil
	case err != nil:
		return it, false, fmt.Errorf("item: get %s: %w", p, err)
	}
	return it, !it.Folder, nil
}

// deleteSidecars deletes the sidecars a delete took with the files it
// named, adding what each released to res.
func (s *Service) deleteSidecars(
	ctx context.Context,
	t Target,
	sidecars []model.Item,
	res port.DeleteResult,
) (port.DeleteResult, error) {
	for _, sc := range sidecars {
		more, err := s.Store.Items().Delete(ctx, t.Repo.Key, t.Cached, sc.FullPath())
		if err != nil {
			return res, fmt.Errorf("item: delete %s: %w", sc.FullPath(), err)
		}
		res.Removed = append(res.Removed, more.Removed...)
		res.Files += more.Files
		res.Folders += more.Folders
		res.Bytes += more.Bytes
		if len(more.BlobRefs) > 0 && res.BlobRefs == nil {
			res.BlobRefs = map[string]int64{}
		}
		for sha, n := range more.BlobRefs {
			res.BlobRefs[sha] += n
		}
	}
	slices.SortFunc(res.Removed, func(a, b model.Item) int { return strings.Compare(a.FullPath(), b.FullPath()) })
	return res, nil
}

// planSidecars plans, after each planned file of a copy or move, the
// sidecars its source format keeps with it, each landing at its sidecar
// path beside the file's target and admitted and checked as the file was. A
// sidecar the transfer names in its own right, as a folder's does, is
// planned with the other sources instead, so it is carried once, and goes
// only together with its file (holdPairs). A file
// whose sidecar cannot land does not go either: a chart moved without its
// provenance file, or copied beside another chart's, fails helm's
// verification (decision 0039). Both are reported, without setting
// res.Refused: what JFrog 7.184.0 answers for a sidecar is not captured, so
// the answer stays 200 [I].
func (s *Service) planSidecars(
	ctx context.Context,
	t Transfer,
	res *TransferResult,
	sources []model.Item,
	steps []step,
) ([]step, error) {
	k, ok := s.format(t.From.Repo.PackageType).(format.SidecarKeeper)
	if !ok {
		return steps, nil
	}
	named := make(map[string]bool, len(sources))
	for _, src := range sources {
		named[src.FullPath()] = true
	}
	steps = holdPairs(k, t, res, sources, steps)
	hooks, env := s.format(t.To.Repo.PackageType), s.env()
	for _, st := range slices.Clone(res.held) {
		followers, err := s.besides(ctx, k, t, st, named)
		if err != nil {
			return nil, err
		}
		for _, sc := range followers {
			// The file alone was asked for: one that stays because the
			// caller may not replace its target keeps its sidecars out.
			sc.kept = st.kept
			res.withhold(t, sc)
		}
	}
	out := make([]step, 0, len(steps))
	for _, st := range steps {
		out = append(out, st)
		if st.src.Folder {
			continue
		}
		followers, problem, err := s.planFollowers(ctx, k, hooks, env, t, st, named)
		if err != nil {
			return nil, err
		}
		if problem == "" {
			out = append(out, followers...)
			continue
		}
		out = out[:len(out)-1]
		for _, sc := range append(followers, st) {
			res.withhold(t, sc)
		}
		res.Failed += 2
		res.Messages = append(res.Messages, Message{LevelError, problem}, Message{
			LevelError, t.apart(st, "its sidecar cannot go with it"),
		})
		if t.FailFast {
			break
		}
	}
	return out, nil
}

// apart is the message of a file of a pair that stays because of the other.
func (t Transfer) apart(st step, why string) string {
	return fmt.Sprintf("Cannot transfer %s:%s to %s:%s: %s",
		t.From.Repo.Key, st.src.FullPath(), t.To.Repo.Key, st.dst, why)
}

// holdPairs returns steps without the files of a pair, a file and its
// sidecars that are all among sources, of which another does not go: the
// target would otherwise be left with a new chart beside the old one's
// provenance file, or the reverse, and a move would split the pair between
// two repositories. Each file held back is reported.
func holdPairs(k format.SidecarKeeper, t Transfer, res *TransferResult, sources []model.Item, steps []step) []step {
	files, going := map[string]bool{}, map[string]bool{}
	for _, src := range sources {
		files[src.FullPath()] = !src.Folder
	}
	for _, st := range steps {
		going[st.src.FullPath()] = true
	}
	held := map[string]string{}
	for _, src := range sources {
		owner := src.FullPath()
		if src.Folder {
			continue
		}
		pair, whole := []string{owner}, going[owner]
		for _, p := range k.Sidecars(t.From.Repo, owner) {
			if files[p] {
				pair, whole = append(pair, p), whole && going[p]
			}
		}
		if whole || len(pair) == 1 {
			continue
		}
		held[owner] = "its sidecar cannot go with it"
		for _, p := range pair[1:] {
			held[p] = "the file it belongs to cannot go with it"
		}
	}
	if len(held) == 0 {
		return steps
	}
	out := make([]step, 0, len(steps))
	for _, st := range steps {
		why, ok := held[st.src.FullPath()]
		if !ok {
			out = append(out, st)
			continue
		}
		res.fail(t, st, t.apart(st, why))
		res.withhold(t, st)
	}
	return out
}

// planFollowers plans the stored sidecars of the file st transfers, and
// says why one cannot land, if one cannot.
func (s *Service) planFollowers(
	ctx context.Context,
	k format.SidecarKeeper,
	hooks format.Handler,
	env format.Env,
	t Transfer,
	st step,
	named map[string]bool,
) ([]step, string, error) {
	out, err := s.besides(ctx, k, t, st, named)
	if err != nil {
		return nil, "", err
	}
	var problem string
	for i, sc := range out {
		planned, why, err := s.planStep(ctx, hooks, env, t, sc.src, sc.dst)
		if err != nil {
			return nil, "", err
		}
		out[i], problem = planned, cmp.Or(problem, why)
	}
	return out, problem, nil
}

// besides returns the stored sidecars of the file st transfers that named
// does not hold, each with the path beside the file's target. A target the
// format would give no such sidecar, as when a copy renames a chart to
// something that is none, takes none.
func (s *Service) besides(
	ctx context.Context,
	k format.SidecarKeeper,
	t Transfer,
	st step,
	named map[string]bool,
) ([]step, error) {
	if st.src.Folder {
		return nil, nil
	}
	owned := k.Sidecars(t.From.Repo, st.src.FullPath())
	beside := k.Sidecars(t.From.Repo, st.dst)
	var out []step
	for i, p := range owned {
		if named[p] || i >= len(beside) {
			continue
		}
		sc, ok, err := s.sidecar(ctx, t.From.Repo, t.From.Cached, p)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, step{src: sc, dst: beside[i]})
		}
	}
	return out, nil
}
