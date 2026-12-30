package item

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// holdsEvidence reports whether c has an evidence folder, the one read an
// operation on a repository without evidence pays for the evidence it
// might have had to take along. A repository whose folder is not the
// server's is never read.
func (s *Service) holdsEvidence(ctx context.Context, c repo.Config, cached bool) (bool, error) {
	if !ReservesEvidence(c, cached) {
		return false, nil
	}
	it, err := s.Store.Items().Get(ctx, c.Key, cached, artapi.EvidenceFolder)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("item: get %s:%s: %w", c.Key, artapi.EvidenceFolder, err)
	}
	return it.Folder, nil
}

// trashing is the trash entry a removed evidence file gets: the time and
// the caller of its subject's entry, which is what a restore of the
// subject finds it by.
type trashing struct {
	at time.Time
	by string
}

// removeEvidenceOf removes the evidence of each file among subjects, the
// files a delete just removed from t's repository, with the folders that
// held it: into the trash can under keep, or for good and with its
// content's references released when keep is nil.
//
// It runs after the subjects are deleted, not before. A create or a
// revocation holds its subject's row lock until it commits
// (LockEvidenceSubject), so the subject's delete has waited for it, and
// the listing made here sees every evidence file there will ever be: one
// listed earlier would miss a file committed in between, and delete it
// below without a trash entry.
//
// The evidence asks nothing of its own. The right to delete the subject
// covers it, no format hook or worker hears of it, and it is in no count
// the delete reports.
//
// below, when set, is the folder the delete named ("" for the whole
// repository), and the evidence that names a path at or below it goes as
// well, whether or not a file is there (removeEvidenceBelow).
func (s *Service) removeEvidenceOf(
	ctx context.Context, t Target, subjects []model.Item, below *string, keep *trashing, at time.Time,
) error {
	if t.KeepEvidence {
		return nil
	}
	holds, err := s.holdsEvidence(ctx, t.Repo, t.Cached)
	if err != nil || !holds {
		return err
	}
	if err := s.dropEvidenceOf(ctx, t, subjects, keep, at); err != nil || below == nil {
		return err
	}
	return s.removeEvidenceBelow(ctx, t, *below, keep, at)
}

// removeEvidenceBelow removes the evidence in t's repository that names a
// path at or below folder, found by what each evidence file says it is
// about and not by the files a delete removed. An overwrite hides a
// file's evidence and keeps it (decision 62), and a push to a Docker tag
// need not write the paths the image before it had: other layers, or
// manifest.json where list.manifest.json was. Evidence of those files
// names nothing a later delete of the tag would list, and without this
// it would stay for good, about a path that is gone.
//
// A property anybody may set decides nothing here that the delete did not:
// the value names a path below folder, and the folder removed is the
// server's own for that path, which goes with the path whoever named it.
func (s *Service) removeEvidenceBelow(ctx context.Context, t Target, folder string, keep *trashing, at time.Time) error {
	subjects, err := s.Store.Items().PropertyValuesBelow(
		ctx, t.Repo.Key, t.Cached, artapi.EvidenceSubjectProperty, folder)
	if err != nil {
		return fmt.Errorf("item: evidence below %s:%s: %w", t.Repo.Key, folder, err)
	}
	for _, subject := range subjects {
		if err := s.dropEvidence(ctx, t, artapi.EvidenceSubjectFolder(subject), keep, at); err != nil {
			return err
		}
	}
	return nil
}

// removeEvidenceAt removes the evidence about a path of a cache that holds
// no item, and about every path below it, and reports whether there was
// any. A cache evicts a file and keeps its evidence (KeepEvidence), so the
// path of an evicted file is the only name a client has for that
// evidence: a delete of the path that found no item still removes it,
// or nothing ever could. A local repository's delete of a missing path
// stays not found: there a file's evidence goes with the file.
func (s *Service) removeEvidenceAt(ctx context.Context, t Target, full string, at time.Time) (bool, error) {
	if !t.Cached || t.KeepEvidence || full == "" {
		return false, nil
	}
	holds, err := s.holdsEvidence(ctx, t.Repo, t.Cached)
	if err != nil || !holds {
		return false, err
	}
	subjects, err := s.Store.Items().PropertyValuesBelow(
		ctx, t.Repo.Key, t.Cached, artapi.EvidenceSubjectProperty, full)
	if err != nil {
		return false, fmt.Errorf("item: evidence below %s:%s: %w", t.Repo.Key, full, err)
	}
	for _, subject := range subjects {
		if err := s.dropEvidence(ctx, t, artapi.EvidenceSubjectFolder(subject), nil, at); err != nil {
			return false, err
		}
	}
	return len(subjects) > 0, nil
}

