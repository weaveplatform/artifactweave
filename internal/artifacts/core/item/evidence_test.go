package item

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// evidenceRefused is the text 7.x answers a write below the folder with,
// spelled out so a change of the constant shows here.
const evidenceRefused = "The .evidence directory is read-only: skipping the operation on: 'libs/.evidence/'"

// wantEvidenceRefusal fails unless err is the folder's 403.
func wantEvidenceRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var rejected *format.RejectionError
	if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden || rejected.Message != evidenceRefused {
		t.Errorf("%s: %v, want the evidence folder's refusal", what, err)
	}
}

// evidenceWorld is the item world with a feed and one evidence file,
// .evidence/aa/doc.json of content "evidence", in libs.
func evidenceWorld(t *testing.T) (*world, *recordingFeed) {
	t.Helper()
	w, f := feedWorld(t)
	if err := w.svc.PutEvidence(t.Context(), w.loc, artapi.EvidenceFile{
		Path: ".evidence/aa/doc.json", Content: []byte("evidence"), CreatedBy: "server",
	}); err != nil {
		t.Fatal(err)
	}
	f.heard()
	return w, f
}

// tree lists c's items as "path sha256", folders with a trailing slash.
func (w *world) tree(c repo.Config) []string {
	w.t.Helper()
	var out []string
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.db.Items().Descendants(context.Background(), c.Key, false, "", page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, it := range batch {
			p := it.FullPath()
			if it.Folder {
				p += "/"
			}
			out = append(out, strings.TrimSpace(p+" "+it.Actual.SHA256))
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// TestUnitEvidenceGate: the folder is the server's in a local and a
// federated repository and in a remote one's cache, at the root only and
// by case; a federated
// member's change passes and a release bundle's write does not.
func TestUnitEvidenceGate(t *testing.T) {
	s := &Service{}
	local := repo.Config{Key: "libs", Class: repo.Local}
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		c       repo.Config
		cached  bool
		path    string
		refused bool
	}{
		{"the folder", t.Context(), local, false, ".evidence", true},
		{"the folder with slashes", t.Context(), local, false, "/.evidence/", true},
		{"a file below", t.Context(), local, false, ".evidence/aa/doc.json", true},
		{"a federated repository", t.Context(), repo.Config{Key: "libs", Class: repo.Federated}, false, ".evidence/x", true},
		{"a release bundle's write", artifactevents.WithBundleWrite(t.Context()), local, false, ".evidence/x", true},
		{"the server's own write through a client path", artifactevents.WithServerWrite(t.Context()), local, false, ".evidence/x", true},
		{"a federated member's change", artifactevents.WithRemote(t.Context()), local, false, ".evidence/x", false},
		{"a remote cache", t.Context(), repo.Config{Key: "libs", Class: repo.Remote}, true, ".evidence/x", true},
		{"a remote repository outside its cache", t.Context(), repo.Config{Key: "libs", Class: repo.Remote}, false, ".evidence/x", false},
		{"a cache flagged on a local", t.Context(), local, true, ".evidence/x", false},
		{"a virtual repository", t.Context(), repo.Config{Key: "libs", Class: repo.Virtual}, false, ".evidence/x", false},
		{"the root", t.Context(), local, false, "", false},
		{"below another folder", t.Context(), local, false, "libs/.evidence/x", false},
		{"another case", t.Context(), local, false, ".Evidence/x", false},
		{"the name as a prefix", t.Context(), local, false, ".evidencex", false},
	} {
		err := s.EvidenceGate(tc.ctx, tc.c, tc.cached, tc.path)
		switch {
		case tc.refused:
			wantEvidenceRefusal(t, tc.name, err)
		case err != nil:
			t.Errorf("%s: %v, want no refusal", tc.name, err)
		}
	}
	if !InEvidenceFolder(local, false, model.Item{Path: ".evidence/aa", Name: "doc.json"}) ||
		!InEvidenceFolder(local, false, model.Item{Path: kernel.RootPath, Name: ".evidence", Folder: true}) ||
		InEvidenceFolder(local, true, model.Item{Path: ".evidence", Name: "x", Cached: true}) ||
		!InEvidenceFolder(repo.Config{Key: "up", Class: repo.Remote}, true, model.Item{Path: ".evidence", Name: "x", Cached: true}) ||
		InEvidenceFolder(local, false, model.Item{Path: "libs/.evidence", Name: "x"}) ||
		InEvidenceFolder(local, false, model.Item{Folder: true}) {
		t.Error("InEvidenceFolder does not follow the gate")
	}
}

// TestUnitEvidenceGateRefusesClientWrites: every write of the item
// service that names a path refuses one in the evidence folder with the
// folder's 403, begins no upload and changes nothing; the same writes one
// folder down are ordinary.
func TestUnitEvidenceGateRefusesClientWrites(t *testing.T) {
	ctx := t.Context()
	w, f := evidenceWorld(t)
	other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	held := w.must("held.txt", "held")
	w.must("libs/.evidence/x", "nested")
	f.heard()
	blobs := &countingBlobs{Store: w.svc.Blobs}
	w.svc.Blobs = blobs
	before := w.tree(w.loc)
	doc, ok := w.get(w.loc, ".evidence/aa/doc.json")
	if !ok {
		t.Fatal("no evidence file")
	}
	at := func(p string) Target { return Target{Repo: w.loc, Path: p} }
	body := func(p string) Deploy { return Deploy{Target: at(p), Body: strings.NewReader("forged"), By: "alice"} }
	writes := map[string]func() error{
		"upload": func() error { _, err := w.svc.Deploy(ctx, body(".evidence/aa/forged.json")); return err },
		"upload over a file": func() error {
			_, err := w.svc.Deploy(ctx, body("/.evidence/aa/doc.json"))
			return err
		},
		"upload for a caller's own write": func() error { _, err := w.svc.Upload(ctx, body(".evidence/forged.json")); return err },
		"deploy of committed content": func() error {
			_, err := w.svc.DeployCommitted(ctx, Deploy{Target: at(".evidence/forged.json")}, blob.Info{Size: held.Size})
			return err
		},
		"deploy of a companion": func() error {
			info := blob.Info{Size: held.Size}
			_, err := w.svc.DeployWithCompanion(ctx,
				CommittedDeploy{Deploy: Deploy{Target: at("pkg.tgz")}, Info: info},
				CommittedDeploy{Deploy: Deploy{Target: at(".evidence/forged.json")}, Info: info})
			return err
		},
		"checksum deploy": func() error {
			_, err := w.svc.DeployByChecksum(ctx, Deploy{
				Target: at(".evidence/forged.json"), Declared: kernel.Checksums{SHA256: held.Actual.SHA256},
			})
			return err
		},
		"folder":     func() error { _, err := w.svc.MakeFolder(ctx, at(".evidence/forged/"), nil, "alice"); return err },
		"the folder": func() error { _, err := w.svc.MakeFolder(ctx, at(".evidence"), nil, "alice"); return err },
		"checksum sidecar": func() error {
			_, err := w.svc.RecordSidecar(ctx, at(".evidence/aa/doc.json"), SHA1, sums("evidence").SHA1, 40)
			return err
		},
		"property change": func() error { return w.svc.Annotate(ctx, w.loc, doc, model.Properties{"k": {"v"}}, nil) },
		"archive explosion": func() error {
			_, err := w.explode(".evidence/arc.zip", zipOf(t, entry{name: "a.txt", body: "a"}), true)
			return err
		},
		"archive entry": func() error {
			_, err := w.explode("arc.zip", zipOf(t, entry{name: "ok.txt", body: "ok"}, entry{name: ".evidence/forged.json", body: "x"}), false)
			return err
		},
		"archive folder entry": func() error {
			_, err := w.explode("arc.zip", zipOf(t, entry{name: ".evidence/"}), true)
			return err
		},
		"delete of a file": func() error { _, err := w.svc.Delete(ctx, at(".evidence/aa/doc.json"), "alice"); return err },
		"delete of the folder": func() error {
			_, err := w.svc.Delete(ctx, at(".evidence/"), "alice")
			return err
		},
		"restore": func() error {
			_, err := w.svc.Restore(ctx, at(".evidence/aa/gone.json"), model.TrashRecord{}, "alice")
			return err
		},
		"copy to": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: at("held.txt"), To: at(".evidence/held.txt")})
			return err
		},
		"copy into the folder": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: at("held.txt"), To: at(".evidence"), IntoFolder: true})
			return err
		},
		// An evidence file is copied with its subject and never by a
		// request that names it: the copy would be evidence of nothing.
		"copy from": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: at(".evidence/aa/doc.json"), To: Target{Repo: other, Path: "copies/doc.json"}})
			return err
		},
		"move from": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{
				From: at(".evidence/aa/doc.json"), To: Target{Repo: other, Path: "doc.json"}, Move: true,
			})
			return err
		},
		"move of the folder": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: at(".evidence"), To: Target{Repo: other, Path: "taken"}, Move: true})
			return err
		},
		// The request names libs/.evidence and the other repository's
		// root; only the plan knows the folder lands as .evidence there.
		"copy of a folder of the name to a root": func() error {
			_, err := w.svc.Transfer(ctx, Transfer{From: Target{Repo: other, Path: "libs/.evidence"}, To: at("")})
			return err
		},
		"release bundle put": func() error {
			_, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: ".evidence/forged.json", SHA256: held.Actual.SHA256})
			return err
		},
		"release bundle put of content": func() error {
			_, err := w.svc.PutBundle(ctx, BundlePut{Repo: w.loc, Path: ".evidence/forged.json", Content: []byte("x")})
			return err
		},
		"release bundle delete": func() error { return w.svc.DeleteBundle(ctx, w.loc, ".evidence/aa/doc.json") },
		"release bundle folder delete": func() error {
			return w.svc.DeleteBundleFolder(ctx, w.loc, ".evidence/aa")
		},
	}
	// The folder the last copy carries is an ordinary one in its source.
	if _, err := w.svc.Deploy(ctx, Deploy{
		Target: Target{Repo: other, Path: "libs/.evidence/x"}, Body: strings.NewReader("nested"),
	}); err != nil {
		t.Fatal(err)
	}
	// That deploy fed the item feed too; only the refused writes count below.
	f.heard()
	beforeOther, begun := w.tree(other), blobs.begun
	for name, write := range writes {
		wantEvidenceRefusal(t, name, write())
		if got := w.tree(w.loc); !slices.Equal(got, before) {
			t.Fatalf("%s changed libs:\n%q\nwant\n%q", name, got, before)
		}
		if got := w.tree(other); !slices.Equal(got, beforeOther) {
			t.Fatalf("%s changed other:\n%q\nwant\n%q", name, got, beforeOther)
		}
		if blobs.begun != begun {
			t.Fatalf("%s began an upload", name)
		}
		wantHeard(t, f)
	}
	if got := w.props(".evidence/aa/doc.json"); len(got) != 0 {
		t.Errorf("properties of the evidence file: %v", got)
	}
	if entries, _, err := w.db.Trash().List(ctx, "", "", kernel.Page{}); err != nil || len(entries) != 0 {
		t.Errorf("trash %v, %v", entries, err)
	}

	// One folder down, and in another case, the name is ordinary.
	for _, p := range []string{"libs/.evidence/y", ".Evidence/y", ".evidencex"} {
		if _, err := w.svc.Deploy(ctx, body(p)); err != nil {
			t.Errorf("upload to %s: %v", p, err)
		}
		if _, err := w.svc.Delete(ctx, at(p), "alice"); err != nil {
			t.Errorf("delete of %s: %v", p, err)
		}
	}
	// What a federated member sends is applied, the folder included.
	if err := w.svc.ApplyFederated(ctx, w.loc, artapi.ItemChange{
		Repository: "libs", Path: ".evidence/bb", Folder: true, ModifiedBy: "peer",
	}); err != nil {
		t.Errorf("a member's evidence folder: %v", err)
	}
	if _, ok := w.get(w.loc, ".evidence/bb"); !ok {
		t.Error("the member's folder was not stored")
	}
}

