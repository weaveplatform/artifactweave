package item

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// markedOnly is a format that admits only bundle writes, as releasebundles
// does, recording that the hooks saw the marker.
type markedOnly struct {
	generic.Handler
	saw *[]string
}

func (m markedOnly) Admit(ctx context.Context, _ format.Env, _ repo.Config, w format.Write) (format.Write, error) {
	if !artifactevents.IsBundleWrite(ctx) {
		return w, format.Rejectf(403, "unmarked")
	}
	*m.saw = append(*m.saw, "admit "+w.Path)
	return w, nil
}

func (m markedOnly) Deleting(ctx context.Context, _ format.Env, _ repo.Config, it model.Item) error {
	if !artifactevents.IsBundleWrite(ctx) {
		return format.Rejectf(403, "unmarked")
	}
	*m.saw = append(*m.saw, "deleting "+it.FullPath())
	return nil
}

// bundleWorld is the item world with a held blob ("held"), a feed, and the
// libs repository served by markedOnly.
func bundleWorld(t *testing.T) (*world, *recordingFeed, *[]string, model.Item) {
	t.Helper()
	w, f := feedWorld(t)
	held, err := w.deploy("held.txt", "held", kernel.Checksums{})
	if err != nil {
		t.Fatal(err)
	}
	f.heard()
	saw := &[]string{}
	w.svc.Formats = func(repo.PackageType) format.Handler { return markedOnly{saw: saw} }
	return w, f, saw, held
}

// PutBundle stores a file from a held blob under the marker, with its
// properties as the whole set, reported to the feed and the events as a
// local change; DeleteBundle removes it the same way.
func TestUnitPutBundle(t *testing.T) {
	ctx := t.Context()
	w, f, saw, held := bundleWorld(t)
	read := watchEvents(t, w)
	sha := held.Actual.SHA256
	it, err := w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: "/bundles/app/1/a.txt", SHA256: sha, Properties: model.Properties{"a": {"1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if it.FullPath() != "bundles/app/1/a.txt" || it.Actual != held.Actual || it.Size != held.Size {
		t.Fatalf("stored %+v", it)
	}
	if !slices.Equal(*saw, []string{"admit bundles/app/1/a.txt"}) {
		t.Fatalf("hooks saw %q", *saw)
	}
	if got := w.props("bundles/app/1/a.txt"); len(got) != 1 || !slices.Equal(got["a"], []string{"1"}) {
		t.Fatalf("properties %v", got)
	}
	if len(f.got) != 1 || f.got[0].Operation != artapi.ItemCreate || !slices.Equal(f.got[0].Properties["a"], []string{"1"}) {
		t.Fatalf("fed %+v", f.got)
	}
	wantHeard(t, f, "put bundles/app/1/a.txt")
	topics := func() []string {
		var out []string
		for _, e := range read() {
			out = append(out, e.Topic)
		}
		return out
	}
	if got := topics(); !slices.Contains(got, artapi.ArtifactDeployed) {
		t.Fatalf("events %q", got)
	}

	// Another put replaces the file's properties with its own, none clears.
	it, err = w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: "bundles/app/1/a.txt", SHA256: sha, Properties: model.Properties{"b": {"2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.props("bundles/app/1/a.txt"); len(got) != 1 || !slices.Equal(got["b"], []string{"2"}) {
		t.Fatalf("replaced properties %v", got)
	}
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "bundles/app/1/a.txt", SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	if got := w.props("bundles/app/1/a.txt"); len(got) != 0 {
		t.Fatalf("cleared properties %v", got)
	}
	wantHeard(t, f, "put bundles/app/1/a.txt", "put bundles/app/1/a.txt")

	// A client's delete is the format's to refuse; the bundle's passes.
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "bundles/app/1/a.txt"}, "alice"); err == nil {
		t.Fatal("the format did not see an unmarked delete")
	}
	*saw = nil
	if err := w.svc.DeleteBundle(ctx, w.loc, "bundles/app/1/a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.get(w.loc, "bundles/app/1/a.txt"); ok {
		t.Fatal("DeleteBundle left the file")
	}
	if !slices.Equal(*saw, []string{"deleting bundles/app/1/a.txt"}) {
		t.Fatalf("hooks saw %q", *saw)
	}
	wantHeard(t, f, "delete bundles/app/1/a.txt")
	if got := topics(); !slices.Contains(got, artapi.ArtifactDeleted) {
		t.Fatalf("events %q", got)
	}
	// Nothing at the path is no error; a folder there is a conflict.
	if err := w.svc.DeleteBundle(ctx, w.loc, "bundles/app/1/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.DeleteBundle(ctx, w.loc, "bundles/app"); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("delete of a folder: %v", err)
	}
}

