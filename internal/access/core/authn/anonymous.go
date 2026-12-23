package authn

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// AnonymousAccessStore is what SetAnonymousAccess writes: the setting, under
// the project guard, in one unit of work. The application's composite store
// satisfies it.
type AnonymousAccessStore interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
	Projects() port.ProjectStore
	Settings() settings.SettingsStore
}

// SetAnonymousAccess writes the security.anonymous_access setting that
// AnonymousAllowed reads. The guard and the write share one transaction, so
// an evaluation in progress never reads half of a change. Errors are the
// store's, unwrapped.
func SetAnonymousAccess(ctx context.Context, st AnonymousAccessStore, on bool) error {
	//nolint:wrapcheck // the store's errors are the contract's
	return st.Tx(ctx, func(ctx context.Context) error {
		if err := st.Projects().Guard(ctx); err != nil {
			return err //nolint:wrapcheck // preserve the shared guard failure
		}
		return st.Settings().Put(ctx, settings.SettingAnonymousAccess, on)
	})
}