// renaming is a format that admits every file at to, resolves every
// download to to, and names to as the file a sidecar is recorded on.
type renaming struct {
	generic.Handler
	to string
}

func (r renaming) Admit(_ context.Context, _ format.Env, _ repo.Config, w format.Write) (format.Write, error) {
	w.Path = r.to
	return w, nil
}

func (r renaming) Resolve(context.Context, format.Env, repo.Config, format.Download) (string, error) {
	return r.to, nil
}

// TestUnitEvidenceGateChecksThePathWritten: the path a format admits, the
// path a worker moves an upload to and the path an archived record is
// restored to are asked as the request's own path is.
func TestUnitEvidenceGateChecksThePathWritten(t *testing.T) {
	ctx := t.Context()
	t.Run("a format's admitted path", func(t *testing.T) {
		w, _ := evidenceWorld(t)
		held := w.must("held.txt", "held")
		before := w.tree(w.loc)
		w.svc.Formats = func(repo.PackageType) format.Handler { return renaming{to: ".evidence/aa/forged.json"} }
		_, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: w.loc, Path: "pkg/a.bin"}, Body: strings.NewReader("a")})
		wantEvidenceRefusal(t, "upload", err)
		_, err = w.svc.DeployByChecksum(ctx, Deploy{
			Target: Target{Repo: w.loc, Path: "pkg/a.bin"}, Declared: kernel.Checksums{SHA256: held.Actual.SHA256},
		})
		wantEvidenceRefusal(t, "checksum deploy", err)
		_, err = w.svc.RecordSidecar(ctx, Target{Repo: w.loc, Path: "held.txt"}, SHA1, sums("held").SHA1, 40)
		wantEvidenceRefusal(t, "checksum sidecar", err)
		_, err = w.svc.Transfer(ctx, Transfer{From: Target{Repo: w.loc, Path: "held.txt"}, To: Target{Repo: w.loc, Path: "pkg/b.txt"}})
		wantEvidenceRefusal(t, "copy", err)
		if got := w.tree(w.loc); !slices.Equal(got, before) {
			t.Fatalf("stored:\n%q\nwant\n%q", got, before)
		}
	})
	t.Run("a worker's modified path", func(t *testing.T) {
		w, g, blobs := gated(t, nil)
		g.decide = map[string]artapi.GateDecision{
			artapi.ActionBeforeUpload: {ModifiedRepoPath: "libs/.evidence/aa/forged.json", Worker: "mover"},
			artapi.ActionBeforeCreate: {},
		}
		_, err := w.svc.Deploy(ctx, Deploy{
			Target: Target{Repo: w.loc, Path: "a.jar"}, Body: strings.NewReader("a"),
			Retarget: retargetTo(w, map[string]bool{"libs": true}),
		})
		wantEvidenceRefusal(t, "moved upload", err)
		if got := w.tree(w.loc); len(got) != 0 || blobs.begun != 0 {
			t.Fatalf("stored %q after %d uploads", got, blobs.begun)
		}
		// One folder down the worker may move it.
		g.decide[artapi.ActionBeforeUpload] = artapi.GateDecision{ModifiedRepoPath: "libs/libs/.evidence/a.jar"}
		it, err := w.svc.Deploy(ctx, Deploy{
			Target: Target{Repo: w.loc, Path: "a.jar"}, Body: strings.NewReader("a"),
			Retarget: retargetTo(w, map[string]bool{"libs": true}),
		})
		if err != nil || it.FullPath() != "libs/.evidence/a.jar" {
			t.Fatalf("moved one folder down: %+v, %v", it, err)
		}
	})
	t.Run("an archived record's path", func(t *testing.T) {
		w := newWorld(t)
		m := archiveRestorer{store: w.db, items: w.svc}
		records := []model.ArchivedItem{
			{Item: model.Item{Path: "aa", Name: "ok.json"}},
			{Item: model.Item{Path: "aa", Name: "doc.json"}},
		}
		// The prefix puts the records below the folder, and a record names
		// the folder itself.
		for name, err := range map[string]error{
			"prefix": m.validateRestoreTarget(ctx, ".evidence", w.loc, records, false),
			"record": m.validateRestoreTarget(ctx, "", w.loc, []model.ArchivedItem{
				records[0], {Item: model.Item{Path: ".evidence/aa", Name: "doc.json"}},
			}, false),
		} {
			wantEvidenceRefusal(t, name, err)
			if !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("%s: %v is not kernel.ErrForbidden", name, err)
			}
			// The restore routes write the chain's first API error.
			var answer *apierror.Error
			if !errors.As(err, &answer) || answer.Status != http.StatusForbidden || answer.Message != evidenceRefused {
				t.Errorf("%s: the answer is %+v, want 403 with the refusal's text", name, answer)
			}
		}
		var rejected *format.RejectionError
		if err := m.validateRestoreTarget(ctx, "libs/.evidence", w.loc, records, false); errors.As(err, &rejected) {
			t.Errorf("one folder down: %v", err)
		}
	})
}

