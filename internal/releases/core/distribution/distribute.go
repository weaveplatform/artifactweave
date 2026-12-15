package distribution

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// Refusal is a refused distribution request whose text is the client's
// whole message. It matches its Kind, kernel.ErrNotFound or ErrInvalid,
// which chooses the answer's status. The texts are [I]: no published
// example shows Distribution's.
type Refusal struct {
	Kind error
	Msg  string
}

func (e *Refusal) Error() string { return e.Msg }
func (e *Refusal) Unwrap() error { return e.Kind }

func refuse(kind error, format string, a ...any) error {
	return &Refusal{Kind: kind, Msg: fmt.Sprintf(format, a...)}
}

// unknownVersion is the refusal of a version this instance does not hold,
// or that the caller may not learn of.
func unknownVersion(name, version string) error {
	return refuse(kernel.ErrNotFound, "Release bundle %s/%s does not exist", name, version)
}

// drawAttempts bounds the redraws of a tracker id that is taken. Ids are
// 63 random bits, so a second draw is already a curiosity.
const drawAttempts = 5

// RepositoryReader is the part of artifacts/api.Repositories distribution
// reads: the source repository's package type, which an edge gives a
// repository it creates for the artifact.
type RepositoryReader interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Distributor serves distribution on the source (decision 0023,
// "Distribution"; DIST-05): it selects edges by rules, creates a tracker
// with one job per edge, opens each job's stream through the transport and
// fills it, records the status each edge returns (releases/api.StatusSink),
// aborts a version's active jobs, and reads trackers back.
type Distributor struct {
	// Requested records a committed distribution tracker.
	Requested func(context.Context)
	Store     port.Store
	Peers     fedapi.DistributionPeers
	Transport releasesapi.DistributionTransport
	// Repositories gives each artifact's source package type; without it,
	// or for a source repository gone since signing, an artifact is sent
	// as generic.
	Repositories RepositoryReader
	Authoriser   Authoriser
	// InstanceID is this instance's jfrt@<uuid>, sent to the edge as the
	// version's source and in edge_nodes for include_source_artifactory.
	InstanceID string
	Now        func() time.Time
	// Rand draws tracker ids; crypto/rand when nil.
	Rand io.Reader
	// RemoveSource deletes a version through the version delete path, the
	// one a direct delete takes, once a remote delete with on_success
	// delete completed on every edge; Work queues it (RemoveSourceKind).
	// Without Work it runs in the transaction that records the last
	// status, and without RemoveSource the version stays and is logged.
	RemoveSource func(ctx context.Context, name, version string) error
	// CreateSigned creates name/version from spec, resolving its queries as
	// the caller in ctx, and signs it with the default signing key in the
	// transaction that stores it (bundlev1.Service.Create with Sign), for a
	// dynamic distribution. Without it dynamic distribution is
	// ErrNoDynamic. RemoveSource removes the version again when its
	// distribution does not start.
	CreateSigned func(ctx context.Context, name, version, projectKey string, spec model.BundleSpec, passphrase string) error
	// StuckAfter is how long a job may go without its edge acknowledging
	// anything before its tracker is stuck; DefaultStuckAfter when zero.
	StuckAfter time.Duration
	Work       Enqueuer
	Log        *slog.Logger
}

var (
	_ releasesapi.StatusSink          = (*Distributor)(nil)
	_ releasesapi.DistributionContent = (*Distributor)(nil)
)

// Carries reports whether the job on stream is a distribution still
// running whose version lists an artifact of content sha256
// (releasesapi.DistributionContent). A final job, a remote delete and a
// stream of no job carry nothing, so an aborted job's content is not
// served again.
func (d *Distributor) Carries(ctx context.Context, stream, sha256 string) (bool, error) {
	j, err := d.Store.Distribution().JobByStream(ctx, stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("job of %s: %w", stream, err)
	}
	if j.Status.Final() {
		return false, nil
	}
	t, err := d.Store.Distribution().Tracker(ctx, j.TrackerID)
	if err != nil {
		return false, fmt.Errorf("tracker %d: %w", j.TrackerID, err)
	}
	if t.Kind != model.TrackerDistribute {
		return false, nil
	}
	arts, err := d.Store.Bundles().Artifacts(ctx, t.BundleName, t.BundleVersion)
	if err != nil {
		return false, fmt.Errorf("artifacts of %s/%s: %w", t.BundleName, t.BundleVersion, err)
	}
	return slices.ContainsFunc(arts, func(a model.BundleArtifact) bool { return a.Checksums.SHA256 == sha256 }), nil
}

func (d *Distributor) now() time.Time {
	if d.Now == nil {
		return time.Now().UTC().Truncate(time.Microsecond)
	}
	return d.Now().UTC().Truncate(time.Microsecond)
}

func (d *Distributor) log() *slog.Logger {
	if d.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Log
}

// Request is a distribute request's body.
type Request struct {
	Rules      []model.DistributionRule
	Priority   model.DistributionPriority
	DryRun     bool
	AutoCreate bool
	// tracker is the id a dynamic distribution drew before it named the
	// version after it; zero draws one.
	tracker int64
	// edge, when set, is the one edge a redistribution by last days sends
	// to, selected by its instance id rather than by Rules, which record
	// it for the reads: a site name is matched as a pattern, and an edge's
	// could hold one's wildcard.
	edge string
}

// Site is one edge a distribution selected or an abort signalled, the
// wire's PlatformServiceInstance.
type Site struct {
	ServiceID string
	Name      string
	Type      string
}

// Site types.
const (
	SiteEdge        = "edge"
	SiteArtifactory = "artifactory"
)

// Result is a distribute request's answer: the tracker (0 on a dry run)
// and the edges selected.
type Result struct {
	Tracker int64
	Sites   []Site
}

// Distribute sends the signed version name/version to the edges req's
// rules select, as p. A dry run answers the selection and writes nothing.
// Otherwise one transaction creates the tracker (distributed by p) and one
// In queue job per edge, records p as the version's distributor, and opens
// each job's stream in priority order, highest first, appending the
// manifest entry, one artifact entry per artifact and complete.
//
// p is refused before anything is read when it is anonymous, or when it is
// not an administrator and its destination permissions cover no edge at
// all (baseline rule 10); once the rules have selected, it must cover each
// selected edge. An unknown version is a Refusal of kernel.ErrNotFound; an
// OPEN version, a priority outside low, medium and high, and rules that
// select no edge are Refusals of kernel.ErrInvalid.
func (d *Distributor) Distribute(ctx context.Context, p kernel.Principal, name, version string, req Request) (Result, error) {
	if err := d.mayDistribute(ctx, p, ActionDistribute); err != nil {
		return Result{}, err
	}
	if err := validPriorities(req); err != nil {
		return Result{}, err
	}
	b, err := d.signedVersion(ctx, d.Store.Bundles().Get, name, version)
	if err != nil {
		return Result{}, err
	}
	targets, err := d.targetsOf(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if err := d.Authoriser.Check(ctx, p, targets, ActionDistribute); err != nil {
		return Result{}, err //nolint:wrapcheck // the typed refusal carries its status
	}
	res := Result{Sites: sitesOf(targets)}
	if req.DryRun {
		return res, nil
	}
	arts, err := d.Store.Bundles().Artifacts(ctx, name, version)
	if err != nil {
		return Result{}, fmt.Errorf("artifacts of %s/%s: %w", name, version, err)
	}
	entries, err := d.entries(ctx, b, arts, req.AutoCreate)
	if err != nil {
		return Result{}, err
	}
	var streams []string
	err = d.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := d.signedVersion(ctx, d.Store.Bundles().GetForUpdate, name, version)
		if err != nil {
			return err
		}
		if cur.ManifestSHA256 != b.ManifestSHA256 {
			return fmt.Errorf("release bundle %s/%s changed while it was distributed: %w", name, version, kernel.ErrConflict)
		}
		tracker, jobs, err := d.create(ctx, p, cur, req, targets, arts)
		if err != nil {
			return err
		}
		if err := d.started(ctx, p.Name, tracker, jobs); err != nil {
			return err
		}
		res.Tracker = tracker.ID
		cur.DistributedBy = p.Name
		if err := d.Store.Bundles().Update(ctx, cur); err != nil {
			return fmt.Errorf("record the distributor of %s/%s: %w", name, version, err)
		}
		all, err := entries.of(tracker.ID)
		if err != nil {
			return err
		}
		if d.Requested != nil {
			d.Store.AfterCommit(ctx, func() { d.Requested(ctx) })
		}
		streams, err = d.open(ctx, tracker, jobs, all)
		return err
	})
	if err != nil {
		return Result{}, err //nolint:wrapcheck // the callback names its failures
	}
	// The first entry already queued each stream's dispatch; a wake only
	// sends sooner, so its failure is logged and the job still goes.
	for _, s := range streams {
		if err := d.Transport.Wake(ctx, s); err != nil {
			d.log().WarnContext(ctx, "distribution stream not woken", "stream", s, "error", err)
		}
	}
	return res, nil
}

