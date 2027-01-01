package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// DefaultBatch is how many files a promotion places in one transaction.
const DefaultBatch = 100

// errSettled stops a run whose promotion is gone or has ended: there is
// nothing left to do.
var errSettled = errors.New("the promotion is no longer running")

// errNotReady is a version whose copy another run has not finished; the
// queue tries again.
var errNotReady = errors.New("the release bundle version is still being copied")

// failure ends a promotion for good, with the message its record gets and,
// where that may hold a fault's own text, the one it is announced with.
type failure struct{ message, told string }

func (f *failure) Error() string { return f.message }

// told is what the failure of a promotion of k for err is announced with.
// The announcement is sent to other systems, and an error may name a path
// on disk or a statement of the database, so only what a client is answered
// is repeated.
func told(k model.VersionKey, err error) string {
	var (
		failed *failure
		typed  *apierror.Error
	)
	switch {
	case errors.As(err, &failed) && failed.told != "":
		return failed.told
	case errors.As(err, &failed):
		return failed.message
	case errors.As(err, &typed) && typed.Status < http.StatusInternalServerError:
		return typed.Error()
	}
	return "Promotion of Release Bundle " + k.String() + " failed"
}

// Snapshot copies a version's files into its folder:
// bundlev2.Snapshotter.Run.
type Snapshot interface {
	Run(ctx context.Context, k model.VersionKey) error
}

// Promoter places the files of a promotion at its targets (research 47,
// "Promotion"), by SHA-256 from the blob store, so that a source deleted
// since the version was created changes nothing.
type Promoter struct {
	Store        port.Store
	Items        artifactsapi.BundleItems
	Stages       accessapi.Stages
	Repositories Repositories
	// Snapshot finishes the copy of a draft the promotion made final.
	Snapshot Snapshot
	// Evidence records a promotion that completes.
	Evidence bundlev2.EvidenceWriter
	// BaseURL is the server's configured base URL, which the evidence
	// names; nil is none.
	BaseURL func(context.Context) string
	// Batch bounds a transaction; DefaultBatch when zero or less.
	Batch int
	// Now is the clock the end of a promotion is announced by; nil means
	// time.Now.
	Now func() time.Time
	Log *slog.Logger
}

func (p Promoter) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p Promoter) log() *slog.Logger {
	if p.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.Log
}

// Handle is the PromoteKind handler. The queue parks an item after its last
// attempt and never runs it again, so a promotion must not be left STARTED
// then: when Run fails on the final attempt the promotion is marked FAILED
// with the error's text, as it is at once for a failure no retry clears.
func (p Promoter) Handle(ctx context.Context, item work.WorkItem) error {
	runErr := p.Run(ctx, item.Key)
	if runErr == nil || !item.FinalAttempt || errors.Is(runErr, work.ErrPermanent) {
		return runErr
	}
	// Run has read the key, so it is one.
	k, created, _ := parseKey(item.Key)
	if err := p.fail(ctx, k, created, runErr); err != nil {
		// The promotion stays STARTED: the item is parked with both errors.
		return errors.Join(runErr, err)
	}
	return runErr
}

// Run places the files of the promotion key names and marks it COMPLETED,
// or FAILED when it meets something no retry clears: other content at a
// target under a strategy that keeps it, content the blob store no longer
// holds, a target that refuses the file, a version that is not COMPLETED.
// Any other error is returned with the promotion still STARTED, for the
// queue to run the item again.
//
// It is safe to repeat and to run twice at once, which a request that
// waits and the queue do: each batch runs under the version's lock and
// continues from the rows already recorded, and a run that finds the
// promotion ended does nothing. nil when the promotion is gone or ended.
func (p Promoter) Run(ctx context.Context, key string) error {
	k, created, ok := parseKey(key)
	if !ok {
		return fmt.Errorf("%w: promotion request %q is not a promotion", work.ErrPermanent, key)
	}
	err := p.run(ctx, k, created)
	var failed *failure
	switch {
	case errors.Is(err, errSettled):
		return nil
	case errors.As(err, &failed):
		return p.fail(ctx, k, created, failed)
	case permanent(err):
		return p.fail(ctx, k, created, err)
	}
	return err
}

// permanent reports whether err is a refusal a retry would meet again: an
// answer to a client, content that is gone, or what a target says of a
// file it cannot take.
func permanent(err error) bool {
	var typed *apierror.Error
	if errors.As(err, &typed) {
		return typed.Status < http.StatusInternalServerError
	}
	return errors.Is(err, artifactsapi.ErrNoContent) || errors.Is(err, kernel.ErrNotFound) ||
		errors.Is(err, kernel.ErrInvalid) || errors.Is(err, kernel.ErrConflict) || errors.Is(err, kernel.ErrForbidden)
}

