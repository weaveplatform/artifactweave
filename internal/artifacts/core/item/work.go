package item

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Freshener brings derived work up to date before a reader reads what it
// derives; *work.Queue is one.
type Freshener interface {
	EnsureFresh(ctx context.Context, kind, key string) error
}

// ErrDuplicateKind reports two formats that claim one kind of work.
var ErrDuplicateKind = errors.New("item: two formats claim one kind of work")

// RegisterWork registers with q a handler for the reindex kinds every
// format shares and for every kind of derived work a format runs, each run
// through s, on a timer for the kinds s.Periodic names. Call it before
// q.Run, which leases only the kinds registered when it starts.
func (s *Service) RegisterWork(q *work.Queue) error {
	owners := map[string]reflect.Type{format.KindArchiveReindex: reflect.TypeOf(s)}
	if err := q.Handle(format.KindArchiveReindex, s.archiveReindexWork); err != nil {
		return fmt.Errorf("item: register %s: %w", format.KindArchiveReindex, err)
	}
	for _, kind := range []string{format.KindReindex, format.KindReindexNoProps, format.KindReindexPath} {
		// The service owns them, so a format that claims one is refused
		// as a second owner.
		owners[kind] = reflect.TypeOf(s)
		if err := q.Handle(kind, s.reindexWork); err != nil {
			return fmt.Errorf("item: register %s: %w", kind, err)
		}
	}
	for _, t := range repo.AllowedPackageTypes(repo.Local) {
		h := s.format(t)
		w, ok := h.(format.Worker)
		if !ok {
			continue
		}
		for _, kind := range w.WorkKinds() {
			if owner, seen := owners[kind]; seen {
				// One format serves several types, as Maven's serves four.
				// Types, not values: a handler need not be comparable.
				if owner != reflect.TypeOf(h) {
					return fmt.Errorf("%w: %q", ErrDuplicateKind, kind)
				}
				continue
			}
			owners[kind] = reflect.TypeOf(h)
			run := func(ctx context.Context, it work.WorkItem) error {
				return w.Work(ctx, s.env(), it) //nolint:wrapcheck // the format's own error
			}
			var err error
			if every, ok := s.Periodic[kind]; ok {
				err = q.HandleEvery(kind, every, run)
			} else {
				err = q.Handle(kind, run)
			}
			if err != nil {
				return fmt.Errorf("item: register %s: %w", kind, err)
			}
		}
	}
	return nil
}

// reindexWork runs a queued reindex, of a whole repository or of a path in
// one, through the format of the repository's package type. A repository
// that is gone, or whose format keeps no index, owes nothing: no run could
// do the work, so failing would only retry it until the queue parked it.
func (s *Service) reindexWork(ctx context.Context, it work.WorkItem) error {
	var req format.WorkRequest
	if len(it.Payload) != 0 {
		if err := json.Unmarshal(it.Payload, &req); err != nil {
			return fmt.Errorf("%w: invalid reindex payload: %w", work.ErrPermanent, err)
		}
	}
	key, path := it.Key, ""
	if it.Kind == format.KindReindexPath {
		key, path, _ = strings.Cut(it.Key, "/")
	}
	c, err := s.Store.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("item: reindex %s: %w", key, err)
	case req.Source != nil && (c.Class != repo.Remote || c.PackageType != repo.NuGet || it.Kind != format.KindReindex):
		return fmt.Errorf("%w: reindex repository changed", work.ErrPermanent)
	case c.Class == repo.Remote && c.PackageType == repo.NuGet && req.Source == nil:
		return fmt.Errorf("%w: remote reindex has no source identity", work.ErrPermanent)
	case it.Kind == format.KindReindexNoProps && c.PackageType != repo.Opkg:
		return fmt.Errorf("%w: property-free reindex requires opkg", work.ErrPermanent)
	case it.Kind == format.KindReindexPath:
		err = s.ReindexPath(ctx, c, path)
	default:
		req.SkipProperties = it.Kind == format.KindReindexNoProps
		err = s.reindex(ctx, c, &req)
	}
	if errors.Is(err, ErrNoReindex) {
		return nil
	}
	return err
}

// fresh does the derived work h owes a download of p from c before it is
// read. Without a queue that runs work here, nothing is run: the work waits
// for the workers.
func (s *Service) fresh(
	ctx context.Context,
	h format.Handler,
	c repo.Config,
	cached bool,
	p string,
) error {
	w, ok := h.(format.Worker)
	if !ok {
		return nil
	}
	return s.ensureFresh(ctx, w.Owed(c, cached, p), p, false)
}

// settleOwed does the derived work that would otherwise replace a client's
// file about to be stored at p in c (format.Settler). It runs outside any
// transaction, as the work it runs does. Parked work does not hold the
// write up: it runs again only once something asks for it after the file.
func (s *Service) settleOwed(ctx context.Context, c repo.Config, cached bool, p string) error {
	w, ok := s.format(c.PackageType).(format.Settler)
	if !ok {
		return nil
	}
	return s.ensureFresh(ctx, w.Settles(c, cached, p), p, true)
}

func (s *Service) ensureFresh(ctx context.Context, refs []format.WorkRef, p string, passParked bool) error {
	f, ok := s.Work.(Freshener)
	if !ok {
		return nil
	}
	for _, ref := range refs {
		err := f.EnsureFresh(ctx, ref.Kind, ref.Key)
		switch {
		case passParked && errors.Is(err, work.ErrParked):
			continue
		case errors.Is(err, work.ErrNoHandler):
			// A queue built without the formats' handlers, as a test's may
			// be, runs none of their work: the read is served as stored.
			continue
		case err != nil:
			return fmt.Errorf("item: %s work for %s: %w", ref.Kind, p, err)
		}
	}
	return nil
}
