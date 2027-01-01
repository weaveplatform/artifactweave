package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/configuration"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/descriptor"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/releases"
)

// ApplyDescriptor runs `artifactweave config apply`: it applies the
// descriptor in file to the store the configuration names, as `migrate` and
// `keys rotate` work on the store directly, and writes what changed to w.
// With dryRun it checks the whole descriptor against the current state and
// writes nothing.
//
// It works on the store rather than calling a running server so that it
// needs no admin credentials in the CI job, only the configuration the
// server itself uses, and so that it can prepare a store before the first
// start. It runs the same code as PATCH /api/system/configuration.
func ApplyDescriptor(
	ctx context.Context,
	cfg config.Config,
	file string,
	dryRun bool,
	w io.Writer,
) error {
	// The master key seals the secrets a descriptor may carry (a remote
	// repository's or a proxy's password).
	if err := cfg.RequireMasterKey(); err != nil {
		return fmt.Errorf("config apply: %w", err)
	}
	// Parse reads no store and no key, so a broken descriptor is reported
	// ahead of a keyring or database error.
	p, err := readDescriptor(descriptor.NewAPI(descriptor.Deps{}).Descriptor, file)
	if err != nil {
		return fmt.Errorf("config apply: %w", err)
	}
	keys, err := Keyring(cfg)
	if err != nil {
		return fmt.Errorf("config apply: %w", err)
	}
	st, err := OpenStore(ctx, cfg, appsql.Options{Keyring: keys})
	if err != nil {
		return fmt.Errorf("config apply: %w", err)
	}
	defer func() { _ = st.Close() }()
	res, err := configurationOver(st, cfg.Configuration(), cfg.Access(), httpSSOTrusted(cfg)).Descriptor.Apply(ctx, p, time.Now(), dryRun)
	if err != nil {
		return fmt.Errorf("config apply: %w", err)
	}
	_, _ = io.WriteString(w, res.String())
	return nil
}

// configurationOver binds the configuration API over st alone, with the
// artifacts and access contracts it applies through: config apply never
// builds the modules, and the bootstrap descriptor is applied before
// OpenRuntime builds them. Every contract is bound over st, the store whose
// unit of work Apply writes in, so the anonymous access setting and the
// repositories are written in Apply's transaction.
//
// installation is cfg.Configuration(), the Settings the configuration
// module is bound with: without its CDN hosts the urlBase check that PATCH
// and PUT baseUrl apply would pass a CDN host here and store it (#1902).
// The binding differs from the module's only in what Apply never reads: no
// Authenticator or Authorizer, which only the export and the logger
// administration recheck, and no loggers.
//
// native is the access settings' native_login part, which SAML's provider
// source reads; trusted counts http_sso.trusted_proxies, which enabling
// HTTP SSO needs. No trusted-proxy middleware exists here to invalidate: a
// running server reads the settings again within httpsso.DefaultSettingsTTL.
func configurationOver(st *appsql.Store, installation configapi.Settings, native accessapi.Settings, trusted func() int) configapi.API {
	// The LDAP bindings count the same external providers the runtime's
	// authenticator does (externalSources), so a descriptor that disables
	// the last connection keeps the internal password switch off while one
	// is enabled. Only Enabled is asked here, so the publisher has no
	// authenticator.
	external := configurationExternal(st, native, trusted)
	repositories := repos.NewRepositories(st, access.KeysOf(st), access.ProjectsOf(st),
		configuration.RepositoryLifecycle(st), federation.MembershipLifecycle(st, installation.BaseURL, st.Repos().Get),
		releases.RepositoryLifecycleOver(st, st.Repos(), artifacts.BundleItemsOver(st, &item.Service{Store: st})))
	if installation.EdgeRole {
		repositories = repos.OnEdge(repositories)
	}
	return descriptor.NewAPI(descriptor.Deps{
		Tx:              st,
		Repositories:    repositories,
		Layouts:         layout.Checker{},
		Configs:         st.Configs(),
		AnonymousAccess: access.AnonymousAccessOf(st),
		LDAP:            access.LDAPSettingsOf(st, external),
		LDAPGroups:      access.LDAPGroupSettingsOf(st, external),
		Crowd:           access.CrowdSettingsOf(st),
		SAML:            access.SAMLSettingsOf(st),
		OAuth:           access.OAuthSettingsOf(st, native.SignInAvailable()),
		HTTPSSO:         access.HTTPSSOSettingsOf(st, trusted, nil),
		Security:        access.SecurityPoliciesOf(st),
		StoragePolicies: artifacts.StoragePoliciesOf(st),
		Projects:        access.ProjectsOf(st),
		Capacity:        st.StorageCapacity(),
		Settings:        installation,
	})
}

func readDescriptor(d configapi.Descriptor, file string) (configapi.Plan, error) {
	doc, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read descriptor: %w", err)
	}
	p, err := d.Parse(doc, os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// bootstrapMarker is the SettingBootstrapDescriptor value: which file was
// applied, for an operator wondering why a later edit to it changed nothing.
type bootstrapMarker struct {
	File   string    `json:"file"`
	SHA256 string    `json:"sha256"`
	At     time.Time `json:"at"`
}

// applyBootstrap applies bootstrap.descriptor once, after the principals are
// seeded; the marker is written in the same transaction. Later starts leave
// the configuration to `config apply` and the API, so a stale bootstrap file
// cannot undo what was changed since. A descriptor that cannot be applied
// stops the start, because the server would otherwise run without the
// configuration the operator asked for.
func applyBootstrap(
	ctx context.Context,
	cfg config.Config,
	st *appsql.Store,
	log *slog.Logger,
) error {
	file := cfg.Bootstrap.Descriptor
	if file == "" {
		return nil
	}
	var m bootstrapMarker
	switch err := st.Settings().Get(ctx, settings.SettingBootstrapDescriptor, &m); {
	case err == nil:
		return nil
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("bootstrap descriptor: %w", err)
	}
	doc, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("bootstrap descriptor: %w", err)
	}
	conf := configurationOver(st, cfg.Configuration(), cfg.Access(), httpSSOTrusted(cfg))
	p, err := conf.Descriptor.Parse(doc, os.LookupEnv)
	if err != nil {
		return fmt.Errorf("bootstrap descriptor %s: %w", file, err)
	}
	sum := sha256.Sum256(doc)
	now := time.Now()
	var res configapi.Result
	// Apply joins this transaction rather than opening its own, so the
	// marker is written only with the whole descriptor.
	err = st.Tx(ctx, func(ctx context.Context) error {
		var err error
		if res, err = conf.Descriptor.Apply(ctx, p, now, false); err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		return st.Settings().
			Put(ctx, settings.SettingBootstrapDescriptor, bootstrapMarker{ //nolint:wrapcheck // as above
				File: file, SHA256: hex.EncodeToString(sum[:]), At: now,
			})
	})
	if err != nil {
		return fmt.Errorf("bootstrap descriptor %s: %w", file, err)
	}
	log.Info("applied the bootstrap descriptor", "file", file,
		"created", len(res.Created), "updated", len(res.Updated), "deleted", len(res.Deleted))
	return nil
}
