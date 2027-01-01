package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// PromoteKind is the work item that places a promotion's files, keyed
// "<repository>/<name>/<version>/<created millis>" (Key).
const PromoteKind = "releases.promote-bundle"

// defaultProject is the project key the captured texts give a bundle that
// belongs to no project.
const defaultProject = "default"

// Finalizer makes a draft final inside the transaction in ctx:
// bundlev2.Service.Finalize.
type Finalizer interface {
	Finalize(ctx context.Context, k model.VersionKey, keyName string) (model.Version, error)
}

// Repositories lists the repositories a stage's targets are chosen from.
type Repositories interface {
	List(ctx context.Context, f artifactsapi.RepoFilter) ([]repo.Config, error)
}

// Enqueuer is the work queue a promotion joins its item to.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// Service is the request side of promotion; Promoter is the work side.
type Service struct {
	Store        port.Store
	Items        artifactsapi.BundleItems
	Authority    authority.Authority
	Stages       accessapi.Stages
	Repositories Repositories
	Signer       bundlev2.Signer
	Finalizer    Finalizer
	Work         Enqueuer
	// Promoter runs a promotion the request waits for.
	Promoter Promoter
	// Evidence removes the evidence of a promotion that is deleted or
	// rolled back.
	Evidence bundlev2.EvidenceWriter
	// InstanceID is a record's service id.
	InstanceID string
	// Now is the clock a promotion's creation time is read from; nil means
	// time.Now.
	Now func() time.Time
}

// PromoteRequest is a promotion whose form has been checked.
type PromoteRequest struct {
	Key   model.VersionKey
	Stage string
	// Operation is model.PromotionCopy or model.PromotionMove.
	Operation string
	// OverwriteStrategy is as sent, "" for none: a value that is no
	// strategy is refused only once the targets are known, with a record.
	OverwriteStrategy string
	// KeyName is the signing header's, "" for the default pair.
	KeyName                                    string
	IncludedRepositories, ExcludedRepositories []string
	IncludedSourcePaths, ExcludedSourcePaths   []string
	Properties                                 []model.Property
	// Sync answers once the files are placed, where the default answers
	// once the promotion is recorded.
	Sync bool
}

// refusal is an answer with the kind of failure it is, so that a caller
// can tell a missing permission from the other refusals.
type refusal struct {
	answer *apierror.Error
	kind   error
}

func (r *refusal) Error() string { return r.answer.Error() }

func (r *refusal) Unwrap() []error { return []error{r.answer, r.kind} }

func forbidden(text string) error {
	return &refusal{answer: apierror.New(http.StatusForbidden, text), kind: kernel.ErrForbidden}
}

func badRequest(text string) error { return apierror.New(http.StatusBadRequest, text) }

// PromotionNotFound is the captured answer for a promotion that is not
// recorded; created is the creation time as the request gave it.
func PromotionNotFound(k model.VersionKey, created time.Time) error {
	return apierror.New(http.StatusNotFound, "Promotion record not found, repository: "+k.Repository+
		", name: "+k.Name+", version: "+k.Version+", created: "+strconv.FormatInt(created.UnixMilli(), 10))
}

// errNoAudit is the captured answer of a status read for a promotion that
// is not recorded.
var errNoAudit = apierror.New(http.StatusNotFound, "No audit record was found")

// Key is the key of a promotion's work item.
func Key(k model.VersionKey, created time.Time) string {
	return k.Repository + "/" + k.Name + "/" + k.Version + "/" + strconv.FormatInt(created.UnixMilli(), 10)
}

// parseKey reads a work item's key. No part holds a slash: a repository
// key, a bundle name and a version cannot.
func parseKey(key string) (model.VersionKey, time.Time, bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return model.VersionKey{}, time.Time{}, false
	}
	millis, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return model.VersionKey{}, time.Time{}, false
	}
	return model.VersionKey{Repository: parts[0], Name: parts[1], Version: parts[2]}, time.UnixMilli(millis).UTC(), true
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return model.Millis(s.Now())
	}
	return model.Millis(time.Now())
}

