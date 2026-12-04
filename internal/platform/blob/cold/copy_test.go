package cold_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

func TestAccCopyVerified(t *testing.T) {
	for _, name := range []string{"fresh", "deduplicated", "corrupt-after-commit", "corrupt-existing", "source-absent"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			src := newStore(t)
			var dst blob.Store = newStore(t)
			data := []byte("archive bytes")
			info := blobtest.Put(ctx, t, src, data)
			sha := info.Digests.SHA256
			var want error
			switch name {
			case "deduplicated", "corrupt-existing":
				blobtest.Put(ctx, t, dst, data)
				if err := src.Delete(ctx, sha); err != nil {
					t.Fatal(err)
				}
			case "source-absent":
				if err := src.Delete(ctx, sha); err != nil {
					t.Fatal(err)
				}
				want = blob.ErrNotFound
			}
			if name == "corrupt-existing" || name == "corrupt-after-commit" {
				dst = corruptStore{Store: dst, content: bytes.Repeat([]byte("x"), len(data))}
				want = blob.ErrDigestMismatch
			}
			if err := cold.CopyVerified(ctx, dst, src, sha, info.Size); !errors.Is(err, want) {
				t.Fatalf("copy = %v, want %v", err, want)
			}
			if want == nil {
				r, _, err := dst.Open(ctx, sha)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = r.Close() }()
				got, err := io.ReadAll(r)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("cold bytes = %q, %v", got, err)
				}
			}
		})
	}
}

func newStore(t *testing.T) *fs.Store {
	t.Helper()
	s, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type corruptStore struct {
	blob.Store
	content []byte
}

func (s corruptStore) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	r, info, err := s.Store.Open(ctx, sha)
	if err != nil {
		return nil, blob.Info{}, fmt.Errorf("open underlying store: %w", err)
	}
	if err := r.Close(); err != nil {
		return nil, blob.Info{}, fmt.Errorf("close underlying blob: %w", err)
	}
	return readSeekCloser{bytes.NewReader(s.content)}, info, nil
}

type readSeekCloser struct{ *bytes.Reader }

func (readSeekCloser) Close() error { return nil }