func (p Promoter) run(ctx context.Context, k model.VersionKey, created time.Time) error {
	rec, err := p.started(ctx, k, created)
	if err != nil {
		return err
	}
	v, err := p.ready(ctx, rec)
	if err != nil {
		return err
	}
	placements, err := p.plan(ctx, v, rec)
	if err != nil {
		return err
	}
	// Both before the transactions: the key pair cannot be created inside
	// one, and the base URL is read from another module's settings.
	if err := p.Evidence.Prepare(ctx, rec.KeyName); err != nil {
		return err //nolint:wrapcheck // the signer names the pair
	}
	baseURL := ""
	if p.BaseURL != nil {
		baseURL = p.BaseURL(ctx)
	}
	batch := p.Batch
	if batch <= 0 {
		batch = DefaultBatch
	}
	prepared := false
	for {
		done, err := p.step(ctx, k, created, placements, batch, baseURL)
		switch {
		case errors.Is(err, bundlev2.ErrNoPair) && !prepared:
			// The pair was deleted after it was prepared. Once is enough:
			// a pair that goes again is deleted on purpose.
			prepared = true
			if err := p.Evidence.Prepare(ctx, rec.KeyName); err != nil {
				return err //nolint:wrapcheck // the signer names the pair
			}
		case err != nil || done:
			return err
		}
	}
}

// step runs one transaction of the promotion k created at created: the next
// batch of placements, and with the last one what ends the promotion. It
// reports whether that was the last.
func (p Promoter) step(
	ctx context.Context, k model.VersionKey, created time.Time, placements []placement, batch int, baseURL string,
) (bool, error) {
	done := false
	err := p.Store.Tx(ctx, func(ctx context.Context) error {
		done = false
		cur, err := p.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return errSettled
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case cur.Status != model.VersionCompleted:
			return &failure{message: notPromotable(cur.Status).Error()}
		}
		rec, err := p.started(ctx, k, created)
		if err != nil {
			return err
		}
		// Each placement gives one row, in a fixed order, so the rows
		// recorded say where an earlier run stopped.
		_, n, err := p.Store.Promotions().Files(ctx, k, created, port.Window{Limit: 1})
		if err != nil {
			return fmt.Errorf("files of the promotion of release bundle %s: %w", k, err)
		}
		end := min(n+batch, len(placements))
		if n < end {
			rows := make([]model.PromotedFile, 0, end-n)
			for _, pl := range placements[n:end] {
				row, err := p.put(ctx, cur, rec, pl)
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			if err := p.Store.Promotions().AddFiles(ctx, k, created, rows); err != nil {
				return fmt.Errorf("record the files of the promotion of release bundle %s: %w", k, err)
			}
		}
		if end < len(placements) {
			return nil
		}
		done = true
		return p.finish(ctx, cur, rec, baseURL)
	})
	return done, err //nolint:wrapcheck // the callback names its failures
}

// started reads the promotion while it is STARTED; errSettled when it is
// gone or has ended.
func (p Promoter) started(ctx context.Context, k model.VersionKey, created time.Time) (model.Promotion, error) {
	rec, err := p.Store.Promotions().Get(ctx, k, created)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Promotion{}, errSettled
	case err != nil:
		return model.Promotion{}, fmt.Errorf("read the promotion of release bundle %s: %w", k, err)
	case rec.Status != model.PromotionStarted:
		return model.Promotion{}, errSettled
	}
	return rec, nil
}

// ready returns the version of rec once it is COMPLETED. A draft the
// promotion made final is STARTED until its files are copied: the copy is
// run here, which is safe beside the queue's run of it, so that a request
// that waits does not depend on the queue. A version that is not COMPLETED
// after that fails the promotion, with the version's own message when its
// copy failed.
func (p Promoter) ready(ctx context.Context, rec model.Promotion) (model.Version, error) {
	k := rec.Key
	read := func() (model.Version, error) {
		v, err := p.Store.Versions().Get(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return v, errSettled
		case err != nil:
			return v, fmt.Errorf("read release bundle %s: %w", k, err)
		}
		return v, nil
	}
	v, err := read()
	if err != nil {
		return v, err
	}
	if v.Status == model.VersionStarted && rec.FinalizedDraft {
		// A copy that failed for good has marked the version FAILED, which
		// the read below finds.
		if err := p.Snapshot.Run(ctx, k); err != nil && !errors.Is(err, work.ErrPermanent) {
			return v, fmt.Errorf("snapshot of release bundle %s: %w", k, err)
		}
		if v, err = read(); err != nil {
			return v, err
		}
	}
	switch {
	case v.Status == model.VersionCompleted:
		return v, nil
	case v.Status == model.VersionStarted:
		return v, errNotReady
	case v.Status == model.VersionFailed && len(v.Messages) > 0:
		return v, &failure{message: v.Messages[0], told: notPromotable(v.Status).Error()}
	}
	return v, &failure{message: notPromotable(v.Status).Error()}
}

