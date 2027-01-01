package item

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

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

// protectTransfer refuses a transfer that would take or replace a
// protected file: a move whose source is one or holds one, or takes a
// sidecar that is one, and a copy or move that lands on one, identical
// content included. The target is asked
// file by file, never as a folder, so a transfer into a folder that holds
// an untouched protected file passes, and so does a copy from one. A move
// that names the protected file is refused with the sentence alone; every
// other refusal names the transfer first, as captured.
//
// held are the files of an API request that are refused for another reason.
// They are asked about as if they went, so the answer is the same 409
// whatever else refuses the file; JFrog's order of the two is not captured
// [I].
func (s *Service) protectTransfer(ctx context.Context, t Transfer, steps, held []step) error {
	if len(steps)+len(held) == 0 {
		return nil
	}
	steps = slices.Concat(steps, held)
	verb := "copy"
	if t.Move {
		verb = "move"
	}
	source, target := strings.Trim(t.From.Path, "/"), strings.Trim(t.To.Path, "/")
	from, to := t.From.Repo.Key+"/"+source, t.To.Repo.Key+"/"+target
	if t.Move {
		refusal, err := s.protectedBelow(ctx, t.From.Repo.Key, t.From.Cached, source)
		switch {
		case err != nil:
			return err
		case refusal != nil && refusal.Path == source:
			return refused(refusal)
		case refusal != nil:
			return refused(refusal.Transfer(verb, from, to))
		}
	}
	for _, st := range steps {
		// A sidecar travels with its file from beside the source, where
		// the read above did not look.
		moved := st.src.FullPath()
		if t.Move && !st.src.Folder && moved != source && !strings.HasPrefix(moved, source+"/") {
			refusal, err := s.protectedFile(ctx, t.From.Repo.Key, t.From.Cached, moved)
			switch {
			case err != nil:
				return err
			case refusal != nil:
				return refused(refusal.Transfer(verb, from, to))
			}
		}
		if st.src.Folder {
			continue
		}
		// Asked also where the plan found nothing: it was made before the
		// transaction, and a promotion may have placed a file there since.
		refusal, err := s.protectedFile(ctx, t.To.Repo.Key, t.To.Cached, st.dst)
		switch {
		case err != nil:
			return err
		case refusal != nil:
			return refused(refusal.Transfer(verb, from, to))
		}
	}
	return nil
}
