package format_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type failingItems struct{ port.ItemStore }

var errItems = errors.New("items down")

func (failingItems) Get(context.Context, string, bool, string) (model.Item, error) {
	return model.Item{}, errItems
}

func (failingItems) Children(context.Context, string, bool, string, kernel.Page) ([]model.Item, string, error) {
	return nil, "", errItems
}

// TestUnitLeadQuery: a query names only files its caller may read, asks the
// store and the match about no other, and finds a file past the first page.
func TestUnitLeadQuery(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	put := func(dir, name string, folder bool) {
		t.Helper()
		if _, err := db.Items().Put(ctx, model.Item{RepoKey: "libs", Path: dir, Name: name, Folder: folder}); err != nil {
			t.Fatal(err)
		}
	}
	put("app/1.0", "a-folder", true)
	put("app/1.0", "b.bin", false)
	put("app/1.0", "c.bin", false)
	for i := range kernel.MaxLimit + 1 {
		put("many/1.0", fmt.Sprintf("%05d.bin", i), false)
	}
	all := func(string) bool { return true }
	query := func(readable func(string) bool) format.LeadQuery {
		return format.LeadQuery{Items: db.Items(), Repo: "libs", Readable: readable}
	}
	every := func(context.Context, model.Item) (bool, error) { return true, nil }

	for _, tc := range []struct {
		name, path, want string
		readable         func(string) bool
	}{
		{"file", "app/1.0/b.bin", "app/1.0/b.bin", all},
		{"folder", "app/1.0/a-folder", "", all},
		{"missing", "app/1.0/z.bin", "", all},
		{"unreadable", "app/1.0/b.bin", "", func(string) bool { return false }},
		{"escaping path", "app/../app/1.0/b.bin", "", all},
	} {
		got, err := query(tc.readable).File(ctx, tc.path)
		if got != tc.want || (tc.want == "") != errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("File %s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}

	last := fmt.Sprintf("many/1.0/%05d.bin", kernel.MaxLimit)
	for _, tc := range []struct {
		name, folder, want string
		readable           func(string) bool
	}{
		{"first file, not the folder before it", "app/1.0", "app/1.0/b.bin", all},
		{"unreadable passed over", "app/1.0", "app/1.0/c.bin", func(p string) bool { return p != "app/1.0/b.bin" }},
		{"second page", "many/1.0", last, func(p string) bool { return p == last }},
		{"missing folder", "app/2.0", "", all},
		{"outer slash", "/app/1.0", "", all},
		{"escaping folder", "app/../app/1.0", "", all},
	} {
		got, err := query(tc.readable).First(ctx, tc.folder, every)
		if got != tc.want || (tc.want == "") != errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("First %s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}

	// The match may read content, so it is asked of readable files alone.
	var asked []string
	_, err := query(func(p string) bool { return p == "app/1.0/c.bin" }).First(ctx, "app/1.0",
		func(_ context.Context, it model.Item) (bool, error) {
			asked = append(asked, it.FullPath())
			return false, nil
		})
	if !errors.Is(err, kernel.ErrNotFound) || len(asked) != 1 || asked[0] != "app/1.0/c.bin" {
		t.Errorf("the match was asked about %v, %v", asked, err)
	}
	errMatch := errors.New("match failed")
	if _, err := query(all).First(ctx, "app/1.0", func(context.Context, model.Item) (bool, error) {
		return false, errMatch
	}); !errors.Is(err, errMatch) {
		t.Errorf("a failed match: %v", err)
	}
	broken := query(all)
	broken.Items = failingItems{db.Items()}
	if _, err := broken.File(ctx, "app/1.0/b.bin"); !errors.Is(err, errItems) {
		t.Errorf("File over a failing store: %v", err)
	}
	if _, err := broken.First(ctx, "app/1.0", every); !errors.Is(err, errItems) {
		t.Errorf("First over a failing store: %v", err)
	}
}