// TestUnitEvidenceResolve: a download of an evidence path reads that
// path, whatever the format's resolver would make of it, in a remote
// repository's cache too; every other path is still the resolver's.
func TestUnitEvidenceResolve(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	w.svc.Formats = func(repo.PackageType) format.Handler { return renaming{to: "elsewhere/file"} }
	for _, tc := range []struct {
		c    repo.Config
		d    format.Download
		want string
	}{
		{w.loc, format.Download{Path: "/.evidence/aa/doc.json"}, ".evidence/aa/doc.json"},
		{w.loc, format.Download{Path: ".evidence"}, ".evidence"},
		{w.loc, format.Download{Path: "libs/.evidence/x"}, "elsewhere/file"},
		{w.loc, format.Download{Path: "a.bin"}, "elsewhere/file"},
		{repo.Config{Key: "up", Class: repo.Remote}, format.Download{Path: ".evidence/x", Cached: true}, ".evidence/x"},
		{repo.Config{Key: "up", Class: repo.Remote}, format.Download{Path: "a.bin", Cached: true}, "elsewhere/file"},
	} {
		got, err := w.svc.Resolve(ctx, tc.c, tc.d)
		if err != nil || got != tc.want {
			t.Errorf("Resolve(%s, %q) = %q, %v; want %q", tc.c.Key, tc.d.Path, got, err, tc.want)
		}
	}
}

