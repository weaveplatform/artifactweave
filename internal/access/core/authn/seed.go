package authn

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Names of the built-in principals Artifactory ships (research 05).
const (
	// AdminUser is the administrator the seed creates, with the password
	// Seed is given.
	AdminUser = accessapi.AdminUser
	// ReadersGroup is the group the seed creates, which every new user
	// joins automatically.
	ReadersGroup = "readers"
	// AnythingPermission grants ReadersGroup read on every repository.
	AnythingPermission = "Anything"
	// AnyRemotePermission covers every remote repository and grants no one
	// anything. Artifactory has shipped it without anonymous since 7.84.3, so
	// a request without credentials reaches remote content only through a
	// permission an administrator writes for anonymous.
	AnyRemotePermission = "Any Remote"
)

// SeedStore is what the seed writes: the users, the group and the
// permissions it creates, the settings that hold the seeded marker, and the
// transaction they are created in. The application passes its composite
// store. Every call joins the transaction ctx carries.
type SeedStore interface {
	tx.Runner
	// Users holds the admin and anonymous users the seed creates.
	Users() port.UserStore
	// Groups holds the readers group the seed creates.
	Groups() port.GroupStore
	// Permissions holds the Anything and Any Remote permissions the seed
	// creates.
	Permissions() port.PermissionStore
	// Settings holds the seeded marker.
	Settings() settings.SettingsStore
}

// seedMarker is the SettingSeeded value.
type seedMarker struct {
	Version int       `json:"version"`
	At      time.Time `json:"at"`
}

// Seeded reports whether the built-in principals have been created.
func Seeded(ctx context.Context, st interface{ Settings() settings.SettingsStore }) (bool, error) {
	var m seedMarker
	err := st.Settings().Get(ctx, settings.SettingSeeded, &m)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: seeded marker: %w", err)
	}
	return true, nil
}

// SeededAt returns when the built-in principals were created, the one time
// kept of the installation's start. A store that was never seeded is a store
// failure and not kernel.ErrNotFound: a caller asks for this while it reads
// something else, whose absence it would take that error for.
func SeededAt(ctx context.Context, st interface{ Settings() settings.SettingsStore }) (time.Time, error) {
	var m seedMarker
	err := st.Settings().Get(ctx, settings.SettingSeeded, &m)
	if errors.Is(err, kernel.ErrNotFound) {
		return time.Time{}, fmt.Errorf("auth: the installation is not seeded: %w", kernel.ErrStore)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("auth: seeded marker: %w", err)
	}
	return m.At, nil
}

// Seed creates, in one transaction, the admin user with adminPassword, the
// anonymous user, the readers group, the Anything and Any Remote
// permissions and the artifactory-build-info and release-bundles
// repositories, then marks the store seeded. It reports whether this call seeded: false when the store
// already was, including when another instance sharing the database won a
// race to seed it first. The repositories belong to the artifacts module,
// so the seed creates them through repos, which must work over st: Create
// gets the transaction's context and joins the transaction as the other
// creates do.
func Seed(
	ctx context.Context,
	st SeedStore,
	repos artifactsapi.Repositories,
	adminPassword string,
	now time.Time,
) (bool, error) {
	if seeded, err := Seeded(ctx, st); err != nil || seeded {
		return false, err
	}
	hash, err := HashPassword(adminPassword)
	if err != nil {
		return false, err
	}
	return SeedHashed(ctx, st, repos, hash, now)
}

// SeedHashed is Seed with the admin password already hashed (HashPassword or
// HashPasswordWith).
func SeedHashed(
	ctx context.Context,
	st SeedStore,
	repos artifactsapi.Repositories,
	adminHash []byte,
	now time.Time,
) (bool, error) {
	if seeded, err := Seeded(ctx, st); err != nil || seeded {
		return false, err
	}
	err := st.Tx(ctx, func(ctx context.Context) error {
		// Checked again inside the transaction for a seed that committed
		// while the hash was computed.
		seeded, err := Seeded(ctx, st)
		if err != nil {
			return err
		}
		if seeded {
			return errAlreadySeeded
		}
		return seed(ctx, st, repos, adminHash, now)
	})
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errAlreadySeeded):
		return false, nil
	case errors.Is(err, kernel.ErrConflict):
		// Two instances seeding one database at once: the loser's creates
		// conflict. It is fine if the winner's marker is now there.
		if seeded, serr := Seeded(ctx, st); serr == nil && seeded {
			return false, nil
		}
	}
	return false, fmt.Errorf("auth: seed: %w", err)
}