// allowed asks d the two permissions a promotion needs on the bundle, Read
// and then distribute, each with its captured refusal. The texts name the
// bundle and never the version, so they are the same for a version that
// exists and one that does not.
func allowed(d accessapi.Decider, k model.VersionKey) error {
	at := k.Repository + "/" + k.Name
	if authority.AllowBy(d, k, authority.Read) != nil {
		return forbidden("No permission to read a Release Bundle in path: " + at)
	}
	if authority.AllowBy(d, k, authority.Promote) != nil {
		return forbidden("No permission to distribute a Release Bundle in path: " + at)
	}
	return nil
}

// notPromotable is the captured refusal of a version whose status takes no
// promotion.
func notPromotable(status model.VersionStatus) error {
	return badRequest("Invalid Release Bundle status: " + string(status) + " for promotion")
}

// strategyOf reads an overwrite strategy: "" is disabled, and a value that
// is none of the three is not known.
func strategyOf(sent string) (string, bool) {
	switch sent {
	case "":
		return model.OverwriteDisabled, true
	case model.OverwriteDisabled, model.OverwriteLatest, model.OverwriteAll:
		return sent, true
	}
	return sent, false
}

// conflict is the captured refusal of a target path that holds other
// content under a strategy that does not replace it.
func conflict(at, strategy string) error {
	return apierror.New(http.StatusConflict, "Target artifact already exists, path: "+at+
		", can't be overwritten due to overwrite strategy: "+strings.ToUpper(strategy))
}

// Promote records a promotion of r.Key to r.Stage and queues the work that
// places its files; with r.Sync it runs that work before it answers. It
// returns the record as it then is.
//
// The order of the refusals is the captured one where it was captured: the
// permissions on the bundle, then the version and its status, the signing
// key, the stage, the targets and the files. None of those leaves a record.
// A draft is made final before the stage is looked at, so a promotion that
// is then refused leaves it final. An overwrite strategy that is none, a
// missing right on a target path and other content at one leave a FAILED
// record with the refusal as its message; the first is answered in both
// modes, the other two only to a request that waits, since JFrog finds
// them in the work a request that does not wait has already left.
func (s Service) Promote(ctx context.Context, r PromoteRequest) (model.Promotion, error) {
	k := r.Key
	d, _ := accessapi.DeciderFrom(ctx)
	if err := allowed(d, k); err != nil {
		return model.Promotion{}, err
	}
	v, err := s.version(ctx, k)
	if err != nil {
		return model.Promotion{}, err
	}
	if v.Status != model.VersionCompleted && !v.Draft() {
		return model.Promotion{}, notPromotable(v.Status)
	}
	draft := v.Draft()
	if err := s.key(ctx, v, r.KeyName); err != nil {
		return model.Promotion{}, err
	}
	if draft {
		if err := s.finalize(ctx, k, r.KeyName); err != nil {
			return model.Promotion{}, err
		}
	}
	if err := s.inLifecycle(ctx, v.ProjectKey, r.Stage); err != nil {
		return model.Promotion{}, err
	}
	placements, targets, err := s.plan(ctx, v, r)
	if err != nil {
		return model.Promotion{}, err
	}
	p := model.Promotion{
		Key: k, Stage: r.Stage, Operation: r.Operation, Status: model.PromotionStarted,
		IncludedRepositories: targets, ExcludedRepositories: r.ExcludedRepositories,
		Properties: r.Properties, KeyName: r.KeyName, ServiceID: s.InstanceID,
		IncludedPaths: r.IncludedSourcePaths, ExcludedPaths: r.ExcludedSourcePaths,
		FinalizedDraft: draft,
	}
	if p.KeyName == "" {
		// The record names the pair that signed the version: a draft made
		// final without a header is signed with the pair it was drafted
		// with.
		p.KeyName = model.DefaultKeyName
		if draft && v.KeyName != "" {
			p.KeyName = v.KeyName
		}
	}
	strategy, known := strategyOf(r.OverwriteStrategy)
	p.OverwriteStrategy = strategy
	var unknown error
	if !known {
		unknown = badRequest("Invalid promotion overwrite strategy type was provided: " + r.OverwriteStrategy)
	}
	// failure is a refusal that leaves the record FAILED: the transaction
	// commits the record, and the refusal is answered after it. Each
	// attempt of the transaction starts from the request's record again.
	request := p
	var failure error
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		p, failure, err = s.record(ctx, request, placements, draft, unknown)
		return err
	})
	switch {
	case err != nil:
		return model.Promotion{}, err //nolint:wrapcheck // record names its failures
	case failure != nil && (r.Sync || !known):
		return p, failure
	case failure != nil || !r.Sync:
		return p, nil
	}
	return s.wait(ctx, p)
}

