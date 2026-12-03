package distribution

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Maintenance settings (decision 0023, "Distribution"; DIST-07).
const (
	// DefaultStuckAfter is how long a job may wait for its edge to
	// acknowledge anything before its tracker is stuck [I]: JFrog documents
	// no threshold, and an hour outlasts a peer engine's retries across a
	// brief outage while an edge that is gone shows within the working day.
	DefaultStuckAfter = time.Hour
	// TokenTTL is how long a maintenance token stays valid, the 3 minutes
	// Distribution documents.
	TokenTTL = 3 * time.Minute
	// MaxLastDays is the longest window distributeByLastDays takes [I]:
	// Distribution's documented default maximum, which no setting here
	// changes.
	MaxLastDays = 7
	// GeneralUnlocked is the general error UNLOCK_STUCK records on the jobs
	// it fails [I].
	GeneralUnlocked = "Unlocked by maintenance"
	// tokenBytes is a maintenance token's randomness.
	tokenBytes = 32
)

// StuckStatus is the state a stuck distribution is stuck in, the wire's
// StuckDistribution status. Only the two a tracker here can be stuck in
// are produced.
type StuckStatus string

// Stuck statuses.
const (
	StuckQueued     StuckStatus = "QUEUED"
	StuckInProgress StuckStatus = "IN_PROGRESS"
)

// Stuck is a stuck distribution: the tracker and the state it is stuck in.
type Stuck struct {
	Tracker model.DistributionTracker
	Status  StuckStatus
}

// StopReport is what STOP_ALL ended, or would end on a dry run.
type StopReport struct {
	// Flushed reports whether the queued sends were withdrawn: false on a
	// dry run.
	Flushed bool
	// Trackers, Jobs and Artifacts count the trackers ended, their jobs
	// that were not final, and those jobs' artifacts not yet distributed.
	Trackers, Jobs, Artifacts int
}

// adminOnly refuses a caller who is not an administrator: every
// maintenance operation is an administrator's.
func adminOnly(p kernel.Principal) error {
	switch {
	case p.Anonymous || p.Name == "":
		return kernel.ErrUnauthenticated
	case !p.Admin:
		return kernel.ErrForbidden
	}
	return nil
}

func (d *Distributor) stuckAfter() time.Duration {
	if d.StuckAfter <= 0 {
		return DefaultStuckAfter
	}
	return d.StuckAfter
}

// StuckDistributions lists the stuck distributions, oldest first, to an
// administrator. A tracker is stuck when one of its jobs that is not final
// was started StuckAfter or longer ago and its edge has acknowledged none of
// its entries, or its stream is gone [I]: a job whose edge is partitioned or
// gone stays so for ever, while one still moving is not stuck however long
// it takes. Its status is IN_PROGRESS when the tracker reads In progress and
// QUEUED otherwise.
func (d *Distributor) StuckDistributions(ctx context.Context, p kernel.Principal) ([]Stuck, error) {
	if err := adminOnly(p); err != nil {
		return nil, err
	}
	return d.stuck(ctx)
}

func (d *Distributor) stuck(ctx context.Context) ([]Stuck, error) {
	trackers, err := d.Store.Distribution().Unfinished(ctx)
	if err != nil {
		return nil, fmt.Errorf("list unfinished trackers: %w", err)
	}
	r := d.reader()
	cutoff := r.at.Add(-d.stuckAfter())
	var out []Stuck
	for _, t := range trackers {
		v, err := r.view(ctx, t)
		if err != nil {
			return nil, err
		}
		if !hasStuckJob(v, cutoff) {
			continue
		}
		s := Stuck{Tracker: t, Status: StuckQueued}
		if v.Status == model.JobInProgress {
			s.Status = StuckInProgress
		}
		out = append(out, s)
	}
	return out, nil
}

// hasStuckJob reports whether one of v's jobs that is not final started at
// or before cutoff and reads as no further than queued: the view moves a
// job to In progress once its edge acknowledged an entry.
func hasStuckJob(v TrackerView, cutoff time.Time) bool {
	for _, j := range v.Jobs {
		started := j.Started
		if started.IsZero() {
			started = v.Tracker.Created
		}
		if !j.Status.Final() && j.Status != model.JobInProgress && !started.After(cutoff) {
			return true
		}
	}
	return false
}