// mayDistribute refuses p before anything is read: anonymous, or not an
// administrator and covered for action on no edge at all.
func (d *Distributor) mayDistribute(ctx context.Context, p kernel.Principal, action accessapi.Actions) error {
	if p.Anonymous || p.Name == "" {
		return kernel.ErrUnauthenticated
	}
	if p.Admin {
		return nil
	}
	if d.Authoriser.Permissions == nil {
		return kernel.ErrForbidden
	}
	edges, err := d.targets(ctx)
	if err != nil {
		return err
	}
	for _, t := range edges {
		err := d.Authoriser.Check(ctx, p, []model.DistributionTarget{t}, action)
		if err == nil {
			return nil
		}
		if !errors.Is(err, kernel.ErrForbidden) {
			return err //nolint:wrapcheck // Check names the edge
		}
	}
	return kernel.ErrForbidden
}

func validPriorities(req Request) error {
	if !req.Priority.Valid() {
		return refuse(kernel.ErrInvalid, "Priority %q is not low, medium or high", req.Priority)
	}
	for _, r := range req.Rules {
		if !r.Priority.Valid() {
			return refuse(kernel.ErrInvalid, "Priority %q is not low, medium or high", r.Priority)
		}
	}
	return nil
}

// signedVersion reads name/version through get and refuses one that is
// unknown or not signed.
func (d *Distributor) signedVersion(
	ctx context.Context, get func(context.Context, string, string) (model.ReleaseBundle, error), name, version string,
) (model.ReleaseBundle, error) {
	b, err := get(ctx, name, version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return b, unknownVersion(name, version)
	case err != nil:
		return b, fmt.Errorf("read release bundle %s/%s: %w", name, version, err)
	case b.Origin == model.BundleReceived:
		// An edge holds what it received; only its source distributes it.
		return b, refuse(kernel.ErrInvalid, "Release bundle %s/%s was received from another instance", name, version)
	case b.State != model.BundleSigned && b.State != model.BundleStored:
		return b, refuse(kernel.ErrInvalid, "Release bundle %s/%s is not signed", name, version)
	}
	return b, nil
}

