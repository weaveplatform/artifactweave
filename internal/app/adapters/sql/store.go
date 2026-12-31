package sql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	accsql "github.com/weaveplatform/artifactweave/internal/access/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/access/core/identitysync"
	"github.com/weaveplatform/artifactweave/internal/access/core/lifecycle"
	accmodel "github.com/weaveplatform/artifactweave/internal/access/core/model"
	accport "github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	artsql "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/sql"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/quota"
	evsql "github.com/weaveplatform/artifactweave/internal/evidence/adapters/sql"
	evport "github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	fedsql "github.com/weaveplatform/artifactweave/internal/federation/adapters/sql"
	fedport "github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	ntfsql "github.com/weaveplatform/artifactweave/internal/notifications/adapters/sql"
	ntfport "github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	platsql "github.com/weaveplatform/artifactweave/internal/platform/store/sql"
	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	relsql "github.com/weaveplatform/artifactweave/internal/releases/adapters/sql"
	relport "github.com/weaveplatform/artifactweave/internal/releases/core/port"
	retsql "github.com/weaveplatform/artifactweave/internal/retention/adapters/sql"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
	wrksql "github.com/weaveplatform/artifactweave/internal/workers/adapters/sql"
	wrkport "github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Store is the composite SQL store over database/sql for one Dialect. The
// embedded dialect store holds the pool, the dialect and the keyring and runs
// the unit of work; Store adds an accessor for each store of the platform and
// the modules. The platform's and the modules' stores are fields over the same
// dialect store rather than embedded, so none of their methods is promoted
// onto Store, where it could shadow an accessor without a compile error.
type Store struct {
	*dialect.Store
	platform      *platsql.Store
	artifacts     *artsql.Store
	access        *accsql.Store
	notifications *ntfsql.Store
	retention     *retsql.Store
	federation    *fedsql.Store
	releases      *relsql.Store
	workers       *wrksql.Store
	evidence      *evsql.Store
	capacity      configapi.StorageCapacity
	feed          itemFeed
	identity      identityFeed
}

// Options configures Open.
type Options struct {
	// SkipMigrate opens without applying migrations.
	SkipMigrate bool
	// Keyring seals secret columns. Without one they are stored in plain
	// text. Enabling a keyring later requires Reseal to convert existing values.
	Keyring *crypt.Keyring
	// Capacity is the volume an enabled quotaConfig measures; nil means none
	// can be measured, as for object storage, and the descriptor then
	// refuses to enable the quota.
	Capacity configapi.StorageCapacity
}

// Open pings db and wraps it. Unless o.SkipMigrate, it first applies the
// pending migrations of every module's stream and then runs each module's
// AfterMigrate hook, in the canonical module order of Modules. It closes db
// on failure. Each backend opens its pool and calls it.
func Open(ctx context.Context, db *sql.DB, d dialect.Dialect, o Options) (*Store, error) {
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect: %w", err)
	}
	mods := Modules()
	if !o.SkipMigrate {
		if _, err := dialect.Migrate(ctx, db, d, mods, ""); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	s := NewWithCapacity(db, d, o.Keyring, o.Capacity)
	if !o.SkipMigrate {
		for _, m := range mods {
			if m.AfterMigrate == nil {
				continue
			}
			if err := m.AfterMigrate(ctx, s.Store); err != nil {
				_ = db.Close()
				return nil, err //nolint:wrapcheck // the module's store names the operation
			}
		}
	}
	return s, nil
}

// New wraps an open, migrated pool. It registers the artifacts module's
// layout watch with the platform's config store: a layout document that is
// created, changed or deleted fences the remote repositories that use it,
// in the same transaction (decision 0007).
// Project storage accounting surrounds every root transaction on this shared
// backend; actual artifact changes and durable warnings settle before fences.
func New(db *sql.DB, d dialect.Dialect, keys *crypt.Keyring) *Store {
	return NewWithCapacity(db, d, keys, nil)
}

