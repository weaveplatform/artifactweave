package storetest

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runDistribution covers the registry of distribution streams (DIST-04).
func runDistribution(t *testing.T, newStore Factory) {
	t.Run("DistributionStreams", func(t *testing.T) { testDistributionStreams(t, newStore(t)) })
}

// testDistributionStreams: a stream registers once, lists in byte order of
// its name, is touched, closes and is deleted; a stream not registered is
// not found.
func testDistributionStreams(t *testing.T, s port.Store) {
	ctx := context.Background()
	ds := s.DistributionStreams()
	src := model.DistributionJob{
		Stream: "distribution:10:" + peerID(2), Peer: peerID(2), Role: model.DistributionSource,
		Priority: 2, State: model.DistributionOpen, Created: storekit.At(1), Touched: storekit.At(1),
	}
	// "Z" sorts before "d" in byte order, as every dialect must list it.
	edge := model.DistributionJob{
		Stream: "Zdistribution:9:" + peerID(1), Peer: peerID(3), Role: model.DistributionEdge,
		State: model.DistributionOpen, Created: storekit.At(2),
	}
	_, err := ds.Get(ctx, src.Stream)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ds.Close(ctx, src.Stream), kernel.ErrNotFound)
	storekit.Must(t, ds.Register(ctx, src))
	storekit.Must(t, ds.Register(ctx, edge))
	storekit.WantErr(t, ds.Register(ctx, src), kernel.ErrConflict)
	storekit.Same(t, "Get", src, storekit.Get[model.DistributionJob](t)(ds.Get(ctx, src.Stream)))
	storekit.Same(t, "List", []model.DistributionJob{edge, src},
		storekit.Get[[]model.DistributionJob](t)(ds.List(ctx)))

	// Touch moves only Touched, and a stream not registered is no error.
	storekit.Must(t, ds.Touch(ctx, edge.Stream, storekit.At(5)))
	storekit.Must(t, ds.Touch(ctx, "distribution:1:"+peerID(9), storekit.At(5)))
	edge.Touched = storekit.At(5)
	storekit.Same(t, "Get once touched", edge, storekit.Get[model.DistributionJob](t)(ds.Get(ctx, edge.Stream)))

	storekit.Must(t, ds.Close(ctx, src.Stream))
	storekit.Must(t, ds.Close(ctx, src.Stream))
	src.State = model.DistributionClosed
	storekit.Same(t, "Get once closed", src, storekit.Get[model.DistributionJob](t)(ds.Get(ctx, src.Stream)))

	storekit.Must(t, ds.Delete(ctx, src.Stream))
	storekit.Must(t, ds.Delete(ctx, src.Stream))
	_, err = ds.Get(ctx, src.Stream)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "List once deleted", []model.DistributionJob{edge},
		storekit.Get[[]model.DistributionJob](t)(ds.List(ctx)))

	failsCancelled(t, map[string]func(context.Context) error{
		"Register": func(ctx context.Context) error { return ds.Register(ctx, src) },                      //nolint:wrapcheck // the error is the subject
		"Get":      func(ctx context.Context) error { _, err := ds.Get(ctx, edge.Stream); return err },    //nolint:wrapcheck // the error is the subject
		"List":     func(ctx context.Context) error { _, err := ds.List(ctx); return err },                //nolint:wrapcheck // the error is the subject
		"Close":    func(ctx context.Context) error { return ds.Close(ctx, edge.Stream) },                 //nolint:wrapcheck // the error is the subject
		"Touch":    func(ctx context.Context) error { return ds.Touch(ctx, edge.Stream, storekit.At(6)) }, //nolint:wrapcheck // the error is the subject
		"Delete":   func(ctx context.Context) error { return ds.Delete(ctx, edge.Stream) },                //nolint:wrapcheck // the error is the subject
	})
}