// TestUnitEvidenceSurvivesRootOperations: a delete, a copy and a move of
// everything in a repository pass its evidence folder over, with and
// keeping the folder out of the trash can and the feed; a federated
// member's delete of an evidence file, and a purge, which only the server
// asks for, are applied.
func TestUnitEvidenceSurvivesRootOperations(t *testing.T) {
	ctx := t.Context()
	evidence := []string{".evidence/", ".evidence/aa/", ".evidence/aa/doc.json " + sums("evidence").SHA256}
	fill := func(t *testing.T) (*world, *recordingFeed, repo.Config) {
		t.Helper()
		w, f := evidenceWorld(t)
		w.must("a.txt", "a")
		w.must("dir/b.txt", "b")
		w.must("dir/sub/c.txt", "c")
		f.heard()
		return w, f, w.addRepo(repo.Config{Key: "other", Class: repo.Local})
	}
	root := func(c repo.Config) Target { return Target{Repo: c} }

	t.Run("delete", func(t *testing.T) {
		w, f, _ := fill(t)
		res, err := w.svc.Delete(ctx, root(w.loc), "alice")
		if err != nil {
			t.Fatal(err)
		}
		if got := w.tree(w.loc); !slices.Equal(got, evidence) {
			t.Fatalf("left %q, want %q", got, evidence)
		}
		for _, it := range res.Removed {
			if artapi.IsEvidencePath(it.FullPath()) {
				t.Errorf("reported %s as removed", it.FullPath())
			}
		}
		if len(res.Removed) != 5 {
			t.Errorf("removed %d items, want the three files and two folders", len(res.Removed))
		}
		for _, heard := range f.heard() {
			if strings.Contains(heard, ".evidence") {
				t.Errorf("fed %q", heard)
			}
		}
		entries, _, err := w.db.Trash().List(ctx, "libs", "", kernel.Page{})
		if err != nil || len(entries) != 5 {
			t.Fatalf("trash %v, %v; want the three files and two folders", entries, err)
		}
		for _, e := range entries {
			if artapi.IsEvidencePath(e.Record.Item.FullPath()) {
				t.Errorf("trashed %s", e.TrashPath())
			}
		}
		if w.refs(sums("evidence").SHA256) != 1 {
			t.Error("the evidence file lost its content's reference")
		}
		// With nothing else left, a delete of everything removes nothing.
		if _, err := w.svc.Delete(ctx, root(w.loc), "alice"); err != nil {
			t.Fatal(err)
		}
		if got := w.tree(w.loc); !slices.Equal(got, evidence) {
			t.Fatalf("a second delete left %q", got)
		}
	})
	t.Run("delete without evidence", func(t *testing.T) {
		w := newWorld(t)
		w.must("dir/b.txt", "b")
		if _, err := w.svc.Delete(ctx, root(w.loc), "alice"); err != nil {
			t.Fatal(err)
		}
		if got := w.tree(w.loc); len(got) != 0 {
			t.Fatalf("left %q", got)
		}
	})
	t.Run("delete fails on a child", func(t *testing.T) {
		w, _, _ := fill(t)
		before := w.tree(w.loc)
		w.svc.Store = faulty{w.db, "delete:dir"}
		if _, err := w.svc.Delete(ctx, root(w.loc), "alice"); !errors.Is(err, errBoom) {
			t.Fatalf("delete: %v", err)
		}
		if got := w.tree(w.loc); !slices.Equal(got, before) {
			t.Fatalf("a failed delete left %q", got)
		}
	})
	t.Run("copy", func(t *testing.T) {
		w, _, other := fill(t)
		before := w.tree(w.loc)
		res := w.transfer(Transfer{From: root(w.loc), To: root(other), By: "alice"})
		if res.Failed != 0 {
			t.Fatalf("copy: %+v", res)
		}
		if got := w.tree(w.loc); !slices.Equal(got, before) {
			t.Fatalf("the source changed: %q", got)
		}
		for _, p := range w.tree(other) {
			if strings.HasPrefix(p, ".evidence") {
				t.Errorf("copied %s", p)
			}
		}
		if _, ok := w.get(other, "dir/sub/c.txt"); !ok {
			t.Error("the rest was not copied")
		}
	})
	t.Run("move", func(t *testing.T) {
		w, f, other := fill(t)
		res := w.transfer(Transfer{From: root(w.loc), To: root(other), Move: true, By: "alice"})
		if res.Failed != 0 {
			t.Fatalf("move: %+v", res)
		}
		if got := w.tree(w.loc); !slices.Equal(got, evidence) {
			t.Fatalf("left %q, want %q", got, evidence)
		}
		for _, p := range w.tree(other) {
			if strings.HasPrefix(p, ".evidence") {
				t.Errorf("moved %s", p)
			}
		}
		if _, ok := w.get(other, "a.txt"); !ok {
			t.Error("the rest was not moved")
		}
		for _, heard := range f.heard() {
			if strings.Contains(heard, ".evidence") {
				t.Errorf("fed %q", heard)
			}
		}
	})
	t.Run("a member's delete and a purge", func(t *testing.T) {
		w, _, _ := fill(t)
		if err := w.svc.DeleteFederated(ctx, w.loc, ".evidence/aa/doc.json", false, false); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.get(w.loc, ".evidence/aa/doc.json"); ok {
			t.Error("a member's delete of an evidence file was not applied")
		}
		if _, err := w.svc.Purge(ctx, Target{Repo: w.loc, Path: ".evidence"}); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.get(w.loc, ".evidence"); ok {
			t.Error("a purge left the folder")
		}
	})
}

