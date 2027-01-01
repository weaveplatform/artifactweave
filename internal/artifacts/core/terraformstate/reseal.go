package terraformstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
)

// ResealReport is what Reseal did.
type ResealReport struct {
	// Resealed counts the states sealed anew under the active key version.
	Resealed int
	// Unreadable lists the states sealed under an older version that did
	// not open, by repository and path. They were lost before the
	// rotation: retiring the old version loses nothing more.
	Unreadable []string
}

// Reseal seals every state of every terraformbackend repository that is
// sealed under an older key version anew under the active one, so the
// older master key can be retired (decision 0041, "encryptStates"), as
// `artifactweave keys rotate` does for the sealed columns. Each state's
// item keeps its path, times and properties; only its content, its
// checksums and its size change, and the index follows.
func (s *Service) Reseal(ctx context.Context) (ResealReport, error) {
	var rep ResealReport
	if s.Keys == nil {
		return rep, ErrNoKeyring
	}
	repos, err := s.store().Repos().List(ctx, port.RepoFilter{Class: repo.Local})
	if err != nil {
		return rep, fmt.Errorf("terraformstate: repositories: %w", err)
	}
	for _, c := range repos {
		if !tfbe.Serves(c.PackageType) {
			continue
		}
		var unreadable []string
		err := settle(func() (bool, error) {
			hits, err := s.listed(ctx, c)
			if err != nil {
				return false, err
			}
			moved := false
			unreadable = nil
			for _, h := range hits {
				f, ok := tfbe.FileOf(h.Item)
				if !ok {
					continue
				}
				did, err := s.reseal(ctx, c, f.Workspace, h.Item)
				switch {
				case errors.Is(err, errUnreadable):
					unreadable = append(unreadable, c.Key+"/"+h.Item.FullPath())
				case err != nil:
					return false, err
				case did == replaced:
					rep.Resealed++
				}
				moved = moved || did != untouched
			}
			return moved, nil
		})
		rep.Unreadable = append(rep.Unreadable, unreadable...)
		if err != nil {
			return rep, fmt.Errorf("terraformstate: reseal the states of %s: %w", c.Key, err)
		}
	}
	return rep, nil
}

// errUnreadable is a state that is sealed under an older version and does
// not open.
var errUnreadable = errors.New("terraformstate: the state does not open")

// reseal seals it, a state of workspace ws, anew when an older version
// sealed it, and reports what it did.
func (s *Service) reseal(
	ctx context.Context,
	c repo.Config,
	ws string,
	it model.Item,
) (replacement, error) {
	stored, err := tfbe.ReadStored(ctx, s.Items.Blobs, it.Actual.SHA256)
	if err != nil {
		return untouched, err //nolint:wrapcheck // the format names it
	}
	if v, err := crypt.Version(stored); err != nil || v == s.Keys.Active() {
		// Plain, or sealed under the active version already.
		return untouched, nil
	}
	plain, err := tfbe.Open(s.Keys, c.Key, ws, stored)
	if err != nil {
		return untouched, fmt.Errorf("%w: %w", errUnreadable, err)
	}
	sealed, err := tfbe.Seal(s.Keys, c.Key, ws, plain)
	if err != nil {
		return untouched, err //nolint:wrapcheck // the format names it
	}
	return s.replace(ctx, c, ws, it, sealed, nil)
}

// replacement is what became of one state a run looked at.
type replacement int

const (
	// untouched: it has the form wanted, or the change is not wanted.
	untouched replacement = iota
	// replaced: its content is stored anew.
	replaced
	// overtaken: it was written or deleted since it was listed, and what it
	// held may be stored under another name now.
	overtaken
)

// replace stores content as the content of it, a state of workspace ws,
// keeping its path, times and properties, and lets the index follow. It
// does nothing when the item was overtaken, or when still, given, says
// inside the transaction that the change is no longer wanted.
func (s *Service) replace(
	ctx context.Context,
	c repo.Config,
	ws string,
	it model.Item,
	content []byte,
	still func(context.Context) (bool, error),
) (replacement, error) {
	meta := tfbe.MetaOf(s.Keys, c.Key, ws, content)
	info, err := s.Items.Upload(ctx, item.Deploy{
		Target: target(c, it.FullPath()), Body: bytes.NewReader(content),
	})
	if err != nil {
		return untouched, fmt.Errorf("terraformstate: store %s: %w", it.FullPath(), err)
	}
	actual := kernel.Checksums{
		SHA256: info.Digests.SHA256, SHA512: info.Digests.SHA512,
		SHA1: info.Digests.SHA1, MD5: info.Digests.MD5,
	}
	var did replacement
	err = s.store().Tx(ctx, func(ctx context.Context) error {
		did = untouched
		if still != nil {
			if ok, err := still(ctx); err != nil || !ok {
				return err
			}
		}
		items := s.store().Items()
		cur, err := items.Get(ctx, c.Key, false, it.FullPath())
		if errors.Is(err, kernel.ErrNotFound) ||
			err == nil && cur.Actual.SHA256 != it.Actual.SHA256 {
			did = overtaken
			return nil
		}
		if err != nil {
			return fmt.Errorf("terraformstate: get %s: %w", it.FullPath(), err)
		}
		if _, err := s.store().Blobs().Ref(ctx, blob.Blob{
			Checksums: actual, Size: info.Size, Created: s.now(),
		}, 1); err != nil {
			return fmt.Errorf("terraformstate: reference %s: %w", it.FullPath(), err)
		}
		// The server wrote the state, so its checksums are its own, as they
		// were (item.Deploy.Trusted).
		cur.Actual, cur.Original, cur.Size = actual, actual, info.Size
		if cur, err = items.Put(ctx, cur); err != nil {
			return fmt.Errorf("terraformstate: put %s: %w", it.FullPath(), err)
		}
		if _, err := s.store().Blobs().Unref(ctx, it.Actual.SHA256, 1); err != nil {
			return fmt.Errorf("terraformstate: release %s: %w", it.FullPath(), err)
		}
		env := s.Items.Env()
		env.Inspection = &meta
		h := tfbe.Handler{Settings: tfbe.Settings{Keys: s.Keys}}
		if err := h.Deployed(ctx, env, c, cur); err != nil {
			return err //nolint:wrapcheck // the format's own error
		}
		did = replaced
		return nil
	})
	if err != nil {
		return untouched, err //nolint:wrapcheck // the transaction returns ours
	}
	return did, nil
}
