package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runReplicas covers the replica index of both tiers (decision 0028).
func runReplicas(t *testing.T, newStore Factory) {
	t.Run("Replicas", func(t *testing.T) { testReplicas(t, newStore(t).Replicas()) })
	t.Run(
		"ColdReplicas",
		func(t *testing.T) { testReplicas(t, newStore(t).ColdReplicas()) },
	)
	t.Run("ReplicaTiersSeparate", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		storekit.Must(t, s.Replicas().Put(ctx, replica(1, "aws", mirror.ReplicaPresent, 1)))
		_, err := s.ColdReplicas().Get(ctx, replica(1, "aws", "", 0).SHA256, "aws")
		storekit.WantErr(t, err, kernel.ErrNotFound)
	})
	runMirrorStragglers(t, newStore)
}

// replica builds the record of fixture blob i on member, updated at minute m.
func replica(i int, member string, state mirror.ReplicaState, m int) mirror.BlobReplica {
	return mirror.BlobReplica{
		SHA256: fmt.Sprintf("%064x", i), Member: member, State: state,
		Size: int64(10 * i), Updated: storekit.At(m),
	}
}

func testReplicas(t *testing.T, r port.ReplicaIndex) {
	ctx := context.Background()
	storekit.WantErr(t, r.Put(ctx, mirror.BlobReplica{Member: "aws"}), kernel.ErrInvalid)
	storekit.WantErr(t, r.Put(ctx, mirror.BlobReplica{SHA256: "x"}), kernel.ErrInvalid)

	fixtures := []mirror.BlobReplica{
		replica(1, "aws", mirror.ReplicaPresent, 5),
		replica(1, "gcp", mirror.ReplicaPending, 3),
		replica(1, "azure", mirror.ReplicaPending, 4),
		replica(2, "aws", mirror.ReplicaPresent, 1),
		replica(2, "gcp", mirror.ReplicaFailed, 2),
		replica(3, "gcp", mirror.ReplicaPending, 0),
	}
	fixtures[5].Updated = fixtures[5].Updated.AddDate(-1, 0, 0) // oldest
	failed := fixtures[4]
	failed.Attempts, failed.LastError = 5, "bucket unreachable"
	fixtures[4] = failed
	for _, f := range fixtures {
		storekit.Must(t, r.Put(ctx, f))
	}
	storekit.Same(
		t,
		"Get",
		failed,
		storekit.Get[mirror.BlobReplica](t)(r.Get(ctx, failed.SHA256, "gcp")),
	)
	_, err := r.Get(ctx, failed.SHA256, "nowhere")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// PostgreSQL refuses the text as it is, and the record with it (#2898).
	refused := failed
	refused.LastError = storekit.ErrorText
	storekit.Must(t, r.Put(ctx, refused))
	refused.LastError = storekit.StoredErrorText
	storekit.Same(t, "Get with the stored error text", refused,
		storekit.Get[mirror.BlobReplica](t)(r.Get(ctx, failed.SHA256, "gcp")))
	storekit.Must(t, r.Put(ctx, failed))

	// Put replaces; an unset time comes back unset and sorts first.
	repaired := fixtures[1]
	repaired.State, repaired.Updated = mirror.ReplicaPresent, storekit.At(9)
	storekit.Must(t, r.Put(ctx, repaired))
	noTime := mirror.BlobReplica{
		SHA256: fmt.Sprintf("%064x", 4),
		Member: "aws",
		State:  mirror.ReplicaPending,
	}
	storekit.Must(t, r.Put(ctx, noTime))
	if got := storekit.Get[mirror.BlobReplica](
		t,
	)(
		r.Get(ctx, noTime.SHA256, "aws"),
	); !got.Updated.IsZero() {
		t.Fatalf("unset Updated came back as %v", got.Updated)
	}

	forBlob := storekit.Get[[]mirror.BlobReplica](t)(r.ForBlob(ctx, fixtures[0].SHA256))
	members := make([]string, 0, len(forBlob))
	for _, v := range forBlob {
		members = append(members, v.Member)
	}
	storekit.Same(t, "ForBlob members", []string{"aws", "azure", "gcp"}, members)

	// The repair queue: pending, oldest first, across pages.
	pending := storekit.Pages(t, 1, func(p kernel.Page) ([]mirror.BlobReplica, string, error) {
		return r.List(
			ctx,
			mirror.ReplicaFilter{States: []mirror.ReplicaState{mirror.ReplicaPending}},
			p,
		)
	})
	order := make([]string, 0, len(pending))
	for _, v := range pending {
		order = append(order, fmt.Sprintf("%s@%s", v.SHA256[63:], v.Member))
	}
	storekit.Same(t, "pending queue", []string{"4@aws", "3@gcp", "1@azure"}, order)

	gcp := storekit.Get[[]mirror.BlobReplica](
		t,
	)(
		firstPage(r.List(ctx, mirror.ReplicaFilter{Member: "gcp"}, kernel.Page{})),
	)
	if len(gcp) != 3 {
		t.Fatalf("member filter: %d records", len(gcp))
	}
	all := storekit.Pages(t, 2, func(p kernel.Page) ([]mirror.BlobReplica, string, error) {
		return r.List(ctx, mirror.ReplicaFilter{}, p)
	})
	if len(all) != 7 {
		t.Fatalf("unfiltered list: %d records", len(all))
	}
	_, _, err = r.List(
		ctx,
		mirror.ReplicaFilter{},
		kernel.Page{After: kernel.Cursor("x", "y", "z")},
	)
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)

	counts := storekit.Get[[]mirror.ReplicaCount](t)(r.Counts(ctx))
	storekit.Same(t, "Counts", []mirror.ReplicaCount{
		{Member: "aws", State: mirror.ReplicaPending, Count: 1, Bytes: 0},
		{Member: "aws", State: mirror.ReplicaPresent, Count: 2, Bytes: 30},
		{Member: "azure", State: mirror.ReplicaPending, Count: 1, Bytes: 10},
		{Member: "gcp", State: mirror.ReplicaFailed, Count: 1, Bytes: 20},
		{Member: "gcp", State: mirror.ReplicaPending, Count: 1, Bytes: 30},
		{Member: "gcp", State: mirror.ReplicaPresent, Count: 1, Bytes: 10},
	}, counts)

	// Blob 1 has two present copies (aws, gcp), blob 2 one, 3 none and 4
	// none. A deleting record takes blob 5 out of the count.
	storekit.Must(t, r.Put(ctx, replica(5, "aws", mirror.ReplicaDeleting, 6)))
	for redundancy, want := range map[int]int64{1: 2, 2: 3, 3: 4} {
		if n := storekit.Get[int64](t)(r.UnderReplicated(ctx, redundancy)); n != want {
			t.Fatalf("UnderReplicated(%d) = %d, want %d", redundancy, n, want)
		}
	}
	// Blob 2's only present copy is on aws. Blob 1 has two, and blob 6's
	// deleting record keeps it out though gcp holds its only copy.
	storekit.Must(t, r.Put(ctx, replica(6, "gcp", mirror.ReplicaPresent, 7)))
	storekit.Must(t, r.Put(ctx, replica(6, "azure", mirror.ReplicaDeleting, 7)))
	storekit.Same(
		t,
		"SoleCopies",
		map[string]int64{"aws": 1},
		storekit.Get[map[string]int64](t)(r.SoleCopies(ctx)),
	)
	if _, err := r.DeleteBlob(ctx, replica(6, "", "", 0).SHA256); err != nil {
		t.Fatal(err)
	}
	storekit.Must(t, r.Delete(ctx, replica(5, "aws", "", 0).SHA256, "aws"))

	storekit.Must(t, r.Delete(ctx, failed.SHA256, "gcp"))
	storekit.WantErr(t, r.Delete(ctx, failed.SHA256, "gcp"), kernel.ErrNotFound)
	n, err := r.DeleteBlob(ctx, fixtures[0].SHA256)
	if err != nil || n != 3 {
		t.Fatalf("DeleteBlob = %d, %v", n, err)
	}
	if left := storekit.Get[[]mirror.BlobReplica](
		t,
	)(
		r.ForBlob(ctx, fixtures[0].SHA256),
	); len(
		left,
	) != 0 {
		t.Fatalf("records left after DeleteBlob: %v", left)
	}
}

// firstPage drops the cursor of a list result.
func firstPage[V any](rows []V, _ string, err error) ([]V, error) { return rows, err }