// plan pairs the files of the promotion with the targets its record names,
// as the request did. A target that is gone fails the promotion: the rows
// already recorded are counted against this list, so it must not shrink.
func (p Promoter) plan(ctx context.Context, v model.Version, rec model.Promotion) ([]placement, error) {
	all, err := p.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, fmt.Errorf("repositories of stage %s: %w", rec.Stage, err)
	}
	byKey := make(map[string]repo.Config, len(all))
	for _, c := range all {
		byKey[c.Key] = c
	}
	targets := make([]repo.Config, 0, len(rec.IncludedRepositories))
	for _, key := range rec.IncludedRepositories {
		c, ok := byKey[key]
		if !ok {
			return nil, &failure{message: "Target repository " + key + " does not exist"}
		}
		targets = append(targets, c)
	}
	files, err := versionFiles(ctx, p.Store, v.Key)
	if err != nil {
		return nil, err
	}
	placements, _, _ := place(selected(files, rec.IncludedPaths, rec.ExcludedPaths), targets)
	return placements, nil
}

// properties are what a placed file gets: the file's recorded properties
// and the ones the promotion adds, a key in both taking the added values.
func properties(f model.VersionFile, added []model.Property) map[string][]string {
	out := make(map[string][]string, len(f.Properties)+len(added)+1)
	for _, set := range [][]model.Property{f.Properties, added} {
		for _, prop := range set {
			out[prop.Key] = append([]string{}, prop.Values...)
		}
	}
	return out
}

// overwrittenBy is the value of model.OverwrittenByProperty for a file a
// promotion of v replaced.
func overwrittenBy(v model.Version) string {
	project := v.ProjectKey
	if project == "" {
		project = defaultProject
	}
	return project + "/" + v.Key.Name + ":" + v.Key.Version
}

// same reports whether r is the promotion k created at created.
func same(r model.Promotion, k model.VersionKey, created time.Time) bool {
	return r.Key == k && r.Created.Equal(created)
}

// put brings one file to its target and returns the row that records it.
//
//   - Nothing at the path: the file is stored.
//   - The same content: the file stays and its properties are replaced, as
//     captured. The row says placed only when a live promotion that placed
//     the file still holds it, so that a file that was there before any
//     promotion outlives them all.
//   - Other content: refused, unless the strategy is "all". Then every
//     other promotion's row at the path is marked first and the file
//     replaced after, rows before files, so that the path's protection,
//     which is answered from the rows in this transaction, does not refuse
//     the module's own write.
func (p Promoter) put(ctx context.Context, v model.Version, rec model.Promotion, pl placement) (model.PromotedFile, error) {
	repository, path := pl.target.Key, pl.file.Path
	at := repository + "/" + path
	row := model.PromotedFile{
		Repository: repository, Path: path, SHA256: pl.file.SHA256, PackageType: pl.file.PackageType, Placed: true,
	}
	props := properties(pl.file, rec.Properties)
	sha, err := p.Items.SHA256(ctx, repository, path)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return row, fmt.Errorf("read %s: %w", at, err)
	case sha == row.SHA256:
		if row.Placed, err = p.placedAt(ctx, rec, row); err != nil {
			return row, err
		}
		if err := p.Items.SetProperties(ctx, repository, path, props); err != nil {
			return row, fmt.Errorf("properties of %s: %w", at, err)
		}
		return row, nil
	case rec.OverwriteStrategy != model.OverwriteAll:
		return row, conflict(at, rec.OverwriteStrategy)
	default:
		if err := p.Store.Promotions().MarkOverwritten(ctx, repository, path, rec.Key, rec.Created); err != nil {
			return row, fmt.Errorf("promotions at %s: %w", at, err)
		}
		props[model.OverwrittenByProperty] = []string{overwrittenBy(v)}
	}
	err = p.Items.Put(ctx, artifactsapi.BundlePut{
		Repository: repository, Path: path, SHA256: row.SHA256, Properties: props,
	})
	if err != nil {
		return row, fmt.Errorf("store %s: %w", at, err)
	}
	return row, nil
}