// IssueToken issues a maintenance token for action to an administrator:
// TokenTTL from now, for that action alone, redeemed once by Execute. Only
// its SHA-256 is stored, so the token is in this answer alone. Tokens
// expired by now are pruned as it is stored. An unknown action is a
// Refusal of kernel.ErrInvalid.
func (d *Distributor) IssueToken(ctx context.Context, p kernel.Principal, action model.MaintenanceAction) (string, error) {
	if err := adminOnly(p); err != nil {
		return "", err
	}
	if !action.Valid() {
		return "", unknownAction(action)
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("draw a maintenance token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := d.now()
	err := d.Store.Tx(ctx, func(ctx context.Context) error {
		ds := d.Store.Distribution()
		if err := ds.PruneMaintenanceTokens(ctx, now); err != nil {
			return fmt.Errorf("prune maintenance tokens: %w", err)
		}
		if err := ds.PutMaintenanceToken(ctx, model.MaintenanceToken{
			Hash: tokenHash(token), Action: action, Expires: now.Add(TokenTTL),
		}); err != nil {
			return fmt.Errorf("store the maintenance token: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err //nolint:wrapcheck // the callback names its failures
	}
	return token, nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func unknownAction(a model.MaintenanceAction) error {
	return refuse(kernel.ErrInvalid, "Maintenance action %q is not UNLOCK_STUCK or STOP_ALL", a)
}

// redeem takes token for action inside ctx's transaction. A missing,
// unknown, used, expired or other-action token is a Refusal of
// kernel.ErrInvalid [I texts]; the transaction's rollback on a refusal
// keeps the row, so a token sent with the wrong action still runs its own
// within its time.
func (d *Distributor) redeem(ctx context.Context, action model.MaintenanceAction, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return refuse(kernel.ErrInvalid, "A maintenance token is required")
	}
	t, err := d.Store.Distribution().TakeMaintenanceToken(ctx, tokenHash(token))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return refuse(kernel.ErrInvalid, "The maintenance token is unknown or was already used")
	case err != nil:
		return fmt.Errorf("redeem the maintenance token: %w", err)
	case !d.now().Before(t.Expires):
		return refuse(kernel.ErrInvalid, "The maintenance token expired")
	case t.Action != action:
		return refuse(kernel.ErrInvalid, "The maintenance token is for %s, not %s", t.Action, action)
	}
	return nil
}

// Unlock runs UNLOCK_STUCK for an administrator with token: it redeems the
// token and, unless dryRun, fails every job of each stuck tracker that is
// not final with GeneralUnlocked, cancelling its stream
// (DistributionTransport.Cancel), and settles the tracker, in the
// transaction that redeems the token. It returns the stuck distributions
// it unlocked, or would unlock on a dry run, which changes nothing but the
// token.
func (d *Distributor) Unlock(ctx context.Context, p kernel.Principal, token string, dryRun bool) ([]Stuck, error) {
	if err := adminOnly(p); err != nil {
		return nil, err
	}
	var out []Stuck
	err := d.Store.Tx(ctx, func(ctx context.Context) error {
		if err := d.redeem(ctx, model.UnlockStuck, token); err != nil {
			return err
		}
		stuck, err := d.stuck(ctx)
		if err != nil {
			return err
		}
		out = stuck
		if dryRun {
			return nil
		}
		now := d.now()
		for _, s := range stuck {
			if err := d.end(ctx, s.Tracker.ID, now, p.Name, func(j *model.DistributionJob) {
				j.Status, j.GeneralError = model.JobFailed, GeneralUnlocked
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the callback names its failures
	}
	return out, nil
}

// StopAll runs STOP_ALL for an administrator with token: it redeems the
// token and, unless dryRun, aborts every job that is not final, as Abort
// does, cancelling its stream, which withdraws the entries its edge has
// not acknowledged [I], and settles each tracker, so every unfinished
// tracker ends Failed, in the transaction that redeems the token. The
// report counts what it ended, or would end on a dry run, which changes
// nothing but the token.
func (d *Distributor) StopAll(ctx context.Context, p kernel.Principal, token string, dryRun bool) (StopReport, error) {
	if err := adminOnly(p); err != nil {
		return StopReport{}, err
	}
	var rep StopReport
	err := d.Store.Tx(ctx, func(ctx context.Context) error {
		if err := d.redeem(ctx, model.StopAll, token); err != nil {
			return err
		}
		trackers, err := d.Store.Distribution().Unfinished(ctx)
		if err != nil {
			return fmt.Errorf("list unfinished trackers: %w", err)
		}
		r := d.reader()
		for _, t := range trackers {
			v, err := r.view(ctx, t)
			if err != nil {
				return err
			}
			active := 0
			for _, j := range v.Jobs {
				if !j.Status.Final() {
					active++
					rep.Artifacts += int(max(j.TotalFiles-j.DistributedFiles, 0))
				}
			}
			if active == 0 {
				continue
			}
			rep.Trackers++
			rep.Jobs += active
			if dryRun {
				continue
			}
			if err := d.end(ctx, t.ID, r.at, p.Name, func(j *model.DistributionJob) { j.Status = model.JobAborted }); err != nil {
				return err
			}
		}
		rep.Flushed = !dryRun
		return nil
	})
	if err != nil {
		return StopReport{}, err //nolint:wrapcheck // the callback names its failures
	}
	return rep, nil
}

// end ends every job of tracker id that is not final, at now, as mark sets
// it, after cancelling its stream, and settles the tracker, as by.
func (d *Distributor) end(ctx context.Context, id int64, now time.Time, by string, mark func(*model.DistributionJob)) error {
	jobs, err := d.Store.Distribution().Jobs(ctx, id)
	if err != nil {
		return fmt.Errorf("jobs of tracker %d: %w", id, err)
	}
	for _, j := range jobs {
		if j.Status.Final() {
			continue
		}
		if j.Stream != "" {
			if err := d.Transport.Cancel(ctx, j.Stream); err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("cancel %s: %w", j.Stream, err)
			}
		}
		mark(&j)
		j.Finished, j.FilesInProgress = now, nil
		if err := d.Store.Distribution().PutJob(ctx, j); err != nil {
			return fmt.Errorf("end the job of tracker %d to %s: %w", id, j.PeerInstanceID, err)
		}
		if err := d.jobEnded(ctx, j, now, by); err != nil {
			return err
		}
	}
	_, err = d.settle(ctx, id, now, by)
	return err
}

// LastDaysRequest is a distributeByLastDays body.
type LastDaysRequest struct {
	// Date is the window's last day, YYYY-MM-DD, in UTC [I].
	Date string
	// Days is the window's length, counting back from Date.
	Days       int
	EdgeName   string
	Priority   model.DistributionPriority
	AutoCreate bool
}

// RedistributeLastDays redistributes to one edge, for an administrator,
// each version that had a distribution created in the window and completed
// on at least one edge [I]: the window is the Days days ending with Date,
// UTC. The edge is named by its reported site name. Each version is
// distributed as Distribute does, oldest first, at req's priority, and
// named in the answer as <storing repository>/<name>/<version>, the form
// Distribution's example shows. A version gone since is skipped. A date
// that is not YYYY-MM-DD, a window outside 1 to MaxLastDays, an unknown
// priority or an edge no edge-role peer reports are Refusals of
// kernel.ErrInvalid.
func (d *Distributor) RedistributeLastDays(ctx context.Context, p kernel.Principal, req LastDaysRequest) ([]string, error) {
	if err := adminOnly(p); err != nil {
		return nil, err
	}
	day, err := time.Parse(time.DateOnly, req.Date)
	if err != nil {
		return nil, refuse(kernel.ErrInvalid, "Date %q is not YYYY-MM-DD", req.Date)
	}
	if req.Days < 1 || req.Days > MaxLastDays {
		return nil, refuse(kernel.ErrInvalid, "lastNumberOfDays %d is not between 1 and %d", req.Days, MaxLastDays)
	}
	if !req.Priority.Valid() {
		return nil, refuse(kernel.ErrInvalid, "Priority %q is not low, medium or high", req.Priority)
	}
	edge, err := d.edgeNamed(ctx, req.EdgeName)
	if err != nil {
		return nil, err
	}
	end := day.AddDate(0, 0, 1)
	versions, err := d.distributedBetween(ctx, end.AddDate(0, 0, -req.Days), end)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, v := range versions {
		b, err := d.Store.Bundles().Get(ctx, v[0], v[1])
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("read release bundle %s/%s: %w", v[0], v[1], err)
		}
		_, err = d.Distribute(ctx, p, v[0], v[1], Request{
			Rules:    []model.DistributionRule{{SiteName: edge.SiteName}},
			Priority: req.Priority, AutoCreate: req.AutoCreate, edge: edge.PeerInstanceID,
		})
		var refused *Refusal
		if errors.As(err, &refused) && errors.Is(refused.Kind, kernel.ErrNotFound) {
			// Deleted between the read and the distribution.
			continue
		}
		if err != nil {
			return out, err
		}
		out = append(out, strings.TrimPrefix(b.StoringRepository+"/"+b.Name+"/"+b.Version, "/"))
	}
	return out, nil
}

// edgeNamed is the edge-role peer reporting site name; none is a Refusal.
func (d *Distributor) edgeNamed(ctx context.Context, name string) (model.DistributionTarget, error) {
	edges, err := d.targets(ctx)
	if err != nil {
		return model.DistributionTarget{}, err
	}
	for _, e := range edges {
		if name != "" && e.SiteName == name {
			return e, nil
		}
	}
	return model.DistributionTarget{}, refuse(kernel.ErrInvalid, "Edge %q is unknown", name)
}

// distributedBetween lists, oldest first and once each, the versions with
// a distribute tracker created in [from, to) one of whose jobs completed.
func (d *Distributor) distributedBetween(ctx context.Context, from, to time.Time) ([][2]string, error) {
	trackers, err := d.Store.Distribution().CreatedBetween(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("list the window's trackers: %w", err)
	}
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, t := range trackers {
		key := [2]string{t.BundleName, t.BundleVersion}
		if t.Kind != model.TrackerDistribute || seen[key] {
			continue
		}
		jobs, err := d.Store.Distribution().Jobs(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("jobs of tracker %d: %w", t.ID, err)
		}
		for _, j := range jobs {
			if j.Status == model.JobCompleted {
				seen[key] = true
				out = append(out, key)
				break
			}
		}
	}
	return out, nil
}
