package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestAccTrashListingAndRestore(t *testing.T) {
	h := statusFixture(t, false)
	admin := basic("admin", "pw")
	if rec := do(
		t,
		h,
		http.MethodDelete,
		"/artifactory/libs-local/fixture/del.txt",
		admin,
		"",
	); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	tc := "/artifactory/api/storage/auto-trashcan"
	root := decodeObject(t, do(t, h, http.MethodGet, tc, admin, "").Body.String())
	if kids := root["children"].([]any); len(kids) != 1 || //nolint:forcetypeassert // fixture
		kids[0].(map[string]any)["uri"] != "/libs-local" { //nolint:forcetypeassert // fixture
		t.Fatalf("root %v", root)
	}
	folder := decodeObject(
		t,
		do(t, h, http.MethodGet, tc+"/libs-local/fixture", admin, "").Body.String(),
	)
	if folder["path"] != "/libs-local/fixture" ||
		len(folder["children"].([]any)) != 1 { //nolint:forcetypeassert // fixture
		t.Fatalf("folder %v", folder)
	}
	file := decodeObject(
		t,
		do(t, h, http.MethodGet, tc+"/libs-local/fixture/del.txt", admin, "").Body.String(),
	)
	props := file["properties"].(map[string]any) //nolint:forcetypeassert // fixture
	if file["size"] != "7" ||
		props["trash.deletedBy"].([]any)[0] != "admin" || //nolint:forcetypeassert // fixture
		props["trash.originalPath"].([]any)[0] != "fixture/del.txt" { //nolint:forcetypeassert // fixture
		t.Fatalf("file %v", file)
	}
	rec := do(
		t,
		h,
		http.MethodPost,
		"/artifactory/api/trash/restore/libs-local/fixture/del.txt?to=libs-local",
		admin,
		"",
	)
	if rec.Code != http.StatusAccepted || rec.Body.String() != restoredMessage ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("restore: %d %q %s", rec.Code, rec.Body, rec.Header())
	}
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/artifactory/libs-local/fixture/del.txt",
		admin,
		"",
	); rec.Body.String() != "fixture" {
		t.Fatalf("restored content: %d %q", rec.Code, rec.Body)
	}
	// The generated one-segment restore route answers the same way.
	do(t, h, http.MethodDelete, "/artifactory/libs-local/fixture/del.txt", admin, "")
	if rec := do(
		t,
		h,
		http.MethodPost,
		"/artifactory/api/trash/restore/libs-local?to=libs-local",
		admin,
		"",
	); rec.Code != http.StatusAccepted ||
		rec.Body.String() != restoredMessage {
		t.Fatalf("one-segment restore: %d %q", rec.Code, rec.Body)
	}
}