// placedAt reports whether the file at row's path, which has the content
// row names, is there because a live promotion other than rec placed it. A
// row for a file that is not says so, and then no promotion removes it.
func (p Promoter) placedAt(ctx context.Context, rec model.Promotion, row model.PromotedFile) (bool, error) {
	others, err := p.Store.Promotions().At(ctx, row.Repository, row.Path)
	if err != nil {
		return false, fmt.Errorf("promotions at %s/%s: %w", row.Repository, row.Path, err)
	}
	for _, o := range others {
		if !same(o.Promotion, rec.Key, rec.Created) && o.Promotion.Status.Live() &&
			o.File.Holds() && o.File.Placed && o.File.SHA256 == row.SHA256 {
			return true, nil
		}
	}
	return false, nil
}

// files reads every file the promotion lists, marked ones included.
func (p Promoter) files(ctx context.Context, k model.VersionKey, created time.Time) ([]model.PromotedFile, error) {
	var rows []model.PromotedFile
	for {
		page, total, err := p.Store.Promotions().Files(ctx, k, created, port.Window{Offset: len(rows), Limit: filesPage})
		if err != nil {
			return nil, fmt.Errorf("files of the promotion of release bundle %s: %w", k, err)
		}
		rows = append(rows, page...)
		if len(page) == 0 || len(rows) >= total {
			return rows, nil
		}
	}
}

// removable returns the files among rows that go with the promotion k
// created at created: those it placed and still held, unless another live
// promotion holds the same content at the path. A path that holds other
// content by now is not the promotion's file, and stays. It changes
// nothing, so a caller can ask a permission on each file before any goes.
func (p Promoter) removable(
	ctx context.Context, k model.VersionKey, created time.Time, rows []model.PromotedFile,
) ([]model.PromotedFile, error) {
	var out []model.PromotedFile
	for _, f := range rows {
		if !f.Placed || !f.Holds() {
			continue
		}
		at := f.Repository + "/" + f.Path
		others, err := p.Store.Promotions().At(ctx, f.Repository, f.Path)
		if err != nil {
			return nil, fmt.Errorf("promotions at %s: %w", at, err)
		}
		held := false
		for _, o := range others {
			if !same(o.Promotion, k, created) && o.Promotion.Status.Live() && o.File.Holds() && o.File.SHA256 == f.SHA256 {
				held = true
			}
		}
		if held {
			continue
		}
		sha, err := p.Items.SHA256(ctx, f.Repository, f.Path)
		switch {
		case errors.Is(err, kernel.ErrNotFound), err == nil && sha != f.SHA256:
			continue
		case err != nil:
			return nil, fmt.Errorf("read %s: %w", at, err)
		}
		out = append(out, f)
	}
	return out, nil
}

// remove deletes the removable files among rows. The caller has dropped or
// marked the rows first: rows before files.
func (p Promoter) remove(ctx context.Context, k model.VersionKey, created time.Time, rows []model.PromotedFile) error {
	files, err := p.removable(ctx, k, created, rows)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := p.Items.Delete(ctx, f.Repository, f.Path); err != nil {
			return fmt.Errorf("remove %s/%s: %w", f.Repository, f.Path, err)
		}
	}
	return nil
}

// previous returns the newest COMPLETED promotion of rec's version created
// before rec, and whether there is one.
func (p Promoter) previous(ctx context.Context, rec model.Promotion) (model.Promotion, bool, error) {
	q := port.PromotionQuery{
		Repository: rec.Key.Repository, Name: rec.Key.Name, Version: rec.Key.Version,
		Window: port.Window{Limit: filesPage},
	}
	for {
		page, total, err := p.Store.Promotions().List(ctx, q)
		if err != nil {
			return model.Promotion{}, false, fmt.Errorf("promotions of release bundle %s: %w", rec.Key, err)
		}
		for _, o := range page {
			if o.Status == model.PromotionCompleted && o.Created.Before(rec.Created) {
				return o, true, nil
			}
		}
		q.Offset += len(page)
		if len(page) == 0 || q.Offset >= total {
			return model.Promotion{}, false, nil
		}
	}
}

