package item

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeProtector protects the paths it is given, "<repository>/<path>", for
// the release bundle version app:1.0, and records what it is asked.
type fakeProtector struct {
	paths []string
	err   error
	asked []string
}

func (p *fakeProtector) protection(repository, path string) artapi.Protection {
	return artapi.Protection{Repository: repository, Path: path, BundleName: "app", BundleVersion: "1.0"}
}

func (p *fakeProtector) Protected(_ context.Context, repository, path string) (artapi.Protection, bool, error) {
	p.asked = append(p.asked, "file "+repository+"/"+path)
	if p.err != nil {
		return artapi.Protection{}, false, p.err
	}
	if !slices.Contains(p.paths, repository+"/"+path) {
		return artapi.Protection{}, false, nil
	}
	return p.protection(repository, path), true, nil
}

func (p *fakeProtector) ProtectedBelow(_ context.Context, repository, folder string) (artapi.Protection, bool, error) {
	p.asked = append(p.asked, "below "+repository+"/"+folder)
	if p.err != nil {
		return artapi.Protection{}, false, p.err
	}
	sorted := slices.Sorted(slices.Values(p.paths))
	for _, full := range sorted {
		path, ok := strings.CutPrefix(full, repository+"/")
		if ok && (folder == "" || path == folder || strings.HasPrefix(path, folder+"/")) {
			return p.protection(repository, path), true, nil
		}
	}
	return artapi.Protection{}, false, nil
}

// protectedText is JFrog's sentence for the file at repository/path.
func protectedText(at string) string {
	return "The artifact " + at + " is protected by Release Bundle v2 app:1.0 and cannot be deleted directly. Delete that promotion."
}

// protecting is a world whose item service asks a protector of paths.
func protecting(t *testing.T, paths ...string) (*world, *fakeProtector) {
	t.Helper()
	w := newWorld(t)
	p := &fakeProtector{paths: paths}
	w.svc.Protector = p
	return w, p
}

// wantProtected fails unless err is the refusal of a promoted file: a
// rejection of 409 with text, behind which the typed refusal is found.
func wantProtected(t *testing.T, what string, err error, text string) {
	t.Helper()
	var rejected *format.RejectionError
	var protected *artapi.ProtectedError
	if !errors.As(err, &rejected) || !errors.As(err, &protected) {
		t.Fatalf("%s: %v, want the refusal of a promoted file", what, err)
	}
	if rejected.Status != http.StatusConflict || rejected.Message != text || protected.Error() != text {
		t.Fatalf("%s: %d %q\nwant 409 %q", what, rejected.Status, rejected.Message, text)
	}
}

// content fails unless the file at p of the world's repository holds body.
func (w *world) content(p, body string) {
	w.t.Helper()
	it, ok := w.get(w.loc, p)
	if !ok || it.Actual.SHA256 != sums(body).SHA256 {
		w.t.Fatalf("%s holds %q (found %v), want the bytes %q", p, it.Actual.SHA256, ok, body)
	}
}

func TestUnitProtectedError(t *testing.T) {
	e := &artapi.ProtectedError{Protection: artapi.Protection{
		Repository: "libs", Path: "a/x.txt", BundleName: "app", BundleVersion: "1.0",
	}}
	text := protectedText("libs/a/x.txt")
	if e.Error() != text {
		t.Fatalf("a delete: %q", e.Error())
	}
	if got, want := e.Undeploy("libs", "a").Error(), "Undeploy of path: 'libs/a' was canceled: "+text; got != want {
		t.Fatalf("a folder's delete: %q", got)
	}
	if got, want := e.Transfer("move", "libs/a", "other/b").Error(),
		"Failed to move from src=libs/a to target=/other/b: "+text; got != want {
		t.Fatalf("a transfer: %q", got)
	}
	// The derived refusals are copies: the original keeps its own text.
	if e.Error() != text {
		t.Fatalf("the refusal changed: %q", e.Error())
	}
	e.Deploy = true
	if got, want := e.Error(), "org.artifactory.exception.CancelException: "+text; got != want {
		t.Fatalf("a deploy: %q", got)
	}
}