// DeleteBundleFolder removes a version's folder with every file below it,
// through the same marked delete; a file at the path is a conflict and
// nothing there is no error.
func TestUnitDeleteBundleFolder(t *testing.T) {
	ctx := t.Context()
	w, f, saw, held := bundleWorld(t)
	for _, p := range []string{"rb/app/1/release-bundle.json.jws", "rb/app/1/libs/a.txt", "rb/app/2/a.txt"} {
		if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: p, SHA256: held.Actual.SHA256}); err != nil {
			t.Fatal(err)
		}
	}
	f.heard()
	if err := w.svc.DeleteBundleFolder(ctx, w.loc, "rb/app/1/libs/a.txt"); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("folder delete of a file: %v", err)
	}
	*saw = nil
	if err := w.svc.DeleteBundleFolder(ctx, w.loc, "rb/app/1"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"rb/app/1", "rb/app/1/libs/a.txt", "rb/app/1/release-bundle.json.jws"} {
		if _, ok := w.get(w.loc, p); ok {
			t.Fatalf("DeleteBundleFolder left %s", p)
		}
	}
	if _, ok := w.get(w.loc, "rb/app/2/a.txt"); !ok {
		t.Fatal("DeleteBundleFolder removed another version's file")
	}
	if len(*saw) == 0 {
		t.Fatal("the format saw no marked delete")
	}
	if err := w.svc.DeleteBundleFolder(ctx, w.loc, "rb/app/1"); err != nil {
		t.Fatalf("a second delete: %v", err)
	}
}

// PruneBundleFolder removes the emptied folder and each emptied one above
// it, stopping at a folder that still holds an item and
// never removing a file or the root.
func TestUnitPruneBundleFolder(t *testing.T) {
	ctx := t.Context()
	w, _, _, held := bundleWorld(t)
	for _, p := range []string{"a/b/c/one.txt", "a/keep.txt", "f/g/two.txt"} {
		if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: p, SHA256: held.Actual.SHA256}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"a/b/c/one.txt", "f/g/two.txt"} {
		if err := w.svc.DeleteBundle(ctx, w.loc, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.PruneBundleFolder(ctx, w.loc, "a/b/c"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"a/b/c": false, "a/b": false, "a": true, "a/keep.txt": true} {
		if _, ok := w.get(w.loc, p); ok != want {
			t.Fatalf("%s present %v, want %v", p, ok, want)
		}
	}
	// A folder already gone still lets its emptied parents go.
	if err := w.svc.DeleteBundleFolder(ctx, w.loc, "f/g"); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.PruneBundleFolder(ctx, w.loc, "/f/g/"); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.get(w.loc, "f"); ok {
		t.Fatal("the emptied parent of a missing folder was kept")
	}
	for _, p := range []string{"a/keep.txt", "", "/", "."} {
		if err := w.svc.PruneBundleFolder(ctx, w.loc, p); err != nil {
			t.Fatalf("prune %q: %v", p, err)
		}
	}
	if _, ok := w.get(w.loc, "a/keep.txt"); !ok {
		t.Fatal("a prune removed a file")
	}
	if err := w.svc.PruneBundleFolder(ctx, w.loc, "a/../b"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a bad path: %v", err)
	}
	remote := *repo.Defaults(&repo.Config{Key: "rem", Class: repo.Remote, URL: "https://example.com"})
	if err := w.svc.PruneBundleFolder(ctx, remote, "a"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a remote: %v", err)
	}
}

// PutBundle's and DeleteBundle's documented errors.
func TestUnitBundleErrors(t *testing.T) {
	ctx := t.Context()
	w, _, _, held := bundleWorld(t)
	sha := held.Actual.SHA256
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "x/y.txt", SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	remote := *repo.Defaults(&repo.Config{Key: "rem", Class: repo.Remote, URL: "https://example.com"})
	for name, c := range map[string]struct {
		p    BundlePut
		want []error
	}{
		"no blob": {
			BundlePut{Repo: w.loc, Path: "a.txt", SHA256: sums("missing").SHA256},
			[]error{kernel.ErrInvalid, ErrNoBlob},
		},
		"no SHA-256":    {BundlePut{Repo: w.loc, Path: "a.txt"}, []error{kernel.ErrInvalid}},
		"bad SHA-256":   {BundlePut{Repo: w.loc, Path: "a.txt", SHA256: "zz"}, []error{kernel.ErrInvalid, ErrBadChecksum}},
		"bad path":      {BundlePut{Repo: w.loc, Path: "a/../b", SHA256: sha}, []error{kernel.ErrInvalid, kernel.ErrInvalidItemPath}},
		"root":          {BundlePut{Repo: w.loc, Path: "/", SHA256: sha}, []error{kernel.ErrInvalid}},
		"folder in way": {BundlePut{Repo: w.loc, Path: "x", SHA256: sha}, []error{kernel.ErrConflict, ErrConflict}},
		"file in way":   {BundlePut{Repo: w.loc, Path: "x/y.txt/z", SHA256: sha}, []error{kernel.ErrConflict}},
		"remote":        {BundlePut{Repo: remote, Path: "a.txt", SHA256: sha}, []error{kernel.ErrInvalid}},
	} {
		_, err := w.svc.PutBundle(ctx, c.p)
		for _, want := range c.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		}
	}
	if err := w.svc.DeleteBundle(ctx, remote, "a.txt"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("delete from a remote: %v", err)
	}
	if err := w.svc.DeleteBundle(ctx, w.loc, "/"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("delete of the root: %v", err)
	}
	// A format's own refusal comes back as the format made it.
	w.svc.Formats = func(repo.PackageType) format.Handler { return generic.Handler{} }
	blackedOut := true
	w.loc.BlackedOut = &blackedOut
	_, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "a.txt", SHA256: sha})
	var r *format.RejectionError
	if !errors.As(err, &r) {
		t.Fatalf("a blacked-out repository: %v", err)
	}
}

