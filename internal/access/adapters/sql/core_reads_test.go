package sql_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/saml"
	"github.com/weaveplatform/artifactweave/internal/access/core/stages"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/mail"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// coreStore is the access store with the platform's settings documents beside
// it, which access's settings services keep their state in.
type coreStore struct {
	*accsql.Store
	platform *platsql.Store
}

func (s *coreStore) Configs() configdoc.ConfigStore   { return s.platform.Configs() }
func (s *coreStore) Settings() settings.SettingsStore { return s.platform.Settings() }

func openCoreStore(s *dialect.Store) *coreStore {
	return &coreStore{Store: accsql.New(s), platform: platsql.New(s)}
}

var coreModules = []dialect.Module{platsql.Module, accsql.Module}

// sameRevision draws the same revision for every write, so that a write rolled
// back and the same write committed leave equal settings.
type sameRevision struct{}

func (sameRevision) Read(p []byte) (int, error) { return copy(p, bytes.Repeat([]byte{7}, len(p))), nil }

// TestAccCoreReadsBesideTheWriter: what access's services read outside a
// caller's transaction, each sign-in provider's settings first, needs no
// writer and is one state (issue 2913).
func TestAccCoreReadsBesideTheWriter(t *testing.T) {
	type (
		read   = func(context.Context) (any, error)
		change = func(context.Context) error
	)
	now := func() time.Time { return storekit.At(1) }
	on := true
	sqltest.RunReads(t, coreModules, openCoreStore, []sqltest.Read[*coreStore]{
		{Name: "crowd Snapshot", Prepare: func(_ *testing.T, s *coreStore) (read, change) {
			svc := crowd.Service{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard, Now: now, Random: sameRevision{}}
			return func(ctx context.Context) (any, error) { return svc.Snapshot(ctx) },
				func(ctx context.Context) error {
					interval := int64(17)
					_, err := svc.Put(ctx, accessapi.CrowdChange{SessionValidationInterval: &interval})
					return err
				}
		}},
		{Name: "httpsso Snapshot", Prepare: func(_ *testing.T, s *coreStore) (read, change) {
			svc := httpsso.Service{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard, Now: now, Random: sameRevision{}}
			return func(ctx context.Context) (any, error) { return svc.Snapshot(ctx) },
				func(ctx context.Context) error {
					_, err := svc.Put(ctx, accessapi.HTTPSSOChange{SyncLDAPGroups: &on})
					return err
				}
		}},
		{Name: "ldap Snapshot", Prepare: func(t *testing.T, s *coreStore) (read, change) {
			svc := ldap.Service{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard, Now: now, Random: sameRevision{}}
			create := func(ctx context.Context, key string) error {
				url, pattern := "ldap://ldap.example.com/dc=example,dc=com", "uid={0},ou=people"
				_, err := svc.Create(ctx, accessapi.LDAPChange{Key: key, URL: &url, UserDNPattern: &pattern})
				return err
			}
			storekit.Must(t, create(t.Context(), "first"))
			return func(ctx context.Context) (any, error) { return svc.Snapshot(ctx) },
				func(ctx context.Context) error { return create(ctx, "second") }
		}},
		{Name: "oauth Snapshot", Prepare: func(_ *testing.T, s *coreStore) (read, change) {
			svc := oauth.Service{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard, Now: now, Random: sameRevision{}}
			return func(ctx context.Context) (any, error) { return svc.Snapshot(ctx) },
				func(ctx context.Context) error {
					_, err := svc.Apply(ctx, accessapi.OAuthChange{PersistUsers: &on})
					return err
				}
		}},
		{Name: "saml Snapshot", Prepare: func(_ *testing.T, s *coreStore) (read, change) {
			svc := saml.Service{Configs: s.Configs(), Tx: s, Guard: s.Projects().Guard, Now: now, Random: sameRevision{}}
			return func(ctx context.Context) (any, error) { return svc.Snapshot(ctx) },
				func(ctx context.Context) error { return svc.SetGeneral(ctx, true) }
		}},
		{Name: "MFA StatusOf", Prepare: func(t *testing.T, s *coreStore) (read, change) {
			storekit.Must(t, s.Users().Create(t.Context(), model.User{Name: "ana", Status: model.UserEnabled}))
			svc := &federated.MFA{Store: s, Enabled: true}
			return func(ctx context.Context) (any, error) { return svc.StatusOf(ctx, "ana") },
				func(ctx context.Context) error {
					return s.MFA().Put(ctx, model.MFAEnrolment{
						User: "ana", Secret: []byte("fixture-secret"), Confirmed: true, Created: storekit.At(1),
					})
				}
		}},
		{Name: "RepositoryShare", Prepare: func(t *testing.T, s *coreStore) (read, change) {
			share := func(ctx context.Context, mode string) error {
				return s.Projects().PutAssignment(ctx, model.RepositoryAssignment{
					RepoKey: "libs", ProjectKey: "alpha", SharedWith: []string{"beta"}, ShareMode: mode, Updated: storekit.At(1),
				})
			}
			for _, key := range []string{"alpha", "beta"} {
				storekit.Must(t, s.Projects().Create(t.Context(), model.Project{Key: key}))
			}
			storekit.Must(t, share(t.Context(), "READ_ONLY_PROXIED"))
			return func(ctx context.Context) (any, error) {
					got, err := project.RepositoryShare(ctx, s, "libs", "beta")
					// A revision is drawn anew by each write.
					got.Revision = ""
					return got, err
				},
				func(ctx context.Context) error { return share(ctx, "READ_WRITE_PROXIED") }
		}},
		{Name: "stage Lifecycle", Prepare: func(t *testing.T, s *coreStore) (read, change) {
			storekit.Must(t, s.Projects().Create(t.Context(), model.Project{Key: "alpha"}))
			// The built-in stages date from the seed, which needs repositories
			// that this store does not hold.
			storekit.Must(t, s.Settings().Put(t.Context(), settings.SettingSeeded, map[string]any{"version": 1, "at": storekit.At(1)}))
			svc := stages.Service{Store: s}
			return func(ctx context.Context) (any, error) { return svc.Lifecycle(ctx, "alpha") },
				func(ctx context.Context) error { return s.Projects().PutLifecycle(ctx, "alpha", []string{}) }
		}},
	})
}

