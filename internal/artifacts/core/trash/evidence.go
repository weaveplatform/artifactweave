package trash

import (
	"context"
	"fmt"
	"path"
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
	// A folder's strays land as evidence about the same path below the
	// place the folder returned to.
	for _, st := range r.strays {
		subject := r.path + strings.TrimPrefix(st.subject, r.entry.Record.Item.FullPath())
		from, to := artapi.EvidenceSubjectFolder(st.subject), artapi.EvidenceSubjectFolder(subject)
		t := item.Target{Repo: dst.Repo, Path: to + strings.TrimPrefix(st.entry.Record.Item.FullPath(), from)}
		if err := s.Items.RestoreEvidence(ctx, t, st.entry.Record, subject); err != nil {
			return err //nolint:wrapcheck // the item service's typed errors
		}
		if err := s.Store.Trash().Delete(ctx, st.entry.ID); err != nil {
			return fmt.Errorf("trash: drop restored entry %d: %w", st.entry.ID, err)
		}
	}
	return nil
}

// stray is a trashed evidence file whose subject no delete trashed with
// it: the delete of a folder takes the evidence that names a path below
// it whether or not a file is there (item.Target.KeepEvidence tells why
// one may not be). subject is the path it is about.
type stray struct {
	entry   model.TrashEntry
	subject string
}

// evidenceBelow returns the trashed evidence files of repoKey that are
// about a path at or below prefix, each with that path. As in subjectOf,
// the path is the one the file's own property names and must hash to the
// folder the file lies in.
//
// It reads every trashed evidence file of the repository: an entry's
// properties are not indexed, and its own path holds only a digest of the
// path it is about.
func (s *Service) evidenceBelow(ctx context.Context, repoKey, prefix string) ([]stray, error) {
	var out []stray
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := s.Store.Trash().List(ctx, repoKey, artapi.EvidenceFolder, page)
		if err != nil {
			return nil, fmt.Errorf("trash: list %s/%s: %w", repoKey, artapi.EvidenceFolder, err)
		}
		for _, e := range batch {
			it := e.Record.Item
			named := e.Record.Properties[artapi.EvidenceSubjectProperty]
			if it.Folder || len(named) != 1 ||
				!strings.HasPrefix(it.FullPath(), artapi.EvidenceSubjectFolder(named[0])+"/") {
				continue
			}
			if prefix == "" || named[0] == prefix || strings.HasPrefix(named[0], prefix+"/") {
				out = append(out, stray{e, named[0]})
			}
		}
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// withStrays gives each restored folder among selected the stray evidence
// its delete trashed: evidence about a path below the folder that has no
// trashed file of that delete to return with. A stray joins the deepest
// selected folder at or above the path it is about, and only when one
// delete trashed both, so of two deletes of a folder a restore returns
// the evidence of the one whose folder it restores, and a path gets the
// strays of one delete at most. Evidence about a path in the repository's
// root has no folder entry to join and stays in the trash can.
func (s *Service) withStrays(ctx context.Context, repoKey, from string, selected []restoration) error {
	folders, files := map[string]int{}, map[string]model.TrashEntry{}
	for i, r := range selected {
		if r.entry.Record.Item.Folder {
			folders[r.entry.Record.Item.FullPath()] = i
		} else {
			files[r.entry.Record.Item.FullPath()] = r.entry
		}
	}
	if len(folders) == 0 {
		return nil
	}
	found, err := s.evidenceBelow(ctx, repoKey, from)
	if err != nil {
		return err
	}
	for _, st := range found {
		if file, ok := files[st.subject]; ok && sameDelete(file, st.entry) {
			continue
		}
		at, ok := -1, false
		for p := st.subject; p != "." && p != "/" && p != ""; p = path.Dir(p) {
			if at, ok = folders[p]; ok {
				break
			}
		}
		if !ok || !sameDelete(selected[at].entry, st.entry) {
			continue
		}
		// A file of the same delete that the restore did not select, a
		// newer entry of its path having been, keeps its evidence.
		if _, kept, err := s.subjectOf(ctx, st.entry); err != nil || kept {
			if err != nil {
				return err
			}
			continue
		}
		selected[at].strays = append(selected[at].strays, st)
	}
	return nil
}