// record writes the promotion p and queues its work, inside the transaction
// in ctx and under the version's lock, after asking the caller's authority
// as it is now. unknown is the refusal of an overwrite strategy that is
// none, nil for one that is known: then the caller's rights on the targets
// and what the targets hold are looked at. It returns the record as
// written, and the refusal that left it FAILED, if one did: such a record
// has no work.
func (s Service) record(
	ctx context.Context, p model.Promotion, placements []placement, draft bool, unknown error,
) (rec model.Promotion, failure, err error) {
	k := p.Key
	now, err := s.Authority.Current(ctx)
	if err != nil {
		return p, nil, err //nolint:wrapcheck // a typed refusal, or the authority's own fault
	}
	if err := allowed(now, k); err != nil {
		return p, nil, err
	}
	cur, err := s.Store.Versions().GetForUpdate(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return p, nil, bundlev2.RecordNotFound(k) //nolint:wrapcheck // the captured answer
	case err != nil:
		return p, nil, fmt.Errorf("read release bundle %s: %w", k, err)
	// A version this request found a draft is STARTED until its copy
	// ends, and the work waits for that. Any other STARTED version is
	// one somebody is still creating.
	case cur.Status != model.VersionCompleted && (cur.Status != model.VersionStarted || !draft):
		return p, nil, notPromotable(cur.Status)
	}
	p.SourceStage = cur.CurrentStage
	if caller, ok := kernel.FromContext(ctx); ok {
		p.CreatedBy = caller.Name
	}
	if p.Created, err = s.free(ctx, k); err != nil {
		return p, nil, err
	}
	failure = unknown
	if failure == nil {
		if failure = s.check(ctx, now, p, placements); failure != nil && !refused(failure) {
			return p, nil, failure
		}
	}
	if failure != nil {
		p.Status, p.Messages = model.PromotionFailed, []string{failure.Error()}
	}
	if err := s.Store.Promotions().Create(ctx, p); err != nil {
		return p, nil, fmt.Errorf("record the promotion of release bundle %s: %w", k, err)
	}
	if err := events.EmitPromotion(ctx, s.Store, releasesapi.ReleaseBundleV2PromotionStarted, p, cur.ProjectKey, "", p.Created); err != nil {
		return p, nil, err //nolint:wrapcheck // names the event
	}
	if failure != nil {
		err := events.EmitPromotion(ctx, s.Store, releasesapi.ReleaseBundleV2PromotionFailed, p, cur.ProjectKey, failure.Error(), p.Created)
		return p, failure, err //nolint:wrapcheck // as above
	}
	if err := s.Work.Enqueue(ctx, PromoteKind, Key(k, p.Created), nil); err != nil {
		return p, nil, fmt.Errorf("queue the promotion of release bundle %s: %w", k, err)
	}
	return p, nil, nil
}

// wait runs the work of the recorded promotion p for a request that waits,
// and returns the record as it then is: with the first message of a
// promotion that failed as a 409.
func (s Service) wait(ctx context.Context, p model.Promotion) (model.Promotion, error) {
	k := p.Key
	if err := s.Promoter.Run(ctx, Key(k, p.Created)); err != nil {
		return p, fmt.Errorf("promotion of release bundle %s: %w", k, err)
	}
	done, err := s.Store.Promotions().Get(ctx, k, p.Created)
	switch {
	case err != nil:
		return p, fmt.Errorf("read the promotion of release bundle %s: %w", k, err)
	case done.Status == model.PromotionFailed:
		return done, apierror.New(http.StatusConflict, firstMessage(done))
	}
	return done, nil
}

// firstMessage is what a failed promotion is answered with.
func firstMessage(p model.Promotion) string {
	if len(p.Messages) == 0 {
		return "Promotion of Release Bundle " + p.Key.String() + " failed"
	}
	return p.Messages[0]
}

// version reads k, or answers the captured 404.
func (s Service) version(ctx context.Context, k model.VersionKey) (model.Version, error) {
	v, err := s.Store.Versions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Version{}, bundlev2.RecordNotFound(k) //nolint:wrapcheck // the captured answer
	case err != nil:
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	return v, nil
}