func TestUnitProtectedFileDelete(t *testing.T) {
	ctx := t.Context()
	w, p := protecting(t, "libs/a/x.txt")
	w.must("a/x.txt", "one")
	w.must("a/y.txt", "two")
	w.must("b/z.txt", "three")
	text := protectedText("libs/a/x.txt")

	_, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a/x.txt"}, "alice")
	wantProtected(t, "the file", err, text)
	_, err = w.svc.Purge(ctx, Target{Repo: w.loc, Path: "a/x.txt"})
	wantProtected(t, "the file, past the trash can", err, text)
	// One protected file refuses the whole folder, and nothing goes.
	_, err = w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a"}, "alice")
	wantProtected(t, "its folder", err, "Undeploy of path: 'libs/a' was canceled: "+text)
	_, err = w.svc.Delete(ctx, Target{Repo: w.loc, Path: ""}, "alice")
	wantProtected(t, "the repository's content", err, "Undeploy of path: 'libs/' was canceled: "+text)
	w.content("a/x.txt", "one")
	w.content("a/y.txt", "two")
	w.content("b/z.txt", "three")
	if trashed := w.trashed(); len(trashed) != 0 {
		t.Fatalf("a refused delete reached the trash can: %v", trashed)
	}

	// A file beside it, and a folder that holds none, go as before.
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a/y.txt"}, "alice"); err != nil {
		t.Fatalf("the file beside it: %v", err)
	}
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "b"}, "alice"); err != nil {
		t.Fatalf("another folder: %v", err)
	}
	w.has(w.loc, false, "a/y.txt", "b/z.txt")

	// The answer is read inside the transaction that would remove.
	p.err = errors.New("the rows cannot be read")
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a/x.txt"}, "alice"); !errors.Is(err, p.err) {
		t.Fatalf("a protector that fails on a file: %v", err)
	}
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: "a"}, "alice"); !errors.Is(err, p.err) {
		t.Fatalf("a protector that fails on a folder: %v", err)
	}
	w.content("a/x.txt", "one")
}

func TestUnitProtectedSidecarDelete(t *testing.T) {
	w := keeping(t)
	w.svc.Protector = &fakeProtector{paths: []string{"libs/a/x.bin.sig"}}
	w.must("a/x.bin", "one")
	w.must("a/x.bin.sig", "signature")
	// The sidecar goes with its file, so it refuses the file's delete.
	_, err := w.svc.Delete(t.Context(), Target{Repo: w.loc, Path: "a/x.bin"}, "alice")
	wantProtected(t, "a file whose sidecar is promoted", err, protectedText("libs/a/x.bin.sig"))
	w.has(w.loc, true, "a/x.bin", "a/x.bin.sig")
}

func TestUnitProtectedFileDeploy(t *testing.T) {
	ctx := t.Context()
	w, p := protecting(t, "libs/a/x.txt")
	seeded, err := w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a/x.txt"}, Body: strings.NewReader("one"),
		Properties: model.Properties{"k": {"v"}}, By: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A first write costs no question: only a path that holds a file can
	// hold a promoted one.
	if len(p.asked) != 0 {
		t.Fatalf("a write to an empty path asked %v", p.asked)
	}
	text := "org.artifactory.exception.CancelException: " + protectedText("libs/a/x.txt")
	for _, body := range []string{"other", "one"} {
		_, err := w.svc.Deploy(ctx, Deploy{
			Target: Target{Repo: w.loc, Path: "a/x.txt"}, Body: strings.NewReader(body),
			Properties: model.Properties{"k": {"changed"}}, By: "bob",
		})
		wantProtected(t, "a deploy of "+body, err, text)
	}
	_, err = w.svc.DeployByChecksum(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a/x.txt"}, Declared: kernel.Checksums{SHA256: sums("one").SHA256}, By: "bob",
	})
	wantProtected(t, "a deploy by checksum", err, text)
	w.content("a/x.txt", "one")
	if got := w.props("a/x.txt"); !slices.Equal(got["k"], []string{"v"}) {
		t.Fatalf("a refused deploy changed the properties: %v", got)
	}
	if it, _ := w.get(w.loc, "a/x.txt"); it.ModifiedBy != seeded.ModifiedBy {
		t.Fatalf("a refused deploy changed the file: %+v", it)
	}

	// A property change is no deletion, and passes.
	if err := w.svc.Annotate(ctx, w.loc, seeded, model.Properties{"k": {"set"}}, nil); err != nil {
		t.Fatalf("a property change: %v", err)
	}
	if got := w.props("a/x.txt"); !slices.Equal(got["k"], []string{"set"}) {
		t.Fatalf("the properties after a change: %v", got)
	}
	// A write that never replaces is refused as existing, and says that
	// a promotion holds the file. It still reads as "already there" to
	// the callers that take that for done.
	_, err = w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a/x.txt"}, Body: strings.NewReader("other"), IfAbsent: true, By: "bob",
	})
	wantProtected(t, "a deploy that never replaces", err, text)
	if !errors.Is(err, ErrExists) {
		t.Fatalf("a deploy that never replaces: %v, want ErrExists as well", err)
	}
	// Another path is written as before.
	w.must("a/y.txt", "two")
	w.must("a/y.txt", "three")
	_, err = w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: w.loc, Path: "a/y.txt"}, Body: strings.NewReader("other"), IfAbsent: true, By: "bob",
	})
	var protected *artapi.ProtectedError
	if !errors.Is(err, ErrExists) || errors.As(err, &protected) {
		t.Fatalf("a deploy that never replaces, to a path nobody holds: %v", err)
	}

	p.err = errors.New("the rows cannot be read")
	if _, err := w.deploy("a/x.txt", "other", kernel.Checksums{}); !errors.Is(err, p.err) {
		t.Fatalf("a protector that fails: %v", err)
	}
	w.content("a/x.txt", "one")
}

