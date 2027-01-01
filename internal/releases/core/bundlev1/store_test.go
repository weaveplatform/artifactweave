package bundlev1

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// storedItems records the files put, keyed by repository/path, and refuses
// content in gone as collected, and every put once failAt puts have
// succeeded.
type storedItems struct {
	put    map[string]artifactsapi.BundlePut
	order  []string
	gone   map[string]bool
	failAt int
	calls  int
	// onPut runs after each recorded put, in its transaction.
	onPut func(ctx context.Context, calls int)
}

var errItems = errors.New("items unavailable")

func (f *storedItems) Put(ctx context.Context, p artifactsapi.BundlePut) error {
	f.calls++
	if f.failAt > 0 && f.calls > f.failAt {
		return errItems
	}
	if f.gone[p.SHA256] {
		return fmt.Errorf("%w: %w", kernel.ErrInvalid, artifactsapi.ErrNoContent)
	}
	if f.put == nil {
		f.put = map[string]artifactsapi.BundlePut{}
	}
	key := p.Repository + "/" + p.Path
	f.put[key] = p
	f.order = append(f.order, key)
	if f.onPut != nil {
		f.onPut(ctx, f.calls)
	}
	return nil
}

func (f *storedItems) Open(context.Context, string, string) (io.ReadCloser, error) {
	return nil, kernel.ErrNotFound
}

func (f *storedItems) Properties(context.Context, string, string) (map[string][]string, error) {
	return nil, kernel.ErrNotFound
}

func (f *storedItems) SHA256(context.Context, string, string) (string, error) {
	return "", kernel.ErrNotFound
}

func (f *storedItems) SetProperties(context.Context, string, string, map[string][]string) error {
	return kernel.ErrNotFound
}

func (f *storedItems) Delete(context.Context, string, string) error { return nil }

func (f *storedItems) DeleteFolder(context.Context, string, string) error { return nil }

func (f *storedItems) PruneFolder(context.Context, string, string) error { return nil }

func (f *storedItems) Hold(context.Context, artifactsapi.BundleContent) error { return nil }

func (f *storedItems) Release(context.Context, string) error { return nil }

// countingStore counts the transactions it runs.
type countingStore struct {
	port.Store
	txs int
}

func (c *countingStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	c.txs++
	return c.Store.Tx(ctx, fn) //nolint:wrapcheck // the store's own error
}