// TestAccWarningDeliveryBesideTheWriter: a project's storage warning is read
// and sent, its recheck before the message included, beside a transaction that
// holds the writer. The delivery refuses a caller's transaction, so RunReads
// cannot call it.
func TestAccWarningDeliveryBesideTheWriter(t *testing.T) {
	s, ctx := sqltest.OpenImpatient(t, coreModules, openCoreStore), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	queue := s.platform.WorkQueue()
	storekit.Must(t, s.Projects().Create(ctx, model.Project{Key: "alpha", StorageQuotaBytes: 100, QuotaEmail: true}))
	storekit.Must(t, s.Users().Create(ctx, model.User{Name: "owner", Email: "owner@example.invalid", Status: model.UserEnabled}))
	storekit.Must(t, s.Projects().PutMember(ctx, model.ProjectMember{
		ProjectKey: "alpha", Type: model.PrincipalUser, Name: "owner", Roles: []string{"Project Admin"},
	}))
	var key string
	service := project.Service{
		Store: s, StorageBytes: func(context.Context, string) (int64, error) { return 70, nil },
		StorageWarning: func(ctx context.Context, w model.ProjectStorageWarning) error {
			key = w.ProjectKey + "/" + string(w.Incarnation) + "/" + w.WarningKey
			return project.EnqueueStorageWarning(ctx, queue, w, now)
		},
	}
	storekit.Must(t, service.ChangeStorage(ctx, "alpha", 5, nil))
	item, leased, err := queue.LeaseKey(ctx, project.StorageWarningKind, key, work.WorkLease{Holder: "worker", Now: now, Until: now.Add(time.Minute)})
	storekit.Must(t, err)
	if !leased {
		t.Fatal("the warning was not queued")
	}
	sent := 0
	delivery := project.WarningDelivery{
		Store: s, Queue: queue, Mail: sqlWarningMail{}, Now: func() time.Time { return now },
		Sender: sqlWarningSender(func(ctx context.Context, _ mail.Server, _ mail.Message, before func(context.Context) error) error {
			sent++
			return before(ctx)
		}),
	}
	storekit.Must(t, s.Tx(ctx, func(context.Context) error {
		// ctx carries no transaction, so the delivery takes connections of its
		// own while this transaction holds the writer.
		return delivery.Handle(ctx, item)
	}))
	if sent != 1 {
		t.Fatalf("%d messages were sent, want 1", sent)
	}
}