// TestAccTrashListingFiltered: a caller that is not an administrator sees what
// was trashed from the repositories where it holds read, and deploy or
// manage, judged at each item's original path, and nothing else (#439;
// without read captured on JFrog 7.184.0).
func TestAccTrashListingFiltered(t *testing.T) {
	w := newItemWorld(t, true)
	ctx := context.Background()
	grant := func(name, user, repoKey string, a api.Actions, include, exclude []string) {
		t.Helper()
		if err := w.db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{user: a}},
				Targets: map[string]accesstest.Target{
					repoKey: {Include: include, Exclude: exclude},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{
		"libs-local/a/one.txt", "libs-local/a/secret/two.txt", "libs-local/b/three.txt",
		"other-local/o.txt", "server-local/s.txt",
	} {
		wantStatus(t, w.do("PUT", "/artifactory/"+p, "admin", p), http.StatusCreated)
	}
	for _, p := range []string{
		"libs-local/a", "libs-local/b", "other-local/o.txt", "server-local/s.txt",
	} {
		wantStatus(t, w.do("DELETE", "/artifactory/"+p, "admin", ""), http.StatusNoContent)
	}
	const tc = "/artifactory/api/storage/auto-trashcan"
	list := func(as, path string, want ...string) {
		t.Helper()
		rec := w.do("GET", tc+path, as, "")
		wantStatus(t, rec, http.StatusOK)
		kids := decodeObject(t, rec.Body.String())["children"].([]any) //nolint:forcetypeassert // fixture
		var got []string
		for _, c := range kids {
			child := c.(map[string]any)              //nolint:forcetypeassert // fixture
			got = append(got, child["uri"].(string)) //nolint:forcetypeassert // fixture
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s lists %q as %v, want %v", as, tc+path, got, want)
		}
	}
	refused := func(as string, paths ...string) {
		t.Helper()
		for _, p := range paths {
			wantStatus(t, w.do("GET", tc+p, as, ""), http.StatusForbidden)
		}
	}

	// Without deploy or manage anywhere the trash can is refused; read is
	// not enough.
	refused("user", "", "/libs-local")
	// Nor does deploy or manage without read show anything: the root opens,
	// empty, and every path below it is refused.
	grant("drop", "user", "libs-local", api.ActionWrite, []string{"**"}, nil)
	grant("drop-other", "user", "other-local", api.ActionManage, []string{"**"}, nil)
	list("user", "")
	refused("user", "/libs-local", "/libs-local/a", "/libs-local/a/one.txt",
		"/libs-local/absent", "/other-local", "/other-local/o.txt")
	rec := w.do("GET", tc+"?list&deep=1", "user", "")
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), ".txt") {
		t.Fatalf("the file list without read: %s", rec.Body)
	}
	for _, name := range []string{"drop", "drop-other"} {
		if err := w.db.Permissions().Delete(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	grant("read-all", "user", api.TargetAnyLocal, api.ActionRead, []string{"**"}, nil)
	refused("user", "", "/libs-local/a/one.txt")

	// Deploy on a/ in libs-local, but not a/secret/.
	grant("deploy-a", "user", "libs-local", api.ActionWrite,
		[]string{"a/**"}, []string{"a/secret/**"})
	list("user", "", "/libs-local")
	list("user", "/libs-local", "/a")
	list("user", "/libs-local/a", "/one.txt")
	file := decodeObject(t, w.do("GET", tc+"/libs-local/a/one.txt", "user", "").Body.String())
	if file["path"] != "/libs-local/a/one.txt" {
		t.Fatalf("file info %v", file)
	}
	// Elsewhere it is refused before the trash is read, so a refusal does
	// not tell whether anything is trashed there.
	refused("user", "/libs-local/a/secret", "/libs-local/a/secret/two.txt",
		"/libs-local/b", "/libs-local/b/absent", "/other-local", "/other-local/o.txt",
		"/gone-repo", "/gone-repo/x")
	// Where it does see, nothing trashed is not found.
	wantStatus(t, w.do("GET", tc+"/libs-local/a/absent", "user", ""), http.StatusNotFound)

	// Manage without deploy is enough too.
	grant("manage-other", "user", "other-local", api.ActionManage, []string{"**"}, nil)
	list("user", "", "/libs-local", "/other-local")
	list("user", "/other-local", "/o.txt")

	// A pattern naming a path below s.txt lets the folder check through,
	// but the trashed file needs the exact right, and its repository shows
	// only for an item the caller sees.
	grant("below-s", "user", "server-local", api.ActionWrite, []string{"s.txt/x"}, nil)
	refused("user", "/server-local/s.txt")
	wantStatus(t, w.do("GET", tc+"/server-local", "user", ""), http.StatusNotFound)
	list("user", "", "/libs-local", "/other-local")

	// Each caller sees its own share; an administrator sees it all.
	list("deployer", "", "/libs-local")
	list("deployer", "/libs-local", "/a", "/b")
	list("admin", "", "/libs-local", "/other-local", "/server-local")

	// Anonymous is refused even holding deploy, with the storage API's
	// 403 naming it (#1600).
	grant("anon-deploy", kernel.AnonymousUser, "libs-local", api.ActionWrite, []string{"**"}, nil)
	for _, p := range []string{"", "/libs-local", "/libs-local/b/three.txt"} {
		wantAnswer(t, http.MethodGet, w.do("GET", tc+p, "", ""), http.StatusForbidden,
			errorBody(t, http.StatusForbidden,
				refusedAs("auto-trashcan:"+strings.TrimPrefix(p, "/"), kernel.AnonymousUser)))
	}

	// Once a repository is gone, only an administrator sees its trash.
	if err := w.db.Repos().Delete(ctx, "other-local"); err != nil {
		t.Fatal(err)
	}
	list("user", "", "/libs-local")
	refused("user", "/other-local", "/other-local/o.txt")
	list("admin", "/other-local", "/o.txt")
}

// A failure reading the repositories a listing is judged by is a server
// error, not a refusal or an empty listing.
func TestAccTrashListingReadFailure(t *testing.T) {
	fail := map[string]bool{}
	w := newItemWorld(t, false, func(c *Config) {
		db := c.Store.(*inmem.Store) //nolint:forcetypeassert // fixture
		c.Store = faultyStore{Store: db, fail: fail}
	})
	const tc = "/artifactory/api/storage/auto-trashcan"
	fail["list"] = true
	wantStatus(t, w.do("GET", tc, "deployer", ""), http.StatusInternalServerError)
	// An administrator needs no repository to see the trash can.
	wantStatus(t, w.do("GET", tc, "admin", ""), http.StatusOK)
	fail["get:libs-local"] = true
	wantStatus(t, w.do("GET", tc+"/libs-local", "deployer", ""), http.StatusInternalServerError)
}

// TestAccTrashRestoreNeedsOrigin: a restore needs, for every item, what
// 7.161.26's flat move asks of it (TrashServiceImpl.restoreBulk through
// RepositoryServiceImpl.moveFlat): to see it in the trash (read, and deploy
// or manage, at its original path),
// delete at its original path (AuthorizationMoveValidator) and delete where
// it lands (AuthorizationMoveCopyValidator). Manage on the destination is
// neither needed nor enough (#380, #2496).
func TestAccTrashRestoreNeedsOrigin(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	grant := func(name, repoKey string, a api.Actions, include, exclude []string) {
		t.Helper()
		if err := w.db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{"user": a}},
				Targets: map[string]accesstest.Target{
					repoKey: {Include: include, Exclude: exclude},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"a/one.txt", "a/secret/two.txt", "b/three.txt", "c/four.txt"} {
		wantStatus(t, w.do("PUT", "/artifactory/libs-local/"+p, "admin", p), http.StatusCreated)
	}
	for _, p := range []string{"a", "b", "c"} {
		wantStatus(t, w.do("DELETE", "/artifactory/libs-local/"+p, "admin", ""),
			http.StatusNoContent)
	}
	trashed := func() int {
		t.Helper()
		entries, _, err := w.db.Trash().List(ctx, "libs-local", "", kernel.Page{})
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	restore := func(from string) *httptest.ResponseRecorder {
		t.Helper()
		return w.do("POST", "/artifactory/api/trash/restore/"+from+"?to=other-local", "user", "")
	}
	restored := func(p string) bool {
		t.Helper()
		return w.do("GET", "/artifactory/other-local/"+p, "admin", "").Code == http.StatusOK
	}

	// Manage on the destination alone: refused, and nothing moves.
	grant("dest-manage", "other-local", api.ActionManage, []string{"**"}, nil)
	wantStatus(t, restore("libs-local/a"), http.StatusBadRequest)
	if restored("a/one.txt") || trashed() != 8 {
		t.Fatalf("a refused restore keeps the trash: %d entries", trashed())
	}
	// Refused before the trash is read: no hint whether anything is there.
	wantStatus(t, restore("libs-local/absent"), http.StatusBadRequest)

	// Deploy and delete on a/ but not a/secret/, and delete on the
	// destination: a/ as a whole is refused, with nothing restored, while
	// the permitted file alone is restored.
	grant("dest-delete", "other-local", api.ActionDelete, []string{"**"}, nil)
	grant("origin-a", "libs-local", api.ActionWrite|api.ActionDelete,
		[]string{"a/**"}, []string{"a/secret/**"})
	// Without read, what was trashed is not the caller's to take out.
	wantStatus(t, restore("libs-local/a/one.txt"), http.StatusBadRequest)
	if restored("a/one.txt") || trashed() != 8 {
		t.Fatalf("a restore without read keeps the trash: %d entries", trashed())
	}
	grant("origin-read", "libs-local", api.ActionRead, []string{"**"}, nil)
	rec := restore("libs-local/a")
	wantStatus(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "everything trashed at 'libs-local/a'") {
		t.Fatalf("refusal: %s", rec.Body)
	}
	if restored("a/one.txt") {
		t.Fatal("a refused restore moves nothing")
	}
	wantStatus(t, restore("libs-local/a/one.txt"), http.StatusAccepted)
	if !restored("a/one.txt") {
		t.Fatal("the permitted file is restored")
	}
	// Permitted, with nothing trashed there: now the caller may know.
	wantStatus(t, restore("libs-local/a/absent"), http.StatusNotFound)
	// b/ is outside the grants.
	wantStatus(t, restore("libs-local/b"), http.StatusBadRequest)

	// Manage on the origin lets the caller see the trashed items, but
	// taking them out of it needs delete there, as a move does.
	grant("origin-secret", "libs-local", api.ActionManage, []string{"a/secret/**"}, nil)
	wantStatus(t, restore("libs-local/a/secret"), http.StatusBadRequest)
	grant("origin-secret-delete", "libs-local", api.ActionDelete, []string{"a/secret/**"}, nil)
	wantStatus(t, restore("libs-local/a/secret"), http.StatusAccepted)
	if !restored("a/secret/two.txt") {
		t.Fatal("manage and delete on the origin restore")
	}
	// Delete alone on the origin does not show the items in the trash.
	grant("origin-b", "libs-local", api.ActionDelete, []string{"b/**"}, nil)
	wantStatus(t, restore("libs-local/b"), http.StatusBadRequest)

	// Without delete on where an item lands it is refused: deploy there is
	// not enough, as 7.x's flat move asks delete of every target.
	grant("origin-c", "libs-local", api.ActionWrite|api.ActionDelete, []string{"c/**"}, nil)
	rec = w.do("POST", "/artifactory/api/trash/restore/libs-local/c?to=server-local", "user", "")
	wantStatus(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(),
		"Delete permission on 'server-local/c' is required") {
		t.Fatalf("destination refusal: %s", rec.Body)
	}
	grant("dest-server-write", "server-local", api.ActionWrite|api.ActionManage, []string{"**"}, nil)
	wantStatus(t, w.do("POST", "/artifactory/api/trash/restore/libs-local/c?to=server-local",
		"user", ""), http.StatusBadRequest)

	// Without to, the items return to their original paths, which need
	// delete there as any destination does.
	wantStatus(t, w.do("POST", "/artifactory/api/trash/restore/libs-local/c", "user", ""),
		http.StatusAccepted)
	wantStatus(t, w.do("GET", "/artifactory/libs-local/c/four.txt", "admin", ""), http.StatusOK)

	// Once the original repository is gone, a permission naming it no
	// longer counts, nor does one on every local repository: 7.x removes the
	// key from every permission when the repository is deleted, and judges a
	// path of a repository it no longer has by a grant on every repository
	// (AuthorizationServiceImpl.createArtifactPermissionScope).
	if err := w.db.Repos().Delete(ctx, "libs-local"); err != nil {
		t.Fatal(err)
	}
	grant("origin-b-all", "libs-local", api.ActionWrite|api.ActionDelete|api.ActionManage,
		[]string{"**"}, nil)
	grant("any-local", api.TargetAnyLocal, api.ActionWrite|api.ActionDelete|api.ActionManage,
		[]string{"**"}, nil)
	wantStatus(t, restore("libs-local/b"), http.StatusBadRequest)
	grant("any", api.TargetAny, api.ActionRead|api.ActionWrite|api.ActionDelete, []string{"**"}, nil)
	wantStatus(t, restore("libs-local/b"), http.StatusAccepted)
	if !restored("b/three.txt") {
		t.Fatal("a grant on every repository restores from a deleted one")
	}
}

// TestAccTrashRestoreWholeRepositoryInPlace: restoring a repository key
// without to puts everything back where it was, as 7.161.26's
// TrashcanResource.restoreFromTrash takes the trashed path for a missing to.
func TestAccTrashRestoreWholeRepositoryInPlace(t *testing.T) {
	w := newItemWorld(t, false)
	for _, p := range []string{"a/one.txt", "b/two.txt"} {
		wantStatus(t, w.do("PUT", "/artifactory/libs-local/"+p, "admin", p), http.StatusCreated)
		wantStatus(t, w.do("DELETE", "/artifactory/libs-local/"+p, "admin", ""),
			http.StatusNoContent)
	}
	wantStatus(t, w.do("POST", "/artifactory/api/trash/restore/libs-local", "admin", ""),
		http.StatusAccepted)
	for _, p := range []string{"a/one.txt", "b/two.txt"} {
		wantStatus(t, w.do("GET", "/artifactory/libs-local/"+p, "admin", ""), http.StatusOK)
	}
}

// A failure reading the original repository is a server error, not a
// refusal or a restore.
func TestAccTrashOriginReadFailure(t *testing.T) {
	fail := map[string]bool{}
	w := newItemWorld(t, false, func(c *Config) {
		db := c.Store.(*inmem.Store) //nolint:forcetypeassert // fixture
		c.Store = faultyStore{Store: db, fail: fail}
	})
	wantStatus(t, w.do("PUT", "/artifactory/libs-local/f.txt", "admin", "f"), http.StatusCreated)
	wantStatus(t, w.do("DELETE", "/artifactory/libs-local/f.txt", "admin", ""),
		http.StatusNoContent)
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: "restore-dest",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionManage}},
			Targets: map[string]accesstest.Target{"other-local": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	fail["get:libs-local"] = true
	wantStatus(t, w.do("POST", "/artifactory/api/trash/restore/libs-local/f.txt?to=other-local",
		"user", ""), http.StatusInternalServerError)
	wantStatus(t, w.do("DELETE", "/artifactory/api/trash/clean/libs-local/f.txt", "user", ""),
		http.StatusInternalServerError)
}

func TestAccStorageInfoBody(t *testing.T) {
	h := statusFixture(t, false)
	rec := do(t, h, http.MethodGet, "/artifactory/api/storageinfo", basic("admin", "pw"), "")
	info := decodeObject(t, rec.Body.String())
	bin := info["binariesSummary"].(map[string]any) //nolint:forcetypeassert // fixture
	rows := info["repositoriesSummaryList"].([]any) //nolint:forcetypeassert // fixture
	last := rows[len(rows)-1].(map[string]any)      //nolint:forcetypeassert // fixture
	// Relations rather than counts, so files added to the shared fixture by
	// other features do not break this test: the TOTAL row agrees with the
	// binaries summary, and the fixture's identical contents are stored once.
	artifacts, _ := strconv.Atoi(bin["artifactsCount"].(string)) //nolint:forcetypeassert // fixture
	binaries, _ := strconv.Atoi(bin["binariesCount"].(string))   //nolint:forcetypeassert // fixture
	if last["repoKey"] != "TOTAL" || last["filesCount"] != float64(artifacts) ||
		binaries < 1 || binaries >= artifacts ||
		!strings.HasSuffix(bin["optimization"].(string), "%") { //nolint:forcetypeassert // fixture
		t.Fatalf("summary %s", rec.Body)
	}
	found := false
	for _, r := range rows {
		if r.(map[string]any)["repoKey"] == "remote-private-cache" { //nolint:forcetypeassert // fixture
			found = true
		}
	}
	if !found {
		t.Fatalf("a remote repository is listed under its cache alias: %s", rec.Body)
	}
}

func TestAccZapMessage(t *testing.T) {
	h := statusFixture(t, false)
	rec := do(
		t,
		h,
		http.MethodPost,
		"/artifactory/api/zap/remote-private-cache",
		basic("admin", "pw"),
		"",
	)
	if decodeObject(t, rec.Body.String())["Message"] != "Completed zapping cache in path remote-private-cache" {
		t.Fatalf("zap: %d %s", rec.Code, rec.Body)
	}
}

// A caller who may not annotate the root of a repository still gives it the
// deleted one's properties with a restore of the whole repository, which asks
// for no annotate permission, as captured on JFrog 7.184.0 (#2883).
func TestAccRestoreRootPropertiesWithoutAnnotate(t *testing.T) {
	w := newItemWorld(t, false)
	const (
		root = "/artifactory/api/storage/libs-local?properties"
		repo = "/artifactory/api/repositories/libs-local"
	)
	wantStatus(t, w.do("PUT", "/artifactory/libs-local/a/one.txt", "admin", "one"), http.StatusCreated)
	wantStatus(t, w.do("PUT", root+"=team=x&recursive=0", "admin", ""), http.StatusNoContent)
	wantStatus(t, w.do("DELETE", repo, "admin", ""), http.StatusOK)
	wantStatus(t, w.do("PUT", repo, "admin", `{"rclass":"local"}`, "Content-Type", "application/json"),
		http.StatusOK)
	grant(t, w, "restore", "user", "libs-local", api.ActionRead|api.ActionWrite|api.ActionDelete)
	wantStatus(t, w.do("PUT", root+"=team=y&recursive=0", "user", ""), http.StatusForbidden)
	wantStatus(t, w.do("GET", root, "admin", ""), http.StatusNotFound)

	wantStatus(t, w.do("POST", "/artifactory/api/trash/restore/libs-local?to=libs-local", "user", ""),
		http.StatusAccepted)
	rec := w.do("GET", root, "admin", "")
	wantStatus(t, rec, http.StatusOK)
	props, _ := decodeObject(t, rec.Body.String())["properties"].(map[string]any)
	if team, _ := props["team"].([]any); len(props) != 1 || len(team) != 1 || team[0] != "x" {
		t.Fatalf("restored root %v", props)
	}
}

// A restore of a whole repository asks delete on the root of the destination
// as well as where each item lands, as captured on JFrog 7.184.0, with and
// without properties on the deleted root. A restore of a path does not (#2883).
func TestAccRestoreRepositoryNeedsDeleteOnTheRoot(t *testing.T) {
	const (
		st   = "/artifactory/api/storage/"
		rs   = "/artifactory/api/trash/restore/"
		repo = "/artifactory/api/repositories/libs-local"
	)
	for _, hasProperties := range []bool{true, false} {
		t.Run(fmt.Sprintf("properties %t", hasProperties), func(t *testing.T) {
			w := newItemWorld(t, false)
			wantStatus(t, w.do("PUT", "/artifactory/libs-local/a/one.txt", "admin", "one"), http.StatusCreated)
			wantStatus(t, w.do("PUT", "/artifactory/libs-local/a/two.txt", "admin", "two"), http.StatusCreated)
			rootStatus := http.StatusNotFound
			if hasProperties {
				rootStatus = http.StatusOK
				wantStatus(t, w.do("PUT", st+"libs-local?properties=team=x&recursive=0", "admin", ""),
					http.StatusNoContent)
			}
			wantStatus(t, w.do("DELETE", repo, "admin", ""), http.StatusOK)
			wantStatus(t, w.do("PUT", repo, "admin", `{"rclass":"local"}`,
				"Content-Type", "application/json"), http.StatusOK)
			grant(t, w, "origin", "user", "libs-local", api.ActionRead|api.ActionWrite|api.ActionDelete)
			if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
				Name: "destination-a",
				Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
					Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionDelete}},
					Targets: map[string]accesstest.Target{"other-local": {Include: []string{"a/**"}}},
				}},
			}); err != nil {
				t.Fatal(err)
			}

			rec := w.do("POST", rs+"libs-local?to=other-local", "user", "")
			wantStatus(t, rec, http.StatusBadRequest)
			if !strings.Contains(rec.Body.String(), "Delete permission on 'other-local' is required") {
				t.Errorf("refusal: %s", rec.Body)
			}
			wantStatus(t, w.do("GET", "/artifactory/other-local/a/one.txt", "admin", ""), http.StatusNotFound)
			wantStatus(t, w.do("GET", st+"other-local?properties", "admin", ""), http.StatusNotFound)
			wantStatus(t, w.do("GET", st+"auto-trashcan/libs-local/a/one.txt", "admin", ""), http.StatusOK)

			// The path alone lands on no root.
			wantStatus(t, w.do("POST", rs+"libs-local/a/one.txt?to=other-local", "user", ""), http.StatusAccepted)
			wantStatus(t, w.do("GET", st+"other-local?properties", "admin", ""), http.StatusNotFound)

			grant(t, w, "destination", "user", "other-local", api.ActionDelete)
			wantStatus(t, w.do("POST", rs+"libs-local?to=other-local", "user", ""), http.StatusAccepted)
			wantStatus(t, w.do("GET", "/artifactory/other-local/a/two.txt", "admin", ""), http.StatusOK)
			wantStatus(t, w.do("GET", st+"other-local?properties", "admin", ""), rootStatus)
		})
	}
}