var errAlreadySeeded = errors.New("auth: already seeded")

func seed(
	ctx context.Context,
	st SeedStore,
	repos artifactsapi.Repositories,
	adminHash []byte,
	now time.Time,
) error {
	// The seed is a new installation's starting state, not a change to it:
	// it stages no group.changed and no user event (P22 ruling R25). No
	// other writer is quiet.
	ctx = port.QuietLifecycleChanges(ctx)
	if err := st.Groups().Create(ctx, model.Group{
		Name: ReadersGroup, Description: "A group for read-only users",
		AutoJoin: true, Realm: "internal",
	}); err != nil {
		return fmt.Errorf("group %s: %w", ReadersGroup, err)
	}
	for _, u := range []model.User{
		{
			Name: AdminUser, PasswordHash: adminHash, Admin: true, ProfileUpdatable: true,
			Realm: "internal", Status: model.UserEnabled, Created: now, PasswordChanged: now,
		},
		// No password: anonymous never logs in, it is what a request without
		// credentials acts as when anonymous access is on.
		{Name: kernel.AnonymousUser, Realm: "internal", Status: model.UserEnabled, Created: now},
	} {
		if err := st.Users().Create(ctx, u); err != nil {
			return fmt.Errorf("user %s: %w", u.Name, err)
		}
	}
	everything := []string{"**"}
	for _, p := range []model.Permission{
		{
			Name: AnythingPermission,
			Resources: map[accessapi.ResourceType]model.Resource{accessapi.ResourceArtifact: {
				Actions: model.Grants{Groups: map[string]accessapi.Actions{ReadersGroup: accessapi.ActionRead}},
				Targets: map[string]model.Target{accessapi.TargetAny: {Include: everything, Exclude: []string{}}},
			}},
			Created: now, Updated: now,
		},
		{
			Name: AnyRemotePermission,
			Resources: map[accessapi.ResourceType]model.Resource{accessapi.ResourceArtifact: {
				// No grants, as Artifactory ships it since 7.84.3: anonymous
				// here would let anyone fetch through every remote, and fill
				// its cache, once anonymous access is on.
				Actions: model.Grants{},
				Targets: map[string]model.Target{
					accessapi.TargetAnyRemote: {Include: everything, Exclude: []string{}},
				},
			}},
			Created: now, Updated: now,
		},
	} {
		if err := st.Permissions().Create(ctx, p); err != nil {
			return fmt.Errorf("permission %s: %w", p.Name, err)
		}
	}
	// The system repositories, which the repositories API cannot create:
	// build-info's package type is in no allowed list, and the release
	// bundles key is reserved. Signing stores a bundle's artifacts in the
	// latter (decision 0023); its description is [I], as 7.x's is in no
	// source.
	for _, c := range []repo.Config{
		{
			Key: accessapi.BuildInfoRepository, Class: repo.Local, PackageType: repo.BuildInfo,
			Description: "Build Info repository", RepoLayoutRef: repo.LayoutSimple,
		},
		{
			Key: accessapi.ReleaseBundlesRepository, Class: repo.Local, PackageType: repo.ReleaseBundles,
			Description: "Release Bundles repository", RepoLayoutRef: repo.LayoutSimple,
		},
	} {
		if err := repos.Create(artifactsapi.Seeding(ctx), *repo.Defaults(&c)); err != nil {
			return fmt.Errorf("repository %s: %w", c.Key, err)
		}
	}
	if err := st.Settings().
		Put(ctx, settings.SettingSeeded, seedMarker{Version: 1, At: now}); err != nil {
		return fmt.Errorf("seeded marker: %w", err)
	}
	return nil
}
