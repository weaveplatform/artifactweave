package configuration

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/configuration/core/system"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// The clone hooks stay exported here because app, which may import a module
// root but not its core, calls them when an instance is cloned. Which
// scalars a clone rewrites, and how, is core/system's.

// StoredBaseURLs binds system.StoredBaseURLs for `artifactweave instance
// clone`, which requires --base-url before it changes anything.
func StoredBaseURLs(ctx context.Context, configs configdoc.ConfigStore) ([]string, error) {
	return system.StoredBaseURLs(ctx, configs) //nolint:wrapcheck // the core rule's errors already name the clone
}

// PrepareClone binds system.PrepareClone as the configuration module's
// clone hook, in the transaction ctx carries.
func PrepareClone(ctx context.Context, configs configdoc.ConfigStore, cdnHosts []string, c instance.Clone, r *instance.CloneReport) error {
	return system.PrepareClone(ctx, configs, cdnHosts, c, r) //nolint:wrapcheck // the core rule's errors already name the clone
}
