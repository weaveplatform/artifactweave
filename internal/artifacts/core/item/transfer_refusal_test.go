package item

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Only a transfer with CanOverwritePath asks the target's patterns for a
// folder: a promotion's keeps landing where they reject it.
func TestUnitTransferRejectsFolderByItsPatterns(t *testing.T) {
	excluded := "**/sub"
	for name, c := range map[string]struct {
		mayReplace func(string) bool
		refused    TransferRefusal
	}{
		"API":    {func(string) bool { return true }, FolderRejected},
		"server": {nil, NothingRefused},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local, ExcludesPattern: &excluded})
			w.must("d/ok.txt", "ok")
			w.must("d/sub/x.txt", "x")
			res := w.transfer(Transfer{
				From: Target{Repo: w.loc, Path: "d"}, To: Target{Repo: other, Path: "d"},
				CanOverwrite: true, CanOverwritePath: c.mayReplace,
			})
			if res.Refused != c.refused {
				t.Fatalf("%+v", res)
			}
			if _, ok := w.get(other, "d/ok.txt"); !ok {
				t.Error("the accepted file did not go")
			}
			if _, ok := w.get(other, "d/sub/x.txt"); ok != (c.refused == NothingRefused) {
				t.Errorf("below the rejected folder: %v", ok)
			}
		})
	}
}

// Delete on a folder that exists is asked again inside the transaction, at
// the folder itself, and only with CanOverwritePath.
func TestUnitTransferExistingFolderCurrentAuthority(t *testing.T) {
	for name, mayReplace := range map[string]func(string) bool{
		"API": func(string) bool { return true }, "server": nil,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			other := w.addRepo(repo.Config{Key: "other", Class: repo.Local})
			w.must("d/new.txt", "new")
			if err := w.svc.ensureFolders(t.Context(), Target{Repo: other}, "d", "", at); err != nil {
				t.Fatal(err)
			}
			_, err := w.svc.Transfer(t.Context(), Transfer{
				From: Target{Repo: w.loc, Path: "d"},
				To: Target{Repo: other, CheckCurrent: func(
					_ context.Context, p string, _ bool, want accessapi.Actions,
				) error {
					if p == "d" && want.Has(accessapi.ActionDelete) {
						return kernel.ErrForbidden
					}
					return nil
				}},
				CanOverwritePath: mayReplace,
			})
			if refused := errors.Is(err, kernel.ErrForbidden); refused != (mayReplace != nil) {
				t.Fatalf("transfer: %v", err)
			}
			if _, ok := w.get(other, "d/new.txt"); ok != (mayReplace == nil) {
				t.Errorf("the file landed: %v", ok)
			}
		})
	}
}

// Only what lies below a skipped folder is skipped, at any depth: not the
// folder itself, nor a neighbour whose name begins with its name.
func TestUnitBelowSkippedFolder(t *testing.T) {
	skipped := map[string]bool{"a/b": true}
	for p, want := range map[string]bool{
		"a/b/c": true, "a/b/c/d/e.txt": true, "a/b": false, "a/bc/d": false, "a/c": false, "b/a": false, "x": false,
	} {
		if got := below(skipped, p); got != want {
			t.Errorf("%s: %v, want %v", p, got, want)
		}
		if below(nil, p) {
			t.Errorf("%s is below nothing", p)
		}
	}
}
