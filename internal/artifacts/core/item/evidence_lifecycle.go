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
func (s *Service) removeEvidenceOf(
	ctx context.Context, t Target, subjects []model.Item, keep *trashing, at time.Time,
) error {
	holds, err := s.holdsEvidence(ctx, t.Repo, t.Cached)
	if err != nil || !holds {
		return err
	}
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
	return s.feedRemoved(ctx, res.Removed)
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
	from, to := artapi.EvidenceSubjectFolder(st.src.FullPath()), artapi.EvidenceSubjectFolder(st.dst)
	if !all {
		from, to = from+"/"+st.src.Actual.SHA256, to+"/"+st.src.Actual.SHA256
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
		target := Target{Repo: t.To.Repo, Path: to + strings.TrimPrefix(it.FullPath(), from)}
		written, err := s.writeEvidence(ctx, target, rec, st.dst, now)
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
func (s *Service) afterRemoval(ctx context.Context, t Target, removed []model.Item, trash bool, by string, now time.Time) error {
	for _, it := range removed {
		if it.Folder {
			continue
		}
		if err := s.emitArtifact(ctx, artapi.ArtifactDeleted, it, nil, by, now); err != nil {
			return err
		}
	}
	if err := s.feedRemoved(ctx, removed); err != nil {
		return err
	}
	var keep *trashing
	if trash {
		keep = &trashing{at: now, by: by}
	}
	return s.removeEvidenceOf(ctx, t, removed, keep, now)
}
