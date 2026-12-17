package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/configuration"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/releases"
)

// ErrCloneRefused is a check of `artifactweave instance clone` that failed
// before anything changed; its text starts "instance clone:" and says what
// to do.
var ErrCloneRefused = errors.New("instance clone")

// CloneOptions are the flags of `artifactweave instance clone`.
type CloneOptions struct {
	// From is the instance id the copy was restored with: the original's.
	From string
	// BaseURL is the clone's own address, required when the copy stores a
	// urlBase or a federatedRepoUrlBase.
	BaseURL string
	// DryRun runs the same transaction and rolls it back.
	DryRun bool
}

// cloneDropWork are the work kinds a clone drops (REC-01's work-queue
// table): each reaches the original's peers, replication targets or
// distribution edges. The periodic federation items come back at the
// next start, which enqueues them again.
var cloneDropWork = []string{
	"federation.",
	"replication:",
	"releases.receive-bundle",
	"releases.remove-distributed-version",
}

// cloneAnnounce is the setting the clone leaves for its first start, which
// logs the line that names the identity it replaced and then deletes it.
const cloneAnnounce = "instance.clone_announce"

// errCloneDryRun rolls the dry run's transaction back.
var errCloneDryRun = errors.New("instance clone: dry run")

// CloneInstance runs `artifactweave instance clone`: it turns a restored
// copy of a database, which has never started since the restore, into an
// independent instance with its own identity, before it can reach any of
// the original's peers. Every change runs in one transaction, so a failure
// part way leaves the copy as it was restored; a re-run after a crash that
// followed the commit reports the copy as already prepared and succeeds.
// The report goes to w. Every refusal wraps ErrCloneRefused.
func CloneInstance(ctx context.Context, cfg config.Config, o CloneOptions, w io.Writer) error {
	return cloneInstance(ctx, cfg, o, w, time.Now, nil)
}

// cloneInstance is CloneInstance with its clock and, for the tests of a
// failure part way, a step that runs last in the transaction.
func cloneInstance(
	ctx context.Context, cfg config.Config, o CloneOptions, w io.Writer,
	now func() time.Time, last func(context.Context) error,
) error {
	if o.From == "" {
		return refuseClone("--from is required: give the instance id the backup was taken from")
	}
	if err := cfg.RequireMasterKey(); err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	keys, err := Keyring(cfg)
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	st, err := OpenStore(ctx, cfg, appsql.Options{Keyring: keys})
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	defer func() { _ = st.Close() }()
	old, err := st.Instance().Get(ctx)
	if errors.Is(err, kernel.ErrNotFound) {
		return refuseClone("the database holds no instance identity: restore the backup first")
	}
	if err != nil {
		return fmt.Errorf("instance clone: the configured master key does not open the stored identity: %w", err)
	}
	at := now().UTC().Truncate(time.Microsecond)
	if old.InstanceID != o.From {
		if old.ClonedFrom == o.From {
			_, _ = fmt.Fprintf(w, "instance clone: this copy was already prepared as %s from %s at %s; nothing changed\n",
				old.InstanceID, old.ClonedFrom, old.ClonedAt.Format(time.RFC3339))
			return nil
		}
		return refuseClone("--from %s is not this database's instance id %s: check that the configuration names the restored copy",
			o.From, old.InstanceID)
	}
	if err := cloneInUse(ctx, st, at); err != nil {
		return err
	}
	stored, err := configuration.StoredBaseURLs(ctx, st.Configs())
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	if len(stored) > 0 && strings.TrimSpace(o.BaseURL) == "" {
		return refuseClone("the copy stores %s, the original's address: give the clone its own with --base-url",
			strings.Join(stored, " and "))
	}
	next, err := instance.NewClone(old, at)
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	c := instance.Clone{Old: old, New: next, BaseURL: o.BaseURL, At: at}
	var r instance.CloneReport
	err = st.Tx(ctx, func(ctx context.Context) error {
		if err := prepareClone(ctx, cfg, st, c, &r); err != nil {
			return err
		}
		if last != nil {
			if err := last(ctx); err != nil {
				return err
			}
		}
		if o.DryRun {
			return errCloneDryRun
		}
		return nil
	})
	if err != nil && !errors.Is(err, errCloneDryRun) {
		return fmt.Errorf("instance clone: nothing was changed: %w", err)
	}
	writeCloneReport(w, cfg, c, &r, o.DryRun)
	return nil
}

func refuseClone(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCloneRefused}, a...)...)
}

// cloneInUse refuses a database that a process still uses: one that holds
// a lease or a leased work item at now. A copy restored from a backup taken
// while the original ran can hold the original's leases; they end on their
// own.
func cloneInUse(ctx context.Context, st *appsql.Store, now time.Time) error {
	leases, err := st.Leases().List(ctx)
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	var held []string
	for _, l := range leases {
		if l.Held(now) {
			held = append(held, fmt.Sprintf("lease %s is held by %s until %s",
				l.Name, l.Holder, l.Expires.UTC().Format(time.RFC3339)))
		}
	}
	work, err := st.LeasedWork(ctx, now)
	if err != nil {
		return fmt.Errorf("instance clone: %w", err)
	}
	if held = append(held, work...); len(held) > 0 {
		return refuseClone("the database is in use (%s): stop the instance that uses it, "+
			"or, for a backup taken while the original ran, wait until then", strings.Join(held, "; "))
	}
	return nil
}

