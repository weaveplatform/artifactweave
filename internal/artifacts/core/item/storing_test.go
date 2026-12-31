package item

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
)

// The storing gate refuses a client's delete in a release bundle v2
// storing repository with the captured 400, whose text names the
// repository key, a slash and the path asked, whatever is at the path and
// before it is looked at. It passes a bundle write, a federated member's
// change, a cache, and every repository that is not a v2 storing one:
// release-bundles keeps v1's answer, which its format gives.
func TestUnitStoringGate(t *testing.T) {
	ctx := context.Background()
	s := &Service{}
	v2 := repo.Config{Key: "p-release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles}
	for asked, named := range map[string]string{
		"app/1/a.bin": "p-release-bundles-v2/app/1/a.bin",
		"app/":        "p-release-bundles-v2/app",
		"/app":        "p-release-bundles-v2/app",
		"":            "p-release-bundles-v2/",
	} {
		err := s.StoringGate(ctx, v2, false, asked)
		var rejected *format.RejectionError
		if !errors.As(err, &rejected) || rejected.Status != http.StatusBadRequest ||
			rejected.Message != "Undeploy of path: '"+named+"' was canceled: "+
				"Forbidden to delete artifacts from Release Bundles repository "+named {
			t.Errorf("a delete of %q = %v", asked, err)
		}
	}
	for name, pass := range map[string]error{
		"a bundle write":   s.StoringGate(artifactevents.WithBundleWrite(ctx), v2, false, "a"),
		"a member":         s.StoringGate(artifactevents.WithRemote(ctx), v2, false, "a"),
		"a cache":          s.StoringGate(ctx, v2, true, "a"),
		"release-bundles":  s.StoringGate(ctx, repo.Config{Key: "release-bundles", PackageType: repo.ReleaseBundles}, false, "a"),
		"a generic v2 key": s.StoringGate(ctx, repo.Config{Key: "x-release-bundles-v2", PackageType: repo.Generic}, false, "a"),
	} {
		if pass != nil {
			t.Errorf("%s = %v", name, pass)
		}
	}
}

// A copy or move with a v2 storing repository on either side is refused
// with its captured text, a move out included; between other releasebundles
// repositories the text stays v1's. A bundle write passes the check.
func TestUnitStoringTransferText(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	w.must("held.txt", "held")
	v2 := w.addRepo(repo.Config{Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles})
	v1 := w.addRepo(repo.Config{Key: "release-bundles", Class: repo.Local, PackageType: repo.ReleaseBundles})
	for _, c := range []struct {
		from, to repo.Config
		text     string
	}{
		{w.loc, v2, StoringTransfer},
		{v2, w.loc, StoringTransfer},
		{v1, v2, StoringTransfer},
		{v2, v1, StoringTransfer},
		{w.loc, v1, ReleaseBundlesTransfer},
		{v1, w.loc, ReleaseBundlesTransfer},
	} {
		for _, move := range []bool{false, true} {
			_, err := w.svc.Transfer(ctx, Transfer{
				From: Target{Repo: c.from, Path: "held.txt"}, To: Target{Repo: c.to, Path: "held.txt"}, Move: move,
			})
			if !errors.Is(err, ErrInvalidTransfer) || !strings.HasSuffix(err.Error(), ": "+c.text) {
				t.Errorf("%s to %s (move %v) = %v", c.from.Key, c.to.Key, move, err)
			}
		}
	}
	if _, ok := w.get(v2, "held.txt"); ok {
		t.Fatal("a refused copy landed")
	}
	if _, err := w.svc.Transfer(artifactevents.WithBundleWrite(ctx), Transfer{
		From: Target{Repo: w.loc, Path: "held.txt"}, To: Target{Repo: v2, Path: "held.txt"},
	}); err != nil {
		t.Fatalf("a bundle write's copy in: %v", err)
	}
}
