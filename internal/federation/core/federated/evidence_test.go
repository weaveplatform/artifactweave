package federated_test

import (
	"slices"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// TestUnitStreamKeepsEvidence: a delete that left the item's evidence in
// place says so in its entry and on its tombstone, a member that applies
// it tells the artifacts module and records it too, and the tombstone's
// snapshot entry carries it to a member that never saw the entry. A plain
// delete, and a put, say nothing.
func TestUnitStreamKeepsEvidence(t *testing.T) {
	f := newStreamFixture(t)
	ctx := t.Context()
	self := must(f.s.Instance().Get(ctx)).InstanceID
	for _, c := range []artifactsapi.ItemChange{
		{Repository: "fed", Path: "kept", Deleted: true, KeepEvidence: true},
		{Repository: "fed", Path: "plain", Deleted: true},
		// Only a removal keeps evidence: the mark on a put is not sent.
		{Repository: "fed", Path: "dir", Folder: true, KeepEvidence: true},
	} {
		if err := f.k.ItemChanged(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	es := f.entries(t)
	if len(es) != 3 || string(es[0].Payload) != `{"path":"kept","keep_evidence":true}` ||
		string(es[1].Payload) != `{"path":"plain"}` || string(es[2].Payload) != `{"path":"dir","folder":true}` {
		t.Fatalf("entries %s", payloads(es))
	}
	if !f.stamp(t, "kept").KeepEvidence || f.stamp(t, "plain").KeepEvidence || f.stamp(t, "dir").KeepEvidence {
		t.Fatalf("stamps: kept %+v, plain %+v, dir %+v", f.stamp(t, "kept"), f.stamp(t, "plain"), f.stamp(t, "dir"))
	}
	page, err := f.k.SnapshotItems(ctx, self, "repo:fed", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	for _, en := range page {
		marked[en.Key] = en.KeepEvidence
	}
	if len(page) != 2 || !marked["kept"] || marked["plain"] {
		t.Fatalf("the snapshot lists %+v, want the two tombstones, one keeping the evidence", page)
	}

	// Another member's entries, applied here.
	for _, e := range []outbox.OutboxEntry{
		entry(federated.EventDelete, "b", 100, `{"path":"theirs","keep_evidence":true}`),
		entry(federated.EventDelete, "b", 101, `{"path":"theirs-plain"}`),
	} {
		e.BlobSHA256, e.BlobSize = "", 0
		if err := f.k.Apply(ctx, e, true); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(f.items.deleted, []string{"fed:theirs", "fed:theirs-plain"}) || !slices.Equal(f.items.kept, []string{"fed:theirs"}) {
		t.Fatalf("deleted %v, keeping the evidence of %v", f.items.deleted, f.items.kept)
	}
	if !f.stamp(t, "theirs").KeepEvidence || f.stamp(t, "theirs-plain").KeepEvidence {
		t.Fatalf("applied stamps: %+v and %+v", f.stamp(t, "theirs"), f.stamp(t, "theirs-plain"))
	}
	// A later put replaces the tombstone and its mark.
	later := entry(federated.EventPut, "b", 200, `{"path":"theirs"}`)
	if err := f.k.Apply(ctx, later, true); err != nil {
		t.Fatal(err)
	}
	if s := f.stamp(t, "theirs"); s.Deleted || s.KeepEvidence {
		t.Fatalf("the stamp of a file put over a tombstone is %+v", s)
	}

	// A snapshot's tombstone: the file and the folder at the key are both
	// removed, each keeping the evidence.
	f.items.deleted, f.items.kept = nil, nil
	if err := f.k.Reconcile(ctx, "b", "repo:fed", model.SnapshotEntry{
		Key: "synced", Time: outbox.HLC{Wall: 300}, Origin: "b", Deleted: true, KeepEvidence: true,
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := f.k.Reconcile(ctx, "b", "repo:fed", model.SnapshotEntry{
		Key: "synced-plain", Time: outbox.HLC{Wall: 301}, Origin: "b", Deleted: true,
	}, false); err != nil {
		t.Fatal(err)
	}
	if want := []string{"fed:synced", "fed:synced"}; !slices.Equal(f.items.kept, want) || len(f.items.deleted) != 4 {
		t.Fatalf("a snapshot's tombstones deleted %v, keeping the evidence of %v", f.items.deleted, f.items.kept)
	}
	if !f.stamp(t, "synced").KeepEvidence || f.stamp(t, "synced-plain").KeepEvidence {
		t.Fatalf("reconciled stamps: %+v and %+v", f.stamp(t, "synced"), f.stamp(t, "synced-plain"))
	}
}

// TestUnitStreamPasses: a repository's snapshot is walked three times, by
// the artifacts module's rule: everything outside the evidence folder,
// then the evidence that is held, then the evidence that is removed.
func TestUnitStreamPasses(t *testing.T) {
	var k federated.Stream
	if got := k.SnapshotPasses("repo:fed"); artifactsapi.FederatedPasses != 3 || got != artifactsapi.FederatedPasses {
		t.Fatalf("%d passes, want 3", got)
	}
	for _, c := range []struct {
		key     string
		removed bool
		want    int
	}{
		{"app/a.jar", false, 1},
		{"app/a.jar", true, 1},
		{"libs/.evidence/x", true, 1},
		{".evidencex", false, 1},
		{".evidence", false, 2},
		{".evidence/aa/bb/doc.json", false, 2},
		{".evidence/aa/bb/doc.json", true, 3},
		{".evidence", true, 3},
	} {
		if got := k.SnapshotPass("repo:fed", c.key, c.removed); got != c.want {
			t.Errorf("%s (removed %v) is in pass %d, want %d", c.key, c.removed, got, c.want)
		}
	}
}

func payloads(es []outbox.OutboxEntry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, string(e.Payload))
	}
	return out
}
