package lifecycle

import (
	"context"
	"errors"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Protector answers the artifacts module's question whether a file is one
// a promotion holds (artifactsapi.ItemProtector; research 47, "Protection
// of promoted files"). A file is protected while a STARTED or COMPLETED
// promotion lists its path with a row that no move took and no later
// promotion replaced, and the file still has the SHA-256 the row names.
// The last part is why a row whose file is gone, or was replaced by a
// change that passes protection (a federation member's), refuses nothing.
//
// It reads through the transaction in ctx and nothing else, so the
// module's own removals pass by dropping or marking their rows first.
type Protector struct {
	Store port.Store
	Items artifactsapi.BundleItems
}

// Protected names the newest promotion that holds the file at path of
// repository.
func (p Protector) Protected(ctx context.Context, repository, path string) (artifactsapi.Protection, bool, error) {
	rows, err := p.Store.Promotions().At(ctx, repository, path)
	if err != nil {
		return artifactsapi.Protection{}, false, fmt.Errorf("promotions at %s/%s: %w", repository, path, err)
	}
	// The file is read only once a row could protect it: most paths have
	// none.
	sha, read := "", false
	for _, r := range rows {
		if !r.Promotion.Status.Live() || !r.File.Holds() {
			continue
		}
		if !read {
			sha, err = p.Items.SHA256(ctx, repository, path)
			switch {
			case errors.Is(err, kernel.ErrNotFound):
				return artifactsapi.Protection{}, false, nil
			case err != nil:
				return artifactsapi.Protection{}, false, fmt.Errorf("read %s/%s: %w", repository, path, err)
			}
			read = true
		}
		if r.File.SHA256 == sha {
			return artifactsapi.Protection{
				Repository: repository, Path: path,
				BundleName: r.Promotion.Key.Name, BundleVersion: r.Promotion.Key.Version,
			}, true, nil
		}
	}
	return artifactsapi.Protection{}, false, nil
}

// ProtectedBelow names the first protected file at or below folder of
// repository, in the order of the paths. The store gives the rows that can
// protect, path by path; one whose file is not the content it names is
// passed over.
func (p Protector) ProtectedBelow(ctx context.Context, repository, folder string) (artifactsapi.Protection, bool, error) {
	for after := ""; ; {
		_, file, found, err := p.Store.Promotions().ProtectingBelow(ctx, repository, folder, after)
		switch {
		case err != nil:
			return artifactsapi.Protection{}, false, fmt.Errorf("promotions below %s/%s: %w", repository, folder, err)
		case !found:
			return artifactsapi.Protection{}, false, nil
		}
		protection, ok, err := p.Protected(ctx, repository, file.Path)
		if err != nil || ok {
			return protection, ok, err
		}
		after = file.Path
	}
}
