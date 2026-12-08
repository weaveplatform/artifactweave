package artifacts

import (
	"context"
	"fmt"
	"strings"
)

// propertyReader is PropertyReader over the store: a local item's
// properties, read without a caller, for the workers module's
// after-actions (HOOK-04).
type propertyReader struct {
	store Store
}

// Properties returns the properties of the item at path in repoKey's own
// content (never a remote's cache); kernel.ErrNotFound when it is gone.
func (r propertyReader) Properties(ctx context.Context, repoKey, path string) (map[string][]string, error) {
	it, err := r.store.Items().Get(ctx, repoKey, false, strings.Trim(path, "/"))
	if err != nil {
		return nil, fmt.Errorf("item %s/%s: %w", repoKey, path, err)
	}
	props, err := r.store.Items().Properties(ctx, it.ID)
	if err != nil {
		return nil, fmt.Errorf("properties of %s/%s: %w", repoKey, path, err)
	}
	return props, nil
}
