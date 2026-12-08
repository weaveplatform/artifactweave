package pkgroute_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// deleteGate refuses BEFORE_DELETE of the paths in refuse and records
// every call.
type deleteGate struct {
	refuse []string
	asked  []string
}

func (g *deleteGate) Wants(action, _, _ string) bool { return action == artapi.ActionBeforeDelete }

func (g *deleteGate) Before(_ context.Context, req artapi.GateRequest) (artapi.GateDecision, error) {
	g.asked = append(g.asked, req.Path)
	if slices.Contains(g.refuse, req.Path) {
		return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "keep it", Worker: "w"}, nil
	}
	return artapi.GateDecision{}, nil
}

// deleteFormat deletes through the kit: DELETE /tree/* a revision with
// DeleteTree, and DELETE /pair/<a>,<b> two files in one transaction of its
// own after GateDeletes, as npm and NuGet do.
func deleteFormat() pkgroute.Protocol {
	return pkgroute.Protocol{
		Name:         "testfmt",
		Types:        []repo.PackageType{repo.Generic},
		ErrorProfile: apierror.ProfileNPM,
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			rest := func(r *http.Request, prefix string) string {
				return strings.TrimPrefix(pkgroute.RequestFrom(r).Rest, prefix)
			}
			answer := func(w http.ResponseWriter, r *http.Request, err error) {
				if err != nil {
					k.Error(w, r, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
			r.Delete("/tree/*", func(w http.ResponseWriter, r *http.Request) {
				answer(w, r, k.DeleteTree(r, rest(r, "tree/")))
			})
			r.Delete("/pair/*", func(w http.ResponseWriter, r *http.Request) {
				paths := strings.Split(rest(r, "pair/"), ",")
				r, err := k.GateDeletes(r, paths...)
				if err == nil {
					err = k.Tx(r.Context(), func(ctx context.Context) error {
						for _, p := range paths {
							if err := k.Delete(r.WithContext(ctx), p); err != nil {
								return err
							}
						}
						return nil
					})
				}
				answer(w, r, err)
			})
		},
	}
}

// A protocol's revision delete and a handler's own delete transaction ask
// BEFORE_DELETE before the transaction, never inside it (HOOK-04): a
// refusal deletes nothing, a proceed deletes everything, and a caller
// without Delete is refused before any worker runs.
func TestAccProtocolDeletesAskTheDeleteGate(t *testing.T) {
	f := newKitFixture(t, nil)
	f.h = f.router(t, onceOptions(f, f.db), deleteFormat())
	for _, p := range []string{"work/tree/a.txt", "work/tree/stop.txt", "work/one.txt", "work/two.txt"} {
		f.deploy(t, local, p, p)
	}
	g := &deleteGate{refuse: []string{"work/tree/stop.txt", "work/two.txt"}}
	f.items.Gate = g
	gone := func(p string) bool {
		_, err := f.db.Items().Get(t.Context(), local, false, p)
		return errors.Is(err, kernel.ErrNotFound)
	}

	if rec := f.do(http.MethodDelete, base+local+"/tree/work/tree", "reader", ""); rec.Code != http.StatusForbidden || len(g.asked) != 0 {
		t.Fatalf("a reader's delete: %d, asked %v", rec.Code, g.asked)
	}
	if rec := f.do(http.MethodDelete, base+local+"/tree/work/tree", "writer", ""); rec.Code == http.StatusNoContent {
		t.Fatalf("a refused tree delete: %d %s", rec.Code, rec.Body)
	}
	if gone("work/tree/a.txt") || gone("work/tree/stop.txt") {
		t.Fatal("a refused tree delete removed a file")
	}
	if rec := f.do(http.MethodDelete, base+local+"/pair/work/one.txt,work/two.txt", "writer", ""); rec.Code == http.StatusNoContent {
		t.Fatalf("a refused pair delete: %d %s", rec.Code, rec.Body)
	}
	if gone("work/one.txt") || gone("work/two.txt") {
		t.Fatal("a refused pair delete removed a file")
	}

	g.refuse, g.asked = nil, nil
	if rec := f.do(http.MethodDelete, base+local+"/tree/work/tree", "writer", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("a tree delete: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodDelete, base+local+"/pair/work/one.txt,work/two.txt", "writer", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("a pair delete: %d %s", rec.Code, rec.Body)
	}
	if !gone("work/tree/a.txt") || !gone("work/one.txt") || !gone("work/two.txt") {
		t.Fatal("an allowed delete kept a file")
	}
	if got := strings.Join(g.asked, ","); got != "work/tree,work/tree/a.txt,work/tree/stop.txt,work/one.txt,work/two.txt" {
		t.Fatalf("asked %s", got)
	}
}
