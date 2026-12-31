package releasebundles_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/apptest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/releasebundles"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

type feed struct{ got []string }

func (f *feed) ItemChanged(_ context.Context, c artapi.ItemChange) error {
	op := "put"
	if c.Deleted {
		op = "delete"
	}
	f.got = append(f.got, op+" "+c.Path)
	return nil
}

// feeding is a store that takes an item feed: every composite does.
type feeding interface{ SetItemFeed(artapi.ItemFeed) }

// A bundle's put and delete run inside the caller's transaction on every
// store: a rollback leaves nothing, a commit stores the
// file with its properties and reports it as a local change. It is so in
// release-bundles and in a release bundle v2 storing repository alike:
// they differ only in what they answer a client.
func TestAccBundleWritesOverStores(t *testing.T) {
	type storing struct {
		name, key string
		open      func(*testing.T) item.Store
	}
	var cases []storing
	for _, b := range apptest.FormatBackends() {
		for _, key := range []string{"release-bundles", "p-release-bundles-v2"} {
			cases = append(cases, storing{name: b.Name + "/" + key, key: key, open: b.Open})
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, key := c.open(t), c.key
			f := &feed{}
			fd, ok := st.(feeding)
			if !ok {
				t.Fatalf("%T takes no item feed", st)
			}
			fd.SetItemFeed(f)
			blobs, err := newBlobs(t)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			items := &item.Service{Store: st, Blobs: blobs, Formats: func(t repo.PackageType) format.Handler {
				if releasebundles.Serves(t) {
					return releasebundles.Handler{}
				}
				return generic.Handler{}
			}}
			rb := *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.ReleaseBundles})
			libs := *repo.Defaults(&repo.Config{Key: "libs", Class: repo.Local, PackageType: repo.Generic})
			for _, c := range []repo.Config{rb, libs} {
				if err := st.Repos().Create(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			held, err := items.Deploy(ctx, item.Deploy{
				Target: item.Target{Repo: libs, Path: "src/a.bin"}, Body: strings.NewReader("a"), By: "alice",
			})
			if err != nil {
				t.Fatal(err)
			}
			f.got = nil
			put := item.BundlePut{
				Repo: rb, Path: "app/1/a.bin", SHA256: held.Actual.SHA256,
				Properties: model.Properties{"release-bundle.name": {"app"}},
			}
			boom := errors.New("boom")
			if err := st.Tx(ctx, func(ctx context.Context) error {
				if _, err := items.PutBundle(ctx, put); err != nil {
					return err
				}
				return boom
			}); !errors.Is(err, boom) {
				t.Fatal(err)
			}
			if _, err := st.Items().Get(ctx, rb.Key, false, "app"); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("a rolled-back put left %v", err)
			}
			// The feed is called inside the transaction, so the federation
			// outbox's write rolls back with it; this recording one does not.
			f.got = nil
			if err := st.Tx(ctx, func(ctx context.Context) error {
				_, err := items.PutBundle(ctx, put)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			it, err := st.Items().Get(ctx, rb.Key, false, "app/1/a.bin")
			if err != nil || it.Actual.SHA256 != held.Actual.SHA256 {
				t.Fatalf("stored %+v, %v", it, err)
			}
			props, err := st.Items().Properties(ctx, it.ID)
			if err != nil || !slices.Equal(props["release-bundle.name"], []string{"app"}) {
				t.Fatalf("properties %v, %v", props, err)
			}
			if !slices.Equal(f.got, []string{"put app/1/a.bin"}) {
				t.Fatalf("fed %q", f.got)
			}
			if err := st.Tx(ctx, func(ctx context.Context) error {
				if err := items.DeleteBundle(ctx, rb, "app/1/a.bin"); err != nil {
					return err
				}
				return boom
			}); !errors.Is(err, boom) {
				t.Fatal(err)
			}
			if _, err := st.Items().Get(ctx, rb.Key, false, "app/1/a.bin"); err != nil {
				t.Fatalf("a rolled-back delete removed the file: %v", err)
			}
			f.got = nil
			if err := st.Tx(ctx, func(ctx context.Context) error {
				return items.DeleteBundle(ctx, rb, "app/1/a.bin")
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Items().Get(ctx, rb.Key, false, "app/1/a.bin"); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("after the delete: %v", err)
			}
			if !slices.Equal(f.got, []string{"delete app/1/a.bin"}) {
				t.Fatalf("fed %q", f.got)
			}
			// The folders above it stay. In release-bundles only files are
			// refused to a client: a folder delete asks the format nothing of
			// the folder itself. A v2 storing repository refuses the empty
			// folder too, before it looks at it.
			_, err = items.Delete(ctx, item.Target{Repo: rb, Path: "app"}, "alice")
			if !rb.StoresBundlesV2() {
				if err != nil {
					t.Fatalf("an empty folder: %v", err)
				}
				return
			}
			var refused *format.RejectionError
			if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest ||
				!strings.HasSuffix(refused.Message, "Release Bundles repository "+key+"/app") {
				t.Fatalf("an empty folder of a storing repository: %v", err)
			}
			if _, err := st.Items().Get(ctx, key, false, "app"); err != nil {
				t.Fatalf("the refused delete removed the folder: %v", err)
			}
		})
	}
}

func newBlobs(t *testing.T) (*fs.Store, error) {
	t.Helper()
	return fs.New(t.TempDir()) //nolint:wrapcheck // test setup
}