// dropEvidenceOf removes the evidence of each file among subjects.
func (s *Service) dropEvidenceOf(
	ctx context.Context, t Target, subjects []model.Item, keep *trashing, at time.Time,
) error {
	for _, subject := range subjects {
		if subject.Folder || InEvidenceFolder(t.Repo, t.Cached, subject) {
			continue
		}
		folder := artapi.EvidenceSubjectFolder(subject.FullPath())
		if err := s.dropEvidence(ctx, t, folder, keep, at); err != nil {
			return err
		}
	}
	return nil
}

// dropEvidence removes the evidence folder at folder of t's repository
// with everything below it, and publishes artapi.EvidenceFileChanged for
// each file that went. Nothing there is not an error.
func (s *Service) dropEvidence(ctx context.Context, t Target, folder string, keep *trashing, at time.Time) error {
	listed, err := s.affected(ctx, t, folder)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	trashed := map[int64]bool{}
	if keep != nil {
		for _, it := range listed {
			if it.Folder {
				// A restore makes the folders its files need.
				continue
			}
			props, err := s.Store.Items().Properties(ctx, it.ID)
			if err != nil {
				return fmt.Errorf("item: properties of %s: %w", it.FullPath(), err)
			}
			if _, err := s.Store.Trash().Add(ctx, model.TrashEntry{
				Record: model.TrashRecord{
					Item: it, Properties: props, PackageType: string(t.Repo.PackageType),
				},
				DeletedAt: keep.at, DeletedBy: keep.by,
			}); err != nil {
				return fmt.Errorf("item: trash %s: %w", it.FullPath(), err)
			}
			trashed[it.ID] = true
		}
	}
	res, err := s.Store.Items().Delete(ctx, t.Repo.Key, t.Cached, folder)
	if err != nil {
		return fmt.Errorf("item: delete %s: %w", folder, err)
	}
	for _, it := range res.Removed {
		if it.Folder {
			continue
		}
		// A trash entry takes over its file's reference. A file with no
		// entry, which only a write that takes no subject lock can have
		// put here since the listing, has nothing to hand its reference to.
		if !trashed[it.ID] && it.Actual.SHA256 != "" {
			if _, err := s.Store.Blobs().Unref(ctx, it.Actual.SHA256, 1); err != nil {
				return fmt.Errorf("item: release blob %s: %w", it.Actual.SHA256, err)
			}
		}
		if err := artifactevents.EmitEvidenceFile(ctx, s.Store, t.Repo.Key, it.FullPath(), at); err != nil {
			return fmt.Errorf("item: stage evidence file event: %w", err)
		}
	}
	return s.feedRemoved(ctx, res.Removed, false)
}

// carryEvidence writes the evidence of the file st transferred beside its
// target: the files below the subject's evidence folder land below the
// folder of the target's path, in the target repository, each with its
// properties as they are but artapi.EvidenceSubjectProperty, which names
// the new path. The verdict and a revocation travel in those properties,
// so nothing is judged again.
//
// With all unset only the evidence of the content transferred goes, which
// is what a copy takes: evidence of content the source no longer holds is
// hidden there and would be hidden at the target. A move takes everything,
// so that it shows again if that content returns at the new path.
//
// A file already at a target path with the same content is left as it is:
// an attachment is shared by the documents that name it, and a document
// copied twice is one document. Any other item there fails the transfer.
// The target format, the transfer gate and the caller's permissions are
// not asked: each was asked about the subject.
func (s *Service) carryEvidence(ctx context.Context, t Transfer, st step, all bool, now time.Time) error {
	sha := st.src.Actual.SHA256
	if all {
		sha = ""
	}
	return s.carryEvidenceOf(ctx, t, st.src.FullPath(), st.dst, sha, now)
}