// Both join the caller's transaction: a rollback leaves nothing, and
// reports nothing to the feed.
func TestUnitBundleWritesRollBack(t *testing.T) {
	ctx := t.Context()
	w, f, _, held := bundleWorld(t)
	boom := errors.New("boom")
	err := w.db.Tx(ctx, func(ctx context.Context) error {
		if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "r/a.txt", SHA256: held.Actual.SHA256}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, ok := w.get(w.loc, "r/a.txt"); ok {
		t.Fatal("a rolled-back put left the file")
	}
	if _, ok := w.get(w.loc, "r"); ok {
		t.Fatal("a rolled-back put left its folder")
	}
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "r/a.txt", SHA256: held.Actual.SHA256}); err != nil {
		t.Fatal(err)
	}
	f.heard()
	err = w.db.Tx(ctx, func(ctx context.Context) error {
		if err := w.svc.DeleteBundle(ctx, w.loc, "r/a.txt"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, ok := w.get(w.loc, "r/a.txt"); !ok {
		t.Fatal("a rolled-back delete removed the file")
	}
}

// HoldBundle indexes content the blob store holds but the index does not,
// with the checksums given, so PutBundle finds it; content the index holds
// keeps its own checksums. Each hold is a reference ReleaseBundle drops.
// Content the blob store lacks, another size and a missing SHA-256 are
// refused, and content garbage collection is removing is not held.
func TestUnitHoldBundle(t *testing.T) {
	ctx := t.Context()
	w, _, _, held := bundleWorld(t)
	fetched := sums("fetched")
	up, err := w.svc.Blobs.BeginUpload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Append(ctx, strings.NewReader("fetched")); err != nil {
		t.Fatal(err)
	}
	if _, err := up.Commit(ctx, blob.Digests{SHA256: fetched.SHA256}); err != nil {
		t.Fatal(err)
	}
	given := kernel.Checksums{SHA256: fetched.SHA256, SHA1: fetched.SHA1, MD5: fetched.MD5}
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "f.txt", SHA256: fetched.SHA256}); !errors.Is(err, ErrNoBlob) {
		t.Fatalf("a put of unindexed content: %v", err)
	}
	if err := w.svc.HoldBundle(ctx, given, 7); err != nil {
		t.Fatal(err)
	}
	b, err := w.db.Blobs().Get(ctx, fetched.SHA256)
	if err != nil || b.Refs != 1 || b.Checksums.SHA1 != fetched.SHA1 || b.Size != 7 {
		t.Fatalf("held row %+v %v", b, err)
	}
	if _, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: "f.txt", SHA256: fetched.SHA256}); err != nil {
		t.Fatalf("a put of held content: %v", err)
	}
	if err := w.svc.ReleaseBundle(ctx, fetched.SHA256); err != nil {
		t.Fatal(err)
	}
	if b, _ := w.db.Blobs().Get(ctx, fetched.SHA256); b.Refs != 1 {
		t.Fatalf("after the release the file alone refers to it: %d", b.Refs)
	}
	// Indexed content keeps its checksums whatever the source sent.
	lying := kernel.Checksums{SHA256: held.Actual.SHA256, SHA1: "not-the-sha1"}
	if err := w.svc.HoldBundle(ctx, lying, held.Size); err != nil {
		t.Fatal(err)
	}
	if b, _ := w.db.Blobs().Get(ctx, held.Actual.SHA256); b.Checksums.SHA1 != held.Actual.SHA1 {
		t.Fatalf("recorded SHA-1 %q", b.Checksums.SHA1)
	}
	for name, c := range map[string]struct {
		sums kernel.Checksums
		size int64
		want []error
	}{
		"absent":     {sums("absent"), 6, []error{kernel.ErrInvalid, ErrNoBlob}},
		"other size": {held.Actual, held.Size + 1, []error{kernel.ErrInvalid, ErrBadChecksum}},
		"no SHA-256": {kernel.Checksums{}, 1, []error{kernel.ErrInvalid, ErrBadChecksum}},
	} {
		err := w.svc.HoldBundle(ctx, c.sums, c.size)
		for _, want := range c.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		}
	}
	// Content being collected cannot be held: a retry after the engine
	// fetches it again succeeds.
	gone := sums("gone")
	up, err = w.svc.Blobs.BeginUpload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Append(ctx, strings.NewReader("gone")); err != nil {
		t.Fatal(err)
	}
	if _, err := up.Commit(ctx, blob.Digests{SHA256: gone.SHA256}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Blobs().MarkDeleting(ctx, blob.Blob{Checksums: gone, Size: 4}, at); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.HoldBundle(ctx, gone, 4); !errors.Is(err, ErrCollected) {
		t.Fatalf("hold of content being collected: %v", err)
	}
}