func TestUnitProtectedFileTransfer(t *testing.T) {
	text := protectedText("libs/a/x.txt")
	seed := func(t *testing.T) (*world, repo.Config) {
		t.Helper()
		w, _ := protecting(t, "libs/a/x.txt")
		other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
		w.must("a/x.txt", "one")
		w.must("a/y.txt", "two")
		w.must("c.txt", "three")
		return w, other
	}
	from := func(w *world, p string) Target { return Target{Repo: w.loc, Path: p} }
	for _, tc := range []struct {
		name string
		t    func(w *world, other repo.Config) Transfer
		want string
	}{
		{"a move of the file", func(w *world, other repo.Config) Transfer {
			return Transfer{From: from(w, "a/x.txt"), To: Target{Repo: other, Path: "x.txt"}, Move: true}
		}, text},
		{"a move of the folder that holds it", func(w *world, other repo.Config) Transfer {
			return Transfer{From: from(w, "a"), To: Target{Repo: other, Path: "b"}, Move: true}
		}, "Failed to move from src=libs/a to target=/other/b: " + text},
		{"a dry run of that move", func(w *world, other repo.Config) Transfer {
			return Transfer{From: from(w, "a"), To: Target{Repo: other, Path: "b"}, Move: true, Dry: true}
		}, "Failed to move from src=libs/a to target=/other/b: " + text},
		{"a copy onto it", func(w *world, _ repo.Config) Transfer {
			return Transfer{From: from(w, "c.txt"), To: from(w, "a/x.txt"), CanOverwrite: true}
		}, "Failed to copy from src=libs/c.txt to target=/libs/a/x.txt: " + text},
		{"a move onto it", func(w *world, _ repo.Config) Transfer {
			return Transfer{From: from(w, "c.txt"), To: from(w, "a/x.txt"), Move: true, CanOverwrite: true}
		}, "Failed to move from src=libs/c.txt to target=/libs/a/x.txt: " + text},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, other := seed(t)
			_, err := w.svc.Transfer(t.Context(), tc.t(w, other))
			wantProtected(t, tc.name, err, tc.want)
			w.content("a/x.txt", "one")
			w.content("a/y.txt", "two")
			w.content("c.txt", "three")
			if got := w.tree(other); len(got) != 0 {
				t.Fatalf("a refused transfer landed %v", got)
			}
		})
	}

	t.Run("a copy onto it of the same bytes", func(t *testing.T) {
		w, _ := seed(t)
		w.must("same.txt", "one")
		_, err := w.svc.Transfer(t.Context(), Transfer{From: from(w, "same.txt"), To: from(w, "a/x.txt"), CanOverwrite: true})
		wantProtected(t, "identical content", err, "Failed to copy from src=libs/same.txt to target=/libs/a/x.txt: "+text)
	})
	t.Run("what passes", func(t *testing.T) {
		w, other := seed(t)
		// A copy takes nothing from its source.
		res := w.transfer(Transfer{From: from(w, "a/x.txt"), To: Target{Repo: other, Path: "x.txt"}})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("a copy from it: %+v", res)
		}
		// The target is asked file by file, so a file landing beside the
		// promoted one, in its folder, passes.
		res = w.transfer(Transfer{From: from(w, "c.txt"), To: from(w, "a/c.txt"), Move: true})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("a move into its folder: %+v", res)
		}
		res = w.transfer(Transfer{From: from(w, "a/y.txt"), To: Target{Repo: other, Path: "y.txt"}, Move: true})
		if res.Files != 1 || res.Failed != 0 {
			t.Fatalf("a move of the file beside it: %+v", res)
		}
		w.content("a/x.txt", "one")
		w.has(w.loc, true, "a/c.txt")
		w.has(w.loc, false, "c.txt", "a/y.txt")
		w.has(other, true, "x.txt", "y.txt")
	})
	t.Run("a sidecar that travels with its file", func(t *testing.T) {
		w := keeping(t)
		w.svc.Protector = &fakeProtector{paths: []string{"libs/a/x.bin.sig"}}
		w.must("a/x.bin", "one")
		w.must("a/x.bin.sig", "signature")
		_, err := w.svc.Transfer(t.Context(), Transfer{From: from(w, "a/x.bin"), To: from(w, "b/x.bin"), Move: true})
		wantProtected(t, "a move that takes a promoted sidecar", err,
			"Failed to move from src=libs/a/x.bin to target=/libs/b/x.bin: "+protectedText("libs/a/x.bin.sig"))
		w.has(w.loc, true, "a/x.bin", "a/x.bin.sig")
		w.has(w.loc, false, "b/x.bin")
	})
	t.Run("a protector that fails", func(t *testing.T) {
		w, other := seed(t)
		fault := errors.New("the rows cannot be read")
		w.svc.Protector = &fakeProtector{err: fault}
		for name, tr := range map[string]Transfer{
			"the source":  {From: from(w, "a"), To: Target{Repo: other, Path: "b"}, Move: true},
			"the target":  {From: from(w, "c.txt"), To: from(w, "a/x.txt"), CanOverwrite: true},
			"the dry run": {From: from(w, "a"), To: Target{Repo: other, Path: "b"}, Move: true, Dry: true},
		} {
			if _, err := w.svc.Transfer(t.Context(), tr); !errors.Is(err, fault) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		w.content("a/x.txt", "one")
	})
}