// targets lists the edges: the distribution peers reporting the edge role.
func (d *Distributor) targets(ctx context.Context) ([]model.DistributionTarget, error) {
	peers, err := d.Peers.Edges(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the edges: %w", err)
	}
	out := make([]model.DistributionTarget, 0, len(peers))
	for _, p := range peers {
		if !p.EdgeRole {
			continue
		}
		out = append(out, model.DistributionTarget{
			PeerInstanceID: p.InstanceID, SiteName: p.SiteName, CityName: p.CityName, CountryCode: p.CountryCode,
		})
	}
	return out, nil
}

// targetsOf returns the edge req names, or else the edges its rules
// select; neither is a Refusal.
func (d *Distributor) targetsOf(ctx context.Context, req Request) ([]model.DistributionTarget, error) {
	if req.edge == "" {
		return d.selectTargets(ctx, req.Rules)
	}
	edges, err := d.targets(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range edges {
		if e.PeerInstanceID == req.edge {
			return []model.DistributionTarget{e}, nil
		}
	}
	return nil, refuse(kernel.ErrInvalid, "The distribution rules select no edge")
}

// selectTargets returns the edges rules select; none is a Refusal.
func (d *Distributor) selectTargets(ctx context.Context, rules []model.DistributionRule) ([]model.DistributionTarget, error) {
	edges, err := d.targets(ctx)
	if err != nil {
		return nil, err
	}
	selected := model.SelectTargets(rules, edges)
	if len(selected) == 0 {
		return nil, refuse(kernel.ErrInvalid, "The distribution rules select no edge")
	}
	return selected, nil
}

func sitesOf(targets []model.DistributionTarget) []Site {
	out := make([]Site, 0, len(targets))
	for _, t := range targets {
		out = append(out, Site{ServiceID: t.PeerInstanceID, Name: t.SiteName, Type: SiteEdge})
	}
	return out
}

// entries are a job's stream entries after its manifest: one artifact
// entry per artifact, in the order the manifest lists them, and complete.
// The manifest entry, which names the tracker, is made by open.
type jobEntries struct {
	manifest releasesapi.ManifestEntry
	rest     []releasesapi.Entry
}

// entries builds the version's stream entries. The canonical manifest is
// rebuilt from the stored record and must give the digest the signature
// was made over; any other is a store fault, never sent.
func (d *Distributor) entries(
	ctx context.Context, b model.ReleaseBundle, arts []model.BundleArtifact, autoCreate bool,
) (jobEntries, error) {
	canonical := signing.Canonical(b, arts)
	if digest := signing.Digest(canonical); digest != b.ManifestSHA256 {
		return jobEntries{}, fmt.Errorf("release bundle %s/%s: manifest digest %s is not the signed %s: %w",
			b.Name, b.Version, digest, b.ManifestSHA256, kernel.ErrStore)
	}
	out := jobEntries{manifest: releasesapi.ManifestEntry{
		V: releasesapi.PayloadVersion, Name: b.Name, Version: b.Version, Manifest: canonical,
		Signature: string(b.Signature), JWS: b.ManifestJWS, Description: b.Description,
		AutoCreateMissingRepositories: autoCreate, SourceArtifactoryID: d.InstanceID,
	}}
	if b.Notes.Content != "" {
		out.manifest.ReleaseNotes = &releasesapi.ReleaseNotes{Syntax: b.Notes.Syntax, Content: b.Notes.Content}
	}
	types := map[string]string{}
	for _, a := range arts {
		repository, path, _ := strings.Cut(a.TargetPath, "/")
		source, _, _ := strings.Cut(a.SourcePath, "/")
		pkg, ok := types[source]
		if !ok {
			var err error
			if pkg, err = d.packageType(ctx, source); err != nil {
				return jobEntries{}, err
			}
			types[source] = pkg
		}
		props := make([]releasesapi.Property, 0, len(a.Props))
		for _, p := range a.Props {
			props = append(props, releasesapi.Property{Key: p.Key, Values: p.Values})
		}
		e, err := releasesapi.NewEntry(releasesapi.EntryArtifact, releasesapi.ArtifactEntry{
			V: releasesapi.PayloadVersion, Repository: repository, Path: path, PackageType: pkg, Properties: props,
			SHA256: a.Checksums.SHA256, SHA1: a.Checksums.SHA1, MD5: a.Checksums.MD5, Size: a.Size,
		})
		if err != nil {
			return jobEntries{}, err //nolint:wrapcheck // NewEntry names the entry
		}
		out.rest = append(out.rest, e)
	}
	complete, err := releasesapi.NewEntry(releasesapi.EntryComplete, releasesapi.CompleteEntry{
		V: releasesapi.PayloadVersion, ArtifactCount: len(arts), ManifestSHA256: b.ManifestSHA256,
	})
	if err != nil {
		return jobEntries{}, err //nolint:wrapcheck // NewEntry names the entry
	}
	out.rest = append(out.rest, complete)
	return out, nil
}

// packageType is the source repository's package type, generic when the
// repository is gone (the stored copy still serves its content) or no
// reader was given.
func (d *Distributor) packageType(ctx context.Context, key string) (string, error) {
	if d.Repositories == nil {
		return string(repo.Generic), nil
	}
	c, err := d.Repositories.Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return string(repo.Generic), nil
	case err != nil:
		return "", fmt.Errorf("repository %s: %w", key, err)
	}
	return string(c.PackageType), nil
}

