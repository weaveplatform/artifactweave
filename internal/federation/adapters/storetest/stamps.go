package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// StampsStore is a store with the conflict rule's item records.
type StampsStore interface {
	tx.Runner
	Stamps() port.ItemStampStore
}

// errRolledBack fails the transaction that checks a record rolls back.
var errRolledBack = errors.New("storetest: rolled back")

func sha(c byte) string { return strings.Repeat(string(c), 64) }

func at(wall int64, logical uint32, origin string) model.Stamp {
	return model.Stamp{Time: outbox.HLC{Wall: wall, Logical: logical}, Origin: origin}
}

// RunStamps runs the item stamp contract (decision 0021, Conflict rule) on
// stores from newStore: a record reads back as stored; Replace sets only
// over the stamp it was given, or where there was none, so a stale read
// never overwrites a newer record; PendingOn and Holds tell waiting from
// live content per repository; tombstones are pruned by time and Clear
// empties one repository; and a rolled-back record is not kept.
func RunStamps(t *testing.T, newStore func(*testing.T) StampsStore) {
	t.Helper()
	t.Run("StampsReplace", func(t *testing.T) { stampsReplace(t, newStore(t).Stamps()) })
	t.Run("StampsPending", func(t *testing.T) { stampsPending(t, newStore(t).Stamps()) })
	t.Run("StampsPrune", func(t *testing.T) { stampsPrune(t, newStore(t)) })
	t.Run("StampsList", func(t *testing.T) { stampsList(t, newStore(t).Stamps()) })
}