// NewWithCapacity is New with the volume the global storage quota measures.
func NewWithCapacity(db *sql.DB, d dialect.Dialect, keys *crypt.Keyring, capacity configapi.StorageCapacity) *Store {
	s := &Store{capacity: capacity}
	accounting := &project.StorageAccounting{
		Service: project.Service{
			Store: s,
			StorageBytes: func(ctx context.Context, key string) (int64, error) {
				usage, ok := s.artifacts.Repos().(artapi.StorageUsage)
				if !ok {
					return 0, fmt.Errorf("project storage totals unavailable: %w", kernel.ErrStore)
				}
				return usage.ProjectStorageBytes(ctx, key) //nolint:wrapcheck // the scalar reader names its operation
			},
			StorageWarning: func(ctx context.Context, warning accmodel.ProjectStorageWarning) error {
				return project.EnqueueStorageWarning(ctx, s.WorkQueue(), warning, time.Now()) //nolint:wrapcheck // the handoff names its operation
			},
		},
		Repository: func(ctx context.Context, key string) (artapi.ProjectRepository, error) {
			return s.Repos().ProjectRepository(ctx, key) //nolint:wrapcheck // the repository projection names its operation
		},
		Admission: func(ctx context.Context, delta int64) error {
			return s.StorageQuota().Admit(ctx, delta) //nolint:wrapcheck // the admission's refusals are API errors
		},
	}
	s.Store = dialect.NewWithMiddleware(db, d, keys, rootMiddleware(accounting, s))
	s.artifacts = artsql.NewWithStorageWatch(s.Store, accounting)
	s.platform = platsql.New(s.Store, s.artifacts.LayoutWatch())
	s.access = accsql.NewWithStorageWatch(s.Store, accounting.Policy)
	s.notifications = ntfsql.New(s.Store)
	s.retention = retsql.New(s.Store)
	s.federation = fedsql.New(s.Store)
	s.releases = relsql.New(s.Store)
	s.workers = wrksql.New(s.Store)
	s.evidence = evsql.New(s.Store)
	return s
}

// rootMiddleware surrounds every root transaction with project storage
// accounting and, inside it, the identity publisher, so the publisher's
// reads and the feed's appends happen while accounting's guard is held and
// before accounting settles. Innermost is the lifecycle stager, bound to
// every root transaction, feed or no feed: a user write that reached a
// store outside it would commit a deactivation or a deletion with no event
// (research 45, "Events and federation").
func rootMiddleware(accounting *project.StorageAccounting, s *Store) platformtx.Middleware {
	publisher := identitysync.Publisher{Store: s, Feed: s.IdentityFeed}
	stager := lifecycle.Stager{Store: s}
	return func(ctx context.Context, next func(context.Context) error) error {
		return accounting.Middleware(ctx, func(ctx context.Context) error {
			return publisher.Middleware(ctx, func(ctx context.Context) error {
				return stager.Middleware(ctx, next)
			})
		})
	}
}

// Origins is the access module's store of applied identity entities' origins.
func (s *Store) Origins() accport.OriginStore { return s.access.Origins() }

// ExternalMemberships is the access module's store of the memberships
// external providers' sign-ins added.
func (s *Store) ExternalMemberships() accport.ExternalMembershipStore {
	return s.access.ExternalMemberships()
}

// ExternalSubjects is the access module's store of external providers'
// stable subjects for stored users.
func (s *Store) ExternalSubjects() accport.ExternalSubjectStore { return s.access.ExternalSubjects() }

// MFA is the access module's store of users' TOTP enrolments.
func (s *Store) MFA() accport.MFAStore { return s.access.MFA() }

// StorageCapacity is the measured volume the store was opened with, or nil.
func (s *Store) StorageCapacity() configapi.StorageCapacity { return s.capacity }

// StorageQuota is the global storage quota's admission over this store,
// joining the caller's transaction.
func (s *Store) StorageQuota() quota.Admission {
	return quota.Admission{Configs: s.Configs(), Settings: s.Settings(), Queue: s.WorkQueue(), Capacity: s.capacity}
}

// Settings is the platform's settings store.
func (s *Store) Settings() settings.SettingsStore { return s.platform.Settings() }

// Leases is the platform's lease store.
func (s *Store) Leases() work.LeaseStore { return s.platform.Leases() }

// WorkQueue is the platform's work queue.
func (s *Store) WorkQueue() work.WorkQueue { return s.platform.WorkQueue() }

// Configs is the platform's config document store, which fences layouts as New
// registered.
func (s *Store) Configs() configdoc.ConfigStore { return s.platform.Configs() }

// Instance is the platform's instance store.
func (s *Store) Instance() instance.InstanceStore { return s.platform.Instance() }