// carryEvidenceOf is carryEvidence by path: the evidence about subject in
// t's source lands as evidence about target in t's target, all of it or,
// with sha, only that of the content with that SHA-256.
func (s *Service) carryEvidenceOf(ctx context.Context, t Transfer, subject, target, sha string, now time.Time) error {
	from, to := artapi.EvidenceSubjectFolder(subject), artapi.EvidenceSubjectFolder(target)
	if sha != "" {
		from, to = from+"/"+sha, to+"/"+sha
	}
	listed, err := s.affected(ctx, t.From, from)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, it := range listed {
		if it.Folder {
			continue
		}
		props, err := s.Store.Items().Properties(ctx, it.ID)
		if err != nil {
			return fmt.Errorf("item: properties of %s: %w", it.FullPath(), err)
		}
		rec := model.TrashRecord{Item: it, Properties: props}
		dst := Target{Repo: t.To.Repo, Path: to + strings.TrimPrefix(it.FullPath(), from)}
		written, err := s.writeEvidence(ctx, dst, rec, target, now)
		if err != nil {
			return err
		}
		if !written {
			continue
		}
		// The copy shares the content: one more reference, no new blob.
		if err := s.reference(ctx, it.Actual, it.Size, now); err != nil {
			return err
		}
	}
	return nil
}

// RestoreEvidence recreates a trashed evidence file at t.Path, beside the
// subject a restore just brought back to the path subject, inside that
// restore's transaction. The file returns as it was trashed, with
// artapi.EvidenceSubjectProperty naming subject, and takes over the
// reference its trash entry held; when the path already holds the same
// content the file there is kept and the entry's reference is released.
// It asks no gate, format or worker and adds no restore property: the
// file is the server's, and the restore of its subject was asked all of
// it.
func (s *Service) RestoreEvidence(ctx context.Context, t Target, rec model.TrashRecord, subject string) error {
	written, err := s.writeEvidence(ctx, t, rec, subject, s.now())
	if err != nil || written || rec.Item.Actual.SHA256 == "" {
		return err
	}
	if _, err := s.Store.Blobs().Unref(ctx, rec.Item.Actual.SHA256, 1); err != nil {
		return fmt.Errorf("item: release blob %s: %w", rec.Item.Actual.SHA256, err)
	}
	return nil
}

// writeEvidence creates the evidence file rec describes at t.Path, about
// the file at subject, and reports it to the item feed and on
// artapi.EvidenceFileChanged. It takes no content reference: the caller
// knows whether one is owed. written is false when the path already holds
// a file of the same content, which is kept untouched; anything else in
// the way is ErrConflict.
func (s *Service) writeEvidence(
	ctx context.Context, t Target, rec model.TrashRecord, subject string, now time.Time,
) (written bool, err error) {
	full, err := evidencePath(t.Repo, t.Path, false)
	if err != nil {
		return false, err
	}
	items := s.Store.Items()
	existing, err := items.Get(ctx, t.Repo.Key, false, full)
	switch {
	case err == nil && !existing.Folder && existing.Actual.SHA256 == rec.Item.Actual.SHA256:
		return false, nil
	case err == nil:
		return false, fmt.Errorf("%w: %s:%s is in the way of an evidence file", ErrConflict, t.Repo.Key, full)
	case !errors.Is(err, kernel.ErrNotFound):
		return false, fmt.Errorf("item: get %s: %w", full, err)
	}
	if err := s.ensureFolders(ctx, Target{Repo: t.Repo}, path.Dir(full), rec.Item.CreatedBy, now); err != nil {
		return false, err
	}
	it := rec.Item
	it.ID, it.RepoKey, it.Cached, it.Path, it.Name = 0, t.Repo.Key, false, "", full
	stored, err := items.Create(ctx, it)
	if err != nil {
		return false, fmt.Errorf("item: put %s: %w", full, err)
	}
	props := maps.Clone(rec.Properties)
	if _, names := props[artapi.EvidenceSubjectProperty]; names {
		props[artapi.EvidenceSubjectProperty] = []string{subject}
	}
	if len(props) > 0 {
		if err := items.SetProperties(ctx, stored.ID, props, now); err != nil {
			return false, fmt.Errorf("item: properties of %s: %w", full, err)
		}
	}
	if err := artifactevents.EmitEvidenceFile(ctx, s.Store, t.Repo.Key, full, now); err != nil {
		return false, fmt.Errorf("item: stage evidence file event: %w", err)
	}
	return true, s.feed(ctx, stored, artapi.ItemCreate)
}

