package item

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// asksProtector reports whether a change to a file of a repository, or of
// a remote's cache when cached, is one the protector is asked about. A
// cache holds no promoted file. A change that arrives from a federation
// member is applied as it is: refusing it would leave the members with
// different content (research 47, "Protection of promoted files").
func (s *Service) asksProtector(ctx context.Context, cached bool) bool {
	return s.Protector != nil && !cached && !artifactevents.IsRemote(ctx)
}

// refused is the refusal e as the item service returns it: a rejection of
// 409 with e's text, whose Cause is e. Every surface already answers a
// format's rejection in its own envelope, so each answers this one too,
// a package manager's route included, and errors.As still finds e.
func refused(e *artapi.ProtectedError) error {
	return &format.RejectionError{Status: http.StatusConflict, Message: e.Error(), Cause: e}
}

// protectedFile returns the refusal of a change to the file at path of
// repository, nil when no live promotion holds it. It reads inside the
// caller's transaction.
func (s *Service) protectedFile(ctx context.Context, repository string, cached bool, path string) (*artapi.ProtectedError, error) {
	if !s.asksProtector(ctx, cached) {
		return nil, nil //nolint:nilnil // no refusal and no fault
	}
	p, found, err := s.Protector.Protected(ctx, repository, path)
	switch {
	case err != nil:
		return nil, fmt.Errorf("item: protection of %s/%s: %w", repository, path, err)
	case !found:
		return nil, nil //nolint:nilnil // as above
	}
	return &artapi.ProtectedError{Protection: p}, nil
}

// holdsFile is protectedFile as a format asks it.
func (s *Service) holdsFile(ctx context.Context, c repo.Config, cached bool, path string) (bool, error) {
	refusal, err := s.protectedFile(ctx, c.Key, cached, path)
	return refusal != nil, err
}

// protectWrite refuses a write over the file at path of t's repository
// that a live promotion holds, whatever the content.
func (s *Service) protectWrite(ctx context.Context, t Target, path string) error {
	refusal, err := s.protectedFile(ctx, t.Repo.Key, t.Cached, path)
	switch {
	case err != nil:
		return err
	case refusal == nil:
		return nil
	}
	refusal.Deploy = true
	return refused(refusal)
}

// protectedBelow is protectedFile for the first protected file at or below
// folder, "" for the repository's root.
func (s *Service) protectedBelow(ctx context.Context, repository string, cached bool, folder string) (*artapi.ProtectedError, error) {
	if !s.asksProtector(ctx, cached) {
		return nil, nil //nolint:nilnil // no refusal and no fault
	}
	p, found, err := s.Protector.ProtectedBelow(ctx, repository, folder)
	switch {
	case err != nil:
		return nil, fmt.Errorf("item: protection below %s/%s: %w", repository, folder, err)
	case !found:
		return nil, nil //nolint:nilnil // as above
	}
	return &artapi.ProtectedError{Protection: p}, nil
}

// protectRemoval refuses a delete of full that would remove a protected
// file: the file itself or one of the sidecars that go with it, or, when
// the delete names a folder, any file at or below it. A folder's refusal
// names the folder before the file, as captured.
func (s *Service) protectRemoval(ctx context.Context, t Target, full string, folder *string, sidecars []model.Item) error {
	if folder != nil {
		refusal, err := s.protectedBelow(ctx, t.Repo.Key, t.Cached, *folder)
		switch {
		case err != nil:
			return err
		case refusal != nil:
			return refused(refusal.Undeploy(t.Repo.Key, *folder))
		}
		return nil
	}
	paths := []string{full}
	for _, sc := range sidecars {
		paths = append(paths, sc.FullPath())
	}
	for _, p := range paths {
		refusal, err := s.protectedFile(ctx, t.Repo.Key, t.Cached, p)
		switch {
		case err != nil:
			return err
		case refusal != nil:
			return refused(refusal)
		}
	}
	return nil
}