// create stores the tracker, under a freshly drawn id, and its In queue
// jobs.
func (d *Distributor) create(
	ctx context.Context, p kernel.Principal, b model.ReleaseBundle, req Request,
	targets []model.DistributionTarget, arts []model.BundleArtifact,
) (model.DistributionTracker, []model.DistributionJob, error) {
	id := req.tracker
	if id == 0 {
		var err error
		if id, err = d.drawID(ctx); err != nil {
			return model.DistributionTracker{}, nil, err
		}
	}
	var bytes int64
	for _, a := range arts {
		bytes += a.Size
	}
	now := d.now()
	jobs := make([]model.DistributionJob, 0, len(targets))
	for _, t := range targets {
		jobs = append(jobs, model.DistributionJob{
			PeerInstanceID: t.PeerInstanceID, SiteName: t.SiteName, Status: model.JobInQueue,
			Priority: model.TargetPriority(req.Rules, req.Priority, t), Started: now,
			TotalFiles: int64(len(arts)), TotalBytes: bytes,
		})
	}
	tracker, err := d.Store.Distribution().CreateTracker(ctx, model.DistributionTracker{
		ID: id, BundleName: b.Name, BundleVersion: b.Version, Kind: model.TrackerDistribute,
		AutoCreateMissingRepositories: req.AutoCreate, Rules: req.Rules, Priority: req.Priority.Or(model.PriorityMedium),
		Status: model.JobInQueue, Created: now, CreatedBy: p.Name,
	}, jobs)
	if err != nil {
		return model.DistributionTracker{}, nil, fmt.Errorf("create the tracker of %s/%s: %w", b.Name, b.Version, err)
	}
	for i := range jobs {
		jobs[i].TrackerID = tracker.ID
	}
	return tracker, jobs, nil
}

