package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// evidenceStore is what the evidence port's tests ask of a store beyond
// what the module does: the access kit's tables, the feed slot and the
// outbox the artifact events are staged in.
type evidenceStore interface {
	Store
	accesstest.Store
	instance.Store
	SetItemFeed(f artifactsapi.ItemFeed)
	Events() outbox.EventStore
}

// withheldStore says of every repository that no one may read its files.
type withheldStore struct{ evidenceStore }

func (s withheldStore) Repos() port.RepoStore { return withheldRepos{s.evidenceStore.Repos()} }

type withheldRepos struct{ port.RepoStore }

func (r withheldRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	c, err := r.RepoStore.Get(ctx, key)
	c.Withheld = true
	return c, err
}

// evidenceStores opens each store the port is proved on: the in-memory
// store and, as the product runs, SQLite and PostgreSQL.
var evidenceStores = map[string]func(t *testing.T) evidenceStore{
	"inmem": func(*testing.T) evidenceStore { return inmem.New() },
	"sqlite": func(t *testing.T) evidenceStore {
		t.Helper()
		st, err := appstoretest.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "aw.db"), appstoretest.SQLiteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	},
	"postgres": func(t *testing.T) evidenceStore {
		t.Helper()
		st, err := appstoretest.OpenPostgres(t.Context(), sqltest.ScratchDSN(t, sqltest.PostgresDSN(t)), appstoretest.PostgresOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	},
}

