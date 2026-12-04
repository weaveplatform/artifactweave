package cold

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// CopyVerified ensures dst holds the expected bytes. Reusing a content address
// still requires checking its bytes: a deduplicated commit or a successful Stat
// only establishes that an object exists at that address.
func CopyVerified(ctx context.Context, dst, src blob.Store, digest string, size int64) error {
	if err := blob.ValidateSHA256(digest); err != nil {
		return fmt.Errorf("cold copy: %w", err)
	}
	if err := verifyObject(ctx, dst, digest, size); !errors.Is(err, blob.ErrNotFound) {
		return err
	}
	if err := copyObject(ctx, dst, src, digest, size); err != nil {
		return err
	}
	return verifyObject(ctx, dst, digest, size)
}

func copyObject(ctx context.Context, dst, src blob.Store, digest string, size int64) error {
	content, _, err := src.Open(ctx, digest)
	if err != nil {
		return fmt.Errorf("open source blob %s: %w", digest, err)
	}
	defer func() { _ = content.Close() }()
	u, err := dst.BeginUpload(ctx, blob.WithExpectedSHA256(digest))
	if err != nil {
		return fmt.Errorf("begin cold upload %s: %w", digest, err)
	}
	if err := uploadObject(ctx, u, content, digest, size); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// Commit may have ended the session on a checksum mismatch.
		return errors.Join(err, u.Abort(cleanup))
	}
	return nil
}

func uploadObject(ctx context.Context, u blob.Upload, content io.Reader, digest string, size int64) error {
	n, err := u.Append(ctx, content)
	if err != nil {
		return fmt.Errorf("stage cold blob %s: %w", digest, err)
	}
	if n != size {
		return fmt.Errorf("stage cold blob %s: got %d bytes, expected %d: %w", digest, n, size, blob.ErrDigestMismatch)
	}
	if _, err := u.Commit(ctx, blob.Digests{SHA256: digest}); err != nil {
		return fmt.Errorf("commit cold blob %s: %w", digest, err)
	}
	return nil
}

func verifyObject(ctx context.Context, dst blob.Store, digest string, size int64) error {
	content, _, err := dst.Open(ctx, digest)
	if err != nil {
		return fmt.Errorf("open cold blob %s: %w", digest, err)
	}
	defer func() { _ = content.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, content)
	if err != nil {
		return fmt.Errorf("read cold blob %s: %w", digest, err)
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return fmt.Errorf("verify cold blob %s: got %d bytes, expected %d: %w", digest, n, size, blob.ErrDigestMismatch)
	}
	return nil
}