// TestAccRepositoryDeleteKeepsItsContent: deleting a repository moves its
// content to the trash can under its key, as deleted by the administrator,
// and only an administrator sees it there or restores it, into a repository
// that exists, as 7.x restores a deleted repository (#504). While the trash
// can is off, a repository delete keeps nothing.
func TestAccRepositoryDeleteKeepsItsContent(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	const (
		st   = "/artifactory/api/storage/"
		tc   = st + "auto-trashcan"
		repo = "/artifactory/api/repositories/"
		rs   = "/artifactory/api/trash/restore/"
	)
	for _, p := range []string{"a/one.txt", "b/two.txt"} {
		wantStatus(t, w.do("PUT", "/artifactory/libs-local/"+p, "admin", p), http.StatusCreated)
	}
	wantStatus(t, w.do("PUT", st+"libs-local?properties=team=x&recursive=0", "admin", ""),
		http.StatusNoContent)
	// user holds every one of these rights in both repositories, so only the
	// deleted repository being gone keeps it out.
	if err := w.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "user-all",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{
				"user": api.ActionRead | api.ActionWrite | api.ActionDelete | api.ActionManage,
			}},
			Targets: map[string]accesstest.Target{
				"libs-local": {Include: []string{"**"}}, "other-local": {Include: []string{"**"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, w.do("DELETE", repo+"libs-local", "admin", ""), http.StatusOK)

	file := decodeObject(t, w.do("GET", tc+"/libs-local/a/one.txt", "admin", "").Body.String())
	props, _ := file["properties"].(map[string]any)
	if by, _ := props["trash.deletedBy"].([]any); len(by) != 1 || by[0] != "admin" {
		t.Fatalf("trashed file %v", file)
	}
	wantStatus(t, w.do("GET", tc+"/libs-local", "user", ""), http.StatusForbidden)
	// The repository's folder has its root's own properties beside the
	// trash.* ones, and none of them is on an item (#2883).
	rootProps := func(u string) map[string]any {
		t.Helper()
		rec := w.do("GET", u+"?properties", "admin", "")
		wantStatus(t, rec, http.StatusOK)
		got, _ := decodeObject(t, rec.Body.String())["properties"].(map[string]any)
		return got
	}
	trashed := rootProps(tc + "/libs-local")
	if team, _ := trashed["team"].([]any); len(team) != 1 || team[0] != "x" ||
		trashed["trash.time"] == nil || trashed["trash.deletedBy"] == nil ||
		props["team"] != nil {
		t.Fatalf("trashed root %v, file %v", trashed, props)
	}
	wantStatus(t, w.do("GET", tc+"/libs-local?properties", "user", ""), http.StatusNotFound)
	root := w.do("GET", tc, "user", "")
	wantStatus(t, root, http.StatusOK)
	if strings.Contains(root.Body.String(), "libs-local") {
		t.Fatalf("user sees the deleted repository's trash: %s", root.Body)
	}
	wantStatus(t, w.do("POST", rs+"libs-local?to=other-local", "user", ""), http.StatusBadRequest)
	// The restore needs a destination that exists: the deleted repository is
	// not created again.
	rec := w.do("POST", rs+"libs-local?to=libs-local", "admin", "")
	wantStatus(t, rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "Destination repository 'libs-local' does not exist") {
		t.Fatalf("restore into the deleted repository: %s", rec.Body)
	}
	wantStatus(t, w.do("PUT", repo+"libs-local", "admin", `{"rclass":"local"}`,
		"Content-Type", "application/json"), http.StatusOK)
	wantStatus(t, w.do("POST", rs+"libs-local?to=libs-local", "admin", ""), http.StatusAccepted)
	for _, p := range []string{"a/one.txt", "b/two.txt"} {
		if rec := w.do(
			"GET",
			"/artifactory/libs-local/"+p,
			"admin",
			"",
		); rec.Code != http.StatusOK ||
			rec.Body.String() != p {
			t.Fatalf("restored %s: %d %q", p, rec.Code, rec.Body)
		}
	}
	wantStatus(t, w.do("GET", tc+"/libs-local", "admin", ""), http.StatusNotFound)
	if got := rootProps(st + "libs-local"); len(got) != 1 || got["team"] == nil {
		t.Fatalf("restored root %v", got)
	}
	if got := rootProps(st + "libs-local/a/one.txt"); got["team"] != nil {
		t.Fatalf("the restore copied the root's properties to an item: %v", got)
	}

	// The batch delete trashes too.
	wantStatus(t, w.do("DELETE", "/artifactory/api/v2/repositories/batch", "admin",
		`["libs-local"]`, "Content-Type", "application/json"), http.StatusOK)
	wantStatus(t, w.do("GET", tc+"/libs-local/a/one.txt", "admin", ""), http.StatusOK)

	setTrashcan(t, w.db, false)
	wantStatus(t, w.do("PUT", "/artifactory/other-local/o.txt", "admin", "o"), http.StatusCreated)
	wantStatus(t, w.do("DELETE", repo+"other-local", "admin", ""), http.StatusOK)
	wantStatus(t, w.do("POST", rs+"other-local?to=server-local", "admin", ""), http.StatusNotFound)
}