// TestUnitProtectedFileRemoteChange proves that a change a federation
// member sends is applied to a promoted file: refusing it would leave the
// members with different content.
func TestUnitProtectedFileRemoteChange(t *testing.T) {
	w, p := protecting(t, "libs/a/x.txt", "libs/a/y.txt")
	w.must("a/x.txt", "one")
	w.must("a/y.txt", "two")
	remote := artifactevents.WithRemote(t.Context())

	if _, err := w.svc.Deploy(remote, Deploy{
		Target: Target{Repo: w.loc, Path: "a/x.txt"}, Body: strings.NewReader("other"), By: "peer",
	}); err != nil {
		t.Fatalf("a member's deploy: %v", err)
	}
	w.content("a/x.txt", "other")
	if _, err := w.svc.Delete(remote, Target{Repo: w.loc, Path: "a/y.txt"}, "peer"); err != nil {
		t.Fatalf("a member's delete: %v", err)
	}
	w.has(w.loc, false, "a/y.txt")
	if _, err := w.svc.Delete(remote, Target{Repo: w.loc, Path: "a"}, "peer"); err != nil {
		t.Fatalf("a member's delete of the folder: %v", err)
	}
	w.has(w.loc, false, "a/x.txt")
	if len(p.asked) != 0 {
		t.Fatalf("a member's change asked the protector: %v", p.asked)
	}
}

// TestUnitProtectedFormatEnvironment proves the rule of the four
// functions by which a format reaches the store: what the server writes
// or removes as a consequence of a write that was admitted is not
// refused, a cleanup leaves a promoted file and goes on, and a move
// reports it as not moved.
func TestUnitProtectedFormatEnvironment(t *testing.T) {
	ctx := t.Context()
	w, _ := protecting(t, "libs/index.json", "libs/held.json", "libs/snap/b.jar", "libs/work/x.tgz")
	for p, body := range map[string]string{
		"index.json": "old", "held.json": "held",
		"snap/a.jar": "a", "snap/b.jar": "b", "snap/c.jar": "c", "work/x.tgz": "x",
	} {
		w.must(p, body)
	}
	env := w.svc.Env()

	for p, want := range map[string]bool{"held.json": true, "snap/a.jar": false} {
		if held, err := env.Protected(ctx, w.loc, false, p); err != nil || held != want {
			t.Fatalf("Protected of %s: %v, %v", p, held, err)
		}
	}

	if _, err := env.Derive(ctx, format.Derived{
		Repo: w.loc, Path: "index.json", Body: strings.NewReader("new"), By: "format",
	}); err != nil {
		t.Fatalf("Derive over a promoted file: %v", err)
	}
	w.content("index.json", "new")

	if err := env.Underive(ctx, w.loc, false, "held.json"); err != nil {
		t.Fatalf("Underive of a promoted file: %v", err)
	}
	w.has(w.loc, false, "held.json")

	if err := env.Remove(ctx, w.loc, []string{"snap/a.jar", "snap/b.jar", "snap/c.jar"}, "format"); err != nil {
		t.Fatalf("Remove past a promoted file: %v", err)
	}
	w.has(w.loc, false, "snap/a.jar", "snap/c.jar")
	w.content("snap/b.jar", "b")

	reason, err := env.Move(ctx, w.loc, "work/x.tgz", "pkg/x.tgz", "format")
	if err != nil || reason != protectedText("libs/work/x.tgz") {
		t.Fatalf("Move of a promoted file: %q, %v", reason, err)
	}
	w.content("work/x.tgz", "x")
	w.has(w.loc, false, "pkg/x.tgz")

	// A client's own deploy over the derived file is a client's write.
	_, err = w.deploy("index.json", "mine", kernel.Checksums{})
	wantProtected(t, "a client's deploy over the derived file", err,
		"org.artifactory.exception.CancelException: "+protectedText("libs/index.json"))

	// A protector that fails ends the cleanup and the move: neither can
	// know what it may touch.
	fault := errors.New("the rows cannot be read")
	w.svc.Protector = &fakeProtector{err: fault}
	env = w.svc.Env()
	if err := env.Remove(ctx, w.loc, []string{"snap/b.jar"}, "format"); !errors.Is(err, fault) {
		t.Fatalf("Remove with a protector that fails: %v", err)
	}
	if _, err := env.Move(ctx, w.loc, "work/x.tgz", "pkg/x.tgz", "format"); !errors.Is(err, fault) {
		t.Fatalf("Move with a protector that fails: %v", err)
	}
	w.content("snap/b.jar", "b")
	w.content("work/x.tgz", "x")
}

// TestUnitProtectedFileBecomesSo proves the move a format makes of a file
// a promotion came to hold after the format looked: the transfer's refusal
// is the reason, and no error.
func TestUnitProtectedFileBecomesSo(t *testing.T) {
	w := newWorld(t)
	w.must("work/x.tgz", "x")
	w.svc.Protector = &lateProtector{fakeProtector: fakeProtector{paths: []string{"libs/work/x.tgz"}}, quiet: 1}
	reason, err := w.svc.Env().Move(t.Context(), w.loc, "work/x.tgz", "pkg/x.tgz", "format")
	if err != nil || reason != protectedText("libs/work/x.tgz") {
		t.Fatalf("Move of a file promoted meanwhile: %q, %v", reason, err)
	}
	w.content("work/x.tgz", "x")
}