// EvidenceFileInfo returns the evidence file at p of c with its digest,
// size and properties (artapi.EvidenceFiles.File). A path that cannot be
// an evidence file's in c is as missing as a file that is gone.
func (s *Service) EvidenceFileInfo(ctx context.Context, c repo.Config, p string) (artapi.EvidenceFile, error) {
	full, err := evidencePath(c, p, false)
	if err != nil {
		return artapi.EvidenceFile{}, fmt.Errorf("%w: %w", kernel.ErrNotFound, err)
	}
	it, err := s.evidenceFile(ctx, c, full)
	if err != nil {
		return artapi.EvidenceFile{}, err
	}
	props, err := s.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return artapi.EvidenceFile{}, fmt.Errorf("item: properties of %s:%s: %w", c.Key, full, err)
	}
	return artapi.EvidenceFile{
		Repository: c.Key, Path: full, SHA256: it.Actual.SHA256, Size: it.Size,
		Properties: props, CreatedBy: it.CreatedBy,
	}, nil
}

// carriesEvidence reports whether st transferred a file evidence can be
// about: not a folder, and not a file of the evidence folder itself, which
// only a federated member's change can name as a source.
func carriesEvidence(t Transfer, st step) bool {
	return !st.src.Folder && !InEvidenceFolder(t.From.Repo, t.From.Cached, st.src)
}

// afterRemoval is what follows a delete's store call, in its transaction:
// the event of each file that went, the report to the federated members,
// and the evidence of what went, a sidecar's too, since a chart's
// provenance file can be a subject in its own right. trash says the delete
// kept trash entries, which the evidence then gets under the same time and
// caller.
func (s *Service) afterRemoval(
	ctx context.Context, t Target, removed []model.Item, below *string, trash bool, by string, now time.Time,
) error {
	for _, it := range removed {
		if it.Folder {
			continue
		}
		if err := s.emitArtifact(ctx, artapi.ArtifactDeleted, it, nil, by, now); err != nil {
			return err
		}
	}
	if err := s.feedRemoved(ctx, removed, t.KeepEvidence); err != nil {
		return err
	}
	var keep *trashing
	if trash {
		keep = &trashing{at: now, by: by}
	}
	return s.removeEvidenceOf(ctx, t, removed, below, keep, now)
}

// carryMovedEvidence takes the evidence of each file a move transferred to
// its new path, and reports whether the source has an evidence folder at all.
//
// It runs after every source file is deleted, as a delete does it and for
// its reason (removeEvidenceOf): each delete has waited for a create that
// held its subject, so the folder and the listings read here hold every
// evidence file the sources will ever have. A folder read before the
// deletes would miss the first evidence of the repository, committed in
// between, and leave it at a path that is gone.
//
// The source keeps its own until dropMovedEvidence. The members of a
// federated repository are sent the new evidence, then the removal of the
// moved files, then the removal of the old evidence: a member that lost
// the old before it had the new would have no verdict to give the new and
// would decide it again (P23 ruling R17).
func (s *Service) carryMovedEvidence(ctx context.Context, t Transfer, steps []step, now time.Time) (holds bool, err error) {
	holds, err = s.holdsEvidence(ctx, t.From.Repo, t.From.Cached)
	if err != nil || !holds {
		return false, err
	}
	for _, st := range steps {
		if !carriesEvidence(t, st) {
			continue
		}
		// With KeepEvidence the source keeps its own, for the content that
		// may return to its path, and what moved takes a copy.
		if err := s.carryEvidence(ctx, t, st, !t.From.KeepEvidence, now); err != nil {
			return false, err
		}
	}
	return true, nil
}