// stampsList pages one repository's records in byte order of path, which
// puts "a-b" before "a/b" as the items' full path order does, and Remove
// takes one record, or a folder's with every record below it.
func stampsList(t *testing.T, st port.ItemStampStore) {
	t.Helper()
	ctx := t.Context()
	for _, p := range []string{"a/b", "a", "a-b", "a/b/c", "b", "a0"} {
		if err := st.Record(ctx, model.ItemStamp{RepoKey: "fed", Path: p, Stamp: at(1, 0, "jfrt@a"), Deleted: p == "b"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Record(ctx, model.ItemStamp{RepoKey: "other", Path: "a", Stamp: at(1, 0, "jfrt@a")}); err != nil {
		t.Fatal(err)
	}
	paths := func(after string, limit int) string {
		t.Helper()
		got, err := st.List(ctx, "fed", after, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(got))
		for _, v := range got {
			out = append(out, v.Path)
		}
		return strings.Join(out, " ")
	}
	if got := paths("", 3); got != "a a-b a/b" {
		t.Fatalf("first page %q", got)
	}
	if got := paths("a/b", 10); got != "a/b/c a0 b" {
		t.Fatalf("next page %q", got)
	}
	if err := st.Remove(ctx, "fed", "a", true); err != nil {
		t.Fatal(err)
	}
	if got := paths("", 10); got != "a-b a0 b" {
		t.Fatalf("after removing a and below %q", got)
	}
	if err := st.Remove(ctx, "fed", "a-b", false); err != nil {
		t.Fatal(err)
	}
	if err := st.Remove(ctx, "fed", "missing", true); err != nil {
		t.Fatal(err)
	}
	if got := paths("", 10); got != "a0 b" {
		t.Fatalf("after removing a-b %q", got)
	}
	if got, err := st.List(ctx, "other", "", 10); err != nil || len(got) != 1 {
		t.Fatalf("another repository's records %+v, %v", got, err)
	}
}

func stampsReplace(t *testing.T, st port.ItemStampStore) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.Stamp(ctx, "fed", "a/b.jar"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("missing stamp: %v", err)
	}
	live := model.ItemStamp{RepoKey: "fed", Path: "a/b.jar", Stamp: at(100, 7, "jfrt@a"), SHA256: sha('a'), Size: 3}
	if err := st.Record(ctx, live); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Stamp(ctx, "fed", "a/b.jar"); err != nil || !reflect.DeepEqual(got, live) {
		t.Fatalf("stamp = %+v, %v; want %+v", got, err, live)
	}
	// A stale read cannot replace what another change recorded.
	newer := live
	newer.Stamp, newer.Deleted, newer.SHA256, newer.Size = at(200, 0, "jfrt@b"), true, "", 0
	stale := at(100, 6, "jfrt@a")
	if ok, err := st.Replace(ctx, &stale, newer); err != nil || ok {
		t.Fatalf("replace over a stale stamp = %v, %v", ok, err)
	}
	if ok, err := st.Replace(ctx, nil, newer); err != nil || ok {
		t.Fatalf("replace of none over a record = %v, %v", ok, err)
	}
	if ok, err := st.Replace(ctx, &live.Stamp, newer); err != nil || !ok {
		t.Fatalf("replace = %v, %v", ok, err)
	}
	if got, _ := st.Stamp(ctx, "fed", "a/b.jar"); !reflect.DeepEqual(got, newer) {
		t.Fatalf("replaced = %+v, want %+v", got, newer)
	}
	fresh := model.ItemStamp{RepoKey: "fed", Path: "c.txt", Stamp: at(150, 0, "jfrt@c"), Folder: true}
	if ok, err := st.Replace(ctx, nil, fresh); err != nil || !ok {
		t.Fatalf("replace of none = %v, %v", ok, err)
	}
	// A tombstone keeps whether its deletion left the evidence, through
	// each of the three writes, and a later change takes the mark away.
	kept := newer
	kept.Stamp, kept.KeepEvidence = at(300, 0, "jfrt@b"), true
	if ok, err := st.Replace(ctx, &newer.Stamp, kept); err != nil || !ok {
		t.Fatalf("replace by a tombstone that keeps the evidence = %v, %v", ok, err)
	}
	if got, _ := st.Stamp(ctx, "fed", "a/b.jar"); !reflect.DeepEqual(got, kept) {
		t.Fatalf("replaced = %+v, want %+v", got, kept)
	}
	inserted := model.ItemStamp{RepoKey: "fed", Path: "d.txt", Stamp: at(310, 0, "jfrt@b"), Deleted: true, KeepEvidence: true}
	if ok, err := st.Replace(ctx, nil, inserted); err != nil || !ok {
		t.Fatalf("insert of a tombstone that keeps the evidence = %v, %v", ok, err)
	}
	recorded := model.ItemStamp{RepoKey: "fed", Path: "e.txt", Stamp: at(320, 0, "jfrt@b"), Deleted: true, KeepEvidence: true}
	if err := st.Record(ctx, recorded); err != nil {
		t.Fatal(err)
	}
	for _, want := range []model.ItemStamp{inserted, recorded} {
		if got, err := st.Stamp(ctx, "fed", want.Path); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("stamp = %+v, %v; want %+v", got, err, want)
		}
	}
	if listed, err := st.List(ctx, "fed", "c.txt", 10); err != nil || len(listed) != 2 || !listed[0].KeepEvidence || !listed[1].KeepEvidence {
		t.Fatalf("listed = %+v, %v; want the two tombstones with their mark", listed, err)
	}
	recorded.Stamp, recorded.Deleted, recorded.KeepEvidence = at(330, 0, "jfrt@b"), false, false
	if err := st.Record(ctx, recorded); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Stamp(ctx, "fed", "e.txt"); err != nil || !reflect.DeepEqual(got, recorded) {
		t.Fatalf("stamp = %+v, %v; want %+v", got, err, recorded)
	}
}

// stampsPending: waiting content is not held; live content is, per
// repository.
func stampsPending(t *testing.T, st port.ItemStampStore) {
	t.Helper()
	ctx := t.Context()
	waiting := model.ItemStamp{
		RepoKey: "fed", Path: "w/2", Stamp: at(300, 0, "jfrt@b"),
		SHA256: sha('b'), Size: 9, Pending: []byte(`{"path":"w/2"}`),
	}
	waiting1 := waiting
	waiting1.Path = "w/1"
	other := waiting
	other.RepoKey = "other"
	held := model.ItemStamp{RepoKey: "fed", Path: "h", Stamp: at(300, 1, "jfrt@a"), SHA256: sha('c'), Size: 1}
	for _, v := range []model.ItemStamp{waiting, waiting1, other, held} {
		if err := st.Record(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.PendingOn(ctx, "fed", sha('b'))
	if err != nil || len(got) != 2 || got[0].Path != "w/1" || got[1].Path != "w/2" ||
		string(got[1].Pending) != `{"path":"w/2"}` {
		t.Fatalf("pending = %+v, %v", got, err)
	}
	for _, c := range []struct {
		repo, sha string
		want      bool
	}{{"fed", sha('c'), true}, {"fed", sha('b'), false}, {"other", sha('c'), false}, {"fed", sha('a'), false}} {
		if is, err := st.Holds(ctx, c.repo, c.sha); err != nil || is != c.want {
			t.Fatalf("holds %s %s = %v, %v", c.repo, c.sha[:1], is, err)
		}
	}
}

// stampsPrune: tombstones before the cutoff go and later ones and live
// records stay; Clear empties one repository; a rolled-back record is not
// kept.
func stampsPrune(t *testing.T, s StampsStore) {
	t.Helper()
	ctx := t.Context()
	st := s.Stamps()
	for _, v := range []model.ItemStamp{
		{RepoKey: "fed", Path: "early", Stamp: at(200, 4, "jfrt@b"), Deleted: true},
		{RepoKey: "fed", Path: "late", Stamp: at(200, 5, "jfrt@a"), Deleted: true},
		{RepoKey: "fed", Path: "live", Stamp: at(100, 0, "jfrt@a"), SHA256: sha('a')},
		{RepoKey: "other", Path: "kept", Stamp: at(300, 0, "jfrt@a")},
	} {
		if err := st.Record(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.PruneTombstones(ctx, outbox.HLC{Wall: 200, Logical: 5}); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	for p, want := range map[string]bool{"early": false, "late": true, "live": true} {
		if _, err := st.Stamp(ctx, "fed", p); (err == nil) != want {
			t.Fatalf("%s after pruning: %v", p, err)
		}
	}
	if err := st.Clear(ctx, "fed"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Stamp(ctx, "fed", "live"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("cleared: %v", err)
	}
	if _, err := st.Stamp(ctx, "other", "kept"); err != nil {
		t.Fatalf("other repository: %v", err)
	}
	err := s.Tx(ctx, func(ctx context.Context) error {
		if err := s.Stamps().Record(ctx, model.ItemStamp{RepoKey: "fed", Path: "gone", Stamp: at(1, 0, "jfrt@a")}); err != nil {
			return fmt.Errorf("record: %w", err)
		}
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatal(err)
	}
	if _, err := st.Stamp(ctx, "fed", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("rolled back record kept: %v", err)
	}
}
