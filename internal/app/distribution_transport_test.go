package app

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// recordingTransport counts the calls it is passed.
type recordingTransport struct{ calls int }

func (r *recordingTransport) Open(context.Context, int64, string, int) (string, error) {
	r.calls++
	return "distribution:1:e", nil
}

func (r *recordingTransport) Append(context.Context, string, releasesapi.Entry) error {
	r.calls++
	return nil
}

func (r *recordingTransport) Wake(context.Context, string) error   { r.calls++; return nil }
func (r *recordingTransport) Cancel(context.Context, string) error { r.calls++; return nil }
func (r *recordingTransport) Close(context.Context, string) error  { r.calls++; return nil }

func (r *recordingTransport) Abandon(context.Context, string) error { r.calls++; return nil }

func (r *recordingTransport) Diverged(context.Context, string) (bool, error) {
	r.calls++
	return false, nil
}

func (r *recordingTransport) Progress(context.Context, string) (int64, int64, error) {
	r.calls++
	return 2, 1, nil
}

// TestUnitBoundTransport: before federation binds it, every call fails,
// which a receive work item retries; once bound, each passes through.
func TestUnitBoundTransport(t *testing.T) {
	ctx := t.Context()
	b := &boundTransport{}
	calls := func() []error {
		_, openErr := b.Open(ctx, 1, "e", 0)
		_, _, progressErr := b.Progress(ctx, "s")
		_, divergedErr := b.Diverged(ctx, "s")
		return []error{
			openErr, progressErr, b.Append(ctx, "s", releasesapi.Entry{}), b.Wake(ctx, "s"),
			b.Cancel(ctx, "s"), b.Close(ctx, "s"), divergedErr, b.Abandon(ctx, "s"),
		}
	}
	for i, err := range calls() {
		if !errors.Is(err, errTransportUnbound) {
			t.Errorf("call %d before binding: %v", i, err)
		}
	}
	r := &recordingTransport{}
	b.bind(nil, nil)
	b.bind(r, nil)
	for i, err := range calls() {
		if err != nil {
			t.Errorf("call %d once bound: %v", i, err)
		}
	}
	if r.calls != 8 {
		t.Fatalf("%d calls passed through, want 8", r.calls)
	}
}

// TestUnitRuntimeDistributionTransport: OpenRuntime binds the releases
// module's transport to federation's distribution stream, through the
// wrapper a test instance passes, and registers the distribution stream.
func TestUnitRuntimeDistributionTransport(t *testing.T) {
	var wrapped releasesapi.DistributionTransport
	r := &recordingTransport{}
	rt, err := OpenRuntime(t.Context(), testConfig(t), slog.New(slog.DiscardHandler), RuntimeOptions{
		DistributionTransport: func(t releasesapi.DistributionTransport) releasesapi.DistributionTransport {
			wrapped = t
			return r
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.WithoutCancel(t.Context())) })
	if _, ok := wrapped.(distfed.Transport); !ok {
		t.Fatalf("the wrapper was given %T", wrapped)
	}
	if _, _, err := rt.modules.federation.DistributionTransport().Progress(t.Context(), "distribution:1:e"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("progress of no stream: %v", err)
	}
	if rt.modules.federation.Streams().Priority == nil {
		t.Fatal("the engine ranks no stream")
	}
}
