package artifacts_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// guardHook is a store whose project guard runs hook once armed, as a
// change that commits while a write waits for the guard would. Only a guard
// taken inside a Tx runs it: a permission evaluation takes the guard too, in a
// read transaction of its own, before the write begins.
type guardHook struct {
	harness.Store
	hook *func(context.Context) error
}

func (s guardHook) Projects() accesstest.ProjectStore {
	return hookedProjects{s.Store.Projects(), s.hook}
}

// guardHookTx carries the context of the transaction that may run the hook.
// The guard itself may be taken in a read joined to it, which refuses the
// hook's write.
type guardHookTx struct{}

func (s guardHook) Tx(ctx context.Context, fn func(context.Context) error) error {
	//nolint:wrapcheck // test double
	return s.Store.Tx(ctx, func(ctx context.Context) error { return fn(context.WithValue(ctx, guardHookTx{}, ctx)) })
}

type hookedProjects struct {
	accesstest.ProjectStore
	hook *func(context.Context) error
}

func (p hookedProjects) Guard(ctx context.Context) error {
	write, writing := ctx.Value(guardHookTx{}).(context.Context)
	if run := *p.hook; writing && run != nil {
		*p.hook = nil
		if err := run(write); err != nil {
			return err
		}
	}
	return p.ProjectStore.Guard(ctx) //nolint:wrapcheck // test double
}

// TestAccDeleteRepositoryRootIsForAdministrators: no grant lets a user who
// is not an administrator delete a repository's root, which would empty it:
// not Delete on **, and not every action, Manage included. The refusal is
// JFrog 7.184.0's text and changes nothing, with the global
// hideUnauthorizedResources on as well. Items and folders below the root
// still need Delete alone, and an administrator empties the repository,
// which stays.
func TestAccDeleteRepositoryRootIsForAdministrators(t *testing.T) {
	ctx := context.Background()
	var hook func(context.Context) error
	w := newItemWorld(t, false, func(c *Config) { c.Store = guardHook{c.Store, &hook} })
	all := api.ActionRead | api.ActionWrite | api.ActionDelete | api.ActionAnnotate | api.ActionManage
	for _, u := range []string{"deleter", "manager"} {
		if err := w.db.Users().Create(ctx, accesstest.User{Name: u, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "root-rights",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{
				"deleter": api.ActionRead | api.ActionDelete, "manager": all,
			}},
			Targets: map[string]accesstest.Target{
				"libs-local": {Include: []string{"**"}}, "up": {Include: []string{"**"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	w.put("/artifactory/libs-local/d/a.txt", "a")
	w.put("/artifactory/libs-local/d/b.txt", "b")
	w.storeCached("up", "c.bin", "c")
	kept := func() {
		t.Helper()
		if !w.hasItem("libs-local", "d/a.txt") || w.item("up", true, "c.bin").Name != "c.bin" {
			t.Fatal("a refused delete removed an item")
		}
	}
	refused := func(path, stored string) {
		t.Helper()
		for _, user := range []string{"deleter", "manager"} {
			rec := w.do(http.MethodDelete, path, user, "")
			want := "Artifact deletion error: Not enough permissions to delete/overwrite all artifacts under '" +
				stored + "' (user: '" + user + "' needs DELETE permission)."
			if got := artifactoryMessage(t, rec); rec.Code != http.StatusForbidden || got != want {
				t.Errorf("DELETE %s as %s: %d %q, want 403 %q", path, user, rec.Code, got, want)
			}
		}
		wantStatus(t, w.do(http.MethodDelete, path, "", ""), http.StatusUnauthorized)
		kept()
	}
	for _, hide := range []string{"false", "true"} {
		wantStatus(t, w.do(http.MethodPatch, "/artifactory/api/system/configuration", "admin",
			"security:\n  hideUnauthorizedResources: "+hide+"\n", "Content-Type", "application/yaml"), http.StatusOK)
		refused("/artifactory/libs-local", "libs-local")
		refused("/artifactory/libs-local/", "libs-local")
		refused("/artifactory/up-cache/", "up-cache")
		// Named as asked: the answer does not say that up is remote.
		refused("/artifactory/up/", "up")
	}
	// The form without the slash is the delete's alone: other methods and
	// keys that name no repository keep their 404.
	wantStatus(t, w.do(http.MethodGet, "/artifactory/libs-local", "admin", ""), http.StatusNotFound)
	wantStatus(t, w.do(http.MethodPut, "/artifactory/libs-local", "admin", "x"), http.StatusNotFound)
	for _, key := range []string{"api", "missing", "libs-local;a=b", "libs-local%2Fd"} {
		wantStatus(t, w.do(http.MethodDelete, "/artifactory/"+key, "admin", ""), http.StatusNotFound)
	}
	kept()

	// An administrator whose rights end while the delete waits for the
	// guard keeps no right to the root, although a grant still names them.
	demoted := accesstest.User{Name: "manager", PasswordHash: support.CheapHash, Admin: true}
	if err := w.db.Users().Update(ctx, demoted); err != nil {
		t.Fatal(err)
	}
	hook = func(ctx context.Context) error {
		demoted.Admin = false
		return w.db.Users().Update(ctx, demoted)
	}
	wantStatus(t, w.do(http.MethodDelete, "/artifactory/libs-local/", "manager", ""), http.StatusForbidden)
	if hook != nil {
		t.Fatal("the delete did not take the guard")
	}
	kept()

	wantStatus(t, w.do(http.MethodDelete, "/artifactory/libs-local/d/b.txt", "deleter", ""), http.StatusNoContent)
	wantStatus(t, w.do(http.MethodDelete, "/artifactory/libs-local/d", "deleter", ""), http.StatusNoContent)
	for _, root := range []string{"/artifactory/libs-local/", "/artifactory/libs-local"} {
		w.put("/artifactory/libs-local/d/a.txt", "a")
		wantStatus(t, w.do(http.MethodDelete, root, "admin", ""), http.StatusNoContent)
		if w.hasItem("libs-local", "d/a.txt") {
			t.Errorf("an administrator's DELETE %s left its content", root)
		}
	}
	wantStatus(t, w.do(http.MethodGet, "/artifactory/api/repositories/libs-local", "admin", ""), http.StatusOK)
}
