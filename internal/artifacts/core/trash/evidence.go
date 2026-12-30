package trash

import (
	"context"
	"fmt"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// isEvidence reports whether e is a trashed item of a repository's
// evidence folder. Only a local or federated repository's items reach the
// trash can, and both keep that folder to the server, so the path decides.
func isEvidence(e model.TrashEntry) bool {
	return !e.Record.Item.Cached && artapi.IsEvidencePath(e.Record.Item.FullPath())
}

// holdsEvidence reports whether anything of an evidence folder is trashed
// from repoKey ("" for every repository): the one read an operation pays
// when none is, after which it looks for no file's evidence.
func (s *Service) holdsEvidence(ctx context.Context, repoKey string) (bool, error) {
	found, _, err := s.Store.Trash().List(ctx, repoKey, artapi.EvidenceFolder, kernel.Page{Limit: 1})
	if err != nil {
		return false, fmt.Errorf("trash: list %s/%s: %w", repoKey, artapi.EvidenceFolder, err)
	}
	return len(found) > 0, nil
}

// sameDelete reports whether a and b were trashed by one delete: by the
// same caller at the same moment, which is how the item service trashes a
// file's sidecars and its evidence with it.
func sameDelete(a, b model.TrashEntry) bool {
	return a.DeletedAt.Equal(b.DeletedAt) && a.DeletedBy == b.DeletedBy
}

// evidenceOf returns the trashed evidence files of the trashed file
// subject that its delete removed with it. Evidence trashed by another
// delete of the same path belongs to that delete's entry and stays.
func (s *Service) evidenceOf(ctx context.Context, subject model.TrashEntry) ([]model.TrashEntry, error) {
	it := subject.Record.Item
	if it.Folder || isEvidence(subject) {
		return nil, nil
	}
	folder := artapi.EvidenceSubjectFolder(it.FullPath())
	var out []model.TrashEntry
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Store.Trash().List(ctx, it.RepoKey, folder, page)
		if err != nil {
			return nil, fmt.Errorf("trash: list %s/%s: %w", it.RepoKey, folder, err)
		}
		for _, e := range batch {
			if !e.Record.Item.Folder && sameDelete(e, subject) {
				out = append(out, e)
			}
		}
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// subjectOf returns the trashed file that the trashed evidence file e is
// about and that the same delete removed, when it is still in the trash
// can. The file is named by e's own property and must hash to the folder e
// lies in, so a file that only claims a subject finds none.
func (s *Service) subjectOf(ctx context.Context, e model.TrashEntry) (model.TrashEntry, bool, error) {
	it := e.Record.Item
	named := e.Record.Properties[artapi.EvidenceSubjectProperty]
	if it.Folder || len(named) != 1 || !strings.HasPrefix(it.FullPath(), artapi.EvidenceSubjectFolder(named[0])+"/") {
		return model.TrashEntry{}, false, nil
	}
	found, err := s.Store.Trash().Find(ctx, it.RepoKey, named[0])
	if err != nil {
		return model.TrashEntry{}, false, fmt.Errorf("trash: find %s/%s: %w", it.RepoKey, named[0], err)
	}
	for _, subject := range found {
		if !subject.Record.Item.Folder && sameDelete(subject, e) {
			return subject, true, nil
		}
	}
	return model.TrashEntry{}, false, nil
}

// together groups entries for a purge so that no transaction drops a
// file's evidence and leaves the file: a restore of that file would then
// bring it back without. Each group is purged whole. A file leads its
// group, followed by the evidence its delete trashed with it, whether or
// not entries holds that evidence; every other entry is a group alone.
//
// An evidence entry whose file is still trashed and is not among entries
// would be purged ahead of it. With pull the file is purged with it, which
// is right where the file is due as well: both share one deletion time, so
// an expiry or an emptying that reached the one will reach the other. A
// clean of a path sets pull off and leaves such an entry for the clean
// that names its file.
//
// evidence is holdsEvidence's answer; false makes every entry a group
// alone at no cost.
func (s *Service) together(
	ctx context.Context, entries []model.TrashEntry, evidence, pull bool,
) ([][]model.TrashEntry, error) {
	groups := make([][]model.TrashEntry, 0, len(entries))
	if !evidence {
		for _, e := range entries {
			groups = append(groups, []model.TrashEntry{e})
		}
		return groups, nil
	}
	listed := make(map[int64]bool, len(entries))
	for _, e := range entries {
		listed[e.ID] = true
	}
	grouped := map[int64]bool{}
	lead := func(subject model.TrashEntry) error {
		companions, err := s.evidenceOf(ctx, subject)
		if err != nil {
			return err
		}
		group := []model.TrashEntry{subject}
		grouped[subject.ID] = true
		for _, c := range companions {
			if !grouped[c.ID] {
				grouped[c.ID] = true
				group = append(group, c)
			}
		}
		groups = append(groups, group)
		return nil
	}
	for _, e := range entries {
		if grouped[e.ID] {
			continue
		}
		if !isEvidence(e) {
			if err := lead(e); err != nil {
				return nil, err
			}
			continue
		}
		subject, found, err := s.subjectOf(ctx, e)
		switch {
		case err != nil:
			return nil, err
		case !found:
			grouped[e.ID] = true
			groups = append(groups, []model.TrashEntry{e})
		case listed[subject.ID]:
			// Its file comes later in entries and takes it then.
		case pull:
			if err := lead(subject); err != nil {
				return nil, err
			}
		}
	}
	return groups, nil
}

// restoreEvidence brings back, beside the file r just restored, the
// evidence its delete trashed with it, and drops those entries. The
// evidence lands in dst's repository below the folder of the path the
// file landed at, which is the original folder when the file returned to
// its own path. It is asked no permit, gate or authority of its own and
// is not counted: all of that was the file's.
func (s *Service) restoreEvidence(ctx context.Context, dst Destination, r restoration) error {
	companions, err := s.evidenceOf(ctx, r.entry)
	if err != nil {
		return err
	}
	from, to := artapi.EvidenceSubjectFolder(r.entry.Record.Item.FullPath()), artapi.EvidenceSubjectFolder(r.path)
	for _, c := range companions {
		t := item.Target{Repo: dst.Repo, Path: to + strings.TrimPrefix(c.Record.Item.FullPath(), from)}
		if err := s.Items.RestoreEvidence(ctx, t, c.Record, r.path); err != nil {
			return err //nolint:wrapcheck // the item service's typed errors
		}
		if err := s.Store.Trash().Delete(ctx, c.ID); err != nil {
			return fmt.Errorf("trash: drop restored entry %d: %w", c.ID, err)
		}
	}
	return nil
}