// PutBundle with Content stores those bytes, which no blob held before,
// under the marker and with the properties; a SHA-256 that is not theirs
// is refused and stores nothing.
func TestUnitPutBundleContent(t *testing.T) {
	ctx := t.Context()
	w, _, saw, _ := bundleWorld(t)
	content := []byte("signed manifest")
	it, err := w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: "app/1/release-bundle.json", Content: content, Properties: model.Properties{"a": {"1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if it.Actual.SHA256 != sums(string(content)).SHA256 || it.Size != int64(len(content)) {
		t.Fatalf("stored %+v", it)
	}
	if !slices.Equal(*saw, []string{"admit app/1/release-bundle.json"}) {
		t.Fatalf("hooks saw %q", *saw)
	}
	if got := w.props("app/1/release-bundle.json"); !slices.Equal(got["a"], []string{"1"}) {
		t.Fatalf("properties %v", got)
	}
	_, err = w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: "app/1/other.json", Content: content, SHA256: sums("else").SHA256,
	})
	if !errors.Is(err, kernel.ErrInvalid) || !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("a SHA-256 of other content: %v", err)
	}
	if _, ok := w.get(w.loc, "app/1/other.json"); ok {
		t.Fatal("a refused put stored the file")
	}
}

// unopenable is a blob store whose Open fails with err.
type unopenable struct {
	blob.Store
	err error
}

func (u unopenable) Open(context.Context, string) (io.ReadSeekCloser, blob.Info, error) {
	return nil, blob.Info{}, u.err
}