// protectSource refuses a move that would take a protected file: one that
// names it or a folder that holds it, or takes a sidecar that is one. A move
// that names the protected file is refused with the sentence alone; every
// other refusal names the transfer first, as captured.
//
// held are the files of an API request that are refused for another reason.
// They are asked about as if they went: JFrog 7.184.0 answers for the
// promoted source before it asks the target's patterns or rights.
//
// The caller's Delete on the promoted file itself comes before its refusal:
// the right on a folder says nothing of the files in it. A file that lacks
// it is passed over, so what answers is what would without the promotion,
// and the next one is asked about. A dry run asks that right here alone.
func (s *Service) protectSource(ctx context.Context, t Transfer, steps, held []step) error {
	if !t.Move || len(steps)+len(held) == 0 {
		return nil
	}
	source := strings.Trim(t.From.Path, "/")
	refusal, err := s.protectedBelow(ctx, t.From.Repo.Key, t.From.Cached, source)
	switch {
	case err != nil:
		return err
	case refusal != nil:
		if err := t.refuseSource(ctx, refusal, source); err != nil {
			return err
		}
	}
	for _, st := range slices.Concat(steps, held) {
		moved := st.src.FullPath()
		inside := source == "" || moved == source || strings.HasPrefix(moved, source+"/")
		// The read above found nothing at or below the source, or only the
		// first of several. A sidecar travels with its file from beside the
		// source, where it did not look.
		if st.src.Folder || inside && refusal == nil {
			continue
		}
		found, err := s.protectedFile(ctx, t.From.Repo.Key, t.From.Cached, moved)
		if err != nil {
			return err
		}
		if found == nil {
			continue
		}
		if err := t.refuseSource(ctx, found, source); err != nil {
			return err
		}
	}
	return nil
}

// refuseSource is the refusal of a move from source that would take a
// protected file, nil when the caller may not delete that file.
func (t Transfer) refuseSource(ctx context.Context, refusal *artapi.ProtectedError, source string) error {
	err := t.From.checkCurrent(ctx, refusal.Path, false, accessapi.ActionDelete)
	switch {
	case errors.Is(err, ErrPermissionDenied):
		return nil
	case err != nil:
		return err
	case refusal.Path == source:
		return refused(refusal)
	}
	return t.refuseProtected(refusal)
}

// protectTarget refuses a copy or move that lands on a protected file,
// identical content included. The target is asked file by file, never as a
// folder, so a transfer into a folder that holds an untouched protected file
// passes, and so does a copy from one.
//
// The caller's right to replace comes first, as on JFrog 7.184.0: a file
// that lacks it is an ordinary refusal, which does not tell the caller of
// the promotion. So of held, as in protectSource, those are left out.
func (s *Service) protectTarget(ctx context.Context, t Transfer, steps, held []step) error {
	for i, st := range slices.Concat(steps, held) {
		if st.src.Folder || st.kept {
			continue
		}
		// Asked also where the plan found nothing: it was made before the
		// transaction, and a promotion may have placed a file there since.
		refusal, err := s.protectedFile(ctx, t.To.Repo.Key, t.To.Cached, st.dst)
		if err != nil {
			return err
		}
		if refusal == nil {
			continue
		}
		if i >= len(steps) && !t.Dry {
			// The plan asked this right before the transaction, which asks
			// it again for the steps alone.
			if err := t.To.checkCurrent(ctx, st.dst, false, accessapi.ActionDelete); err != nil {
				return err
			}
		}
		return t.refuseProtected(refusal)
	}
	return nil
}

// refuseProtected is refusal as a copy or move answers it, naming t first.
func (t Transfer) refuseProtected(refusal *artapi.ProtectedError) error {
	verb := "copy"
	if t.Move {
		verb = "move"
	}
	return refused(refusal.Transfer(verb,
		t.From.Repo.Key+"/"+strings.Trim(t.From.Path, "/"),
		t.To.Repo.Key+"/"+strings.Trim(t.To.Path, "/")))
}