// Outbox is the platform's federation outbox store.
func (s *Store) Outbox() outbox.OutboxStore { return s.platform.Outbox() }

// Events is the module-event view of the same transactional platform outbox.
func (s *Store) Events() outbox.EventStore { return s.platform.Events() }

// Schedules is the platform's durable logical schedule state.
func (s *Store) Schedules() schedule.Store { return s.platform.Schedules() }

// Uploads is the platform's upload session store.
func (s *Store) Uploads() session.UploadStore { return s.platform.Uploads() }

// Replays is the platform's API replay store.
func (s *Store) Replays() idempotency.ReplayStore { return s.platform.Replays() }

// RequestBudgets is the platform's request budget store.
func (s *Store) RequestBudgets() apilimit.RequestBudgetStore { return s.platform.RequestBudgets() }

// Repos is the artifacts module's repository store.
func (s *Store) Repos() artport.RepoStore { return s.artifacts.Repos() }

// RemoteCache is the artifacts module's remote cache store.
func (s *Store) RemoteCache() artport.RemoteCacheStore { return s.artifacts.RemoteCache() }

// Items is the artifacts module's item store.
func (s *Store) Items() artport.ItemStore { return s.artifacts.Items() }

// Trash is the artifacts module's trash store.
func (s *Store) Trash() artport.TrashStore { return s.artifacts.Trash() }

// Packages is the artifacts module's package store.
func (s *Store) Packages() artport.PackageStore { return s.artifacts.Packages() }

// Blobs is the artifacts module's blob index.
func (s *Store) Blobs() artport.BlobIndex { return s.artifacts.Blobs() }

// Replicas is the artifacts module's replica index.
func (s *Store) Replicas() artport.ReplicaIndex { return s.artifacts.Replicas() }

// GitLFSLocks is the artifacts module's Git LFS lock store.
func (s *Store) GitLFSLocks() artport.GitLFSLockStore { return s.artifacts.GitLFSLocks() }

// BowerRegistrations is the artifacts module's Bower registration store.
func (s *Store) BowerRegistrations() artport.BowerRegistrationStore {
	return s.artifacts.BowerRegistrations()
}

// NPMExternals returns the artifacts module's external npm bindings.
func (s *Store) NPMExternals() artport.NPMExternalStore { return s.artifacts.NPMExternals() }

// UploadDigests is the artifacts module's upload digest store.
func (s *Store) UploadDigests() artport.UploadDigestStore {
	return s.artifacts.UploadDigests()
}

// Builds is the artifacts module's build store.
func (s *Store) Builds() artport.BuildStore { return s.artifacts.Builds() }

// ArchivedItems is the artifacts module's archived-item store.
func (s *Store) ArchivedItems() artport.ArchivedItemStore { return s.artifacts.ArchivedItems() }

// ColdBlobs is the artifacts module's blob index over the archive tier.
func (s *Store) ColdBlobs() artport.BlobIndex { return s.artifacts.ColdBlobs() }

// ColdReplicas is the artifacts module's replica index over the archive tier.
func (s *Store) ColdReplicas() artport.ReplicaIndex { return s.artifacts.ColdReplicas() }

// Users is the access module's user store.
func (s *Store) Users() accport.UserStore { return s.access.Users() }

// Groups is the access module's group store.
func (s *Store) Groups() accport.GroupStore { return s.access.Groups() }

// Permissions is the access module's permission store.
func (s *Store) Permissions() accport.PermissionStore { return s.access.Permissions() }

// Tokens is the access module's token store.
func (s *Store) Tokens() accport.TokenStore { return s.access.Tokens() }

// Keys is the access module's key store.
func (s *Store) Keys() accport.KeyStore { return s.access.Keys() }

// BundleKeys is the access module's release bundle signing key store.
func (s *Store) BundleKeys() accport.BundleKeyStore { return s.access.BundleKeys() }

// Projects is the access module's project store.
func (s *Store) Projects() accport.ProjectStore { return s.access.Projects() }

// APIRestrictions is the access module's API restriction store.
func (s *Store) APIRestrictions() accport.APIRestrictionStore { return s.access.APIRestrictions() }

// Webhooks is the notifications module's webhook store.
func (s *Store) Webhooks() ntfport.WebhookStore { return s.notifications.Webhooks() }