// OpenBundle returns a file's bytes. Nothing at the path, a folder and a
// file whose content the blob store lost are all not found, so a caller
// answers them alike; any other fault of the blob store is not.
func TestUnitOpenBundle(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	it, err := w.deploy("app/1/release-bundle.json.evd", `{"payload":"e30="}`, kernel.Checksums{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"app/1/release-bundle.json.evd", "/app/1/release-bundle.json.evd/"} {
		rc, err := w.svc.OpenBundle(ctx, w.loc, p)
		if err != nil {
			t.Fatalf("OpenBundle(%q): %v", p, err)
		}
		got, err := io.ReadAll(rc)
		if cerr := rc.Close(); err != nil || cerr != nil || string(got) != `{"payload":"e30="}` {
			t.Fatalf("OpenBundle(%q) read %q, %v, %v", p, got, err, cerr)
		}
	}
	for name, p := range map[string]string{"nothing at the path": "app/1/missing.evd", "a folder": "app/1"} {
		if rc, err := w.svc.OpenBundle(ctx, w.loc, p); !errors.Is(err, kernel.ErrNotFound) || rc != nil {
			t.Errorf("OpenBundle of %s = %v, %v; want kernel.ErrNotFound", name, rc, err)
		}
	}
	if err := w.svc.Blobs.Delete(ctx, it.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.OpenBundle(ctx, w.loc, "app/1/release-bundle.json.evd"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("OpenBundle of a file whose content is gone = %v, want kernel.ErrNotFound", err)
	}
	errBlobs := errors.New("the blob store is down")
	w.svc.Blobs = unopenable{Store: w.svc.Blobs, err: errBlobs}
	if _, err := w.svc.OpenBundle(ctx, w.loc, "app/1/release-bundle.json.evd"); !errors.Is(err, errBlobs) || errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("OpenBundle over a failing blob store = %v", err)
	}
}

// BundleProperties returns a file's properties in a map of its own, an
// empty one for a file without any. Nothing at the path and a folder are
// not found.
func TestUnitBundleProperties(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const path = "app/1/release-bundle.json.evd"
	if _, err := w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: path, Content: []byte(`{"payload":"e30="}`),
		Properties: model.Properties{"team": {"core"}, "env": {"prod", "test"}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, "/" + path + "/"} {
		got, err := w.svc.BundleProperties(ctx, w.loc, p)
		if err != nil || len(got) != 2 || !slices.Equal(got["team"], []string{"core"}) || !slices.Equal(got["env"], []string{"prod", "test"}) {
			t.Fatalf("BundleProperties(%q) = %v, %v", p, got, err)
		}
		// The map is the caller's: a change to it is none to the file.
		got["team"][0] = "changed"
		delete(got, "env")
	}
	if _, err := w.deploy("app/1/plain.txt", "plain", kernel.Checksums{}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.svc.BundleProperties(ctx, w.loc, "app/1/plain.txt"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("BundleProperties of a file without any = %v, %v", got, err)
	}
	for name, p := range map[string]string{"nothing at the path": "app/1/missing.evd", "a folder": "app/1"} {
		if got, err := w.svc.BundleProperties(ctx, w.loc, p); !errors.Is(err, kernel.ErrNotFound) || got != nil {
			t.Errorf("BundleProperties of %s = %v, %v; want kernel.ErrNotFound", name, got, err)
		}
	}
}

// BundleSHA256 tells what a path holds, and SetBundleProperties makes a set
// the whole one of the file there without writing the file. Nothing at the
// path and a folder are not found for both.
func TestUnitBundleSHA256AndSetProperties(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const path = "app/1/file.bin"
	it, err := w.svc.PutBundle(ctx, BundlePut{
		Repo: w.loc, Path: path, Content: []byte("v1"),
		Properties: model.Properties{"team": {"core"}, "env": {"prod"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, "/" + path + "/"} {
		if got, err := w.svc.BundleSHA256(ctx, w.loc, p); err != nil || got != it.Actual.SHA256 {
			t.Fatalf("BundleSHA256(%q) = %q, %v; want %q", p, got, err, it.Actual.SHA256)
		}
	}
	for name, p := range map[string]string{"nothing at the path": "app/1/missing.bin", "a folder": "app/1"} {
		if got, err := w.svc.BundleSHA256(ctx, w.loc, p); !errors.Is(err, kernel.ErrNotFound) || got != "" {
			t.Errorf("BundleSHA256 of %s = %q, %v; want kernel.ErrNotFound", name, got, err)
		}
		if err := w.svc.SetBundleProperties(ctx, w.loc, p, map[string][]string{"a": {"1"}}); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("SetBundleProperties of %s = %v, want kernel.ErrNotFound", name, err)
		}
	}

	want := map[string][]string{"env": {"test"}, "new": {"1", "2"}}
	// The second call finds the set in place and changes nothing.
	for range 2 {
		if err := w.svc.SetBundleProperties(ctx, w.loc, "/"+path, want); err != nil {
			t.Fatal(err)
		}
		got := w.props(path)
		if len(got) != 2 || !slices.Equal(got["env"], []string{"test"}) || !slices.Equal(got["new"], []string{"1", "2"}) {
			t.Fatalf("properties %v, want %v", got, want)
		}
	}
	if err := w.svc.SetBundleProperties(ctx, w.loc, path, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.props(path); len(got) != 0 {
		t.Fatalf("properties after an empty set: %v", got)
	}
	if after, ok := w.get(w.loc, path); !ok || after.Actual.SHA256 != it.Actual.SHA256 {
		t.Fatalf("the file after its properties were set: %+v, %v", after, ok)
	}

	remote := repo.Config{Key: "up", Class: repo.Remote}
	if err := w.svc.SetBundleProperties(ctx, remote, path, want); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("SetBundleProperties in a remote repository = %v, want kernel.ErrInvalid", err)
	}
}