// evidenceModule is the module over st with a blob store of its own and
// the repositories given, each with the defaults of its class.
func evidenceModule(t *testing.T, st evidenceStore, repos ...repo.Config) *Module {
	t.Helper()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{Store: st, Blobs: blobs, Access: accesstest.Over(t, st).API(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	for _, c := range repos {
		if err := st.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// evidenceRefs is how many items reference the content, none when the
// blob index has no row of it.
func evidenceRefs(t *testing.T, st evidenceStore, content string) int64 {
	t.Helper()
	b, err := st.Blobs().Find(t.Context(), kernel.Checksums{SHA256: sha256Hex(content)})
	if errors.Is(err, kernel.ErrNotFound) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Refs
}

func evidenceExists(t *testing.T, st evidenceStore, p string) bool {
	t.Helper()
	_, err := st.Items().Get(t.Context(), "libs", false, p)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// TestAccEvidenceFilesTransaction: each write of the port joins the
// transaction its caller holds, which is how the evidence module commits
// a file with its record. A transaction that fails leaves neither the
// file, its folders nor a reference to its content, and undoes a
// property change and a delete; one that commits leaves all of them. A
// second put at a path is kernel.ErrConflict, in and out of a transaction.
func TestAccEvidenceFilesTransaction(t *testing.T) {
	errRecord := errors.New("the record was refused")
	const doc = ".evidence/aa/doc.json"
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := open(t)
			m := evidenceModule(t, st, repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic})
			files := m.API().EvidenceFiles
			file := artifactsapi.EvidenceFile{
				Repository: "libs", Path: doc, Content: []byte("evidence"),
				Properties: map[string][]string{"evidence.kind": {"sbom"}}, CreatedBy: "server",
			}

			err := st.Tx(ctx, func(ctx context.Context) error {
				if err := files.Put(ctx, file); err != nil {
					return err
				}
				// The caller reads its own write before it commits.
				rc, err := files.Open(ctx, "libs", doc)
				if err != nil {
					return err
				}
				defer func() { _ = rc.Close() }()
				if got, err := io.ReadAll(rc); err != nil || string(got) != "evidence" {
					t.Errorf("content inside the transaction: %q, %v", got, err)
				}
				return errRecord
			})
			if !errors.Is(err, errRecord) {
				t.Fatalf("transaction: %v, want its own failure", err)
			}
			for _, p := range []string{doc, ".evidence/aa", ".evidence"} {
				if evidenceExists(t, st, p) {
					t.Errorf("a failed transaction left %s", p)
				}
			}
			if refs := evidenceRefs(t, st, "evidence"); refs != 0 {
				t.Errorf("a failed transaction left %d references to the content", refs)
			}

			if err := st.Tx(ctx, func(ctx context.Context) error { return files.Put(ctx, file) }); err != nil {
				t.Fatal(err)
			}
			if !evidenceExists(t, st, doc) || evidenceRefs(t, st, "evidence") != 1 {
				t.Fatalf("after the commit: present %v, references %d",
					evidenceExists(t, st, doc), evidenceRefs(t, st, "evidence"))
			}

			// Never overwritten: the same path again, with the same content
			// or other content, alone or inside a caller's transaction.
			other := file
			other.Content = []byte("other")
			for what, put := range map[string]func() error{
				"alone":            func() error { return files.Put(ctx, other) },
				"the same content": func() error { return files.Put(ctx, file) },
				"in a transaction": func() error {
					return st.Tx(ctx, func(ctx context.Context) error { return files.Put(ctx, other) })
				},
			} {
				if err := put(); !errors.Is(err, kernel.ErrConflict) {
					t.Errorf("second put %s: %v, want kernel.ErrConflict", what, err)
				}
			}
			if evidenceRefs(t, st, "evidence") != 1 || evidenceRefs(t, st, "other") != 0 {
				t.Errorf("after the refused puts: %d references to the file's content, %d to the other",
					evidenceRefs(t, st, "evidence"), evidenceRefs(t, st, "other"))
			}

			// A property change and a delete roll back with their caller too.
			err = st.Tx(ctx, func(ctx context.Context) error {
				if err := files.SetProperties(ctx, "libs", doc, map[string][]string{
					"evidence.kind": nil, "evidence.verified": {"true"},
				}); err != nil {
					return err
				}
				if err := files.Delete(ctx, "libs", doc); err != nil {
					return err
				}
				if err := files.DeleteFolder(ctx, "libs", ".evidence"); err != nil {
					return err
				}
				return errRecord
			})
			if !errors.Is(err, errRecord) {
				t.Fatalf("transaction: %v, want its own failure", err)
			}
			it, err := st.Items().Get(ctx, "libs", false, doc)
			if err != nil {
				t.Fatalf("a failed transaction deleted the file: %v", err)
			}
			props, err := st.Items().Properties(ctx, it.ID)
			if err != nil || len(props) != 1 || !props.Has("evidence.kind", "sbom") {
				t.Errorf("a failed transaction changed the properties: %v, %v", props, err)
			}
			if refs := evidenceRefs(t, st, "evidence"); refs != 1 {
				t.Errorf("a failed transaction left %d references", refs)
			}

			if err := st.Tx(ctx, func(ctx context.Context) error {
				if err := files.SetProperties(ctx, "libs", doc, map[string][]string{"evidence.verified": {"true"}}); err != nil {
					return err
				}
				return files.DeleteFolder(ctx, "libs", ".evidence/aa")
			}); err != nil {
				t.Fatal(err)
			}
			if evidenceExists(t, st, doc) || evidenceExists(t, st, ".evidence/aa") || !evidenceExists(t, st, ".evidence") {
				t.Error("the committed folder delete did not remove the folder alone")
			}
			if refs := evidenceRefs(t, st, "evidence"); refs != 0 {
				t.Errorf("the committed delete left %d references", refs)
			}
		})
	}
}

// TestAccEntityPlaceholderTransaction: a placeholder joins its caller's
// transaction as an evidence file does, is found by the next call for the
// same entity, and refuses a call that finds other content without
// failing a statement: the caller's transaction, which PostgreSQL would
// have aborted, still reads.
func TestAccEntityPlaceholderTransaction(t *testing.T) {
	errRecord := errors.New("the record was refused")
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice"})
			st := open(t)
			m := evidenceModule(t, st, repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic})
			files := m.API().EvidenceFiles
			at := artifactsapi.EntityPlaceholder("sbom", "app-1")
			put := func(ctx context.Context, id string) (artifactsapi.EvidenceSubject, error) {
				return files.PutEntity(ctx, "libs", "sbom", id)
			}

			err := st.Tx(ctx, func(ctx context.Context) error {
				if _, err := put(ctx, "app-1"); err != nil {
					return err
				}
				if _, err := files.LockSubject(ctx, "libs", at); err != nil {
					t.Errorf("the placeholder inside its transaction: %v", err)
				}
				return errRecord
			})
			if !errors.Is(err, errRecord) || evidenceExists(t, st, at) || evidenceExists(t, st, ".entities") || evidenceRefs(t, st, "app-1") != 0 {
				t.Fatalf("a failed transaction: %v; the placeholder is there: %v", err, evidenceExists(t, st, at))
			}

			want := artifactsapi.EvidenceSubject{Repository: "libs", Class: repo.Local, Path: at, SHA256: sha256Hex("app-1"), Size: 5}
			for i := range 2 {
				if err := st.Tx(ctx, func(ctx context.Context) error {
					got, err := put(ctx, "app-1")
					if err == nil && got != want {
						t.Errorf("call %d: %+v, want %+v", i, got, want)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			it, err := st.Items().Get(ctx, "libs", false, at)
			if err != nil || it.CreatedBy != "alice" || evidenceRefs(t, st, "app-1") != 1 {
				t.Errorf("the placeholder: %+v, %v, %d references", it, err, evidenceRefs(t, st, "app-1"))
			}

			libs, err := st.Repos().Get(ctx, "libs")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.items.Deploy(ctx, item.Deploy{
				Target: item.Target{Repo: libs, Path: at}, Body: strings.NewReader("other"), By: "alice",
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Tx(ctx, func(ctx context.Context) error {
				if _, err := put(ctx, "app-1"); !errors.Is(err, kernel.ErrConflict) {
					t.Errorf("an overwritten placeholder: %v, want kernel.ErrConflict", err)
				}
				return errRecord
			}); !errors.Is(err, errRecord) {
				t.Errorf("the transaction of the conflict: %v", err)
			}
		})
	}
}

// heardFeed records what the item feed is told.
type heardFeed struct{ got []artifactsapi.ItemChange }

func (f *heardFeed) ItemChanged(_ context.Context, c artifactsapi.ItemChange) error {
	f.got = append(f.got, c)
	return nil
}

// heard lists the changes as "operation path" and forgets them.
func (f *heardFeed) heard() []string {
	var out []string
	for _, c := range f.got {
		out = append(out, string(c.Operation)+" "+c.Path)
	}
	f.got = nil
	return out
}

// TestUnitEvidenceFilesFeedAndEvents: a write through the port publishes
// no artifact event, so no webhook or worker sees a file no client
// uploaded, and reaches the item feed, so a federated member receives it.
// A client's deploy through the same module does both, which shows the
// test would see an event. A repository that does not exist is not found.
func TestUnitEvidenceFilesFeedAndEvents(t *testing.T) {
	ctx := t.Context()
	st := inmem.New()
	m := evidenceModule(t, st, repo.Config{Key: "libs", Class: repo.Federated, PackageType: repo.Generic})
	feed := &heardFeed{}
	st.SetItemFeed(feed)
	origin, err := instance.EnsureID(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Events().RegisterConsumer(ctx, origin, "proof"); err != nil {
		t.Fatal(err)
	}
	topics := func() []string {
		t.Helper()
		events, _, err := st.Events().Next(ctx, origin, "proof", 1000)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range events {
			out = append(out, e.Topic)
		}
		return out
	}
	files := m.API().EvidenceFiles
	const doc = ".evidence/aa/doc.json"

	if err := files.Put(ctx, artifactsapi.EvidenceFile{
		Repository: "libs", Path: doc, Content: []byte("evidence"),
		Properties: map[string][]string{"evidence.kind": {"sbom"}}, CreatedBy: "server",
	}); err != nil {
		t.Fatal(err)
	}
	if len(feed.got) != 1 || feed.got[0].Operation != artifactsapi.ItemCreate || feed.got[0].Repository != "libs" ||
		feed.got[0].Path != doc || feed.got[0].Actual.SHA256 != sha256Hex("evidence") || feed.got[0].Size != 8 ||
		!slices.Equal(feed.got[0].Properties["evidence.kind"], []string{"sbom"}) {
		t.Fatalf("the feed heard %+v of the put", feed.got)
	}
	feed.heard()
	if err := files.SetProperties(ctx, "libs", doc, map[string][]string{"evidence.verified": {"true"}}); err != nil {
		t.Fatal(err)
	}
	if len(feed.got) != 1 || feed.got[0].Operation != artifactsapi.ItemProperties ||
		!slices.Equal(feed.got[0].Properties["evidence.verified"], []string{"true"}) {
		t.Fatalf("the feed heard %+v of the property change", feed.got)
	}
	file, err := files.File(ctx, "libs", doc)
	if err != nil || file.Repository != "libs" || file.Path != doc || file.SHA256 != sha256Hex("evidence") || file.Size != 8 ||
		file.CreatedBy != "server" || file.Content != nil || !slices.Equal(file.Properties["evidence.verified"], []string{"true"}) ||
		!slices.Equal(file.Properties["evidence.kind"], []string{"sbom"}) {
		t.Fatalf("the port reads the file as %+v, %v", file, err)
	}
	feed.heard()
	if err := files.Delete(ctx, "libs", doc); err != nil {
		t.Fatal(err)
	}
	if got, want := feed.heard(), []string{string(artifactsapi.ItemDelete) + " " + doc}; !slices.Equal(got, want) {
		t.Fatalf("the feed heard %q of the delete, want %q", got, want)
	}
	if err := files.DeleteFolder(ctx, "libs", ".evidence"); err != nil {
		t.Fatal(err)
	}
	if got := feed.heard(); len(got) != 2 || got[1] != string(artifactsapi.ItemDelete)+" .evidence" {
		t.Fatalf("the feed heard %q of the folder delete", got)
	}
	if got := topics(); len(got) != 0 {
		t.Fatalf("the port published %q", got)
	}

	libs, err := st.Repos().Get(ctx, "libs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: libs, Path: "app/a.bin"}, Body: strings.NewReader("a"), By: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	if got := topics(); !slices.Contains(got, artifactsapi.ArtifactDeployed) {
		t.Fatalf("a client's deploy published %q", got)
	}
	if got := feed.heard(); len(got) != 1 || got[0] != string(artifactsapi.ItemCreate)+" app/a.bin" {
		t.Fatalf("the feed heard %q of a client's deploy", got)
	}

	for what, call := range map[string]func() error{
		"subject": func() error { _, err := files.Subject(ctx, "gone", "app/a.bin"); return err },
		"locate":  func() error { _, err := files.Locate(ctx, "gone", "app/a.bin"); return err },
		"put": func() error {
			return files.Put(ctx, artifactsapi.EvidenceFile{Repository: "gone", Path: doc, Content: []byte("x")})
		},
		"put entity":     func() error { _, err := files.PutEntity(ctx, "gone", "sbom", "app-1"); return err },
		"open":           func() error { _, err := files.Open(ctx, "gone", doc); return err },
		"file":           func() error { _, err := files.File(ctx, "gone", doc); return err },
		"set properties": func() error { return files.SetProperties(ctx, "gone", doc, map[string][]string{"k": {"v"}}) },
		"delete":         func() error { return files.Delete(ctx, "gone", doc) },
		"delete folder":  func() error { return files.DeleteFolder(ctx, "gone", ".evidence") },
	} {
		if err := call(); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s in a missing repository: %v, want kernel.ErrNotFound", what, err)
		}
	}
}

// TestAccEvidenceFilesLocate: the subject of evidence asked for through a
// virtual repository is the file in the first member that holds it, the
// local and federated members before the caches of the remote ones, where
// the evidence module then checks the caller and keeps the evidence. A
// remote repository answers to its key and to its cache's, and is named
// by its own (#2783, LIFE-01b); Subject does not resolve a virtual
// repository.
func TestAccEvidenceFilesLocate(t *testing.T) {
	for name, open := range evidenceStores {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := open(t)
			m := evidenceModule(t, st,
				repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic},
				repo.Config{Key: "fed", Class: repo.Federated, PackageType: repo.Generic},
				repo.Config{Key: "up", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.invalid/"},
				repo.Config{
					Key: "virt", Class: repo.Virtual, PackageType: repo.Generic,
					Repositories: []string{"up", "libs", "fed"},
				},
			)
			deploy := func(key string, cached bool, p, content string) artifactsapi.EvidenceSubject {
				t.Helper()
				c, err := st.Repos().Get(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				it, err := m.items.Deploy(ctx, item.Deploy{
					Target: item.Target{Repo: c, Cached: cached, Path: p}, Body: bytes.NewReader([]byte(content)),
				})
				if err != nil {
					t.Fatal(err)
				}
				return artifactsapi.EvidenceSubject{
					Repository: key, Class: c.Class, Path: p, SHA256: sha256Hex(content), Size: it.Size,
				}
			}
			inLibs := deploy("libs", false, "pkg/both.bin", "libs")
			deploy("fed", false, "pkg/both.bin", "fed")
			inFed := deploy("fed", false, "pkg/fed.bin", "fed-only")
			deploy("up", true, "pkg/both.bin", "up")
			inUp := deploy("up", true, "pkg/cached.bin", "cached")
			files := m.API().EvidenceFiles

			for _, tc := range []struct {
				repository, path string
				want             artifactsapi.EvidenceSubject
			}{
				{"virt", "pkg/both.bin", inLibs},
				{"virt", "/pkg/fed.bin", inFed},
				{"libs", "pkg/both.bin", inLibs},
				{"fed", "pkg/fed.bin", inFed},
				{"virt", "pkg/cached.bin", inUp},
				{"up", "pkg/cached.bin", inUp},
				{"up-cache", "pkg/cached.bin", inUp},
			} {
				got, err := files.Locate(ctx, tc.repository, tc.path)
				if err != nil || got != tc.want {
					t.Errorf("Locate(%s, %s) = %+v, %v; want %+v", tc.repository, tc.path, got, err, tc.want)
				}
			}
			if inLibs.Class != repo.Local || inFed.Class != repo.Federated || inLibs.Size != 4 {
				t.Errorf("subjects %+v and %+v", inLibs, inFed)
			}
			if got, err := files.Subject(ctx, "fed", "pkg/fed.bin"); err != nil || got != inFed {
				t.Errorf("Subject(fed) = %+v, %v; want %+v", got, err, inFed)
			}
			for _, tc := range []struct {
				name             string
				repository, path string
				want             error
			}{
				{"a file no member holds", "virt", "pkg/none.bin", kernel.ErrNotFound},
				{"a file the remote has not cached", "up", "pkg/fed.bin", kernel.ErrNotFound},
				{"the cache of a repository that is not remote", "libs-cache", "pkg/both.bin", kernel.ErrNotFound},
				{"the cache of no repository", "nowhere-cache", "pkg/both.bin", kernel.ErrNotFound},
				{"a folder", "virt", "pkg", kernel.ErrInvalid},
				{"an evidence path", "virt", ".evidence/aa/doc.json", kernel.ErrInvalid},
				{"an evidence path of a cache", "up-cache", ".evidence/aa/doc.json", kernel.ErrInvalid},
			} {
				if _, err := files.Locate(ctx, tc.repository, tc.path); !errors.Is(err, tc.want) {
					t.Errorf("Locate of %s: %v, want %v", tc.name, err, tc.want)
				}
			}
			if _, err := files.Subject(ctx, "virt", "pkg/both.bin"); !errors.Is(err, kernel.ErrInvalid) {
				t.Errorf("Subject in a virtual repository: %v, want kernel.ErrInvalid", err)
			}

			// LockSubject is Subject, inside a transaction and outside one.
			if err := st.Tx(ctx, func(ctx context.Context) error {
				got, err := files.LockSubject(ctx, "fed", "pkg/fed.bin")
				if err != nil || got != inFed {
					t.Errorf("LockSubject(fed) = %+v, %v; want %+v", got, err, inFed)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := files.LockSubject(ctx, "libs", "pkg/both.bin"); err != nil || got != inLibs {
				t.Errorf("LockSubject(libs) = %+v, %v; want %+v", got, err, inLibs)
			}
			if err := st.Tx(ctx, func(ctx context.Context) error {
				got, err := files.LockSubject(ctx, "up-cache", "pkg/cached.bin")
				if err != nil || got != inUp {
					t.Errorf("LockSubject(up-cache) = %+v, %v; want %+v", got, err, inUp)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				repository, path string
				want             error
			}{
				{"virt", "pkg/both.bin", kernel.ErrInvalid},
				{"libs", "pkg/none.bin", kernel.ErrNotFound},
				{"nowhere", "pkg/both.bin", kernel.ErrNotFound},
			} {
				if _, err := files.LockSubject(ctx, tc.repository, tc.path); !errors.Is(err, tc.want) {
					t.Errorf("LockSubject(%s, %s): %v, want %v", tc.repository, tc.path, err, tc.want)
				}
			}

			// CurrentDigests answers for the files that are there now, and
			// refuses the repositories the other subject reads refuse.
			digests, err := files.CurrentDigests(ctx, "fed", []string{"pkg/fed.bin", "pkg/both.bin", "pkg/none.bin", "pkg"})
			if want := map[string]string{"pkg/fed.bin": inFed.SHA256, "pkg/both.bin": sha256Hex("fed")}; err != nil ||
				!maps.Equal(digests, want) {
				t.Errorf("CurrentDigests(fed) = %v, %v; want %v", digests, err, want)
			}
			deploy("fed", false, "pkg/fed.bin", "fed-only, overwritten")
			if digests, err = files.CurrentDigests(ctx, "fed", []string{"pkg/fed.bin"}); err != nil ||
				digests["pkg/fed.bin"] != sha256Hex("fed-only, overwritten") {
				t.Errorf("CurrentDigests(fed) after an overwrite = %v, %v", digests, err)
			}
			for key, want := range map[string]error{"virt": kernel.ErrInvalid, "nowhere": kernel.ErrNotFound} {
				if _, err := files.CurrentDigests(ctx, key, []string{"pkg/both.bin"}); !errors.Is(err, want) {
					t.Errorf("CurrentDigests(%s): %v, want %v", key, err, want)
				}
			}
			for _, key := range []string{"up", "up-cache"} {
				digests, err := files.CurrentDigests(ctx, key, []string{"pkg/cached.bin", "pkg/fed.bin"})
				if want := map[string]string{"pkg/cached.bin": inUp.SHA256}; err != nil || !maps.Equal(digests, want) {
					t.Errorf("CurrentDigests(%s) = %v, %v; want %v", key, digests, err, want)
				}
			}
			// A repository whose files no one may read has none to compare a
			// record with, so the reader shows no record about one.
			gated := EvidenceFilesOver(withheldStore{st}, m.items.Blobs, nil, nil)
			if digests, err := gated.CurrentDigests(ctx, "up", []string{"pkg/cached.bin"}); err != nil || len(digests) != 0 {
				t.Errorf("CurrentDigests(up) while withheld = %v, %v", digests, err)
			}

			// An evidence file of a remote repository is an item of its
			// cache, under either key, with no retrieval state.
			const doc = ".evidence/aa/bb/doc.json"
			if err := files.Put(ctx, artifactsapi.EvidenceFile{
				Repository: "up-cache", Path: doc, Content: []byte("evidence"),
				Properties: map[string][]string{artifactsapi.EvidenceSubjectProperty: {"pkg/cached.bin"}}, CreatedBy: "server",
			}); err != nil {
				t.Fatal(err)
			}
			stored, err := st.Items().Get(ctx, "up", true, doc)
			if err != nil || stored.Folder || stored.Actual.SHA256 != sha256Hex("evidence") {
				t.Fatalf("the evidence file in the cache: %+v, %v", stored, err)
			}
			if _, err := st.Items().Get(ctx, "up", false, doc); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("the evidence file outside the cache: %v, want none", err)
			}
			if entries, _, err := st.RemoteCache().List(ctx, "up", doc, kernel.Page{Limit: 10}); err != nil || len(entries) != 0 {
				t.Errorf("the evidence file has %d retrieval entries, %v; want none", len(entries), err)
			}
			if err := files.Put(ctx, artifactsapi.EvidenceFile{Repository: "up", Path: doc, Content: []byte("other")}); !errors.Is(err, kernel.ErrConflict) {
				t.Errorf("a second Put at the path: %v, want kernel.ErrConflict", err)
			}
			rc, err := files.Open(ctx, "up", doc)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || string(got) != "evidence" {
				t.Errorf("the content read back: %q, %v", got, err)
			}
			if err := files.SetProperties(ctx, "up", doc, map[string][]string{"evidence.revocation": {"now"}}); err != nil {
				t.Fatal(err)
			}
			info, err := files.File(ctx, "up-cache", doc)
			if err != nil || info.Repository != "up" || info.SHA256 != sha256Hex("evidence") ||
				!slices.Equal(info.Properties["evidence.revocation"], []string{"now"}) ||
				!slices.Equal(info.Properties[artifactsapi.EvidenceSubjectProperty], []string{"pkg/cached.bin"}) {
				t.Errorf("File = %+v, %v", info, err)
			}
			if err := files.Delete(ctx, "up", doc); err != nil {
				t.Fatal(err)
			}
			if err := files.DeleteFolder(ctx, "up-cache", ".evidence"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Items().Get(ctx, "up", true, ".evidence"); !errors.Is(err, kernel.ErrNotFound) {
				t.Errorf("the cache's evidence folder after its removal: %v, want none", err)
			}
			if refs := evidenceRefs(t, st, "evidence"); refs != 0 {
				t.Errorf("the removed evidence file keeps %d references", refs)
			}
		})
	}
}
