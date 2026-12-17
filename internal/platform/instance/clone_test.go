package instance_test

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// A clone's identity shares nothing that identifies the original: id, key
// pair and namespace are new, and the original's id is recorded.
func TestUnitNewClone(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.FixedZone("x", 3600))
	old, err := instance.NewClone(instance.InstanceIdentity{InstanceID: "jfrt@0f8fad5b-d9cb-469f-a165-70867728950e", ProtocolVersion: 3}, at)
	if err != nil {
		t.Fatal(err)
	}
	old.ClonedFrom, old.ClonedAt = "", time.Time{}
	next, err := instance.NewClone(old, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.ValidateInstanceID(next.InstanceID); err != nil {
		t.Fatal(err)
	}
	if next.InstanceID == old.InstanceID || next.NamespaceID == "" || next.NamespaceID == old.NamespaceID ||
		bytes.Equal(next.PublicKey, old.PublicKey) || len(next.PrivateKey) == 0 {
		t.Fatalf("clone %+v shares the original's %+v", next, old)
	}
	if next.ClonedFrom != old.InstanceID || !next.ClonedAt.Equal(at) || next.ClonedAt.Location() != time.UTC ||
		next.ProtocolVersion != 3 {
		t.Fatalf("clone record %+v", next)
	}
}

// The report keeps every count, zero included, and every name in order,
// and prints its sections in a fixed order.
func TestUnitCloneReport(t *testing.T) {
	var r instance.CloneReport
	if _, ok := r.Counted(instance.CloneDiscarded, "peers"); ok {
		t.Fatal("an empty report counted peers")
	}
	var empty bytes.Buffer
	r.WriteSections(&empty)
	if empty.String() != "discarded:\n  none\nchanged:\n  none\ndisabled:\n  none\n" {
		t.Fatalf("empty report %q", empty.String())
	}
	r.Count(instance.CloneDiscarded, "peers", 2)
	r.Count(instance.CloneDiscarded, "peers", 1)
	r.Count(instance.CloneChanged, "archived items", 0)
	r.Name(instance.CloneDisabled, "replication a")
	r.Name(instance.CloneDisabled, "worker b")
	if n, ok := r.Counted(instance.CloneDiscarded, "peers"); !ok || n != 3 {
		t.Fatalf("peers %d %v", n, ok)
	}
	if n, ok := r.Counted(instance.CloneChanged, "archived items"); !ok || n != 0 {
		t.Fatalf("zero count %d %v", n, ok)
	}
	if got := r.Names(instance.CloneDisabled); !slices.Equal(got, []string{"replication a", "worker b"}) {
		t.Fatalf("names %q", got)
	}
	var out bytes.Buffer
	r.WriteSections(&out)
	want := "discarded:\n  peers: 2\n  peers: 1\nchanged:\n  archived items: 0\ndisabled:\n  replication a\n  worker b\n"
	if out.String() != want {
		t.Fatalf("report %q, want %q", out.String(), want)
	}
}