// drawID draws a positive 63-bit tracker id no tracker here holds. A
// random id rather than a count: an edge refuses a stream name another
// source holds (distribution:<tracker>:<edge>), and two sources counting
// from 1 would send it the same names.
func (d *Distributor) drawID(ctx context.Context) (int64, error) {
	r := d.Rand
	if r == nil {
		r = rand.Reader
	}
	for range drawAttempts {
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, fmt.Errorf("draw a tracker id: %w", err)
		}
		id := int64(binary.BigEndian.Uint64(b[:]) >> 1) //nolint:gosec // shifted below 2^63
		if id == 0 {
			continue
		}
		_, err := d.Store.Distribution().Tracker(ctx, id)
		if errors.Is(err, kernel.ErrNotFound) {
			return id, nil
		}
		if err != nil {
			return 0, fmt.Errorf("check tracker id %d: %w", id, err)
		}
	}
	return 0, fmt.Errorf("no free tracker id in %d draws: %w", drawAttempts, kernel.ErrConflict)
}

// of is the job's entries for tracker: the manifest entry, which names
// it, and the rest.
func (e jobEntries) of(tracker int64) ([]releasesapi.Entry, error) {
	e.manifest.TrackerID = tracker
	manifest, err := releasesapi.NewEntry(releasesapi.EntryManifest, e.manifest)
	if err != nil {
		return nil, err //nolint:wrapcheck // NewEntry names the entry
	}
	return append([]releasesapi.Entry{manifest}, e.rest...), nil
}

// open opens each job's stream, highest priority first so the higher
// job's dispatch is queued first, and appends entries to each.
func (d *Distributor) open(
	ctx context.Context, tracker model.DistributionTracker, jobs []model.DistributionJob, entries []releasesapi.Entry,
) ([]string, error) {
	ordered := slices.Clone(jobs)
	slices.SortStableFunc(ordered, func(x, y model.DistributionJob) int {
		return cmp.Compare(y.Priority.Level(), x.Priority.Level())
	})
	streams := make([]string, 0, len(ordered))
	for _, j := range ordered {
		stream, err := d.Transport.Open(ctx, tracker.ID, j.PeerInstanceID, j.Priority.Level())
		if err != nil {
			return nil, fmt.Errorf("open the stream of tracker %d to %s: %w", tracker.ID, j.PeerInstanceID, err)
		}
		j.Stream = stream
		if err := d.Store.Distribution().PutJob(ctx, j); err != nil {
			return nil, fmt.Errorf("record the stream of %s: %w", stream, err)
		}
		for _, entry := range entries {
			if err := d.Transport.Append(ctx, stream, entry); err != nil {
				return nil, fmt.Errorf("append %s to %s: %w", entry.Type, stream, err)
			}
		}
		streams = append(streams, stream)
	}
	return streams, nil
}

