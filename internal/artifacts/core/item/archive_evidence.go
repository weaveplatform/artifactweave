package item

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// archiveCompanions lists the evidence of the files an archive unit holds:
// every file below each one's evidence folder, evidence of content the
// file no longer has included, since an archived file can show none of it
// and a restore brings that content's history back with the file.
//
// The files are already locked (archiveItem). A create or a revocation
// holds its subject's row lock until it commits, so this listing sees the
// evidence there will be when the unit is published; what a second read
// in the publication transaction finds different fails the unit
// (sameArchiveFiles).
func (m archiveMover) archiveCompanions(ctx context.Context, repository string, files []model.Item) ([]model.Item, error) {
	// One read for a repository that never held evidence.
	root, err := m.store.Items().Get(ctx, repository, false, artapi.EvidenceFolder)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && !root.Folder {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read archive repository's evidence folder: %w", err)
	}
	var out []model.Item
	for _, file := range files {
		listed, err := m.items.affected(ctx, Target{Repo: repo.Config{Key: repository}}, artapi.EvidenceSubjectFolder(file.FullPath()))
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list archive evidence of %s: %w", file.FullPath(), err)
		}
		for _, it := range listed {
			if !it.Folder {
				out = append(out, it)
			}
		}
	}
	return out, nil
}

// companionRecords are the archive records of a unit's evidence. Each has
// the execution and the times of the unit's own records, which is how a
// restore finds it and why one expiry sweep removes both, and no package
// type, name or version: the version's lookups, searches and membership
// never see it.
func (m archiveMover) companionRecords(
	ctx context.Context, evidence []model.Item, subject model.ArchivedItem,
) ([]model.ArchivedItem, error) {
	records := make([]model.ArchivedItem, 0, len(evidence))
	items := m.store.Items()
	for _, it := range evidence {
		props, err := items.Properties(ctx, it.ID)
		if err != nil {
			return nil, fmt.Errorf("archive properties of %s: %w", it.FullPath(), err)
		}
		records = append(records, model.ArchivedItem{
			Namespace: subject.Namespace, Item: it, Properties: props,
			PolicyKey: subject.PolicyKey, ExecutionID: subject.ExecutionID,
			ArchivedAt: subject.ArchivedAt, ExpiresAt: subject.ExpiresAt,
			ColdBlobSHA256: it.Actual.SHA256, Project: subject.Project,
		})
	}
	return records, nil
}

// removeArchivedEvidence removes a unit's evidence from the hot
// repository once its records are stored, one file at a time as the
// unit's own files go, so each removal is checked to have taken that file
// and no other, and then the folders that held nothing else. A trash
// entry gets the time and the user of the subject's, which is what a
// trash restore of the subject finds it by. No format hook hears of it
// and no package version counts it; its event is the evidence file's
// (removeArchivedFile, through EmitArtifact).
func (m archiveMover) removeArchivedEvidence(
	ctx context.Context, cfg repo.Config, companions []model.ArchivedItem, by string, at time.Time, trash bool,
) error {
	var folders []string
	for _, record := range companions {
		if err := m.removeArchivedFile(ctx, cfg, record, by, at, trash); err != nil {
			return err
		}
		// .evidence/<hash of the subject's path>: the first two segments.
		parts := strings.SplitN(record.Item.FullPath(), "/", 3)
		if folder := path.Join(parts[:min(2, len(parts))]...); !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}
	for _, folder := range folders {
		if err := m.pruneEvidenceFolder(ctx, cfg, folder); err != nil {
			return err
		}
	}
	return nil
}

// pruneEvidenceFolder deletes folder when no file is left below it. A
// file there is one a write that takes no subject lock put in since the
// unit was read: it stays, with its folder.
func (m archiveMover) pruneEvidenceFolder(ctx context.Context, cfg repo.Config, folder string) error {
	listed, err := m.items.affected(ctx, Target{Repo: cfg}, folder)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list archived evidence folder %s: %w", folder, err)
	}
	if slices.ContainsFunc(listed, func(it model.Item) bool { return !it.Folder }) {
		return nil
	}
	if _, err := m.store.Items().Delete(ctx, cfg.Key, false, folder); err != nil {
		return fmt.Errorf("remove archived evidence folder %s: %w", folder, err)
	}
	return nil
}

// isArchivedEvidence reports whether record is of a file below the
// evidence folder: a companion, which no search, listing, preview or
// restore selection names.
func isArchivedEvidence(record model.ArchivedItem) bool {
	return artapi.IsEvidencePath(record.Item.FullPath())
}