// lateProtector answers that nothing is protected for its first quiet
// questions about a file, and as its fakeProtector after.
type lateProtector struct {
	fakeProtector
	quiet int
}

func (p *lateProtector) Protected(ctx context.Context, repository, path string) (artapi.Protection, bool, error) {
	if p.quiet > 0 {
		p.quiet--
		return artapi.Protection{}, false, nil
	}
	return p.fakeProtector.Protected(ctx, repository, path)
}

// TestUnitProtectedCacheIsNotAsked proves that a remote's cache, which
// holds no promoted file, is changed without a question.
func TestUnitProtectedCacheIsNotAsked(t *testing.T) {
	w, u := remoteWorld(t)
	// The upload's path, as remoteWorld began it.
	const cachedPath = "a.bin"
	p := &fakeProtector{paths: []string{u.Repo.Key + "/" + cachedPath}}
	w.svc.Protector = p
	if _, err := w.svc.Cache(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(t.Context(), Target{Repo: u.Repo, Cached: true, Path: cachedPath, KeepEvidence: true}, "alice"); err != nil {
		t.Fatalf("a delete in a cache: %v", err)
	}
	if len(p.asked) != 0 {
		t.Fatalf("a cache asked the protector: %v", p.asked)
	}
}

// TestUnitItemServiceWithoutProtector proves that a service with no
// protector removes, replaces and moves as it did before there was one.
func TestUnitItemServiceWithoutProtector(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	if w.svc.Protector != nil {
		t.Fatal("the world's service has a protector")
	}
	w.must("a/x.txt", "one")
	w.must("a/y.txt", "two")
	w.must("b/z.txt", "three")
	w.must("a/x.txt", "other")
	w.content("a/x.txt", "other")
	res := w.transfer(Transfer{
		From: Target{Repo: w.loc, Path: "a/x.txt"}, To: Target{Repo: w.loc, Path: "a/y.txt"}, Move: true, CanOverwrite: true,
	})
	if res.Files != 1 || res.Failed != 0 {
		t.Fatalf("a move onto a file: %+v", res)
	}
	w.content("a/y.txt", "other")
	if err := w.svc.Env().Remove(ctx, w.loc, []string{"b/z.txt"}, "format"); err != nil {
		t.Fatalf("a format's cleanup: %v", err)
	}
	reason, err := w.svc.Env().Move(ctx, w.loc, "a/y.txt", "c/y.txt", "format")
	if err != nil || reason != "" {
		t.Fatalf("a format's move: %q, %v", reason, err)
	}
	if _, err := w.svc.Delete(ctx, Target{Repo: w.loc, Path: ""}, "alice"); err != nil {
		t.Fatalf("a delete of the repository's content: %v", err)
	}
	w.has(w.loc, false, "c/y.txt")
}

// TestUnitArchiveProtectedFile proves that an archive policy cannot take a
// promoted file from its path: the unit stays hot, whole.
func TestUnitArchiveProtectedFile(t *testing.T) {
	w, dst, req, first, second := seedArchiveVersion(t)
	held := w.loc.Key + "/" + second.FullPath()
	w.svc.Protector = &fakeProtector{paths: []string{held}}
	_, err := NewArchiveMover(w.db, w.svc, dst, nil).Move(t.Context(), req, false, archiveChecks(t, w))
	wantProtected(t, "an archive of a unit with a promoted file", err, protectedText(held))
	assertArchiveUnpublished(t, w, req, first, second)
}

// TestUnitProtectedFileRestore proves that a restore from the trash can
// replaces a promoted file no more than a deploy does, and that one beside
// it passes.
func TestUnitProtectedFileRestore(t *testing.T) {
	w, _ := protecting(t, "libs/a/x.txt")
	w.must("a/x.txt", "one")
	trashed := w.must("a/y.txt", "two")
	_, err := w.svc.Restore(t.Context(), Target{Repo: w.loc, Path: "a/x.txt"}, model.TrashRecord{Item: trashed}, "bob")
	wantProtected(t, "a restore over it", err, "org.artifactory.exception.CancelException: "+protectedText("libs/a/x.txt"))
	w.content("a/x.txt", "one")
	if _, err := w.svc.Restore(t.Context(), Target{Repo: w.loc, Path: "a/z.txt"}, model.TrashRecord{Item: trashed}, "bob"); err != nil {
		t.Fatalf("a restore beside it: %v", err)
	}
	w.content("a/z.txt", "two")
}

// TestUnitProtectedTransferTargetPlacedSincePlan proves that the target is
// asked about in the transaction, also where the plan, made before it, found
// nothing: a promotion may have placed a file there since.
func TestUnitProtectedTransferTargetPlacedSincePlan(t *testing.T) {
	w, _ := protecting(t, "libs/a/x.txt")
	w.must("c.txt", "three")
	_, err := w.svc.Transfer(t.Context(), Transfer{
		From: Target{Repo: w.loc, Path: "c.txt"}, To: Target{Repo: w.loc, Path: "a/x.txt"}, CanOverwrite: true,
	})
	wantProtected(t, "a copy onto a path the plan found free", err,
		"Failed to copy from src=libs/c.txt to target=/libs/a/x.txt: "+protectedText("libs/a/x.txt"))
	w.has(w.loc, false, "a/x.txt")
}

// TestUnitProtectedFileDeployWithoutDelete proves the order of the two
// refusals: a caller who may not replace the file is told so, and learns
// nothing of the promotion that holds it.
func TestUnitProtectedFileDeployWithoutDelete(t *testing.T) {
	w, _ := protecting(t, "libs/a/x.txt")
	w.must("a/x.txt", "one")
	_, err := w.svc.Deploy(t.Context(), Deploy{
		Target: Target{Repo: w.loc, Path: "a/x.txt"}, Body: strings.NewReader("other"), By: "bob",
		CanOverwritePath: func(string) bool { return false },
	})
	var denied *OverwriteDeniedError
	var protected *artapi.ProtectedError
	if !errors.As(err, &denied) || errors.As(err, &protected) {
		t.Fatalf("a deploy without the delete permission: %v", err)
	}
	w.content("a/x.txt", "one")
}

// patterned admits what the target's patterns accept, as the generic format
// does, and keeps sidecars as keeper does.
type patterned struct{ keeper }

func (patterned) Admit(_ context.Context, _ format.Env, c repo.Config, w format.Write) (format.Write, error) {
	if repo.PatternsOf(c).Accepts(w.Path, false) {
		return w, nil
	}
	return w, &format.RejectionError{Status: http.StatusConflict, Message: "rejected", Policy: true, Patterns: true}
}

// mayDeleteBut is a Target.CheckCurrent that refuses Delete at paths alone.
func mayDeleteBut(paths ...string) func(context.Context, string, bool, accessapi.Actions) error {
	return func(_ context.Context, p string, _ bool, want accessapi.Actions) error {
		if want.Has(accessapi.ActionDelete) && slices.Contains(paths, p) {
			return ErrPermissionDenied
		}
		return nil
	}
}

// A caller with Delete on a folder but not on the promoted file in it is
// refused the folder's move for that right, as without the promotion. The
// dry run, which reports no missing right of the source, reports none.
func TestUnitProtectedSourceWithoutDelete(t *testing.T) {
	for _, dry := range []bool{false, true} {
		for _, may := range []bool{false, true} {
			t.Run(fmt.Sprintf("dry=%v, may delete it=%v", dry, may), func(t *testing.T) {
				w, _ := protecting(t, "libs/a/x.txt")
				other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
				w.must("a/x.txt", "one")
				w.must("a/y.txt", "two")
				from := Target{Repo: w.loc, Path: "a"}
				if !may {
					from.CheckCurrent = mayDeleteBut("a/x.txt")
				}
				res, err := w.svc.Transfer(t.Context(), Transfer{
					From: from, To: Target{Repo: other, Path: "b"}, Move: true, Dry: dry,
					CanOverwritePath: func(string) bool { return true },
				})
				var protected *artapi.ProtectedError
				switch {
				case may:
					wantProtected(t, "with the right", err, "Failed to move from src=libs/a to target=/other/b: "+protectedText("libs/a/x.txt"))
				case dry:
					if err != nil || res.Files != 2 || res.Failed != 0 {
						t.Errorf("%+v, %v, want the report of a move that nothing refuses", res, err)
					}
				case !errors.Is(err, ErrPermissionDenied) || errors.As(err, &protected):
					t.Errorf("%v, want the missing right alone", err)
				}
				w.content("a/x.txt", "one")
				w.content("a/y.txt", "two")
				if got := w.tree(other); len(got) != 0 {
					t.Errorf("the target holds %v", got)
				}
			})
		}
	}
}

// TestUnitProtectedFileRefusedOtherwise proves what a promoted file does to
// a copy or move through the API in which something else is refused as well,
// by the target's patterns or a missing delete right. A promoted source
// that the caller may delete refuses a move whole, and so does a promoted
// target that they may replace. One they may not delete or replace, or that
// lands below a folder they may not replace, is refused as it would be
// without the promotion: the others go, and nothing tells the caller of it.
func TestUnitProtectedFileRefusedOtherwise(t *testing.T) {
	type transferCase struct {
		name      string
		protected string
		from, to  string
		into      bool
		move      []bool
		exclude   string
		keep      []string // no delete right here in the target
		stay      []string // no delete right here in the source
		second    string   // promoted too, and named when it may be moved
		failFast  bool
		ordinary  bool   // the promotion changes nothing
		text      string // what the refusal says before the sentence
	}
	both := []bool{false, true}
	for _, c := range []transferCase{
		{
			name: "source file, rejected", protected: "libs/a/x.txt", move: []bool{true},
			from: "a/x.txt", to: "new/x.txt", exclude: "**/x.txt",
		},
		{
			name: "source file, not replaced", protected: "libs/a/x.txt", move: []bool{true},
			from: "a/x.txt", to: "a/x.txt", keep: []string{"a/x.txt"},
		},
		{
			name: "file in a source folder, rejected", protected: "libs/a/x.txt", move: []bool{true},
			from: "a", to: "new", exclude: "**/x.txt", text: "Failed to VERB from src=libs/a to target=/other/new: ",
		},
		{
			name: "source folder, rejected", protected: "libs/a/x.txt", move: []bool{true},
			from: "a", to: "new", exclude: "new", text: "Failed to VERB from src=libs/a to target=/other/new: ",
		},
		{
			name: "source folder, not replaced", protected: "libs/a/x.txt", move: []bool{true},
			from: "a", to: "", into: true, keep: []string{"a"}, text: "Failed to VERB from src=libs/a to target=/other/: ",
		},
		{
			name: "sidecar of a source file, not replaced", protected: "libs/a/b.bin.sig", move: []bool{true},
			from: "a/b.bin", to: "a/b.bin", keep: []string{"a/b.bin"},
			text: "Failed to VERB from src=libs/a/b.bin to target=/other/a/b.bin: ",
		},
		{
			name: "file in a source folder, rejected and not movable", protected: "libs/a/x.txt", move: []bool{true}, ordinary: true,
			from: "a", to: "new", exclude: "**/x.txt", stay: []string{"a/x.txt"},
		},
		{
			name: "source folder, rejected, its file not movable", protected: "libs/a/x.txt", move: []bool{true}, ordinary: true,
			from: "a", to: "new", exclude: "new", stay: []string{"a/x.txt"},
		},
		{
			name: "source folder, not replaced, its file not movable", protected: "libs/a/x.txt", move: []bool{true}, ordinary: true,
			from: "a", to: "", into: true, keep: []string{"a"}, stay: []string{"a/x.txt"},
		},
		{
			name: "file in the source repository, rejected and not movable", protected: "libs/a/x.txt", move: []bool{true}, ordinary: true,
			from: "", to: "new", exclude: "**/x.txt", stay: []string{"a/x.txt"},
		},
		{
			name: "sidecar of a source file, not replaced and not movable", protected: "libs/a/b.bin.sig", move: []bool{true}, ordinary: true,
			from: "a/b.bin", to: "a/b.bin", keep: []string{"a/b.bin"}, stay: []string{"a/b.bin.sig"},
		},
		{
			name: "two files in a source folder, one not movable", protected: "libs/a/b.bin", second: "libs/a/x.txt", move: []bool{true},
			from: "a", to: "new", exclude: "new/b.bin", stay: []string{"a/b.bin"},
			text: "Failed to VERB from src=libs/a to target=/other/new: ",
		},
		{
			name: "target file, rejected", protected: "other/a/x.txt", move: both,
			from: "a/x.txt", to: "a/x.txt", exclude: "**/x.txt",
			text: "Failed to VERB from src=libs/a/x.txt to target=/other/a/x.txt: ",
		},
		{
			name: "target folder, rejected", protected: "other/a/x.txt", move: both,
			from: "a", to: "", into: true, exclude: "a", text: "Failed to VERB from src=libs/a to target=/other/: ",
		},
		{
			name: "target file beside one not replaced", protected: "other/a/x.txt", move: both,
			from: "a", to: "", into: true, keep: []string{"a/b.bin"},
			text: "Failed to VERB from src=libs/a to target=/other/: ",
		},
		{
			name: "after the refusal that ends the plan", protected: "other/a/x.txt", move: both,
			from: "a", to: "", into: true, keep: []string{"a/b.bin"}, failFast: true,
			text: "Failed to VERB from src=libs/a to target=/other/: ",
		},
		{
			name: "file held back with its sidecar", protected: "other/a/b.bin", move: both,
			from: "a", to: "", into: true, keep: []string{"a/b.bin.sig"},
			text: "Failed to VERB from src=libs/a to target=/other/: ",
		},
		{
			name: "target file, not replaced", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a/x.txt", to: "a/x.txt", keep: []string{"a/x.txt"},
		},
		{
			name: "target file, rejected and not replaced", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a/x.txt", to: "a/x.txt", exclude: "**/x.txt", keep: []string{"a/x.txt"},
		},
		{
			name: "file in a target folder, not replaced", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a", to: "", into: true, keep: []string{"a/x.txt"},
		},
		{
			name: "target folder, not replaced", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a", to: "", into: true, keep: []string{"a"},
		},
		{
			name: "target folder, rejected and not replaced", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a", to: "", into: true, exclude: "a", keep: []string{"a"},
		},
		{
			name: "folder not replaced, after the end of the plan", protected: "other/a/x.txt", move: both, ordinary: true,
			from: "a", to: "", into: true, keep: []string{"a"}, failFast: true,
		},
		{
			name: "sidecar of a file that is not replaced", protected: "other/a/b.bin.sig", move: both, ordinary: true,
			from: "a/b.bin", to: "a/b.bin", keep: []string{"a/b.bin"},
		},
		{
			name: "sidecar that is not replaced", protected: "other/a/b.bin.sig", move: both, ordinary: true,
			from: "a/b.bin", to: "a/b.bin", keep: []string{"a/b.bin.sig"},
		},
	} {
		// run makes the request in a world of its own, and returns its
		// result and what both repositories and the protected file hold.
		run := func(t *testing.T, move, dry, promoted bool) (res TransferResult, err error, source, target []string) {
			t.Helper()
			w := newWorld(t)
			w.svc.Formats = func(repo.PackageType) format.Handler { return patterned{} }
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			for _, p := range []string{"a/b.bin", "a/b.bin.sig", "a/x.txt"} {
				w.must(p, "new "+p)
				if _, err := w.svc.Deploy(t.Context(), Deploy{
					Target: Target{Repo: other, Path: p}, Body: strings.NewReader("old " + p),
				}); err != nil {
					t.Fatal(err)
				}
			}
			other.ExcludesPattern = &c.exclude
			if promoted {
				w.svc.Protector = &fakeProtector{paths: []string{c.protected, c.second}}
			}
			res, err = w.svc.Transfer(t.Context(), Transfer{
				From: Target{Repo: w.loc, Path: c.from, CheckCurrent: mayDeleteBut(c.stay...)}, To: Target{Repo: other, Path: c.to},
				IntoFolder: c.into, Move: move, Dry: dry, FailFast: c.failFast,
				CanOverwritePath: func(p string) bool { return !slices.Contains(c.keep, p) },
			})
			held := func(key repo.Config) []string {
				var out []string
				for _, p := range []string{"a/b.bin", "a/b.bin.sig", "a/x.txt"} {
					if it, ok := w.get(key, p); ok {
						out = append(out, p+" "+it.Actual.SHA256)
					}
				}
				return out
			}
			return res, err, held(w.loc), held(other)
		}
		content := func(age string) []string {
			var out []string
			for _, p := range []string{"a/b.bin", "a/b.bin.sig", "a/x.txt"} {
				out = append(out, p+" "+sums(age+" "+p).SHA256)
			}
			return out
		}
		for _, move := range c.move {
			for _, dry := range both {
				verb := "copy"
				if move {
					verb = "move"
				}
				t.Run(strings.Join([]string{c.name, verb, map[bool]string{true: "dry", false: "real"}[dry]}, "/"), func(t *testing.T) {
					plain, err, plainSource, plainTarget := run(t, move, dry, false)
					if err != nil || plain.Failed == 0 {
						t.Fatalf("without the promotion nothing refuses it: %+v, %v", plain, err)
					}
					res, err, source, target := run(t, move, dry, true)
					if c.ordinary {
						if err != nil || res.Refused != plain.Refused || res.Files != plain.Files || !slices.Equal(res.Messages, plain.Messages) {
							t.Errorf("%+v, %v, want as without the promotion: %+v", res, err, plain)
						}
						if !slices.Equal(source, plainSource) || !slices.Equal(target, plainTarget) {
							t.Errorf("source %v, target %v, want %v and %v", source, target, plainSource, plainTarget)
						}
						return
					}
					wantProtected(t, c.name, err, strings.Replace(c.text, "VERB", verb, 1)+protectedText(cmp.Or(c.second, c.protected)))
					if !slices.Equal(source, content("new")) || !slices.Equal(target, content("old")) {
						t.Errorf("a whole refusal changed something: source %v, target %v", source, target)
					}
				})
			}
		}
	}
}

// The right to replace a file is asked before its promotion inside the
// transaction too, where a caller may have lost it since the plan. Whether
// the file goes or something else refuses it, they learn nothing of the
// promotion.
func TestUnitProtectedFileRightLostSincePlan(t *testing.T) {
	for name, exclude := range map[string]string{"a file that goes": "", "a file the patterns reject": "**/x.txt"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.svc.Formats = func(repo.PackageType) format.Handler { return patterned{} }
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			w.must("a/x.txt", "new")
			if _, err := w.svc.Deploy(t.Context(), Deploy{
				Target: Target{Repo: other, Path: "a/x.txt"}, Body: strings.NewReader("old"),
			}); err != nil {
				t.Fatal(err)
			}
			other.ExcludesPattern = &exclude
			w.svc.Protector = &fakeProtector{paths: []string{"other/a/x.txt"}}
			_, err := w.svc.Transfer(t.Context(), Transfer{
				From: Target{Repo: w.loc, Path: "a/x.txt"},
				To: Target{Repo: other, Path: "a/x.txt", CheckCurrent: func(
					_ context.Context, _ string, _ bool, want accessapi.Actions,
				) error {
					if want.Has(accessapi.ActionDelete) {
						return kernel.ErrForbidden
					}
					return nil
				}},
				CanOverwritePath: func(string) bool { return true },
			})
			var protected *artapi.ProtectedError
			if !errors.Is(err, kernel.ErrForbidden) || errors.As(err, &protected) {
				t.Fatalf("%v, want the missing right alone", err)
			}
			if it, _ := w.get(other, "a/x.txt"); it.Actual.SHA256 != sums("old").SHA256 {
				t.Error("the target's file was replaced")
			}
		})
	}
}