// Received records an edge's status entry on its job (StatusSink): the
// job becomes Completed or Failed with the edge's general error, counters
// and file errors, the tracker's status follows, its finish time is set
// once every job is final, and the stream is closed. It joins the peer
// engine's apply transaction. A status for a stream no job has, from a
// peer other than the job's edge, or for a job already final (an aborted
// job's edge reports the abort) changes nothing.
func (d *Distributor) Received(ctx context.Context, edge, stream string, s releasesapi.StatusEntry) error {
	return d.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		j, err := d.Store.Distribution().JobByStream(ctx, stream)
		if errors.Is(err, kernel.ErrNotFound) {
			d.log().WarnContext(ctx, "distribution status for no job", "edge", edge, "stream", stream, "status", s.Status)
			return nil
		}
		if err != nil {
			return fmt.Errorf("job of %s: %w", stream, err)
		}
		if j.PeerInstanceID != edge {
			d.log().WarnContext(ctx, "distribution status from another peer", "edge", edge, "stream", stream)
			return nil
		}
		if j.Status.Final() {
			return nil
		}
		now := d.now()
		j.Status, j.GeneralError = model.JobFailed, s.GeneralError
		if s.Status == releasesapi.StatusCompleted {
			j.Status = model.JobCompleted
		} else if s.Status != releasesapi.StatusFailed && j.GeneralError == "" {
			j.GeneralError = fmt.Sprintf("The edge reported %q", s.Status)
		}
		j.FileErrors, j.FilesInProgress, j.Finished = s.FileErrors, nil, now
		j.TotalFiles, j.TotalBytes = max(j.TotalFiles, s.TotalFiles), max(j.TotalBytes, s.TotalBytes)
		j.DistributedFiles, j.DistributedBytes = s.DistributedFiles, s.DistributedBytes
		if err := d.Store.Distribution().PutJob(ctx, j); err != nil {
			return fmt.Errorf("record the status of %s: %w", stream, err)
		}
		if err := d.jobEnded(ctx, j, now, ""); err != nil {
			return err
		}
		t, err := d.settle(ctx, j.TrackerID, now, "")
		if err != nil {
			return err
		}
		if err := d.removeSource(ctx, t); err != nil {
			return err
		}
		if err := d.Transport.Close(ctx, stream); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("close %s: %w", stream, err)
		}
		return nil
	})
}

// settle stores the tracker's status from its jobs, and its finish time
// once every job is final, and returns the tracker as stored. The write
// that sets the finish time stages the tracker's final event, once, as
// by: the aborting user, or the system for an edge's status.
func (d *Distributor) settle(ctx context.Context, id int64, now time.Time, by string) (model.DistributionTracker, error) {
	t, err := d.Store.Distribution().Tracker(ctx, id)
	if err != nil {
		return t, fmt.Errorf("tracker %d: %w", id, err)
	}
	jobs, err := d.Store.Distribution().Jobs(ctx, id)
	if err != nil {
		return t, fmt.Errorf("jobs of tracker %d: %w", id, err)
	}
	t.Status = model.TrackerStatus(jobs)
	ending := t.Finished.IsZero() && !slices.ContainsFunc(jobs, func(j model.DistributionJob) bool { return !j.Status.Final() })
	if ending {
		t.Finished = now
	}
	if err := d.Store.Distribution().UpdateTracker(ctx, t); err != nil {
		return t, fmt.Errorf("update tracker %d: %w", id, err)
	}
	if ending {
		if err := d.ended(ctx, by, t, jobs); err != nil {
			return t, err
		}
	}
	return t, nil
}