// TestUnitEvidenceFiles: the port's writes. A put stores a new file from
// content or from content already held, with its properties, and never
// replaces anything; properties are set and removed by name; a delete
// releases the content at once and keeps nothing in the trash can. No
// format hook and no worker gate is asked, and the feed hears each change.
func TestUnitEvidenceFiles(t *testing.T) {
	ctx := t.Context()
	w, f := feedWorld(t)
	read := watchEvents(t, w)
	hooks := &recorder{calls: map[string]bool{}}
	w.svc.Formats = func(repo.PackageType) format.Handler { return hooks }
	gate := &fakeGate{decide: map[string]artapi.GateDecision{
		artapi.ActionBeforeUpload: refuse, artapi.ActionBeforeCreate: refuse, artapi.ActionBeforeDelete: refuse,
		artapi.ActionBeforePropertyCreate: refuse, artapi.ActionBeforePropertyDelete: refuse,
	}}
	w.svc.Gate = gate
	// An edge refuses every client write; the server's evidence is its own.
	w.svc.EdgeRole = true
	sha := sums("evidence").SHA256

	if err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{
		Path: "/.evidence/aa/doc.json", Content: []byte("evidence"), SHA256: sha,
		Properties: map[string][]string{"evidence.kind": {"sbom"}, "drop": {"me"}}, CreatedBy: "server",
	}); err != nil {
		t.Fatal(err)
	}
	it, ok := w.get(w.loc, ".evidence/aa/doc.json")
	if !ok || it.Size != 8 || it.Actual != sums("evidence") || it.Original != it.Actual ||
		it.CreatedBy != "server" || !it.Created.Equal(at) {
		t.Fatalf("stored %+v", it)
	}
	if len(f.got) != 1 || f.got[0].Operation != artapi.ItemCreate || f.got[0].Path != ".evidence/aa/doc.json" ||
		f.got[0].Actual.SHA256 != sha || !slices.Equal(f.got[0].Properties["evidence.kind"], []string{"sbom"}) {
		t.Fatalf("fed %+v", f.got)
	}
	f.heard()
	rc, err := w.svc.OpenEvidence(ctx, w.loc, ".evidence/aa/doc.json")
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(content) != "evidence" {
		t.Fatalf("content %q, %v", content, err)
	}

	// The same bytes again, named by their SHA-256.
	if err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: ".evidence/bb/doc.json", SHA256: sha}); err != nil {
		t.Fatal(err)
	}
	if again, ok := w.get(w.loc, ".evidence/bb/doc.json"); !ok || again.Size != 8 || again.Actual != it.Actual {
		t.Fatalf("stored by checksum %+v", again)
	}
	if w.refs(sha) != 2 {
		t.Fatalf("references %d, want 2", w.refs(sha))
	}
	wantHeard(t, f, "put .evidence/bb/doc.json")

	// Never replaced: a file, a folder, or a file where a folder must go.
	for _, p := range []string{".evidence/aa/doc.json", ".evidence/aa", ".evidence/aa/doc.json/below"} {
		err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: p, Content: []byte("other")})
		if !errors.Is(err, kernel.ErrConflict) {
			t.Errorf("put over %s: %v, want kernel.ErrConflict", p, err)
		}
	}
	if again, _ := w.get(w.loc, ".evidence/aa/doc.json"); again.Actual != it.Actual {
		t.Error("a second put replaced the file")
	}
	wantHeard(t, f)

	if err := w.svc.SetEvidenceProperties(ctx, w.loc, ".evidence/aa/doc.json", map[string][]string{
		"drop": nil, "absent": {}, "evidence.verified": {"true"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := w.props(".evidence/aa/doc.json"); len(got) != 2 || !got.Has("evidence.kind", "sbom") ||
		!got.Has("evidence.verified", "true") {
		t.Fatalf("properties %v", got)
	}
	if len(f.got) != 1 || f.got[0].Operation != artapi.ItemProperties ||
		!slices.Equal(f.got[0].Properties["evidence.verified"], []string{"true"}) || f.got[0].Properties["drop"] != nil {
		t.Fatalf("fed %+v", f.got)
	}
	f.heard()

	// A delete names its kind, and nothing there is no error.
	if err := w.svc.DeleteEvidence(ctx, w.loc, ".evidence/aa", false); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("file delete of a folder: %v", err)
	}
	if err := w.svc.DeleteEvidence(ctx, w.loc, ".evidence/aa/doc.json", true); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("folder delete of a file: %v", err)
	}
	for _, folder := range []bool{false, true} {
		if err := w.svc.DeleteEvidence(ctx, w.loc, ".evidence/none", folder); err != nil {
			t.Errorf("delete of nothing: %v", err)
		}
	}
	wantHeard(t, f)
	if err := w.svc.DeleteEvidence(ctx, w.loc, ".evidence/aa/doc.json", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.get(w.loc, ".evidence/aa/doc.json"); ok || w.refs(sha) != 1 {
		t.Fatalf("after the delete: present %v, references %d", ok, w.refs(sha))
	}
	// The folder the file was in stays, as 7.x leaves it.
	if _, ok := w.get(w.loc, ".evidence/aa"); !ok {
		t.Error("the delete removed the file's folder")
	}
	wantHeard(t, f, "delete .evidence/aa/doc.json")
	if err := w.svc.DeleteEvidence(ctx, w.loc, ".evidence", true); err != nil {
		t.Fatal(err)
	}
	if got := w.tree(w.loc); len(got) != 0 || w.refs(sha) != 0 {
		t.Fatalf("after the folder's delete: %q, references %d", got, w.refs(sha))
	}
	// The file is reported before its folders and the folder itself last;
	// the two folders of one depth come in the store's order.
	heard := f.heard()
	if len(heard) != 4 || heard[0] != "delete .evidence/bb/doc.json" || heard[3] != "delete .evidence/" ||
		!slices.Contains(heard, "delete .evidence/aa/") || !slices.Contains(heard, "delete .evidence/bb/") {
		t.Fatalf("fed %q", heard)
	}

	if entries, _, err := w.db.Trash().List(ctx, "", "", kernel.Page{}); err != nil || len(entries) != 0 {
		t.Errorf("trash %v, %v", entries, err)
	}
	if len(hooks.order) != 0 || len(gate.calls) != 0 {
		t.Errorf("asked hooks %q and gates %q", hooks.order, gate.actions())
	}
	if events := read(); len(events) != 0 {
		t.Errorf("published %+v", events)
	}
}

// TestUnitEvidenceFilesRefusals: what the port refuses, and each store
// failure it reports.
func TestUnitEvidenceFilesRefusals(t *testing.T) {
	ctx := t.Context()
	w, _ := evidenceWorld(t)
	held := w.must("held.txt", "held")
	virt := w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual, Repositories: []string{"libs"}})
	file := func(p string) artapi.EvidenceFile { return artapi.EvidenceFile{Path: p, Content: []byte("x")} }
	const doc = ".evidence/aa/doc.json"

	calls := map[string]func(c repo.Config, p string) error{
		"put":  func(c repo.Config, p string) error { return w.svc.PutEvidence(ctx, c, file(p)) },
		"open": func(c repo.Config, p string) error { _, err := w.svc.OpenEvidence(ctx, c, p); return err },
		"set properties": func(c repo.Config, p string) error {
			return w.svc.SetEvidenceProperties(ctx, c, p, map[string][]string{"k": {"v"}})
		},
		"delete":        func(c repo.Config, p string) error { return w.svc.DeleteEvidence(ctx, c, p, false) },
		"delete folder": func(c repo.Config, p string) error { return w.svc.DeleteEvidence(ctx, c, p, true) },
	}
	for name, call := range calls {
		if err := call(virt, doc); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s in a virtual repository: %v, want kernel.ErrInvalid", name, err)
		}
		for _, p := range []string{"", "held.txt", "libs/.evidence/x", ".Evidence/x", ".evidence/../held.txt", ".evidence//x"} {
			if err := call(w.loc, p); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("%s at %q: %v, want kernel.ErrInvalid", name, p, err)
			}
		}
		// Only a folder delete may name the folder itself.
		if err := call(w.loc, ".evidence"); name != "delete folder" && !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s at the folder: %v, want kernel.ErrInvalid", name, err)
		}
	}
	if _, ok := w.get(w.loc, doc); ok {
		t.Fatal("the folder delete that names the folder did not remove it")
	}
	if err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: doc, Content: []byte("evidence")}); err != nil {
		t.Fatal(err)
	}

	// Content: none, a digest that is not the content's, a digest no
	// content has, and content the index still names but the store lost.
	lost := w.must("lost.txt", "lost")
	if err := w.svc.Blobs.Delete(ctx, lost.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]artapi.EvidenceFile{
		"no content":     {Path: ".evidence/n"},
		"blank digest":   {Path: ".evidence/n", SHA256: "  "},
		"wrong digest":   {Path: ".evidence/n", Content: []byte("x"), SHA256: held.Actual.SHA256},
		"unknown digest": {Path: ".evidence/n", SHA256: sums("nowhere").SHA256},
		"lost content":   {Path: ".evidence/n", SHA256: lost.Actual.SHA256},
	} {
		if err := w.svc.PutEvidence(ctx, w.loc, f); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("put with %s: %v, want kernel.ErrInvalid", name, err)
		}
	}
	if _, ok := w.get(w.loc, ".evidence/n"); ok {
		t.Error("a refused put stored a file")
	}

	// Missing: nothing, and a folder, at the path of a file.
	for _, p := range []string{".evidence/none", ".evidence/aa"} {
		if _, err := w.svc.OpenEvidence(ctx, w.loc, p); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("open %s: %v, want kernel.ErrNotFound", p, err)
		}
		err := w.svc.SetEvidenceProperties(ctx, w.loc, p, map[string][]string{"k": {"v"}})
		if !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("set properties of %s: %v, want kernel.ErrNotFound", p, err)
		}
	}
	if err := w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: ".evidence/lost", SHA256: held.Actual.SHA256}); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Blobs.Delete(ctx, held.Actual.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.OpenEvidence(ctx, w.loc, ".evidence/lost"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("open a file whose content is gone: %v, want kernel.ErrNotFound", err)
	}

	sha := sums("evidence").SHA256
	blobs := w.svc.Blobs
	for _, tc := range []struct {
		name  string
		store Store
		blobs blob.Store
		call  func() error
	}{
		{"put: begin upload", w.db, writeFaultBlobs{Store: blobs, begin: errBoom}, func() error { return w.svc.PutEvidence(ctx, w.loc, file(".evidence/f")) }},
		{"put: append", w.db, writeFaultBlobs{Store: blobs, write: errBoom}, func() error { return w.svc.PutEvidence(ctx, w.loc, file(".evidence/f")) }},
		{"put: commit", w.db, writeFaultBlobs{Store: blobs, commit: errBoom}, func() error { return w.svc.PutEvidence(ctx, w.loc, file(".evidence/f")) }},
		{"put: find", faulty{w.db, "find"}, blobs, func() error {
			return w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: ".evidence/f", SHA256: sha})
		}},
		{"put: exists", w.db, faultyBlobStore{blobs, "exists"}, func() error {
			return w.svc.PutEvidence(ctx, w.loc, artapi.EvidenceFile{Path: ".evidence/f", SHA256: sha})
		}},
		{"put: reference", faulty{w.db, "ref"}, blobs, func() error { return w.svc.PutEvidence(ctx, w.loc, file(".evidence/f")) }},
		{"put: feed", w.db, blobs, func() error {
			w.db.SetItemFeed(&recordingFeed{err: errBoom})
			defer w.db.SetItemFeed(&recordingFeed{})
			return w.svc.PutEvidence(ctx, w.loc, file(".evidence/f"))
		}},
		{"open: get", faulty{w.db, "get"}, blobs, func() error { _, err := w.svc.OpenEvidence(ctx, w.loc, doc); return err }},
		{"open: content", w.db, openFault{blobs}, func() error { _, err := w.svc.OpenEvidence(ctx, w.loc, doc); return err }},
		{"set properties: patch", faulty{w.db, "patch"}, blobs, func() error {
			return w.svc.SetEvidenceProperties(ctx, w.loc, doc, map[string][]string{"k": {"v"}})
		}},
		{"delete: get", faulty{w.db, "get"}, blobs, func() error { return w.svc.DeleteEvidence(ctx, w.loc, doc, false) }},
		{"delete: delete", faulty{w.db, "delete"}, blobs, func() error { return w.svc.DeleteEvidence(ctx, w.loc, doc, false) }},
		{"delete: release", faulty{w.db, "unref"}, blobs, func() error { return w.svc.DeleteEvidence(ctx, w.loc, doc, false) }},
	} {
		w.svc.Store, w.svc.Blobs = tc.store, tc.blobs
		if err := tc.call(); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v, want the store's failure", tc.name, err)
		}
		w.svc.Store, w.svc.Blobs = w.db, blobs
		// The failure was inside the write's transaction or before it.
		if _, ok := w.get(w.loc, ".evidence/f"); ok {
			t.Errorf("%s stored the file", tc.name)
		}
		if _, ok := w.get(w.loc, doc); !ok || len(w.props(doc)) != 0 || w.refs(sha) != 1 {
			t.Errorf("%s changed the evidence file", tc.name)
		}
	}
}