// dropMovedEvidence removes from the source the evidence of each file a
// move transferred, which carryMovedEvidence wrote beside the file's new
// path. With KeepEvidence the source keeps it.
func (s *Service) dropMovedEvidence(ctx context.Context, t Transfer, steps []step, now time.Time) error {
	if t.From.KeepEvidence {
		return nil
	}
	source := Target{Repo: t.From.Repo, Cached: t.From.Cached}
	for _, st := range steps {
		if !carriesEvidence(t, st) {
			continue
		}
		if err := s.dropEvidence(ctx, source, artapi.EvidenceSubjectFolder(st.src.FullPath()), nil, now); err != nil {
			return err
		}
	}
	return nil
}

// folderNamed returns full when a delete or a move of it names a folder,
// the repository's root included: removed is what the path held, the item
// at full first. Evidence about paths below a folder goes with the folder
// (removeEvidenceBelow); a file takes its own alone.
func folderNamed(full string, removed []model.Item) *string {
	if full != "" && (len(removed) == 0 || !removed[0].Folder) {
		return nil
	}
	return &full
}

// moveEvidenceBelow takes, after a move of a folder, the evidence that
// names a path below the folder and that no moved file took with it:
// evidence of files an overwrite elsewhere left behind
// (removeEvidenceBelow). It lands as evidence about the same path below
// the folder's target.
//
// It acts only when the whole folder went. Items that failed to move stay
// with their folder, and what names a path there stays with them; a move
// that translates between layouts plans no folder and a move of a whole
// repository none either, so neither has one place for such a path to go,
// and both leave it at the source.
func (s *Service) moveEvidenceBelow(ctx context.Context, t Transfer, steps []step, now time.Time) error {
	from := strings.Trim(t.From.Path, "/")
	if t.From.KeepEvidence || len(steps) == 0 || from == "" {
		return nil
	}
	root := steps[0]
	if !root.src.Folder || root.src.FullPath() != from {
		return nil
	}
	_, err := s.Store.Items().Get(ctx, t.From.Repo.Key, t.From.Cached, from)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("item: get %s: %w", from, err)
	}
	subjects, err := s.Store.Items().PropertyValuesBelow(
		ctx, t.From.Repo.Key, t.From.Cached, artapi.EvidenceSubjectProperty, from)
	if err != nil {
		return fmt.Errorf("item: evidence below %s:%s: %w", t.From.Repo.Key, from, err)
	}
	source := Target{Repo: t.From.Repo, Cached: t.From.Cached}
	for _, subject := range subjects {
		if err := s.carryEvidenceOf(ctx, t, subject, root.dst+strings.TrimPrefix(subject, from), "", now); err != nil {
			return err
		}
		if err := s.dropEvidence(ctx, source, artapi.EvidenceSubjectFolder(subject), nil, now); err != nil {
			return err
		}
	}
	return nil
}

// ShareEvidence copies the evidence of each file below the folder from of
// c to the file at the same place below the folder to, when that file has
// the same content, in ctx's transaction or one of its own. It is for two
// folders that hold one image: Docker's Tag Retention keeps a tag's
// previous manifest in a digest folder that a push by digest had already
// made, so no move carries the tag's evidence there. Evidence already at
// the target is kept, and the source keeps its own.
func (s *Service) ShareEvidence(ctx context.Context, c repo.Config, from, to string) error {
	from, to = strings.Trim(from, "/"), strings.Trim(to, "/")
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		holds, err := s.holdsEvidence(ctx, c, false)
		if err != nil || !holds {
			return err
		}
		source := Target{Repo: c, Path: from}
		listed, err := s.affected(ctx, source, from)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		for _, it := range listed {
			if it.Folder {
				continue
			}
			target := to + strings.TrimPrefix(it.FullPath(), from)
			twin, err := s.Store.Items().Get(ctx, c.Key, false, target)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				continue
			case err != nil:
				return fmt.Errorf("item: get %s: %w", target, err)
			case twin.Folder || twin.Actual.SHA256 != it.Actual.SHA256:
				continue
			}
			t := Transfer{From: source, To: Target{Repo: c}}
			if err := s.carryEvidenceOf(ctx, t, it.FullPath(), target, it.Actual.SHA256, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}
