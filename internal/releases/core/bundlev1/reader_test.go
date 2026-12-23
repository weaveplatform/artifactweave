package bundlev1

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// seedBundles stores, oldest first: app/1 OPEN, app/2 STORED into rb and
// kept, app/3 SIGNED into the default storing repository with no store
// job yet, and lib/1 received from jfrt@source.
func seedBundles(t *testing.T, st port.Store) {
	t.Helper()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	arts := []model.BundleArtifact{
		{SourcePath: "libs/a.jar", TargetPath: "prod/a.jar", Checksums: kernel.Checksums{SHA256: "aa"}},
		{SourcePath: "libs/b.jar", TargetPath: "prod/b.jar", Checksums: kernel.Checksums{SHA256: "bb"}},
	}
	for i, b := range []model.ReleaseBundle{
		{Name: "app", Version: "1", State: model.BundleOpen, Origin: model.BundleSource},
		{
			Name: "app", Version: "2", State: model.BundleStored, Origin: model.BundleSource,
			StoringRepository: "rb", Signature: []byte("sig-2"),
		},
		{Name: "app", Version: "3", State: model.BundleSigned, Origin: model.BundleSource, Signature: []byte("sig-3")},
		{
			Name: "lib", Version: "1", State: model.BundleSigned, Origin: model.BundleReceived,
			Signature: []byte("sig-l"), SourceArtifactoryID: "jfrt@source",
		},
	} {
		b.Created = at.Add(time.Duration(i) * time.Minute)
		if err := st.Bundles().Create(t.Context(), b, arts); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Bundles().SetKeep(t.Context(), "app", "2", true); err != nil {
		t.Fatal(err)
	}
}

// testReader: the reader lists the view's versions newest first in
// windows with a cursor, with the view's status, the AQL type, storing
// repository, keep mark and source; an OPEN version is not listed and its
// artifacts are not found. A source version's artifacts are its stored
// copies under the version's folder, a received one's its target paths.
func testReader(t *testing.T, st port.Store) {
	t.Helper()
	seedBundles(t, st)
	rd := Reader{View: View{Store: st}}
	ctx := t.Context()
	var rows []releasesapi.ReleaseRow
	after, windows := "", 0
	for {
		page, next, err := rd.Releases(ctx, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		rows, windows = append(rows, page...), windows+1
		if next == "" {
			break
		}
		after = next
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	want := []releasesapi.ReleaseRow{
		{
			Name: "lib", Version: "1", Status: "COMPLETE", Created: at.Add(3 * time.Minute), Signature: "sig-l",
			Type: "TARGET", SourceServiceID: "jfrt@source",
		},
		{
			Name: "app", Version: "3", Status: "IN_PROGRESS", Created: at.Add(2 * time.Minute), Signature: "sig-3",
			Type: "SOURCE", StoringRepo: "release-bundles",
		},
		{
			Name: "app", Version: "2", Status: "COMPLETE", Created: at.Add(time.Minute), Signature: "sig-2",
			Type: "SOURCE", StoringRepo: "rb", Keep: 1,
		},
	}
	for i := range rows {
		rows[i].Created = rows[i].Created.UTC()
	}
	if !slices.Equal(rows, want) || windows != 2 {
		t.Fatalf("%d windows: %+v", windows, rows)
	}
	all, next, err := rd.Releases(ctx, "", 0)
	if err != nil || len(all) != 3 || next != "" {
		t.Fatalf("default window: %d rows, next %q, %v", len(all), next, err)
	}
	for name, want := range map[string][]releasesapi.ReleaseArtifactRow{
		"app/2": {{Path: "rb/app/2/prod/a.jar", SHA256: "aa"}, {Path: "rb/app/2/prod/b.jar", SHA256: "bb"}},
		"app/3": {
			{Path: "release-bundles/app/3/prod/a.jar", SHA256: "aa"},
			{Path: "release-bundles/app/3/prod/b.jar", SHA256: "bb"},
		},
		"lib/1": {{Path: "prod/a.jar", SHA256: "aa"}, {Path: "prod/b.jar", SHA256: "bb"}},
	} {
		n, v, _ := cutVersion(name)
		got, err := rd.ReleaseArtifacts(ctx, n, v)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s artifacts %+v, %v", name, got, err)
		}
	}
	if _, err := rd.ReleaseArtifacts(ctx, "app", "1"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an OPEN version's artifacts: %v", err)
	}
	if _, err := rd.ReleaseArtifacts(ctx, "app", "9"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unknown version's artifacts: %v", err)
	}
}

func cutVersion(s string) (name, version string, ok bool) {
	i := len(s) - 2
	return s[:i], s[i+1:], s[i] == '/'
}

// TestUnitReader reads the view over the in-memory store; a cursor that
// is not one Releases returned is refused, and a store failure is the
// reader's.
func TestUnitReader(t *testing.T) {
	testReader(t, relinmem.New(memtx.New()))
	rd := Reader{View: View{Store: relinmem.New(memtx.New())}}
	for _, after := range []string{"x", "-1"} {
		if _, _, err := rd.Releases(t.Context(), after, 1); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("cursor %q: %v", after, err)
		}
	}
	db := relinmem.New(memtx.New())
	seedBundles(t, db)
	if _, _, err := (Reader{View: View{Store: failingReads{db, true}}}).Releases(t.Context(), "", 1); !errors.Is(err, errReads) {
		t.Fatalf("a failing listing: %v", err)
	}
	if _, _, err := (Reader{View: View{Store: failingReads{db, false}}}).Releases(t.Context(), "", 1); !errors.Is(err, errReads) {
		t.Fatalf("a failing keep mark: %v", err)
	}
}

var errReads = errors.New("reads fail")

// failingReads is a store whose bundle listing, with list, or else whose
// keep marks cannot be read.
type failingReads struct {
	*relinmem.Store
	list bool
}

type failingReadBundles struct {
	port.BundleStore
	list bool
}

func (f failingReads) Bundles() port.BundleStore {
	return failingReadBundles{f.Store.Bundles(), f.list}
}

func (f failingReadBundles) List(
	ctx context.Context,
	filter port.BundleFilter,
	p port.BundlePage,
) ([]model.ReleaseBundle, bool, error) {
	if f.list {
		return nil, false, errReads
	}
	return f.BundleStore.List(ctx, filter, p) //nolint:wrapcheck // the store's own error
}

func (failingReadBundles) Kept(context.Context, string, string) (bool, error) {
	return false, errReads
}