// signedVersion creates app/1 over five artifacts and signs it, and
// returns the fixture with the store work item it asked for.
func signedVersion(t *testing.T) (signingFixture, work.WorkItem) {
	t.Helper()
	f := newSigning(t, true)
	var many []artifactsapi.BundleItem
	for i := range 5 {
		many = append(many, item("libs", fmt.Sprintf("f%d.jar", i), fmt.Sprintf("sha%d", i),
			map[string][]string{"k": {fmt.Sprint(i)}}))
	}
	f.queries.items["many"] = many
	ctx := admin(t)
	if _, err := f.svc.Create(ctx, "app", "1", "", content("many")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Sign(ctx, "app", "1", nil, testPassphrase); err != nil {
		t.Fatal(err)
	}
	return f, work.WorkItem{Kind: StoreKind, Key: f.work.keys[0], Payload: []byte(f.work.payloads[0])}
}

// The store work copies each artifact by SHA-256 with its properties
// under <name>/<version>/<target path>, in transactions of Batch, then the
// canonical manifest, whose SHA-256 is the version's digest, and its JWS,
// with STORED in a last transaction. A second run finds STORED and copies
// nothing.
func TestUnitStorerStores(t *testing.T) {
	f, it := signedVersion(t)
	ctx := t.Context()
	items := &storedItems{}
	counting := &countingStore{Store: f.store}
	s := Storer{Store: counting, Items: items, Batch: 2}
	if err := s.Run(ctx, it); err != nil {
		t.Fatal(err)
	}
	if counting.txs != 4 {
		t.Fatalf("%d transactions, want 3 batches and the last", counting.txs)
	}
	want := []string{
		"release-bundles/app/1/libs/f0.jar", "release-bundles/app/1/libs/f1.jar", "release-bundles/app/1/libs/f2.jar",
		"release-bundles/app/1/libs/f3.jar", "release-bundles/app/1/libs/f4.jar",
		"release-bundles/app/1/" + ManifestFile, "release-bundles/app/1/" + JWSFile,
	}
	if !slices.Equal(items.order, want) {
		t.Fatalf("put %q", items.order)
	}
	if p := items.put[want[2]]; p.SHA256 != "sha2" || !slices.Equal(p.Properties["k"], []string{"2"}) || p.Content != nil {
		t.Fatalf("artifact put %+v", p)
	}
	b, err := f.store.Bundles().Get(ctx, "app", "1")
	if err != nil || b.State != model.BundleStored {
		t.Fatalf("after storing = %s, %v", b.State, err)
	}
	if got := items.put[want[5]].Content; signing.Digest(got) != b.ManifestSHA256 {
		t.Fatalf("the stored manifest's SHA-256 is not the version's: %s", got)
	}
	if got := string(items.put[want[6]].Content); got != b.ManifestJWS {
		t.Fatalf("stored JWS %q", got)
	}

	items.order = nil
	if err := s.Run(ctx, it); err != nil || len(items.order) != 0 {
		t.Fatalf("second run = %v, put %q", err, items.order)
	}
}

// A run that fails part-way leaves the version SIGNED and is retried; the
// retry puts every file again and ends STORED.
func TestUnitStorerRerunAfterFailure(t *testing.T) {
	f, it := signedVersion(t)
	ctx := t.Context()
	items := &storedItems{failAt: 3}
	s := Storer{Store: f.store, Items: items, Batch: 2}
	if err := s.Run(ctx, it); !errors.Is(err, errItems) || errors.Is(err, work.ErrPermanent) {
		t.Fatalf("failing run = %v", err)
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleSigned {
		t.Fatalf("after a failed run = %s", b.State)
	}
	items.failAt, items.order = 0, nil
	if err := s.Run(ctx, it); err != nil || len(items.order) != 7 {
		t.Fatalf("rerun = %v, put %q", err, items.order)
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleStored {
		t.Fatalf("after the rerun = %s", b.State)
	}
	// A failure writing the manifest leaves it SIGNED too.
	g, git := signedVersion(t)
	if err := (Storer{Store: g.store, Items: &storedItems{failAt: 5}}).Run(ctx, git); !errors.Is(err, errItems) {
		t.Fatalf("manifest failure = %v", err)
	}
	if b, _ := g.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleSigned {
		t.Fatalf("after a manifest failure = %s", b.State)
	}
}

// Content collected between create and sign leaves the version SIGNED,
// fails the item for good and logs the artifact's paths.
func TestUnitStorerMissingBlob(t *testing.T) {
	f, it := signedVersion(t)
	ctx := t.Context()
	var logs bytes.Buffer
	s := Storer{
		Store: f.store, Items: &storedItems{gone: map[string]bool{"sha3": true}},
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	err := s.Run(ctx, it)
	if !errors.Is(err, work.ErrPermanent) || !errors.Is(err, artifactsapi.ErrNoContent) || !strings.Contains(err.Error(), "libs/f3.jar") {
		t.Fatalf("missing blob = %v", err)
	}
	if !strings.Contains(logs.String(), "target=libs/f3.jar") || !strings.Contains(logs.String(), "source=libs/f3.jar") {
		t.Fatalf("log = %s", logs.String())
	}
	if b, _ := f.store.Bundles().Get(ctx, "app", "1"); b.State != model.BundleSigned {
		t.Fatalf("after a missing blob = %s", b.State)
	}
}

// Nothing is stored for a version that is gone or OPEN, and a payload
// that names no version fails for good.
func TestUnitStorerNothingToStore(t *testing.T) {
	f := newSigning(t, true)
	ctx := admin(t)
	items := &storedItems{}
	s := Storer{Store: f.store, Items: items}
	gone := work.WorkItem{Kind: StoreKind, Key: "app/9", Payload: []byte(`{"name":"app","version":"9"}`)}
	if err := s.Run(ctx, gone); err != nil {
		t.Fatalf("gone = %v", err)
	}
	if _, err := f.svc.Create(ctx, "app", "1", "", content("a")); err != nil {
		t.Fatal(err)
	}
	open := work.WorkItem{Kind: StoreKind, Key: "app/1", Payload: []byte(`{"name":"app","version":"1"}`)}
	if err := s.Run(ctx, open); err != nil || items.calls != 0 {
		t.Fatalf("open = %v, %d puts", err, items.calls)
	}
	// A version received from a source (DIST-03) is SIGNED but never
	// stored here: an item left for a deleted source version of the same
	// name and version copies nothing.
	if err := f.store.Bundles().Create(ctx, model.ReleaseBundle{
		Name: "app", Version: "r", State: model.BundleSigned, Origin: model.BundleReceived,
	}, []model.BundleArtifact{{SourcePath: "libs/a", TargetPath: "libs/a"}}); err != nil {
		t.Fatal(err)
	}
	received := work.WorkItem{Kind: StoreKind, Key: "app/r", Payload: []byte(`{"name":"app","version":"r"}`)}
	if err := s.Run(ctx, received); err != nil || items.calls != 0 {
		t.Fatalf("received = %v, %d puts", err, items.calls)
	}
	if b, err := f.store.Bundles().Get(ctx, "app", "r"); err != nil || b.State != model.BundleSigned {
		t.Fatalf("received version %+v %v", b, err)
	}
	for _, payload := range []string{`not json`, `{"name":"app"}`} {
		if err := s.Run(ctx, work.WorkItem{Kind: StoreKind, Key: "x", Payload: []byte(payload)}); !errors.Is(err, work.ErrPermanent) {
			t.Fatalf("payload %s = %v", payload, err)
		}
	}
}

// A version deleted while it is being stored stops the copy at the next
// batch, which re-reads it under its lock: the delete removed the folder,
// and nothing copied after it would be removed with it.
func TestUnitStorerStopsForADeletedVersion(t *testing.T) {
	f, it := signedVersion(t)
	items := &storedItems{}
	items.onPut = func(ctx context.Context, calls int) {
		if calls == 2 {
			if err := f.store.Bundles().Delete(ctx, "app", "1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := (Storer{Store: f.store, Items: items, Batch: 2}).Run(t.Context(), it); err != nil {
		t.Fatalf("run = %v", err)
	}
	if len(items.order) != 2 {
		t.Fatalf("put %q after the delete", items.order)
	}
}