// prepareClone is the clone's transaction: the new identity, every
// module's clone hook, the releases module's jobs, the token signing key
// and the stored base URLs.
func prepareClone(ctx context.Context, cfg config.Config, st *appsql.Store, c instance.Clone, r *instance.CloneReport) error {
	if err := st.Instance().Update(ctx, c.New); err != nil {
		return fmt.Errorf("write the new identity: %w", err)
	}
	if err := st.PrepareClone(ctx, c, cloneDropWork, r); err != nil {
		return err //nolint:wrapcheck // each hook names its step
	}
	items := artifacts.BundleItemsOver(st, &item.Service{Store: st})
	if err := releases.PrepareClone(ctx, st, items, r); err != nil {
		return err //nolint:wrapcheck // names its step
	}
	// Built after the identity changed, so the service issues under the
	// clone's issuer and knows the original's as the previous one.
	tokens, err := token.New(ctx, st, token.Options{KeyBits: tokenKeyBits})
	if err != nil {
		return fmt.Errorf("access tokens: %w", err)
	}
	if err := tokens.PrepareClone(ctx, r); err != nil {
		return err //nolint:wrapcheck // the token service names its step
	}
	if err := configuration.PrepareClone(ctx, st.Configs(), cfg.Configuration().CDNHosts, c, r); err != nil {
		return err //nolint:wrapcheck // names its step
	}
	if err := st.Settings().Put(ctx, cloneAnnounce, true); err != nil {
		return fmt.Errorf("record the clone for its first start: %w", err)
	}
	return nil
}

// writeCloneReport prints what the clone changed and what to do next.
func writeCloneReport(w io.Writer, cfg config.Config, c instance.Clone, r *instance.CloneReport, dryRun bool) {
	if dryRun {
		_, _ = fmt.Fprintln(w, "instance clone: dry run; nothing was changed. The run would make these changes:")
	} else {
		_, _ = fmt.Fprintf(w, "instance clone: prepared %s as a clone of %s\n", c.New.InstanceID, c.Old.InstanceID)
	}
	_, _ = fmt.Fprintf(w, "instance id: %s -> %s\n", c.Old.InstanceID, c.New.InstanceID)
	_, _ = fmt.Fprintf(w, "archive namespace: %s -> %s\n", c.Old.NamespaceID, c.New.NamespaceID)
	r.WriteSections(w)
	_, _ = fmt.Fprintln(w, "storage the clone uses; give it its own copy, never the original's:")
	_, _ = fmt.Fprintf(w, "  hot: %s\n", cloneStoreLocation(cfg, cfg.Blob, false))
	_, _ = fmt.Fprintf(w, "  cold: %s\n", cloneStoreLocation(cfg, cfg.ColdBlob, true))
	if dryRun {
		return
	}
	_, _ = fmt.Fprintln(w, "next steps:")
	_, _ = fmt.Fprintln(w, "  1. start the clone: artifactweave serve")
	_, _ = fmt.Fprintf(w, "  2. check that GET /artifactory/api/system/service_id answers %s\n", c.New.InstanceID)
	_, _ = fmt.Fprintf(w, "  3. check that GET /artifactory/api/retention/namespace answers %s\n", c.New.NamespaceID)
	_, _ = fmt.Fprintln(w, "  4. pair the clone with its peers again and enable what it should run")
}

// cloneStoreLocation names where a blob tier keeps its content.
func cloneStoreLocation(cfg config.Config, b config.Blob, cold bool) string {
	root, _ := cfg.BlobDirectories(cold)
	switch b.Backend {
	case "":
		if cold {
			return "none"
		}
		return "fs " + root
	case "fs":
		return "fs " + root
	case "s3":
		return "s3 bucket " + b.S3.Bucket
	case "gcs":
		return "gcs bucket " + b.GCS.Bucket
	case "azure":
		return "azure container " + b.Azure.Container
	}
	return b.Backend + " of " + strings.Join(b.Mirror.Members, ", ")
}

// announceClone logs, at a clone's first start, the identity it replaced,
// once.
func announceClone(ctx context.Context, st *appsql.Store, log *slog.Logger) error {
	var pending bool
	err := st.Settings().Get(ctx, cloneAnnounce, &pending)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("clone announcement: %w", err)
	}
	id, err := st.Instance().Get(ctx)
	if err != nil {
		return fmt.Errorf("clone announcement: %w", err)
	}
	log.InfoContext(ctx, fmt.Sprintf("instance %s was prepared as a clone of %s at %s",
		id.InstanceID, id.ClonedFrom, id.ClonedAt.Format(time.RFC3339)))
	if err := st.Settings().Delete(ctx, cloneAnnounce); err != nil {
		return fmt.Errorf("clone announcement: %w", err)
	}
	return nil
}