// restoreCompanion is one archived evidence file a restore brings back
// with its subject: its record, where it lands and the path of the file
// it is then about.
type restoreCompanion struct {
	record  model.ArchivedItem
	path    string
	subject string
	blob    restoreBlob
}

// restoreCompanions finds the archived evidence of records: for each, the
// records of the same namespace, repository and execution below the
// evidence folder of its original path. Each lands below the folder of
// the path its subject is restored to. A record archived before evidence
// was archived has none.
func (m archiveRestorer) restoreCompanions(
	ctx context.Context, records []model.ArchivedItem, prefix string,
) ([]restoreCompanion, error) {
	archived := m.store.ArchivedItems()
	var out []restoreCompanion
	for _, record := range records {
		if isArchivedEvidence(record) {
			continue
		}
		from := artapi.EvidenceSubjectFolder(record.Item.FullPath())
		subject := path.Join(prefix, record.Item.FullPath())
		to := artapi.EvidenceSubjectFolder(subject)
		filter := port.ArchivedFilter{RepoKey: record.Item.RepoKey, ExecutionID: record.ExecutionID, Below: from}
		page := kernel.Page{Limit: kernel.MaxLimit}
		for {
			batch, next, err := archived.Items(ctx, filter, page)
			if err != nil {
				return nil, fmt.Errorf("read archived evidence of %s: %w", record.Item.FullPath(), err)
			}
			for _, companion := range batch {
				if companion.Namespace != record.Namespace || companion.Item.Folder {
					continue
				}
				out = append(out, restoreCompanion{
					record: companion, subject: subject,
					path: to + strings.TrimPrefix(companion.Item.FullPath(), from),
				})
			}
			if next == "" {
				break
			}
			page.After = next
		}
	}
	return out, nil
}

// sameRestoreCompanions reports whether the publication transaction found
// the evidence the unit staged.
func sameRestoreCompanions(staged, current []restoreCompanion) bool {
	return slices.EqualFunc(staged, current, func(a, b restoreCompanion) bool {
		return a.record.ID == b.record.ID && a.path == b.path && a.record.ColdBlobSHA256 == b.record.ColdBlobSHA256 &&
			a.record.Item.Size == b.record.Item.Size
	})
}

// stageRestoreEvidence verifies each companion's content in the hot store,
// as stageRestoreUnit does a unit's files, without asking the format: an
// evidence file is the server's own.
func (m archiveRestorer) stageRestoreEvidence(ctx context.Context, evidence []restoreCompanion) ([]restoreCompanion, error) {
	verified := make(map[string]restoreBlob)
	for i, companion := range evidence {
		sha := companion.record.ColdBlobSHA256
		state, ok := verified[sha]
		if !ok {
			var err error
			if state, err = m.stageRestoreContent(ctx, companion.record); err != nil {
				return nil, err
			}
			verified[sha] = state
		}
		if state.size != companion.record.Item.Size {
			return nil, fmt.Errorf("archive restore file %d has inconsistent size: %w", companion.record.ID, kernel.ErrStore)
		}
		evidence[i].blob = state
	}
	return evidence, nil
}

// writeRestoredEvidence recreates each companion beside its restored
// subject and returns those it wrote, which each owe a hot reference. A
// path that already holds the same content keeps its file; any other item
// there fails the unit, which is the path check a companion needs of its
// own, since the unit's check refuses every occupied path and asked about
// the subjects' alone. The file comes back with the properties it was
// archived with, the path of its subject rewritten, and is published as
// an evidence file and fed to the federated members as its subject is. No
// format hook, package index, worker or count hears of it.
func (m archiveRestorer) writeRestoredEvidence(
	ctx context.Context, cfg repo.Config, evidence []restoreCompanion, at time.Time,
) ([]restoreCompanion, error) {
	written := make([]restoreCompanion, 0, len(evidence))
	for _, companion := range evidence {
		rec := model.TrashRecord{Item: companion.record.Item, Properties: companion.record.Properties}
		ok, err := m.items.writeEvidence(ctx, Target{Repo: cfg, Path: companion.path}, rec, companion.subject, at)
		if errors.Is(err, ErrConflict) {
			// As an occupied path of the unit's own files answers, so a
			// restore job records the unit's destination as changed.
			return nil, fmt.Errorf("restore archived evidence %s: %w: %w", companion.path, err, kernel.ErrConflict)
		}
		if err != nil {
			return nil, fmt.Errorf("restore archived evidence %s: %w", companion.path, err)
		}
		if ok {
			written = append(written, companion)
		}
	}
	return written, nil
}
