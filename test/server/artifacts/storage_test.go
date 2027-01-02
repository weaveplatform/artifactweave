package artifacts_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// storageWorld is an item world with a small tree in libs-local and
// other-local (both members of virt):
//
//	libs-local/dir/a.txt, libs-local/dir/sub/b.txt, libs-local/top.txt
//	other-local/dir/c.txt, other-local/dir/a.txt (shadowed by libs-local's)
func storageWorld(t *testing.T, anonymous bool) *itemWorld {
	t.Helper()
	w := newItemWorld(t, anonymous)
	for path, body := range map[string]string{
		"/artifactory/libs-local/dir/a.txt":     "aaa",
		"/artifactory/libs-local/dir/sub/b.txt": "bbbb",
		"/artifactory/libs-local/top.txt":       "t",
		"/artifactory/other-local/dir/c.txt":    "cc",
		"/artifactory/other-local/dir/a.txt":    "other",
	} {
		wantStatus(t, w.do(http.MethodPut, path, "admin", body), http.StatusCreated)
	}
	return w
}

func decodeObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return m
}

func TestAccStorageInfo(t *testing.T) {
	w := storageWorld(t, false)
	const api = "/artifactory/api/storage/"

	rec := w.do(http.MethodGet, api+"libs-local/dir/a.txt", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != mediaFileInfo {
		t.Fatalf("content type %q", ct)
	}
	file := decodeObject(t, rec.Body.String())
	for k, want := range map[string]any{
		"uri":         "https://reg.example/artifactory/api/storage/libs-local/dir/a.txt",
		"downloadUri": "https://reg.example/artifactory/libs-local/dir/a.txt",
		"repo":        "libs-local",
		"path":        "/dir/a.txt",
		"size":        "3",
		"createdBy":   "admin",
	} {
		if file[k] != want {
			t.Errorf("file %s = %v, want %v", k, file[k], want)
		}
	}
	if file["checksums"].(map[string]any)["sha1"] != sha1Hex("aaa") || file["lastModified"] == nil {
		t.Errorf("file info %v", file)
	}

	rec = w.do(http.MethodGet, api+"libs-local/dir", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	folder := decodeObject(t, rec.Body.String())
	want := []any{
		map[string]any{"uri": "/a.txt", "folder": false},
		map[string]any{"uri": "/sub", "folder": true},
	}
	if rec.Header().Get("Content-Type") != mediaFolderInfo ||
		!reflect.DeepEqual(folder["children"], want) || folder["path"] != "/dir" {
		t.Fatalf("folder info %v", folder)
	}

	// The root, with and without a trailing slash, has no stored item: no
	// times, path "/".
	for _, p := range []string{api + "libs-local", api + "libs-local/"} {
		rec = w.do(http.MethodGet, p, "admin", "")
		wantStatus(t, rec, http.StatusOK)
		root := decodeObject(t, rec.Body.String())
		if root["path"] != "/" || root["created"] != nil ||
			root["uri"] != "https://reg.example/artifactory/api/storage/libs-local" ||
			len(root["children"].([]any)) != 2 {
			t.Fatalf("root info %s: %v", p, root)
		}
	}

	// A virtual repository reports under its own key and merges its members'
	// children, the first member that holds a name winning.
	rec = w.do(http.MethodGet, api+"virt/dir/a.txt", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if v := decodeObject(t, rec.Body.String()); v["repo"] != "virt" || v["size"] != "5" {
		t.Fatalf("virtual file %v", v)
	}
	rec = w.do(http.MethodGet, api+"virt/dir", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	var names []string
	for _, c := range decodeObject(t, rec.Body.String())["children"].([]any) {
		names = append(names, c.(map[string]any)["uri"].(string))
	}
	if strings.Join(names, " ") != "/a.txt /c.txt /sub" {
		t.Fatalf("virtual children %v", names)
	}

	wantStatus(t, w.do(http.MethodGet, api+"libs-local/absent", "admin", ""), http.StatusNotFound)
	wantStatus(t, w.do(http.MethodGet, api+"missing/x", "admin", ""), http.StatusNotFound)
	wantStatus(
		t,
		w.do(http.MethodGet, api+"libs-local/dir/a.txt", "user", ""),
		http.StatusForbidden,
	)
	wantStatus(t, w.do(http.MethodGet, api+"libs-local/dir/a.txt", "", ""), http.StatusUnauthorized)
}

func TestAccStorageList(t *testing.T) {
	w := storageWorld(t, true)
	const list = "/artifactory/api/storage/libs-local?list"
	filesOf := func(repoKey, query string) []string {
		t.Helper()
		rec := w.do(http.MethodGet, "/artifactory/api/storage/"+repoKey+"?list"+query, "admin", "")
		wantStatus(t, rec, http.StatusOK)
		if rec.Header().Get("Content-Type") != mediaFileList {
			t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
		}
		var out []string
		for _, f := range decodeObject(t, rec.Body.String())["files"].([]any) {
			e := f.(map[string]any)
			// size is a JSON number, which decodes as a float64.
			s := e["uri"].(string) + ":" + strconv.FormatFloat(e["size"].(float64), 'f', -1, 64)
			if _, ok := e["mdTimestamps"]; ok {
				s += ":md"
			}
			out = append(out, s)
		}
		return out
	}
	files := func(query string) []string {
		t.Helper()
		return filesOf("libs-local", query)
	}
	for query, want := range map[string]string{
		"":                              "/top.txt:1",
		"&deep=1":                       "/dir/a.txt:3 /dir/sub/b.txt:4 /top.txt:1",
		"&deep=1&listFolders=1":         "/dir:-1 /dir/a.txt:3 /dir/sub:-1 /dir/sub/b.txt:4 /top.txt:1",
		"&deep=1&listFolders=1&depth=1": "/dir:-1 /top.txt:1",
		"&deep=1&depth=2":               "/dir/a.txt:3 /top.txt:1",
		"&deep=1&depth=0":               "/dir/a.txt:3 /dir/sub/b.txt:4 /top.txt:1",
		"&mdTimestamps=1":               "/top.txt:1",
		"&deep=1&listFolders=":          "/dir/a.txt:3 /dir/sub/b.txt:4 /top.txt:1",
		"&deep=true&includeRootPath=1":  "/:-1 /dir/a.txt:3 /dir/sub/b.txt:4 /top.txt:1",
		// An empty flag is its default, off.
		"&listFolders=1&includeRootPath":   "/dir:-1 /top.txt:1",
		"&listFolders=1&includeRootPath=1": "/:-1 /dir:-1 /top.txt:1",
		"&includeRootPath=0":               "/top.txt:1",
	} {
		if got := strings.Join(files(query), " "); got != want {
			t.Errorf("list%s = %q, want %q", query, got, want)
		}
	}
	// Below a folder, uris are relative to it, and includeRootPath adds
	// the folder itself as "/", with its own time.
	rec := w.do(
		http.MethodGet,
		"/artifactory/api/storage/libs-local/dir?list&deep=1&includeRootPath=1",
		"admin",
		"",
	)
	wantStatus(t, rec, http.StatusOK)
	entries := decodeObject(t, rec.Body.String())["files"].([]any)
	first, second := entries[0].(map[string]any), entries[1].(map[string]any)
	if first["uri"] != "/" || first["folder"] != true || first["size"] != float64(-1) ||
		first["lastModified"] == nil || first["sha1"] != nil || first["sha2"] != nil {
		t.Fatalf("includeRootPath entry %v", first)
	}
	if second["uri"] != "/a.txt" || second["size"] != float64(3) ||
		second["sha1"] != sha1Hex("aaa") || second["sha2"] != sha256Hex("aaa") {
		t.Fatalf("file entry %v", second)
	}
	rec = w.do(http.MethodGet, "/artifactory/api/storage/libs-local/dir?list", "admin", "")
	if got := decodeObject(t, rec.Body.String())["files"].([]any)[0].(map[string]any)["uri"]; got != "/a.txt" {
		t.Fatalf("relative entry %v", got)
	}

	wantStatus(
		t,
		w.do(http.MethodGet, "/artifactory/api/storage/libs-local/top.txt?list", "admin", ""),
		http.StatusBadRequest,
	)
	for _, bad := range []string{"&deep=2", "&depth=-1", "&depth=x"} {
		wantStatus(t, w.do(http.MethodGet, list+bad, "admin", ""), http.StatusBadRequest)
	}
	// Listing refuses anonymous callers even where they may read, with
	// prepareFileListResponse's 403 (#1573).
	grant(t, w, "anon-read", "anonymous", "libs-local", accessapi.ActionRead)
	wantStatus(
		t,
		w.do(http.MethodGet, "/artifactory/api/storage/libs-local/top.txt", "", ""),
		http.StatusOK,
	)
	wantStatus(t, w.do(http.MethodGet, list, "", ""), http.StatusForbidden)

	// The list names only files a download serves (#2883): none the
	// patterns of the repository, or of the virtual repository asked, reject.
	wantFiles := func(repoKey, query, want string) {
		t.Helper()
		if got := strings.Join(filesOf(repoKey, query), " "); got != want {
			t.Errorf("%s?list%s = %q, want %q", repoKey, query, got, want)
		}
	}
	info := func(path string) string {
		t.Helper()
		rec := w.do(http.MethodGet, "/artifactory/api/storage/"+path, "admin", "")
		wantStatus(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	wantFiles("virt", "&deep=1", "/dir/a.txt:5 /dir/c.txt:2 /dir/sub/b.txt:4 /top.txt:1")
	folder, modified := info("libs-local/dir/sub"), info("libs-local/dir?lastModified")

	w.patchRepo("libs-local", func(c *repo.Config) { c.ExcludesPattern = ptr("dir/sub/*") })
	wantFiles("libs-local", "&deep=1", "/dir/a.txt:3 /top.txt:1")
	wantFiles("libs-local/dir/sub", "", "")
	// The folders on the way down stay.
	wantFiles("libs-local", "&deep=1&listFolders=1", "/dir:-1 /dir/a.txt:3 /dir/sub:-1 /top.txt:1")
	wantFiles("virt", "&deep=1", "/dir/a.txt:5 /dir/c.txt:2 /top.txt:1")
	// The other views describe the repository whatever its patterns say.
	if got := info("libs-local/dir/sub"); got != folder || !strings.Contains(got, `"/b.txt"`) {
		t.Errorf("folder info %s, want %s", got, folder)
	}
	if got := info("libs-local/dir?lastModified"); got != modified {
		t.Errorf("last modified %s, want %s", got, modified)
	}

	// A folder whose own path the patterns reject is left out with all
	// below it, also what they accept there, and lists nothing itself.
	for _, excluded := range []string{"dir/sub/**", "dir/sub"} {
		w.patchRepo("libs-local", func(c *repo.Config) { c.ExcludesPattern = &excluded })
		wantFiles("libs-local", "&deep=1&listFolders=1", "/dir:-1 /dir/a.txt:3 /top.txt:1")
		wantFiles("libs-local/dir/sub", "&deep=1", "")
		wantFiles("libs-local/dir/sub", "&includeRootPath=1", "/:-1")
		wantFiles("virt", "&deep=1&listFolders=1", "/dir:-1 /dir/a.txt:5 /dir/c.txt:2 /top.txt:1")
		wantFiles("virt/dir/sub", "&deep=1", "")
		if got := info("libs-local/dir/sub"); got != folder {
			t.Errorf("folder info %s, want %s", got, folder)
		}
	}
	// Children only: the folder stays, a folder among them does not.
	w.patchRepo("libs-local", func(c *repo.Config) { c.ExcludesPattern = ptr("dir/*") })
	wantFiles("libs-local", "&deep=1&listFolders=1", "/dir:-1 /top.txt:1")
	// An include for files keeps every folder on the way to one.
	w.patchRepo("libs-local", func(c *repo.Config) {
		c.IncludesPattern, c.ExcludesPattern = ptr("**/b.txt"), nil
	})
	wantFiles("libs-local", "&deep=1&listFolders=1", "/dir:-1 /dir/sub:-1 /dir/sub/b.txt:4")
	w.patchRepo("libs-local", func(c *repo.Config) {
		c.IncludesPattern, c.ExcludesPattern = ptr("**/*"), ptr("dir/sub/*")
	})

	// other-local comes first in virt: what it rejects, or holds while
	// blacked out, is libs-local's to serve, and is listed once.
	w.patchRepo("other-local", func(c *repo.Config) { c.ExcludesPattern = ptr("dir/a.txt") })
	wantFiles("virt", "&deep=1", "/dir/a.txt:3 /dir/c.txt:2 /top.txt:1")
	w.patchRepo("other-local", func(c *repo.Config) { c.BlackedOut = ptr(true) })
	wantFiles("virt", "&deep=1", "/dir/a.txt:3 /top.txt:1")

	// A virtual repository's own patterns apply to what is asked through it,
	// nested or not, and not to a member that another route reaches.
	w.patchRepo("virt", func(c *repo.Config) { c.ExcludesPattern = ptr("top.txt") })
	wantFiles("virt", "&deep=1", "/dir/a.txt:3")
	wantFiles("libs-local", "&deep=1", "/dir/a.txt:3 /top.txt:1")
	for key, members := range map[string][]string{
		"list-outer": {"virt"}, "list-beside": {"virt", "libs-local"},
	} {
		c := repo.Defaults(&repo.Config{Key: key, Class: repo.Virtual, Repositories: members})
		if err := w.db.Repos().Create(context.Background(), *c); err != nil {
			t.Fatal(err)
		}
	}
	wantFiles("list-outer", "&deep=1", "/dir/a.txt:3")
	wantFiles("list-beside", "&deep=1", "/dir/a.txt:3 /top.txt:1")
	// The same for a folder that the virtual repository's patterns reject.
	w.patchRepo("virt", func(c *repo.Config) { c.ExcludesPattern = ptr("dir") })
	wantFiles("virt", "&deep=1&listFolders=1", "/top.txt:1")
	wantFiles("virt/dir", "&deep=1", "")
	wantFiles("list-outer", "&deep=1&listFolders=1", "/top.txt:1")
	wantFiles("list-beside", "&deep=1&listFolders=1", "/dir:-1 /dir/a.txt:3 /dir/sub:-1 /top.txt:1")
}

// grant gives user actions on a repository.
func grant(t *testing.T, w *itemWorld, name, user, repoKey string, a accessapi.Actions) {
	t.Helper()
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: name,
		Resources: map[accessapi.ResourceType]accesstest.Resource{accessapi.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{user: a}},
			Targets: map[string]accesstest.Target{repoKey: {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAccStorageModes(t *testing.T) {
	w := storageWorld(t, false)
	const file = "/artifactory/api/storage/libs-local/top.txt"
	for _, q := range []string{"?properties&stats", "?list&lastModified", "?deep=1", "?includeRootPath=1"} {
		wantStatus(t, w.do(http.MethodGet, file+q, "admin", ""), http.StatusBadRequest)
	}
	wantStatus(t, w.do(http.MethodGet, file+"?%zz", "admin", ""), http.StatusBadRequest)
	wantStatus(t, w.do(http.MethodGet, file+"?a=%zz", "admin", ""), http.StatusBadRequest)
}

func TestAccStorageProperties(t *testing.T) {
	w := storageWorld(t, false)
	const api = "/artifactory/api/storage/"
	props := func(path string) map[string]any {
		t.Helper()
		rec := w.do(http.MethodGet, api+path+"?properties", "admin", "")
		if rec.Code == http.StatusNotFound {
			return nil
		}
		wantStatus(t, rec, http.StatusOK)
		return decodeObject(t, rec.Body.String())["properties"].(map[string]any)
	}

	// ";" and "|" separate properties, "," values, and %5C escapes.
	wantStatus(
		t,
		w.do(http.MethodPut, api+"libs-local/dir/a.txt?properties=a=1,2;b=x|c=y%5C,z&recursive=0",
			"admin", ""),
		http.StatusNoContent,
	)
	got := props("libs-local/dir/a.txt")
	want := map[string]any{"a": []any{"1", "2"}, "b": []any{"x"}, "c": []any{"y,z"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("properties %v, want %v", got, want)
	}
	rec := w.do(http.MethodGet, api+"libs-local/dir/a.txt?properties=a,zz", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if p := decodeObject(
		t,
		rec.Body.String(),
	); rec.Header().
		Get("Content-Type") !=
		mediaProperties ||
		len(p["properties"].(map[string]any)) != 1 {
		t.Fatalf("named properties %v", p)
	}
	wantStatus(t, w.do(http.MethodGet, api+"libs-local/dir/a.txt?properties=zz", "admin", ""),
		http.StatusNotFound)
	wantStatus(
		t,
		w.do(http.MethodGet, api+"libs-local?properties", "admin", ""),
		http.StatusNotFound,
	)

	// recursive (the default) reaches everything below a folder; 0 only the
	// folder.
	wantStatus(t, w.do(http.MethodPut, api+"libs-local/dir?properties=team=core", "admin", ""),
		http.StatusNoContent)
	if props("libs-local/dir/sub/b.txt")["team"] == nil || props("libs-local/dir")["team"] == nil {
		t.Fatal("recursive set missed an item")
	}
	wantStatus(
		t,
		w.do(http.MethodPut, api+"libs-local/dir?properties=only=folder&recursive=0", "admin", ""),
		http.StatusNoContent,
	)
	if props("libs-local/dir/a.txt")["only"] != nil || props("libs-local/dir")["only"] == nil {
		t.Fatal("recursive=0 reached below the folder")
	}
	// The root holds properties of its own, and recursive reaches every
	// item below it too.
	wantStatus(
		t,
		w.do(http.MethodPut, api+"libs-local?properties=all=yes", "admin", ""),
		http.StatusNoContent,
	)
	if props("libs-local/top.txt")["all"] == nil || props("libs-local")["all"] == nil {
		t.Fatal("root set missed the root or top.txt")
	}
	wantStatus(t, w.do(http.MethodPut, api+"libs-local?properties=none=1&recursive=0", "admin", ""),
		http.StatusNoContent)
	if props("libs-local/top.txt")["none"] != nil || props("libs-local")["none"] == nil {
		t.Fatal("recursive=0 on the root reached below it, or missed the root")
	}

	wantStatus(
		t,
		w.do(http.MethodDelete, api+"libs-local/dir/a.txt?properties=a,b,absent&recursive=0",
			"admin", ""),
		http.StatusNoContent,
	)
	if got := props("libs-local/dir/a.txt"); got["a"] != nil || got["b"] != nil || got["c"] == nil {
		t.Fatalf("after delete %v", got)
	}
	wantStatus(t, w.do(http.MethodDelete, api+"libs-local/dir?properties=team", "admin", ""),
		http.StatusNoContent)
	if props("libs-local/dir/sub/b.txt")["team"] != nil {
		t.Fatal("recursive delete missed an item")
	}

	for _, bad := range []string{
		"?properties=",
		"?properties=k",
		"?properties=bad%2Fkey=1",
		"?properties=k=v&recursive=2",
	} {
		wantStatus(
			t,
			w.do(http.MethodPut, api+"libs-local/top.txt"+bad, "admin", ""),
			http.StatusBadRequest,
		)
	}
	wantStatus(t, w.do(http.MethodDelete, api+"libs-local/top.txt?properties=,", "admin", ""),
		http.StatusBadRequest)
	wantStatus(
		t,
		w.do(http.MethodPut, api+"virt/top.txt?properties=k=v", "admin", ""),
		http.StatusBadRequest,
	)
	wantStatus(
		t,
		w.do(http.MethodPut, api+"up/x?properties=k=v", "admin", ""),
		http.StatusBadRequest,
	)
	wantStatus(
		t,
		w.do(http.MethodPut, api+"libs-local/absent?properties=k=v", "admin", ""),
		http.StatusNotFound,
	)
	// deployer may write but not annotate.
	wantStatus(t, w.do(http.MethodPut, api+"libs-local/top.txt?properties=k=v", "deployer", ""),
		http.StatusForbidden)
	wantStatus(t, w.do(http.MethodPut, api+"libs-local/top.txt?properties=k=v", "", ""),
		http.StatusUnauthorized)
}

// TestAccStorageRootProperties follows the Terraform provider's
// TestAccItemProperties_repo_only: properties set on a repository itself,
// with no item path, read back, patched and deleted like an item's.
func TestAccStorageRootProperties(t *testing.T) {
	ctx := context.Background()
	w := storageWorld(t, false)
	const (
		api  = "/artifactory/api/storage/"
		meta = "/artifactory/api/metadata/"
	)
	props := func(path string) map[string]any {
		t.Helper()
		rec := w.do(http.MethodGet, api+path+"?properties=", "admin", "")
		if rec.Code == http.StatusNotFound {
			return nil
		}
		wantStatus(t, rec, http.StatusOK)
		return decodeObject(t, rec.Body.String())["properties"].(map[string]any)
	}
	if props("libs-local") != nil {
		t.Fatal("a new repository's root has properties")
	}

	// The provider's create: recursive=1 sets the root and everything below.
	wantStatus(t, w.do(http.MethodPut,
		api+"libs-local?properties=key1=value1,value2;key2=value3,value4&recursive=1", "admin", ""),
		http.StatusNoContent)
	want := map[string]any{"key1": []any{"value1", "value2"}, "key2": []any{"value3", "value4"}}
	if got := props("libs-local"); !reflect.DeepEqual(got, want) {
		t.Fatalf("root properties %v, want %v", got, want)
	}
	if !reflect.DeepEqual(props("libs-local/dir/sub/b.txt"), want) {
		t.Fatal("recursive=1 on the root missed an item below it")
	}
	rec := w.do(http.MethodGet, api+"libs-local?properties=key2", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	body := decodeObject(t, rec.Body.String())
	if body["uri"] != "https://reg.example"+api+"libs-local" ||
		len(body["properties"].(map[string]any)) != 1 {
		t.Fatalf("named root properties %v", body)
	}
	// The other root views describe the repository as before.
	rec = w.do(http.MethodGet, api+"libs-local", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if info := decodeObject(t, rec.Body.String()); info["path"] != "/" || info["created"] != nil {
		t.Fatalf("root info %v", info)
	}

	// The provider's update: a PATCH that replaces, adds and removes keys
	// on the root alone.
	wantStatus(t, w.do(http.MethodPatch, meta+"libs-local?recursiveProperties=0", "admin",
		`{"props":{"key1":"value1","key3":"value5","key2":null}}`), http.StatusNoContent)
	want = map[string]any{"key1": []any{"value1"}, "key3": []any{"value5"}}
	if got := props("libs-local"); !reflect.DeepEqual(got, want) {
		t.Fatalf("patched root properties %v, want %v", got, want)
	}
	if props("libs-local/top.txt")["key2"] == nil {
		t.Fatal("recursiveProperties=0 on the root reached top.txt")
	}

	// AQL finds the root as Artifactory reports it, and the property search
	// as the repository's storage URI.
	rows, _ := aqlRows(t, w, "admin",
		`items.find({"repo":"libs-local","type":"folder","@key3":"value5"})`)
	if !slices.Equal(rows, []string{"libs-local/./."}) {
		t.Fatalf("AQL rows %v", rows)
	}
	wantURIs(t, w.do(http.MethodGet, "/artifactory/api/search/prop?key3=value5", "admin", ""),
		"libs-local")
	// items.delete passes the root over: it would empty the repository.
	rows, _ = aqlRows(t, w, "admin",
		`items.delete({"repo":"libs-local","type":"folder","@key3":"value5"}).dryRun("false")`)
	if len(rows) != 0 {
		t.Fatalf("items.delete acted on the root: %v", rows)
	}

	// Deleting the repository's content keeps the root's properties.
	wantStatus(t, w.do(http.MethodDelete, "/artifactory/libs-local/", "admin", ""),
		http.StatusNoContent)
	if got := props("libs-local"); !reflect.DeepEqual(got, want) {
		t.Fatalf("root properties after a content delete %v", got)
	}

	// The provider's delete; the last key gone, the view is a 404 again.
	wantStatus(t, w.do(http.MethodDelete, api+"libs-local?properties=key1,key3&recursive=0",
		"admin", ""), http.StatusNoContent)
	if got := props("libs-local"); got != nil {
		t.Fatalf("root properties after delete %v", got)
	}
	// Removing keys from a root that never had any creates nothing.
	wantStatus(t, w.do(http.MethodDelete, api+"other-local?properties=k&recursive=0", "admin", ""),
		http.StatusNoContent)
	if _, err := w.db.Items().Root(ctx, "other-local", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a delete created a root record: %v", err)
	}

	// A remote repository's root properties are its cache's, read through
	// either key. A virtual repository's root holds none of its own and
	// shows its first member's that has any (ArtifactResource.
	// resolveProperties, #1537): up's cache, as other-local's and
	// libs-local's roots have none now.
	wantStatus(t, w.do(http.MethodPut, api+"up-cache?properties=k=v", "admin", ""),
		http.StatusNoContent)
	for _, key := range []string{"up-cache", "up", "virt"} {
		if !reflect.DeepEqual(props(key)["k"], []any{"v"}) {
			t.Fatalf("%s: root properties %v", key, props(key))
		}
	}
	wantStatus(t, w.do(http.MethodPut, api+"up?properties=k=v", "admin", ""), http.StatusBadRequest)
	wantStatus(t, w.do(http.MethodPut, api+"virt?properties=k=v", "admin", ""),
		http.StatusBadRequest)

	// Annotating the root needs the action on the whole repository; reading
	// or deploying there is not enough.
	grant(t, w, "read-libs", "user", "libs-local", accessapi.ActionRead)
	wantStatus(t, w.do(http.MethodPut, api+"libs-local?properties=k=v", "user", ""),
		http.StatusForbidden)
	wantStatus(t, w.do(http.MethodPatch, meta+"libs-local", "deployer", `{"props":{"k":"v"}}`),
		http.StatusForbidden)
}

// failingRoots fails every read and creation of a repository root's record.
type failingRoots struct{ port.ItemStore }

func (failingRoots) Root(context.Context, string, bool) (artmodel.Item, error) {
	return artmodel.Item{}, errBoom
}

func (failingRoots) EnsureRoot(context.Context, artmodel.Item) (artmodel.Item, error) {
	return artmodel.Item{}, errBoom
}

type failingRootStore struct{ harness.Store }

func (s failingRootStore) Items() port.ItemStore { return failingRoots{s.Store.Items()} }

// A store that cannot read or create a root's record answers 500.
func TestAccStorageRootStoreErrors(t *testing.T) {
	w := newItemWorld(t, false, func(c *Config) { c.Store = failingRootStore{c.Store} })
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/artifactory/api/storage/libs-local?properties", ""},
		{http.MethodGet, "/artifactory/api/storage/libs-local", ""},
		{http.MethodPut, "/artifactory/api/storage/libs-local?properties=k=v", ""},
		{http.MethodDelete, "/artifactory/api/storage/libs-local?properties=k", ""},
		{http.MethodPatch, "/artifactory/api/metadata/libs-local", `{"props":{"k":"v"}}`},
	} {
		rec := w.do(r.method, r.path, "admin", r.body)
		if rec.Code != http.StatusInternalServerError ||
			strings.Contains(rec.Body.String(), "boom") {
			t.Errorf("%s %s: %d %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
}

func TestAccStoragePropertiesOnRemoteCache(t *testing.T) {
	w := storageWorld(t, false)
	if _, err := w.db.Items().Put(context.Background(), artmodel.Item{
		RepoKey:  "up",
		Cached:   true,
		Name:     "cached.txt",
		Size:     1,
		Created:  time.Now(),
		Modified: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	wantStatus(
		t,
		w.do(http.MethodPut, "/artifactory/api/storage/up-cache/cached.txt?properties=k=v",
			"admin", ""),
		http.StatusNoContent,
	)
	rec := w.do(
		http.MethodGet,
		"/artifactory/api/storage/up-cache/cached.txt?properties",
		"admin",
		"",
	)
	wantStatus(t, rec, http.StatusOK)
	if p := decodeObject(
		t,
		rec.Body.String(),
	); !strings.HasSuffix(
		p["uri"].(string),
		"/up-cache/cached.txt",
	) {
		t.Fatalf("cache uri %v", p["uri"])
	}
}

func TestAccMetadataPatch(t *testing.T) {
	w := storageWorld(t, false)
	const meta = "/artifactory/api/metadata/"
	patch := func(path, body string) int {
		t.Helper()
		return w.do(
			http.MethodPatch,
			meta+path,
			"admin",
			body,
			"Content-Type",
			"application/json",
		).Code
	}
	if c := patch(
		"libs-local/dir/a.txt",
		`{"props":{"a":"1","b":["x","y"],"c":"z"}}`,
	); c != http.StatusNoContent {
		t.Fatalf("set: %d", c)
	}
	if c := patch(
		"libs-local/dir/a.txt",
		`{"props":{"a":null,"b":[],"c":"new"}}`,
	); c != http.StatusNoContent {
		t.Fatalf("patch: %d", c)
	}
	p, err := w.db.Items().
		Properties(context.Background(), w.item("libs-local", false, "dir/a.txt").ID)
	if err != nil || !reflect.DeepEqual(p, artmodel.Properties{"c": {"new"}}) {
		t.Fatalf("properties %v, %v", p, err)
	}
	if c := patch(
		"libs-local/dir?recursiveProperties=0",
		`{"props":{"f":"1"}}`,
	); c != http.StatusNoContent {
		t.Fatalf("non-recursive: %d", c)
	}
	sub, _ := w.db.Items().
		Properties(context.Background(), w.item("libs-local", false, "dir/sub/b.txt").ID)
	if len(sub) != 0 {
		t.Fatalf("recursiveProperties=0 reached %v", sub)
	}
	for body, want := range map[string]int{
		// A props field that changes nothing is still a props field; only a
		// body with neither props nor stats is refused (#401).
		`{"props":{}}`:           http.StatusNoContent,
		`{}`:                     http.StatusBadRequest,
		`not json`:               http.StatusBadRequest,
		`{"props":{"k":5}}`:      http.StatusBadRequest,
		`{"props":{"a/b":"1"}}`:  http.StatusBadRequest,
		`{"props":{"k":[1,2]}}`:  http.StatusBadRequest,
		`{"props":{"k":"fine"}}`: http.StatusNoContent,
	} {
		if c := patch("libs-local/top.txt", body); c != want {
			t.Errorf("%s: %d, want %d", body, c, want)
		}
	}
	if c := patch("virt/top.txt", `{"props":{"k":"v"}}`); c != http.StatusBadRequest {
		t.Fatalf("virtual: %d", c)
	}
	rec := w.do(http.MethodPatch, meta+"libs-local/top.txt", "reader", `{"props":{"k":"v"}}`)
	wantStatus(t, rec, http.StatusForbidden)
}

func TestAccStorageStatsAndLastModified(t *testing.T) {
	w := storageWorld(t, false)
	const api = "/artifactory/api/storage/"
	wantStatus(
		t,
		w.do(http.MethodGet, "/artifactory/libs-local/dir/a.txt", "admin", ""),
		http.StatusOK,
	)

	rec := w.do(http.MethodGet, api+"libs-local/dir/a.txt?stats", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	st := decodeObject(t, rec.Body.String())
	if rec.Header().Get("Content-Type") != mediaStats || st["downloadCount"] != 1.0 ||
		st["lastDownloadedBy"] != "admin" || st["lastDownloaded"].(float64) <= 0 {
		t.Fatalf("stats %v", st)
	}
	rec = w.do(http.MethodGet, api+"libs-local/top.txt?stats", "admin", "")
	if st := decodeObject(
		t,
		rec.Body.String(),
	); st["lastDownloaded"] != 0.0 ||
		st["lastDownloadedBy"] != nil {
		t.Fatalf("stats of an undownloaded file %v", st)
	}
	// A folder keeps no statistics and answers zero counts (TestAccStorageAnswersStats).
	wantStatus(
		t,
		w.do(http.MethodGet, api+"libs-local/dir?stats", "admin", ""),
		http.StatusOK,
	)

	rec = w.do(http.MethodGet, api+"libs-local/dir?lastModified", "deployer", "")
	wantStatus(t, rec, http.StatusOK)
	lm := decodeObject(t, rec.Body.String())
	if rec.Header().Get("Content-Type") != mediaLastModified ||
		!strings.HasPrefix(
			lm["uri"].(string),
			"https://reg.example/artifactory/api/storage/libs-local/dir/",
		) {
		t.Fatalf("lastModified %v", lm)
	}
	rec = w.do(http.MethodGet, api+"libs-local/top.txt?lastModified", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if decodeObject(t, rec.Body.String())["uri"] != "https://reg.example/artifactory/api/storage/libs-local/top.txt" {
		t.Fatal("lastModified of a file names another item")
	}
	// Read is enough, as captured on JFrog 7.184.0, for a file and a folder,
	// and a reader gets the administrator's answer.
	for _, target := range []string{"libs-local/top.txt", "libs-local/dir"} {
		got := w.do(http.MethodGet, api+target+"?lastModified", "reader", "")
		wantStatus(t, got, http.StatusOK)
		want := w.do(http.MethodGet, api+target+"?lastModified", "admin", "")
		if got.Body.String() != want.Body.String() {
			t.Fatalf("%s: a reader got %s, an administrator %s", target, got.Body, want.Body)
		}
		wantStatus(t, w.do(http.MethodGet, api+target+"?lastModified", "user", ""), http.StatusForbidden)
		wantStatus(t, w.do(http.MethodGet, api+target+"?lastModified", "", ""), http.StatusUnauthorized)
	}
	// A reader of the text files below dir is refused every other path
	// alike, whether or not it exists, and dir names no file that the
	// caller may not read.
	wantStatus(t, w.do(http.MethodPut, "/artifactory/libs-local/dir/newer.bin", "admin", "newer"), http.StatusCreated)
	storageGrant(t, w, "text-below-dir", "user", accessapi.ActionRead, "dir/**/*.txt", "dir/*.txt")
	for _, target := range []string{"libs-local/top.txt", "libs-local/dir/newer.bin", "libs-local/dir/missing.bin"} {
		wantStatus(t, w.do(http.MethodGet, api+target+"?lastModified", "user", ""), http.StatusForbidden)
	}
	rec = w.do(http.MethodGet, api+"libs-local/dir?lastModified", "user", "")
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "newer.bin") {
		t.Fatalf("lastModified names an unreadable file: %s", rec.Body)
	}
	wantStatus(t, w.do(http.MethodGet, api+"libs-local/dir/a.txt?lastModified", "user", ""), http.StatusOK)
	wantStatus(
		t,
		w.do(http.MethodGet, api+"server-local?lastModified", "admin", ""),
		http.StatusNotFound,
	)
}

// storageGrant gives user actions on the paths of libs-local that include
// names.
func storageGrant(t *testing.T, w *itemWorld, name, user string, actions accessapi.Actions, include ...string) {
	t.Helper()
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: name, Resources: map[accessapi.ResourceType]accesstest.Resource{
			accessapi.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]accessapi.Actions{user: actions}},
				Targets: map[string]accesstest.Target{"libs-local": {Include: include}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAccStoragePermissionsForAManager: a caller with Manage and Read on the
// path reads who may reach it, with the administrator's body, as captured on
// JFrog 7.184.0. Every other right, Manage without Read [I], Manage on other
// paths and Manage below the folder asked for answer 403.
func TestAccStoragePermissionsForAManager(t *testing.T) {
	const (
		view    = "/artifactory/api/storage/libs-local/"
		content = accessapi.ActionRead | accessapi.ActionAnnotate | accessapi.ActionWrite | accessapi.ActionDelete
	)
	for _, c := range []struct {
		name     string
		actions  accessapi.Actions
		include  string
		target   string
		expected int
	}{
		{"manager", accessapi.ActionManage | accessapi.ActionRead, "**", "top.txt", http.StatusOK},
		{"manager of the folder", accessapi.ActionManage | accessapi.ActionRead, "dir/**", "dir", http.StatusOK},
		{"manager of the folder, its file", accessapi.ActionManage | accessapi.ActionRead, "dir/**", "dir/a.txt", http.StatusOK},
		{"every right but Manage", content, "**", "top.txt", http.StatusForbidden},
		{"Manage without Read", accessapi.ActionManage, "**", "top.txt", http.StatusForbidden},
		{"manager of another path", accessapi.ActionManage | accessapi.ActionRead, "dir/**", "top.txt", http.StatusForbidden},
		{"manager below the folder", accessapi.ActionManage | accessapi.ActionRead, "dir/sub/**", "dir", http.StatusForbidden},
		{"manager below the root", accessapi.ActionManage | accessapi.ActionRead, "dir/**", "", http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := storageWorld(t, false)
			storageGrant(t, w, "granted", "user", c.actions, c.include)
			got := w.do(http.MethodGet, view+c.target+"?permissions", "user", "")
			wantStatus(t, got, c.expected)
			if c.expected != http.StatusOK {
				return
			}
			want := w.do(http.MethodGet, view+c.target+"?permissions", "admin", "")
			if got.Body.String() != want.Body.String() {
				t.Fatalf("a manager got %s, an administrator %s", got.Body, want.Body)
			}
		})
	}
	w := storageWorld(t, false)
	wantStatus(t, w.do(http.MethodGet, view+"top.txt?permissions", "", ""), http.StatusUnauthorized)
}

func TestAccStoragePermissions(t *testing.T) {
	w := storageWorld(t, false)
	rec := w.do(
		http.MethodGet,
		"/artifactory/api/storage/libs-local/top.txt?permissions",
		"admin",
		"",
	)
	wantStatus(t, rec, http.StatusOK)
	p := decodeObject(t, rec.Body.String())["principals"].(map[string]any)
	if !reflect.DeepEqual(p["users"], map[string]any{"deployer": []any{"r", "w"}}) ||
		!reflect.DeepEqual(p["groups"], map[string]any{"readers": []any{"r"}}) {
		t.Fatalf("principals %v", p)
	}
	// The seeded Any Remote grants no one (#383), so a remote's cache shows
	// only Anything's readers.
	cachePerms := func() map[string]any {
		t.Helper()
		rec := w.do(http.MethodGet, "/artifactory/api/storage/up-cache?permissions", "admin", "")
		wantStatus(t, rec, http.StatusOK)
		return decodeObject(t, rec.Body.String())["principals"].(map[string]any)
	}
	if p := cachePerms(); !reflect.DeepEqual(p["users"], map[string]any{}) ||
		!reflect.DeepEqual(p["groups"], map[string]any{"readers": []any{"r"}}) {
		t.Fatalf("seeded principals on a remote %v", p)
	}
	// A grant through Any Remote shows on the cache of every remote.
	anyRemote, err := w.db.Permissions().Get(context.Background(), authn.AnyRemotePermission)
	if err != nil {
		t.Fatal(err)
	}
	r := anyRemote.Resources[accessapi.ResourceArtifact]
	r.Actions.Users = map[string]accessapi.Actions{"user": accessapi.ActionRead}
	anyRemote.Resources[accessapi.ResourceArtifact] = r
	if err := w.db.Permissions().Update(context.Background(), anyRemote); err != nil {
		t.Fatal(err)
	}
	if p := cachePerms(); !reflect.DeepEqual(p["users"], map[string]any{"user": []any{"r"}}) {
		t.Fatalf("Any Remote does not show on a remote: %v", p)
	}
	// A target spelled as the remote's cache is a target on the remote, as
	// the authorizer judges it.
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: "up-cache-deployers", Resources: map[accessapi.ResourceType]accesstest.Resource{
			accessapi.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]accessapi.Actions{"deployer": accessapi.ActionWrite}},
				Targets: map[string]accesstest.Target{"up-cache": {}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if p := cachePerms(); !reflect.DeepEqual(p["users"], map[string]any{"user": []any{"r"}, "deployer": []any{"w"}}) {
		t.Fatalf("a target on the remote's cache does not show: %v", p)
	}
	wantStatus(
		t,
		w.do(
			http.MethodGet,
			"/artifactory/api/storage/libs-local/top.txt?permissions",
			"reader",
			"",
		),
		http.StatusForbidden,
	)
}

func TestAccStoragePropertiesIgnoreRequestBody(t *testing.T) {
	w := storageWorld(t, false)
	for _, path := range []string{"libs-local", "libs-local/top.txt", "libs-local/dir/a.txt"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct{ method, query string }{
				{http.MethodPut, "properties=release=test"},
				{http.MethodDelete, "properties=release"},
			} {
				req := httptest.NewRequest(tc.method, "/artifactory/api/storage/"+path+"?"+tc.query+"&recursive=0", support.UnreadBody(t))
				req.SetBasicAuth("admin", "pw")
				rec := httptest.NewRecorder()
				w.h.ServeHTTP(rec, req)
				wantStatus(t, rec, http.StatusNoContent)
			}
		})
	}
}