// finish ends the promotion rec in the transaction that recorded its last
// file: it is COMPLETED, a move takes the files of the version's previous
// promotion, the evidence of the promotion is stored, and the version gets
// the stage of its newest COMPLETED promotion.
//
// A move marks every row of the previous promotion, and that promotion
// MOVED, before it removes a file: rows before files. All its files are
// taken, also when this promotion placed fewer, as captured; one that this
// promotion, or another live one, holds at the same path stays.
func (p Promoter) finish(ctx context.Context, v model.Version, rec model.Promotion, baseURL string) error {
	k := rec.Key
	if rec.Operation == model.PromotionMove {
		prev, found, err := p.previous(ctx, rec)
		if err != nil {
			return err
		}
		if found {
			rows, err := p.files(ctx, k, prev.Created)
			if err != nil {
				return err
			}
			if err := p.Store.Promotions().MarkMoved(ctx, k, prev.Created, rec.Created); err != nil {
				return fmt.Errorf("move the promotion of release bundle %s: %w", k, err)
			}
			prev.Status = model.PromotionMoved
			if err := p.Store.Promotions().Update(ctx, prev); err != nil {
				return fmt.Errorf("move the promotion of release bundle %s: %w", k, err)
			}
			if err := p.remove(ctx, k, prev.Created, rows); err != nil {
				return err
			}
		}
	}
	rec.Status = model.PromotionCompleted
	if err := p.Store.Promotions().Update(ctx, rec); err != nil {
		return fmt.Errorf("complete the promotion of release bundle %s: %w", k, err)
	}
	if err := p.Evidence.Write(ctx, k, evidenceOf(rec, baseURL)); err != nil {
		return err //nolint:wrapcheck // the writer names the evidence and the version
	}
	if err := stage(ctx, p.Store, p.Stages, v); err != nil {
		return err
	}
	return events.EmitPromotion(ctx, p.Store, releasesapi.ReleaseBundleV2PromotionCompleted, rec, v.ProjectKey, "", p.now()) //nolint:wrapcheck // names the event
}

// stage writes the stage fields of the version v from its newest COMPLETED
// promotion: the stage, the promotion's time and the release status, which
// is RELEASED only while that stage is the release stage of the lifecycle
// of the version's project. A version without such a promotion has none.
func stage(ctx context.Context, store port.Store, stages accessapi.Stages, v model.Version) error {
	latest, err := store.Promotions().Latest(ctx, v.Key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "", time.Time{}, model.PreRelease
	case err != nil:
		return fmt.Errorf("latest promotion of release bundle %s: %w", v.Key, err)
	default:
		v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = latest.Stage, latest.Created, model.PreRelease
		lc, err := stages.Lifecycle(ctx, v.ProjectKey)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return fmt.Errorf("lifecycle of project %q: %w", v.ProjectKey, err)
		case lc.ReleaseStage == latest.Stage:
			v.ReleaseStatus = model.Released
		}
	}
	if err := store.Versions().Update(ctx, v); err != nil {
		return fmt.Errorf("stage of release bundle %s: %w", v.Key, err)
	}
	return nil
}

// fail ends the promotion k created at created as FAILED with the text of
// cause: its rows are dropped, then the files it placed are removed (rows
// before files), and the version's stage stays as it was. Content an "all"
// replacement overwrote is not put back. A promotion that is gone or has
// ended is left as it is.
func (p Promoter) fail(ctx context.Context, k model.VersionKey, created time.Time, cause error) error {
	message := cause.Error()
	p.log().WarnContext(ctx, "a release bundle promotion failed",
		"repository", k.Repository, "bundle", k.Name, "version", k.Version, "cause", message)
	err := p.Store.Tx(ctx, func(ctx context.Context) error {
		v, err := p.Store.Versions().GetForUpdate(ctx, k)
		if err != nil {
			if errors.Is(err, kernel.ErrNotFound) {
				return errSettled
			}
			return fmt.Errorf("read release bundle %s: %w", k, err)
		}
		rec, err := p.started(ctx, k, created)
		if err != nil {
			return err
		}
		rows, err := p.files(ctx, k, created)
		if err != nil {
			return err
		}
		if err := p.Store.Promotions().DropFiles(ctx, k, created); err != nil {
			return fmt.Errorf("drop the files of the promotion of release bundle %s: %w", k, err)
		}
		if err := p.remove(ctx, k, created, rows); err != nil {
			return err
		}
		rec.Status, rec.Messages = model.PromotionFailed, []string{message}
		if err := p.Store.Promotions().Update(ctx, rec); err != nil {
			return fmt.Errorf("fail the promotion of release bundle %s: %w", k, err)
		}
		return events.EmitPromotion(ctx, p.Store, releasesapi.ReleaseBundleV2PromotionFailed, rec, v.ProjectKey, told(k, cause), p.now()) //nolint:wrapcheck // names the event
	})
	if errors.Is(err, errSettled) {
		return nil
	}
	return err //nolint:wrapcheck // the callback names its failures
}