// openFault fails every Open with errBoom.
type openFault struct{ blob.Store }

func (openFault) Open(context.Context, string) (io.ReadSeekCloser, blob.Info, error) {
	return nil, blob.Info{}, errBoom
}

// TestUnitEvidenceSubject: a subject is a file outside the evidence folder
// of a local or federated repository, or of a remote repository's cache; a
// virtual repository gives the first of its members that holds the file,
// the local and federated ones before the caches.
func TestUnitEvidenceSubject(t *testing.T) {
	ctx := t.Context()
	w, _ := evidenceWorld(t)
	fed := w.addRepo(repo.Config{Key: "fed", Class: repo.Federated})
	up := w.addRepo(repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"})
	virt := w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual, Repositories: []string{"up", "libs", "fed"}})
	onlyUp := w.addRepo(repo.Config{Key: "only-up", Class: repo.Virtual, Repositories: []string{"up"}})
	put := func(c repo.Config, cached bool, p, content string) model.Item {
		t.Helper()
		it, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: c, Cached: cached, Path: p}, Body: strings.NewReader(content)})
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	inLibs := put(w.loc, false, "pkg/both.bin", "libs")
	put(fed, false, "pkg/both.bin", "fed")
	inFed := put(fed, false, "pkg/fed.bin", "fed-only")
	inUpBoth := put(up, true, "pkg/both.bin", "up")
	inUp := put(up, true, "pkg/cached.bin", "cached")
	put(up, true, "dir/file.bin", "cached")
	put(w.loc, false, "dir/sub/file.bin", "below")
	// A folder in one member, a file in a later one.
	put(w.loc, false, "mixed/inner.bin", "inner")
	inFedMixed := put(fed, false, "mixed", "file")

	want := func(c repo.Config, it model.Item) artapi.EvidenceSubject {
		return artapi.EvidenceSubject{
			Repository: c.Key, Class: c.Class, Path: it.FullPath(), SHA256: it.Actual.SHA256, Size: it.Size,
		}
	}
	for _, tc := range []struct {
		name string
		c    repo.Config
		path string
		want artapi.EvidenceSubject
	}{
		{"a local file", w.loc, "/pkg/both.bin", want(w.loc, inLibs)},
		{"a federated file", fed, "pkg/fed.bin", want(fed, inFed)},
		{"a virtual's local member before its remote", virt, "pkg/both.bin", want(w.loc, inLibs)},
		{"a virtual's federated member", virt, "pkg/fed.bin/", want(fed, inFed)},
		{"a file behind another member's folder", virt, "mixed", want(fed, inFedMixed)},
		{"a remote repository's cached file", up, "pkg/cached.bin", want(up, inUp)},
		{"a virtual's cached file", virt, "pkg/cached.bin", want(up, inUp)},
		{"a virtual of remotes only", onlyUp, "pkg/both.bin", want(up, inUpBoth)},
	} {
		got, err := w.svc.LocateEvidenceSubject(ctx, tc.c, tc.path)
		if err != nil || got != tc.want {
			t.Errorf("locate %s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
		if tc.c.Class == repo.Virtual {
			continue
		}
		if got, err := w.svc.EvidenceSubject(ctx, tc.c, tc.path); err != nil || got != tc.want {
			t.Errorf("subject %s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		c    repo.Config
		path string
		want error
	}{
		{"a missing file", w.loc, "pkg/none.bin", kernel.ErrNotFound},
		{"a folder", w.loc, "pkg", kernel.ErrInvalid},
		{"an evidence file", w.loc, ".evidence/aa/doc.json", kernel.ErrInvalid},
		{"the evidence folder", w.loc, ".evidence", kernel.ErrInvalid},
		{"no path", w.loc, "", kernel.ErrInvalid},
		{"a path that is no item's", w.loc, "pkg/../x", kernel.ErrInvalid},
		{"a file a remote repository has not cached", up, "pkg/fed.bin", kernel.ErrNotFound},
		{"a remote repository's folder", up, "pkg", kernel.ErrInvalid},
		{"a virtual's missing file", virt, "pkg/none.bin", kernel.ErrNotFound},
		{"a virtual's folder", virt, "pkg", kernel.ErrInvalid},
		{"a virtual's folder in two members", virt, "dir", kernel.ErrInvalid},
		{"a virtual's evidence file", virt, ".evidence/aa/doc.json", kernel.ErrInvalid},
		{"a virtual with no path", virt, "/", kernel.ErrInvalid},
	} {
		if _, err := w.svc.LocateEvidenceSubject(ctx, tc.c, tc.path); !errors.Is(err, tc.want) {
			t.Errorf("locate %s: %v, want %v", tc.name, err, tc.want)
		}
		if tc.c.Class == repo.Virtual {
			continue
		}
		if _, err := w.svc.EvidenceSubject(ctx, tc.c, tc.path); !errors.Is(err, tc.want) {
			t.Errorf("subject %s: %v, want %v", tc.name, err, tc.want)
		}
	}
	// Subject does not resolve a virtual repository; Locate does.
	if _, err := w.svc.EvidenceSubject(ctx, virt, "pkg/both.bin"); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("subject in a virtual repository: %v", err)
	}

	w.svc.Store = faulty{w.db, "get"}
	if _, err := w.svc.EvidenceSubject(ctx, w.loc, "pkg/both.bin"); !errors.Is(err, errBoom) {
		t.Errorf("subject over a failing store: %v", err)
	}
	if _, err := w.svc.LocateEvidenceSubject(ctx, virt, "pkg/both.bin"); !errors.Is(err, errBoom) {
		t.Errorf("locate over a failing store: %v", err)
	}
	w.svc.Store = w.db
	// A member that no longer exists is passed over, as a download does.
	if err := w.db.Repos().Delete(ctx, "fed"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.LocateEvidenceSubject(ctx, virt, "pkg/fed.bin"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a file of a deleted member: %v, want kernel.ErrNotFound", err)
	}
}

// relocking is a store whose GetByID answers from byID, in turn, before
// the store's own answer: what a lock by id finds when another transaction
// deleted or replaced the item after the read by path.
type relocking struct {
	*inmem.Store
	byID *[]func(model.Item) (model.Item, error)
}

func (r relocking) Items() port.ItemStore { return relockingItems{r.Store.Items(), r.byID} }

type relockingItems struct {
	port.ItemStore
	byID *[]func(model.Item) (model.Item, error)
}

func (r relockingItems) GetByID(ctx context.Context, id int64) (model.Item, error) {
	it, err := r.ItemStore.GetByID(ctx, id)
	if err != nil || len(*r.byID) == 0 {
		return it, err
	}
	next := (*r.byID)[0]
	*r.byID = (*r.byID)[1:]
	return next(it)
}

// TestUnitLockEvidenceSubject: the lock gives the subject Subject gives,
// refuses what Subject refuses, and reads the path again when the row it
// locked is no longer the file at that path.
func TestUnitLockEvidenceSubject(t *testing.T) {
	ctx := t.Context()
	w, _ := evidenceWorld(t)
	up := w.addRepo(repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"})
	virt := w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual, Repositories: []string{"libs"}})
	it := w.must("pkg/app.bin", "content")
	want := artapi.EvidenceSubject{
		Repository: "libs", Class: repo.Local, Path: "pkg/app.bin", SHA256: it.Actual.SHA256, Size: it.Size,
	}
	if got, err := w.svc.LockEvidenceSubject(ctx, w.loc, "/pkg/app.bin"); err != nil || got != want {
		t.Errorf("lock = %+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct {
		name string
		c    repo.Config
		path string
		want error
	}{
		{"a missing file", w.loc, "pkg/none.bin", kernel.ErrNotFound},
		{"a folder", w.loc, "pkg", kernel.ErrInvalid},
		{"an evidence file", w.loc, ".evidence/aa/doc.json", kernel.ErrInvalid},
		{"no path", w.loc, "", kernel.ErrInvalid},
		{"a file a remote repository has not cached", up, "pkg/app.bin", kernel.ErrNotFound},
		{"a virtual repository", virt, "pkg/app.bin", kernel.ErrInvalid},
	} {
		if _, err := w.svc.LockEvidenceSubject(ctx, tc.c, tc.path); !errors.Is(err, tc.want) {
			t.Errorf("lock of %s: %v, want %v", tc.name, err, tc.want)
		}
	}
	// A remote repository's subject is the item of its cache.
	cached, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: up, Cached: true, Path: "pkg/cached.bin"}, Body: strings.NewReader("cached")})
	if err != nil {
		t.Fatal(err)
	}
	inCache := artapi.EvidenceSubject{
		Repository: "up", Class: repo.Remote, Path: "pkg/cached.bin", SHA256: cached.Actual.SHA256, Size: cached.Size,
	}
	if got, err := w.svc.LockEvidenceSubject(ctx, up, "pkg/cached.bin"); err != nil || got != inCache {
		t.Errorf("lock in a cache = %+v, %v; want %+v", got, err, inCache)
	}

	gone := func(model.Item) (model.Item, error) { return model.Item{}, kernel.ErrNotFound }
	moved := func(it model.Item) (model.Item, error) { it.Name = "other.bin"; return it, nil }
	folder := func(it model.Item) (model.Item, error) { it.Folder = true; return it, nil }
	var script []func(model.Item) (model.Item, error)
	w.svc.Store = relocking{w.db, &script}
	// Each kind of stale row is passed over and the path read again.
	script = []func(model.Item) (model.Item, error){gone, moved}
	if got, err := w.svc.LockEvidenceSubject(ctx, w.loc, "pkg/app.bin"); err != nil || got != want {
		t.Errorf("lock after two stale rows = %+v, %v; want %+v", got, err, want)
	}
	script = []func(model.Item) (model.Item, error){folder, gone, moved}
	if _, err := w.svc.LockEvidenceSubject(ctx, w.loc, "pkg/app.bin"); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("lock of a file that keeps changing: %v, want kernel.ErrConflict", err)
	}
	script = []func(model.Item) (model.Item, error){func(model.Item) (model.Item, error) { return model.Item{}, errBoom }}
	if _, err := w.svc.LockEvidenceSubject(ctx, w.loc, "pkg/app.bin"); !errors.Is(err, errBoom) {
		t.Errorf("lock over a failing store: %v", err)
	}
	w.svc.Store = faulty{w.db, "get"}
	if _, err := w.svc.LockEvidenceSubject(ctx, w.loc, "pkg/app.bin"); !errors.Is(err, errBoom) {
		t.Errorf("lock over a store that cannot read the path: %v", err)
	}
}