// Abort stops every job of name/version's trackers that is not final, as
// p: each job's stream is cancelled (DistributionTransport.Cancel, which
// tells the edge to discard what it staged) and the job recorded
// JobAborted. It returns the edges signalled, none when nothing was
// active. p is refused as Distribute refuses it, and must cover every edge
// with an active job; an unknown version is a Refusal of
// kernel.ErrNotFound.
func (d *Distributor) Abort(ctx context.Context, p kernel.Principal, name, version string) ([]Site, error) {
	if err := d.mayDistribute(ctx, p, ActionDistribute); err != nil {
		return nil, err
	}
	if _, err := d.Store.Bundles().Get(ctx, name, version); errors.Is(err, kernel.ErrNotFound) {
		return nil, unknownVersion(name, version)
	} else if err != nil {
		return nil, fmt.Errorf("read release bundle %s/%s: %w", name, version, err)
	}
	var sites []Site
	err := d.Store.Tx(ctx, func(ctx context.Context) error {
		active, err := d.active(ctx, name, version)
		if err != nil || len(active) == 0 {
			return err
		}
		if err := d.Authoriser.Check(ctx, p, d.located(ctx, active), ActionDistribute); err != nil {
			return err //nolint:wrapcheck // the typed refusal carries its status
		}
		now := d.now()
		seen := map[string]bool{}
		touched := map[int64]bool{}
		for _, j := range active {
			if j.Stream != "" {
				if err := d.Transport.Cancel(ctx, j.Stream); err != nil && !errors.Is(err, kernel.ErrNotFound) {
					return fmt.Errorf("cancel %s: %w", j.Stream, err)
				}
			}
			j.Status, j.Finished, j.FilesInProgress = model.JobAborted, now, nil
			if err := d.Store.Distribution().PutJob(ctx, j); err != nil {
				return fmt.Errorf("record the abort of tracker %d to %s: %w", j.TrackerID, j.PeerInstanceID, err)
			}
			if err := d.jobEnded(ctx, j, now, p.Name); err != nil {
				return err
			}
			touched[j.TrackerID] = true
			if !seen[j.PeerInstanceID] {
				seen[j.PeerInstanceID] = true
				sites = append(sites, Site{ServiceID: j.PeerInstanceID, Name: j.SiteName, Type: SiteEdge})
			}
		}
		for id := range touched {
			if _, err := d.settle(ctx, id, now, p.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the callback names its failures
	}
	return sites, nil
}

// active lists the jobs of name/version's trackers that are not final.
func (d *Distributor) active(ctx context.Context, name, version string) ([]model.DistributionJob, error) {
	trackers, err := d.Store.Distribution().Trackers(ctx, name, version)
	if err != nil {
		return nil, fmt.Errorf("trackers of %s/%s: %w", name, version, err)
	}
	var out []model.DistributionJob
	for _, t := range trackers {
		jobs, err := d.Store.Distribution().Jobs(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("jobs of tracker %d: %w", t.ID, err)
		}
		for _, j := range jobs {
			if !j.Status.Final() {
				out = append(out, j)
			}
		}
	}
	return out, nil
}

// located is the targets of jobs with each edge's location as it now
// reports it, for the destination check; an edge no longer listed keeps
// the site name its job recorded.
func (d *Distributor) located(ctx context.Context, jobs []model.DistributionJob) []model.DistributionTarget {
	out := make([]model.DistributionTarget, 0, len(jobs))
	for _, j := range jobs {
		t := model.DistributionTarget{PeerInstanceID: j.PeerInstanceID, SiteName: j.SiteName}
		if e, err := d.Peers.Edge(ctx, j.PeerInstanceID); err == nil {
			t.SiteName, t.CityName, t.CountryCode = e.SiteName, e.CityName, e.CountryCode
		}
		out = append(out, t)
	}
	return out
}

// EdgeNodes lists the edges, this instance first when includeSource is
// set, capped at limit when it is positive. p must be authenticated.
func (d *Distributor) EdgeNodes(ctx context.Context, p kernel.Principal, includeSource bool, limit int) ([]Site, error) {
	if p.Anonymous || p.Name == "" {
		return nil, kernel.ErrUnauthenticated
	}
	var out []Site
	if includeSource {
		self, err := d.Peers.Self(ctx)
		if err != nil {
			return nil, fmt.Errorf("this instance's report: %w", err)
		}
		out = append(out, Site{ServiceID: cmp.Or(self.InstanceID, d.InstanceID), Name: self.SiteName, Type: SiteArtifactory})
	}
	edges, err := d.targets(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, sitesOf(edges)...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
