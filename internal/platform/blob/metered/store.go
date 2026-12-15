package metered

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

type store struct {
	blob.Store
	tier                      attribute.KeyValue
	operations, written, read metric.Int64Counter
	duration                  metric.Float64Histogram
}

type (
	collector interface {
		DeleteForCollection(context.Context, string) error
	}
	collection struct {
		store   *store
		backend collector
	}
)

// Wrap records operations on one logical tier, preserving the store's optional
// interfaces. Wrapping the completed mirror counts each operation once.
func Wrap(s blob.Store, meters metric.MeterProvider, tier string) blob.Store {
	if s == nil || meters == nil {
		return s
	}
	meter := meters.Meter("github.com/weaveplatform/artifactweave/internal/platform/blob")
	operations, err := meter.Int64Counter("artifactweave.blob.operations")
	if err != nil {
		panic(err)
	}
	duration, err := meter.Float64Histogram("artifactweave.blob.operation.duration", metric.WithUnit("s"))
	if err != nil {
		panic(err)
	}
	written, err := meter.Int64Counter("artifactweave.blob.bytes.written", metric.WithUnit("By"))
	if err != nil {
		panic(err)
	}
	read, err := meter.Int64Counter("artifactweave.blob.bytes.read", metric.WithUnit("By"))
	if err != nil {
		panic(err)
	}
	base := &store{Store: s, tier: attribute.String("tier", tier), operations: operations, duration: duration, written: written, read: read}
	signer, signs := s.(blob.Signer)
	sizer, sizes := s.(blob.PartSizer)
	backend, collects := s.(collector)
	remove := collection{base, backend}
	switch {
	case signs && sizes && collects:
		return struct {
			*store
			blob.Signer
			blob.PartSizer
			collection
		}{base, signer, sizer, remove}
	case signs && sizes:
		return struct {
			*store
			blob.Signer
			blob.PartSizer
		}{base, signer, sizer}
	case signs && collects:
		return struct {
			*store
			blob.Signer
			collection
		}{base, signer, remove}
	case sizes && collects:
		return struct {
			*store
			blob.PartSizer
			collection
		}{base, sizer, remove}
	case signs:
		return struct {
			*store
			blob.Signer
		}{base, signer}
	case sizes:
		return struct {
			*store
			blob.PartSizer
		}{base, sizer}
	case collects:
		return struct {
			*store
			collection
		}{base, remove}
	default:
		return base
	}
}

func (s *store) record(ctx context.Context, start time.Time, op string, err error) {
	elapsed := time.Since(start)
	outcome := "ok"
	switch {
	case errors.Is(err, blob.ErrNotFound):
		outcome = "not_found"
	case err != nil:
		outcome = "error"
	}
	operation := attribute.String("operation", op)
	s.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(s.tier, operation))
	s.operations.Add(ctx, 1, metric.WithAttributes(s.tier, operation, attribute.String("outcome", outcome)))
}

func (s *store) BeginUpload(ctx context.Context, opts ...blob.UploadOption) (blob.Upload, error) {
	start := time.Now()
	u, err := s.Store.BeginUpload(ctx, opts...)
	s.record(ctx, start, "begin_upload", err)
	if err != nil {
		return nil, err //nolint:wrapcheck // preserve backend error identity
	}
	return &upload{u, s}, nil
}

func (s *store) ResumeUpload(ctx context.Context, id string) (blob.Upload, error) {
	start := time.Now()
	u, err := s.Store.ResumeUpload(ctx, id)
	s.record(ctx, start, "resume_upload", err)
	if err != nil {
		return nil, err //nolint:wrapcheck // preserve backend error identity
	}
	return &upload{u, s}, nil
}

type upload struct {
	blob.Upload
	store *store
}

func (u *upload) Append(ctx context.Context, r io.Reader) (int64, error) {
	// A short append can leave bytes in a session even when it returns an error.
	n, err := u.Upload.Append(ctx, r)
	u.store.written.Add(ctx, n, metric.WithAttributes(u.store.tier))
	return n, err //nolint:wrapcheck // preserve backend error identity
}

func (u *upload) Commit(ctx context.Context, want blob.Digests) (blob.Info, error) {
	start := time.Now()
	info, err := u.Upload.Commit(ctx, want)
	u.store.record(ctx, start, "commit", err)
	return info, err //nolint:wrapcheck // preserve backend error identity
}

func (s *store) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	start := time.Now()
	r, info, err := s.Store.Open(ctx, sha)
	s.record(ctx, start, "open", err)
	if err != nil {
		return nil, info, err //nolint:wrapcheck // preserve backend error identity
	}
	return &reader{ReadSeekCloser: r, store: s, ctx: ctx}, info, nil
}

type reader struct {
	io.ReadSeekCloser
	store *store
	ctx   context.Context
	bytes atomic.Int64
}

func (r *reader) Read(b []byte) (int, error) {
	n, err := r.ReadSeekCloser.Read(b)
	r.bytes.Add(int64(n))
	return n, err //nolint:wrapcheck // io.EOF must remain identical
}

func (r *reader) Close() error {
	err := r.ReadSeekCloser.Close()
	r.store.read.Add(r.ctx, r.bytes.Swap(0), metric.WithAttributes(r.store.tier))
	return err //nolint:wrapcheck // preserve backend error identity
}

func (s *store) Stat(ctx context.Context, sha string) (blob.Info, error) {
	start := time.Now()
	info, err := s.Store.Stat(ctx, sha)
	s.record(ctx, start, "stat", err)
	return info, err //nolint:wrapcheck // preserve backend error identity
}

func (s *store) Exists(ctx context.Context, sha string) (bool, error) {
	start := time.Now()
	exists, err := s.Store.Exists(ctx, sha)
	s.record(ctx, start, "exists", err)
	return exists, err //nolint:wrapcheck // preserve backend error identity
}

func (s *store) Delete(ctx context.Context, sha string) error {
	start := time.Now()
	err := s.Store.Delete(ctx, sha)
	s.record(ctx, start, "delete", err)
	return err //nolint:wrapcheck // preserve backend error identity
}

func (c collection) DeleteForCollection(ctx context.Context, sha string) error {
	start := time.Now()
	err := c.backend.DeleteForCollection(ctx, sha)
	c.store.record(ctx, start, "delete", err)
	return err //nolint:wrapcheck // preserve backend error identity
}

func (s *store) Walk(ctx context.Context, fn func(blob.Info) error) error {
	start := time.Now()
	err := s.Store.Walk(ctx, fn)
	s.record(ctx, start, "walk", err)
	return err //nolint:wrapcheck // preserve callback error identity
}