// key checks the pair the request names. For a draft it is the pair the
// finalize signs with, the request's or else the draft's own, and the
// default pair is created when it is that one and missing: the finalize
// only reads the pair, and a pair cannot be created inside its
// transaction. For any other version nothing is created.
func (s Service) key(ctx context.Context, v model.Version, keyName string) error {
	if !v.Draft() {
		_, err := s.Signer.Resolve(ctx, keyName)
		return err //nolint:wrapcheck // the signer's typed refusal
	}
	if keyName == "" && v.KeyName != model.DefaultKeyName {
		keyName = v.KeyName
	}
	_, err := s.Signer.Prepare(ctx, keyName)
	return err //nolint:wrapcheck // as above
}

// finalize makes the draft k final in a transaction of its own, after
// asking the caller's authority as it is now. A draft another request made
// final meanwhile is no failure: the version is final either way.
func (s Service) finalize(ctx context.Context, k model.VersionKey, keyName string) error {
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		now, err := s.Authority.Current(ctx)
		if err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		if err := allowed(now, k); err != nil {
			return err
		}
		_, err = s.Finalizer.Finalize(ctx, k, keyName)
		return err //nolint:wrapcheck // the finalize names its failures
	})
	// ErrNotDraft wraps the forbidden sentinel, so it is matched by itself
	// and never by its kind.
	if errors.Is(err, bundlev2.ErrNotDraft) {
		return nil
	}
	return err //nolint:wrapcheck // as above
}

// inLifecycle refuses a stage that is not in the lifecycle of the bundle's
// project. Stage names are compared with regard to case, as captured, which
// is why accessapi.Stages.InLifecycle is not asked.
func (s Service) inLifecycle(ctx context.Context, project, stage string) error {
	lc, err := s.Stages.Lifecycle(ctx, project)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("lifecycle of project %q: %w", project, err)
	case stage == lc.ReleaseStage:
		return nil
	default:
		for _, name := range lc.PromoteStages {
			if name == stage {
				return nil
			}
		}
	}
	if project == "" {
		project = defaultProject
	}
	return badRequest("Stage: " + stage + " is not a part of project: " + project + " lifecycle")
}

// free returns the creation time of a new promotion of k: now, moved
// forward a millisecond at a time while the version has a promotion of that
// time. The caller holds the version's lock, so no other promotion of k is
// being created.
func (s Service) free(ctx context.Context, k model.VersionKey) (time.Time, error) {
	for created := s.now(); ; created = created.Add(time.Millisecond) {
		_, err := s.Store.Promotions().Get(ctx, k, created)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return created, nil
		case err != nil:
			return time.Time{}, fmt.Errorf("read the promotions of release bundle %s: %w", k, err)
		}
	}
}

// refused reports whether err is an answer to the client and no fault.
func refused(err error) bool {
	var typed *apierror.Error
	return errors.As(err, &typed)
}

// check asks the caller's rights on every target path and looks at what
// each holds, in the order the files are placed in, and returns the first
// refusal: a path needs write and annotate, whatever it holds, and delete
// as well to replace other content, which only the strategy "all" does.
// An error that is not refused is a fault of a read.
func (s Service) check(ctx context.Context, d accessapi.Decider, p model.Promotion, placements []placement) error {
	for _, pl := range placements {
		at := pl.target.Key + "/" + pl.file.Path
		may := func(a accessapi.Actions) bool {
			return d.Allows(accessapi.ResourceArtifact, pl.target, pl.file.Path, a)
		}
		if !may(accessapi.ActionWrite) {
			return forbidden("No permission to write an artifact in path: " + at)
		}
		if !may(accessapi.ActionAnnotate) {
			return forbidden("Promotion blocked: user '" + p.CreatedBy + "' lacks ANNOTATE permission on '" + at +
				"'. Existing artifact properties would be cleared. Grant ANNOTATE permission or use an account with sufficient privileges.")
		}
		sha, err := s.Items.SHA256(ctx, pl.target.Key, pl.file.Path)
		switch {
		case errors.Is(err, kernel.ErrNotFound), err == nil && sha == pl.file.SHA256:
		case err != nil:
			return fmt.Errorf("read %s: %w", at, err)
		case p.OverwriteStrategy != model.OverwriteAll:
			return conflict(at, p.OverwriteStrategy)
		case !may(accessapi.ActionDelete):
			return forbidden("No permission to overwrite an artifact in path: " + at)
		}
	}
	return nil
}