// TestUnitCurrentEvidenceDigests: each path that holds a file gives the
// file's SHA-256 under the spelling asked; a missing path, a folder, an
// evidence file and no path give no entry; a remote repository answers
// for its cache, and a virtual one is refused.
func TestUnitCurrentEvidenceDigests(t *testing.T) {
	ctx := t.Context()
	w, _ := evidenceWorld(t)
	up := w.addRepo(repo.Config{Key: "up", Class: repo.Remote, URL: "https://up.example"})
	app := w.must("pkg/app.bin", "content")
	other := w.must("pkg/other.bin", "other content")
	got, err := w.svc.CurrentEvidenceDigests(ctx, w.loc, []string{
		"pkg/app.bin", "/pkg/other.bin", "pkg/app.bin", "pkg/none.bin", "pkg", ".evidence/aa/doc.json", "",
	})
	want := map[string]string{"pkg/app.bin": app.Actual.SHA256, "/pkg/other.bin": other.Actual.SHA256}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("digests = %v, %v; want %v", got, err, want)
	}
	if got, err := w.svc.CurrentEvidenceDigests(ctx, w.loc, nil); err != nil || len(got) != 0 {
		t.Errorf("digests of no path = %v, %v", got, err)
	}
	virt := w.addRepo(repo.Config{Key: "virt", Class: repo.Virtual, Repositories: []string{"libs"}})
	if _, err := w.svc.CurrentEvidenceDigests(ctx, virt, []string{"pkg/app.bin"}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("digests in a virtual repository: %v, want kernel.ErrInvalid", err)
	}
	// A remote repository answers for what its cache holds.
	cached, err := w.svc.Deploy(ctx, Deploy{Target: Target{Repo: up, Cached: true, Path: "pkg/cached.bin"}, Body: strings.NewReader("cached")})
	if err != nil {
		t.Fatal(err)
	}
	got, err = w.svc.CurrentEvidenceDigests(ctx, up, []string{"pkg/cached.bin", "pkg/app.bin"})
	if want := map[string]string{"pkg/cached.bin": cached.Actual.SHA256}; err != nil || !maps.Equal(got, want) {
		t.Errorf("digests in a remote repository = %v, %v; want %v", got, err, want)
	}
	w.svc.Store = faulty{w.db, "get"}
	if _, err := w.svc.CurrentEvidenceDigests(ctx, w.loc, []string{"pkg/app.bin"}); !errors.Is(err, errBoom) {
		t.Errorf("digests over a store that cannot read: %v", err)
	}
}
