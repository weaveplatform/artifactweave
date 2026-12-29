package composer

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// leadBlobs fails to open one blob, or serves it cut short.
type leadBlobs struct {
	blob.Store
	missing, cut string
}

func (b leadBlobs) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	if sha == b.missing {
		return nil, blob.Info{}, errors.New("blob store down")
	}
	rc, info, err := b.Store.Open(ctx, sha)
	if sha == b.cut {
		info.Size++
	}
	return rc, info, err
}

type failingProperties struct{ port.ItemStore }

func (failingProperties) Properties(context.Context, int64) (model.Properties, error) {
	return nil, errors.New("properties down")
}

// TestUnitFindLead: the archive's composer.json decides its version, with
// the composer.version property for one that has none, and a fault while an
// archive is read is an error, never another archive's answer.
func TestUnitFindLead(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shas := map[string]string{}
	store := func(cached bool, path string, content []byte, props model.Properties) {
		t.Helper()
		info := blobtest.Put(ctx, t, blobs, content)
		dir, name := path[:strings.LastIndex(path, "/")], path[strings.LastIndex(path, "/")+1:]
		it, err := db.Items().Put(ctx, model.Item{
			RepoKey: "php", Cached: cached, Path: dir, Name: name, Size: info.Size, Actual: kernel.Checksums(info.Digests),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Items().SetProperties(ctx, it.ID, props, it.Updated); err != nil {
			t.Fatal(err)
		}
		shas[path] = info.Digests.SHA256
	}
	pkg := func(name, version string) []byte {
		return archive(t, `{"name":"`+name+`","version":"`+version+`"}`, nil)
	}
	store(false, "acme/demo/a-broken.zip", []byte("no archive"), nil)
	store(false, "acme/demo/b-other.zip", pkg("acme/other", "1.0.0"), nil)
	store(false, "acme/demo/c-old.zip", pkg("acme/demo", "0.9.0"), nil)
	store(false, "acme/demo/d-named-by-content.zip", pkg("acme/demo", "1.0.0"), nil)
	store(false, "acme/demo/e-again.zip", pkg("acme/demo", "1.0.0"), nil)
	store(false, "acme/demo/f-property.zip", archive(t, `{"name":"acme/demo"}`, nil), model.Properties{"composer.version": {"2.0.0"}})
	store(false, "acme/demo/readme.txt", []byte("text"), nil)
	store(true, "acme/demo/3.0.0.zip", pkg("acme/demo", "3.0.0"), nil)

	find := func(q format.LeadQuery, version string) (string, error) {
		q.Repo, q.Name, q.Version = "php", "acme/demo", version
		if q.Items == nil {
			q.Items = db.Items()
		}
		if q.Blobs == nil {
			q.Blobs = blobs
		}
		if q.Readable == nil {
			q.Readable = func(string) bool { return true }
		}
		return Handler{}.FindLead(ctx, q)
	}
	for _, tc := range []struct {
		name, version, want string
		q                   format.LeadQuery
	}{
		{"content", "1.0.0", "acme/demo/d-named-by-content.zip", format.LeadQuery{}},
		{"property", "2.0.0", "acme/demo/f-property.zip", format.LeadQuery{}},
		{"cache", "3.0.0", "acme/demo/3.0.0.zip", format.LeadQuery{Cached: true}},
		{"unreadable passed over", "1.0.0", "acme/demo/e-again.zip", format.LeadQuery{
			Readable: func(p string) bool { return p != "acme/demo/d-named-by-content.zip" },
		}},
		{"unknown version", "9.0.0", "", format.LeadQuery{}},
		{"cached version asked of the hosted tree", "3.0.0", "", format.LeadQuery{}},
		{"invalid version", "../1", "", format.LeadQuery{}},
	} {
		got, err := find(tc.q, tc.version)
		if got != tc.want || (tc.want == "") != errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	for name, q := range map[string]format.LeadQuery{
		"open":       {Blobs: leadBlobs{Store: blobs, missing: shas["acme/demo/c-old.zip"]}},
		"read":       {Blobs: leadBlobs{Store: blobs, cut: shas["acme/demo/c-old.zip"]}},
		"properties": {Items: failingProperties{db.Items()}},
	} {
		if got, err := find(q, "1.0.0"); err == nil || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s fault: %q, %v; want the fault", name, got, err)
		}
	}
}