// Cleanup is the retention module's cleanup store.
func (s *Store) Cleanup() retport.CleanupStore { return s.retention.Cleanup() }

// CleanupExclusions shares artifact download admission and cleanup barriers.
func (s *Store) CleanupExclusions() artapi.CleanupExclusions { return s.artifacts.CleanupExclusions() }

// Archive is the retention module's archive store.
func (s *Store) Archive() retport.ArchiveStore { return s.retention.Archive() }

// ArchiveRestore returns the retention module's durable restore plans and positions.
func (s *Store) ArchiveRestore() retport.ArchiveRestoreStore { return s.retention.ArchiveRestore() }

// ArchiveRuns returns the archive worker's private retention store.
func (s *Store) ArchiveRuns() retport.ArchiveRunsStore { return s.retention.ArchiveRuns() }

// Replications is the federation module's replication store.
func (s *Store) Replications() fedport.ReplicationStore { return s.federation.Replications() }

// PushProgress is the federation module's private durable execution evidence.
func (s *Store) PushProgress() fedport.PushProgressStore { return s.federation.PushProgress() }

// PullProgress returns the federation module's durable owning-cache intents.
func (s *Store) PullProgress() fedport.PullProgressStore { return s.federation.PullProgress() }

// Executions returns durable single-replication dispatch state.
func (s *Store) Executions() fedport.ExecutionProgressStore { return s.federation.Executions() }

// CleanupIntents retains fenced coordinator outcomes across worker recovery.
func (s *Store) CleanupIntents() fedport.CleanupIntentStore { return s.federation.CleanupIntents() }

// Peers is the federation module's peer store.
func (s *Store) Peers() fedport.PeerStore { return s.federation.Peers() }

// RequestNonces is the federation module's replay cache of signed peer
// requests.
func (s *Store) RequestNonces() fedport.RequestNonceStore { return s.federation.RequestNonces() }

// Resyncs is the federation module's record of receivers behind an
// origin's pruned floor.
func (s *Store) Resyncs() fedport.StreamResyncStore { return s.federation.Resyncs() }

// Snapshots is the federation module's store of the stream snapshots this
// instance has taken for its receivers.
func (s *Store) Snapshots() fedport.SnapshotStore { return s.federation.Snapshots() }

// Federation is the federation module's federated repository store.
func (s *Store) Federation() fedport.FederationStore { return s.federation.Federation() }

// Stamps is the federation module's conflict-rule item records.
func (s *Store) Stamps() fedport.ItemStampStore { return s.federation.Stamps() }

// Platform is the federation module's platform federation store.
func (s *Store) Platform() fedport.PlatformStore { return s.federation.Platform() }

// DistributionStreams is the federation module's registry of distribution
// streams.
func (s *Store) DistributionStreams() fedport.DistributionStreamStore {
	return s.federation.DistributionStreams()
}

// Bundles is the releases module's bundle store.
func (s *Store) Bundles() relport.BundleStore { return s.releases.Bundles() }

// Distribution is the releases module's distribution store.
func (s *Store) Distribution() relport.DistributionStore { return s.releases.Distribution() }

// Received is the releases module's store of what an edge receives.
func (s *Store) Received() relport.ReceiveStore { return s.releases.Received() }

// Versions is the releases module's release bundle v2 version store.
func (s *Store) Versions() relport.VersionStore { return s.releases.Versions() }

// VersionFiles is the releases module's store of the versions' files.
func (s *Store) VersionFiles() relport.VersionFileStore { return s.releases.VersionFiles() }

// Promotions is the releases module's promotion store.
func (s *Store) Promotions() relport.PromotionStore { return s.releases.Promotions() }

// DeletedVersions is the releases module's store of deleted versions.
func (s *Store) DeletedVersions() relport.DeletedVersionStore { return s.releases.DeletedVersions() }

// Workers is the workers module's worker store.
func (s *Store) Workers() wrkport.WorkerStore { return s.workers.Workers() }

// EvidenceRecords is the evidence module's record store.
func (s *Store) EvidenceRecords() evport.EvidenceStore { return s.evidence.EvidenceRecords() }

// VirtualCopies returns the artifacts module's transformed virtual files.
func (s *Store) VirtualCopies() virtual.CopyStore { return s.artifacts.VirtualCopies() }
