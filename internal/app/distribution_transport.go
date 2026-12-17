package app

import (
	"context"
	"errors"
	"sync"

	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// errTransportUnbound refuses a distribution transport call made before
// OpenRuntime opened federation's streams. The releases module is built
// first, with this transport, since federation's distribution stream
// applies entries through the releases module's applier.
var errTransportUnbound = errors.New("the distribution transport is not open yet")

// boundTransport is the releases module's DistributionTransport, bound to
// federation's once OpenStreams has built it (DIST-04). A call before then,
// which only a receive work item left from an earlier run can make, fails
// and is retried by the queue.
type boundTransport struct {
	mu sync.RWMutex
	t  releasesapi.DistributionTransport
}

var _ releasesapi.DistributionTransport = (*boundTransport)(nil)

// bind makes t, wrapped by wrap when a test instance passes one, the
// transport the calls reach. A nil t (federation without the distribution
// stream) leaves them failing.
func (b *boundTransport) bind(t releasesapi.DistributionTransport, wrap func(releasesapi.DistributionTransport) releasesapi.DistributionTransport) {
	if t == nil {
		return
	}
	if wrap != nil {
		t = wrap(t)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.t = t
}

func (b *boundTransport) get() (releasesapi.DistributionTransport, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.t == nil {
		return nil, errTransportUnbound
	}
	return b.t, nil
}

func (b *boundTransport) Open(ctx context.Context, tracker int64, edge string, priority int) (string, error) {
	t, err := b.get()
	if err != nil {
		return "", err
	}
	return t.Open(ctx, tracker, edge, priority) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Append(ctx context.Context, stream string, e releasesapi.Entry) error {
	t, err := b.get()
	if err != nil {
		return err
	}
	return t.Append(ctx, stream, e) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Wake(ctx context.Context, stream string) error {
	t, err := b.get()
	if err != nil {
		return err
	}
	return t.Wake(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Cancel(ctx context.Context, stream string) error {
	t, err := b.get()
	if err != nil {
		return err
	}
	return t.Cancel(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Progress(ctx context.Context, stream string) (int64, int64, error) {
	t, err := b.get()
	if err != nil {
		return 0, 0, err
	}
	return t.Progress(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Close(ctx context.Context, stream string) error {
	t, err := b.get()
	if err != nil {
		return err
	}
	return t.Close(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Diverged(ctx context.Context, stream string) (bool, error) {
	t, err := b.get()
	if err != nil {
		return false, err
	}
	return t.Diverged(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

func (b *boundTransport) Abandon(ctx context.Context, stream string) error {
	t, err := b.get()
	if err != nil {
		return err
	}
	return t.Abandon(ctx, stream) //nolint:wrapcheck // the transport names the stream
}

// distributionSink is the sink federation hands edges' status entries to:
// the test seam's when a test instance passes one, else the releases
// module's distribution, nil when the module has none.
func distributionSink(opts RuntimeOptions, mods modules) releasesapi.StatusSink {
	if opts.DistributionSink != nil {
		return opts.DistributionSink
	}
	return mods.releases.API().StatusSink
}
