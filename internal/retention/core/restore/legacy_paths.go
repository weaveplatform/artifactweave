package restore

import (
	"fmt"
	"strings"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// LegacySources validates explicit item paths using the legacy addNamespace
// convention. The namespace is part of the source identity, never its warm path.
func LegacySources(namespace string, items []string, addNamespace bool) ([]artapi.ArchiveRestorePath, error) {
	if len(items) == 0 || len(items) > model.MaxRestoreItems {
		return nil, fmt.Errorf("restore requires between 1 and %d item paths: %w", model.MaxRestoreItems, model.ErrInvalidRestore)
	}
	out := make([]artapi.ArchiveRestorePath, 0, len(items))
	seen := make(map[artapi.ArchiveRestorePath]struct{}, len(items))
	for _, input := range items {
		value := input
		if !addNamespace {
			ns, rest, _ := strings.Cut(value, "/")
			if ns != namespace {
				return nil, fmt.Errorf("restore path must use the local archive namespace: %w", model.ErrInvalidRestore)
			}
			value = rest
		}
		key, full, ok := strings.Cut(value, "/")
		if !ok || key == "" || full == "" || strings.HasSuffix(full, "/") || strings.HasPrefix(full, "/") || strings.ContainsAny(key, "\\:") {
			return nil, fmt.Errorf("restore requires explicit artifact paths; folders are unsupported: %w", model.ErrInvalidRestore)
		}
		if _, _, _, err := kernel.SplitItemPath(key); err != nil || strings.TrimSpace(key) != key {
			return nil, fmt.Errorf("invalid archive repository key: %w", model.ErrInvalidRestore)
		}
		if _, _, _, err := kernel.SplitItemPath(full); err != nil {
			return nil, fmt.Errorf("invalid restored artifact path: %w", model.ErrInvalidRestore)
		}
		source := artapi.ArchiveRestorePath{Namespace: namespace, Repository: key, Path: full}
		if _, ok := seen[source]; !ok {
			seen[source] = struct{}{}
			out = append(out, source)
		}
	}
	return out, nil
}
