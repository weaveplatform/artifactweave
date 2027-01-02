package artifacts_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// projectSourceReaders grants what the cached-file tests read beside
// newProjectSourceWorldOn's own grants: bob and carol read and fill beta's
// package remotes, carol beta-npm alone and there not each package's version
// 2.0.0, and alice reads alpha's repositories and nothing of beta's. Who may
// not fill a remote is given none of its metadata, which is cached for each
// caller apart.
func projectSourceReaders(t *testing.T, st harness.Store) {
	t.Helper()
	for _, p := range []struct {
		name, user string
		actions    api.Actions
		targets    map[string]accesstest.Target
	}{
		{"beta-packages", "bob", api.ActionRead | api.ActionWrite, map[string]accesstest.Target{"beta-npm": {}, "beta-maven": {}}},
		{"beta-first-versions", "carol", api.ActionRead | api.ActionWrite, map[string]accesstest.Target{"beta-npm": {Exclude: []string{"*/-/*-2.0.0.tgz"}}}},
		{"alpha-readers", "alice", api.ActionRead, map[string]accesstest.Target{"alpha-generic": {}, "alpha-npm": {}, "alpha-maven": {}}},
	} {
		if err := st.Permissions().Create(t.Context(), accesstest.Permission{
			Name: p.name, Resources: map[api.ResourceType]accesstest.Resource{
				api.ResourceArtifact: {
					Actions: accesstest.Grants{Users: map[string]api.Actions{p.user: p.actions}}, Targets: p.targets,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// storedRead is one way to reach a file a project-scoped remote cached.
type storedRead struct {
	name, method, path, body string
	header                   map[string]string
	// status is the answer while shared; 0 is any success.
	status int
	// holds is what a body that discloses the file contains.
	holds string
	// lists marks an answer about many items, which leaves the file out
	// once the share is gone; every other answer is refused.
	lists bool
	// admin marks a read only an administrator has the rights for.
	admin bool
}

// cachedPackage is a file of one package type that alpha shares and beta's
// remote has cached, and the reads only its type has.
type cachedPackage struct {
	typ, folder, name string
	content           string
	// entry is the text of content's in.txt, for an archive.
	entry string
	own   func(c cachedPackage) []storedRead
}

func (c cachedPackage) producer() string { return "alpha-" + c.typ }
func (c cachedPackage) remote() string   { return "beta-" + c.typ }
func (c cachedPackage) virtual() string  { return "beta-virtual-" + c.typ }
func (c cachedPackage) path() string     { return c.folder + "/" + c.name }

// native is where c's client reads the repository key.
func (c cachedPackage) native(key string) string {
	if c.typ == "npm" {
		return "/artifactory/api/npm/" + key + "/"
	}
	return "/artifactory/" + key + "/"
}

// noted is c with other bytes, which hold note.
func (c cachedPackage) noted(t *testing.T, note string) cachedPackage {
	t.Helper()
	if c.typ == "npm" {
		name, version := c.npm()
		c.content = string(support.NPMTarballNoted(name, version, note))
		return c
	}
	c.entry, c.content = note, string(zipBytes(t, map[string]string{"in.txt": note}))
	return c
}

// old is a file of c's repository beside c: an earlier version, or for npm
// another package, whose folder c's own file is not in.
func (c cachedPackage) old(t *testing.T) cachedPackage {
	t.Helper()
	c.folder = strings.Replace(strings.Replace(c.folder, "1.0", "0.9", 1), "left", "right", 1)
	c.name = strings.Replace(strings.Replace(c.name, "1.0", "0.9", 1), "left", "right", 1)
	return c.noted(t, "entry of the old source alone")
}

// npm is the package and version of an npm c.
func (c cachedPackage) npm() (name, version string) {
	name, _, _ = strings.Cut(c.folder, "/")
	return name, strings.TrimSuffix(strings.TrimPrefix(c.name, name+"-"), ".tgz")
}

// cachedPackages are a generic archive, a Maven module and an npm package.
func cachedPackages(t *testing.T) []cachedPackage {
	t.Helper()
	const text = "shared entry"
	archive := string(zipBytes(t, map[string]string{"in.txt": text}))
	entry := func(c cachedPackage, key string) storedRead {
		return storedRead{name: "archive entry of " + key, path: "/artifactory/" + key + "/" + c.path() + "!/in.txt", holds: c.entry}
	}
	itemRoutes := func(c cachedPackage) []storedRead {
		file := "/artifactory/" + c.remote() + "/" + c.path()
		return []storedRead{
			entry(c, c.remote()), entry(c, c.remote()+"-cache"), entry(c, c.virtual()),
			{name: "remote's folder", path: "/artifactory/" + c.remote() + "/" + c.folder + "/", holds: c.name, lists: true},
			{name: "remote GET", path: file, status: 200, holds: c.content},
			{name: "remote HEAD", method: http.MethodHead, path: file, status: 200},
			{name: "remote range", path: file, header: map[string]string{"Range": "bytes=0-3"}},
			{name: "remote conditional", path: file, header: map[string]string{"If-None-Match": sha1Hex(c.content)}},
			{name: "remote checksum", path: file + ".sha1", status: 200, holds: sha1Hex(c.content)},
			{name: "virtual GET", path: "/artifactory/" + c.virtual() + "/" + c.path(), status: 200, holds: c.content},
		}
	}
	return []cachedPackage{
		{typ: "generic", folder: "org/acme/tool/1.0", name: "tool-1.0.zip", content: archive, entry: text, own: itemRoutes},
		{typ: "maven", folder: "org/acme/lib/1.0", name: "lib-1.0.jar", content: archive, entry: text, own: func(c cachedPackage) []storedRead {
			const search, module = "/artifactory/api/search/", "g=org.acme&a=lib&repos="
			return append([]storedRead{
				{name: "coordinate search", path: search + "gavc?" + module + c.remote(), holds: c.name, lists: true},
				{name: "coordinate search of the virtual", path: search + "gavc?specific=true&" + module + c.virtual(), holds: c.name, lists: true},
				{name: "version search", path: search + "versions?" + module + c.remote(), holds: `"1.0"`, lists: true},
				{name: "latest version search", path: search + "latestVersion?" + module + c.remote(), holds: "1.0", lists: true},
				{name: "module metadata", path: "/artifactory/" + c.remote() + "/org/acme/lib/maven-metadata.xml", holds: "<version>1.0</version>"},
				{name: "virtual's module metadata", path: "/artifactory/" + c.virtual() + "/org/acme/lib/maven-metadata.xml", holds: "<version>1.0</version>"},
			}, itemRoutes(c)...)
		}},
		{typ: "npm", folder: "left/-", name: "left-1.0.0.tgz", content: string(support.NPMTarballOf("left", "1.0.0")), own: func(c cachedPackage) []storedRead {
			remote, virtual := "/artifactory/api/npm/"+c.remote(), "/artifactory/api/npm/"+c.virtual()
			return []storedRead{
				{name: "packument", path: remote + "/left", status: 200, holds: c.name},
				{name: "version", path: remote + "/left/1.0.0", status: 200, holds: c.name},
				{name: "tarball GET", path: remote + "/" + c.path(), status: 200, holds: c.content},
				{name: "tarball HEAD", method: http.MethodHead, path: remote + "/" + c.path(), status: 200},
				{name: "virtual's packument", path: virtual + "/left", status: 200, holds: c.name},
				{name: "virtual's tarball", path: virtual + "/" + c.path(), status: 200, holds: c.content},
			}
		}},
	}
}

// reads are every route to c's cached file: stored's, and then c's own, which
// may fetch the file again and so come last.
func (c cachedPackage) reads() []storedRead { return append(c.stored(), c.own(c)...) }

// stored are the routes every type has that answer from the cache alone: the
// cache alias, the storage API, the searches, AQL and a copy out.
func (c cachedPackage) stored() []storedRead {
	alias := "/artifactory/" + c.remote() + "-cache/"
	file := alias + c.path()
	storage := "/artifactory/api/storage/" + c.remote() + "/"
	const search, aql = "/artifactory/api/search/", "/artifactory/api/search/aql"
	repos := "&repos=" + c.remote()
	sums := "checksum?sha256=" + sha256Hex(c.content)
	find := func(criteria string) string { return "items.find({" + criteria + "})" }
	return []storedRead{
		{name: "alias GET", path: file, status: 200, holds: c.content},
		{name: "alias HEAD", method: http.MethodHead, path: file, status: 200},
		{name: "alias range", path: file, header: map[string]string{"Range": "bytes=0-3"}, status: 206, holds: c.content[:4]},
		{name: "alias conditional", path: file, header: map[string]string{"If-None-Match": sha1Hex(c.content)}, status: 304},
		{name: "alias checksum", path: file + ".sha256", status: 200, holds: sha256Hex(c.content)},
		{name: "alias folder", path: alias + c.folder + "/", status: 200, holds: c.name, lists: true},

		{name: "storage info", path: storage + c.path(), status: 200, holds: c.name},
		{name: "storage folder", path: storage + c.folder, status: 200, holds: c.name},
		{name: "storage list", path: storage + c.folder + "?list&deep=1", status: 200, holds: c.name},
		{name: "storage properties", path: storage + c.path() + "?properties", status: 200, holds: "held"},
		{name: "storage statistics", path: storage + c.path() + "?stats", status: 200, holds: "downloadCount"},
		{name: "storage last modified", path: storage + c.path() + "?lastModified", status: 200, holds: c.name},
		// The answer names the newest item, which may be the folder itself.
		{name: "storage last modified of the folder", path: storage + c.folder + "?lastModified", status: 200, holds: `"lastModified"`},
		{name: "virtual's storage info", path: "/artifactory/api/storage/" + c.virtual() + "/" + c.path(), status: 200, holds: c.name},
		{name: "virtual's storage list", path: "/artifactory/api/storage/" + c.virtual() + "/" + c.folder + "?list", status: 200, holds: c.name},

		{name: "name search", path: search + "artifact?name=" + c.name + repos, status: 200, holds: c.name, lists: true},
		{name: "property search", path: search + "prop?held=yes" + repos, status: 200, holds: c.name, lists: true},
		{name: "checksum search", path: search + sums + repos, status: 200, holds: c.name, lists: true},
		{name: "checksum search of the virtual", path: search + sums + "&repos=" + c.virtual(), status: 200, holds: c.name, lists: true},
		{name: "checksum search of everything", path: search + sums, status: 200, holds: c.remote() + "-cache", lists: true},
		{name: "dates search", path: search + "dates?dateFields=created&from=0" + repos, status: 200, holds: c.name, lists: true},
		{name: "creation search", path: search + "creation?from=0" + repos, status: 200, holds: c.name, lists: true},
		{name: "usage search", path: search + "usage?notUsedSince=4102444800000" + repos, status: 200, holds: c.name, lists: true},
		{name: "pattern search", path: search + "pattern?pattern=" + c.remote() + ":" + c.folder + "/*", status: 200, holds: c.name, lists: true},

		{name: "AQL by repository", method: http.MethodPost, path: aql, body: find(`"repo":"` + c.remote() + `"`), status: 200, holds: c.name, lists: true},
		{name: "AQL by cache", method: http.MethodPost, path: aql, body: find(`"repo":"` + c.remote() + `-cache"`), status: 200, holds: c.name, lists: true},
		{name: "AQL by name", method: http.MethodPost, path: aql, body: find(`"name":"` + c.name + `"`), status: 200, holds: c.remote() + "-cache", lists: true},
		{
			name: "AQL delete", method: http.MethodPost, path: aql, admin: true, status: 200, holds: c.name, lists: true,
			body: `items.delete({"repo":"` + c.remote() + `"}).dryRun("true")`,
		},
		{
			name: "AQL property update", method: http.MethodPost, path: aql, admin: true, status: 200, holds: c.name, lists: true,
			body: `properties.update({"item.repo":"` + c.remote() + `"}).keys("held").newValue("yes").dryRun("true")`,
		},
		{name: "copy out", method: http.MethodPost, path: "/artifactory/api/copy/" + c.remote() + "-cache/" + c.path() + "?to=/copies/" + c.path(), admin: true, status: 200},
		{
			name:   "copy out by the remote's key",
			method: http.MethodPost,
			path:   "/artifactory/api/copy/" + c.remote() + "/" + c.path() + "?to=/copies/" + c.path(),
			admin:  true,
			status: 200,
		},
	}
}

// publish makes c's repositories, connected, with c's file in alpha's and
// cached in beta's.
func (w *projectSourceWorld) publish(c cachedPackage) {
	w.t.Helper()
	w.want("PUT", "/artifactory/api/repositories/"+c.producer(), "admin",
		`{"rclass":"local","packageType":"`+c.typ+`","projectKey":"alpha"}`, 200)
	w.put(c)
	w.share(c.producer(), "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/"+c.remote(), "admin", `{"rclass":"remote","packageType":"`+c.typ+
		`","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"`+c.producer()+`"}`, 200)
	w.want("PUT", "/artifactory/api/repositories/"+c.virtual(), "admin",
		`{"rclass":"virtual","packageType":"`+c.typ+`","projectKey":"beta","repositories":["`+c.remote()+`"]}`, 200)
	if body := w.want("GET", c.native(c.remote())+c.path(), "bob", "", 200); body != c.content {
		w.t.Fatalf("%s: the first read gave other bytes", c.typ)
	}
}

func (w *projectSourceWorld) read(s storedRead, user string) *httptest.ResponseRecorder {
	w.t.Helper()
	headers := support.Basic(user, "pw")
	for k, v := range s.header {
		headers[k] = v
	}
	method := s.method
	if method == "" {
		method = http.MethodGet
	}
	return support.Do(w.t, w.h.h, method, s.path, headers, s.body)
}

// eachRead runs check for each of reads and each user who may ask.
func (w *projectSourceWorld) eachRead(when string, c cachedPackage, reads []storedRead, check func(s storedRead, rec *httptest.ResponseRecorder) string) {
	w.t.Helper()
	for _, s := range reads {
		for _, user := range []string{"bob", "admin"} {
			if s.admin && user != "admin" {
				continue
			}
			rec := w.read(s, user)
			if problem := check(s, rec); problem != "" {
				w.t.Errorf("%s, %s, %s as %s: %s: %d %.300q", when, c.typ, s.name, user, problem, rec.Code, rec.Body)
			}
		}
	}
}

// served checks that every route to c's file answers it.
func (w *projectSourceWorld) served(when string, c cachedPackage) {
	w.t.Helper()
	// Put back each time: a read that fetched the file again may have
	// replaced the cached item and its properties with it.
	w.want("PUT", "/artifactory/api/storage/"+c.remote()+"-cache/"+c.path()+"?properties=held=yes", "admin", "", 204)
	w.eachRead(when, c, c.reads(), func(s storedRead, rec *httptest.ResponseRecorder) string {
		switch {
		case s.status == 0 && rec.Code >= http.StatusBadRequest, s.status != 0 && rec.Code != s.status:
			return fmt.Sprintf("want status %d", s.status)
		case !strings.Contains(rec.Body.String(), s.holds):
			return "the file is not in the answer"
		}
		return ""
	})
}

// withheld checks that no route to c's file answers it, or anything about
// it: a list leaves it out or is refused, any other read is refused.
func (w *projectSourceWorld) withheld(when string, c cachedPackage) {
	w.t.Helper()
	w.refused(when, c, c.reads(), false)
}

// absent checks the routes that answer from the cache as withheld does, of a
// file the cache may no longer hold: a copy of nothing is a bad request.
func (w *projectSourceWorld) absent(when string, c cachedPackage) {
	w.t.Helper()
	w.refused(when, c, c.stored(), true)
}

func (w *projectSourceWorld) refused(when string, c cachedPackage, reads []storedRead, gone bool) {
	w.t.Helper()
	w.eachRead(when, c, reads, func(s storedRead, rec *httptest.ResponseRecorder) string {
		refused := rec.Code == http.StatusForbidden || rec.Code == http.StatusNotFound ||
			gone && rec.Code == http.StatusBadRequest && strings.HasPrefix(s.path, "/artifactory/api/copy/")
		switch {
		case !refused && (!s.lists || rec.Code != http.StatusOK):
			return "not refused"
		case !refused && strings.Contains(rec.Body.String(), s.holds):
			return "the list holds the file"
		case rec.Header().Get("X-Checksum-Sha256") != "" || rec.Header().Get("X-Checksum-Sha1") != "":
			return "the refusal names the file's checksum"
		case strings.Contains(rec.Body.String(), c.content):
			return "the refusal holds the file's bytes"
		}
		return ""
	})
}

// TestAccProjectScopedRemoteWithholdsItsCacheOnceRevoked holds #487's row
// "Unshare after cache fill" for a generic, a Maven and an npm remote over
// SQLite and PostgreSQL. Every route to a cached file, an administrator's
// too, gives it while the share holds, refuses it or leaves it out once the
// share is gone, and gives it again once shared again. The owner reads its
// own repository throughout, and what reads nothing still works: editing
// the remote and deleting what it cached.
func TestAccProjectScopedRemoteWithholdsItsCacheOnceRevoked(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			w := newProjectSourceWorldOn(t, backend)
			w.want("PUT", "/artifactory/api/repositories/copies", "admin", `{"rclass":"local","packageType":"generic"}`, 200)
			packages := cachedPackages(t)
			for _, c := range packages {
				w.publish(c)
				w.served("while shared", c)
			}
			for _, c := range packages {
				// A move out of a cache is refused whatever the share; the
				// answer before names the rule, the one after nothing.
				move := "/artifactory/api/move/" + c.remote() + "-cache/" + c.path() + "?to=/copies/moved/" + c.path()
				w.want("POST", move, "admin", "", 400)
				w.want("DELETE", "/artifactory/copies/"+c.path(), "admin", "", 204)
				w.unshare(c.producer())
				w.withheld("after the unshare", c)
				w.want("POST", move, "admin", "", 403)
				w.want("GET", "/artifactory/copies/"+c.path(), "admin", "", 404)
				if body := w.want("GET", "/artifactory/"+c.producer()+"/"+c.path(), "alice", "", 200); body != c.content {
					t.Errorf("%s: alpha's own read gives other bytes", c.typ)
				}
				w.want("POST", "/artifactory/api/repositories/"+c.remote(), "admin", `{"description":"being repaired"}`, 200)
			}
			for _, c := range packages {
				w.share(c.producer(), "READ_ONLY_PROXIED")
				w.served("once shared again", c)
				w.unshare(c.producer())
				w.want("DELETE", "/artifactory/"+c.remote()+"-cache/"+c.path(), "admin", "", 204)
				w.share(c.producer(), "READ_ONLY_PROXIED")
				w.want("GET", "/artifactory/"+c.remote()+"-cache/"+c.path(), "admin", "", 404)
			}
		})
	}
}

// TestAccProjectScopedRemoteWithholdsItsCacheWhenTheSourceChanges: the
// share is as gone when the shared repository is shared directly, moves to
// the reading project or is deleted, and no setting of the remote that
// serves a cached file without its source, offline or stale, gives it back.
func TestAccProjectScopedRemoteWithholdsItsCacheWhenTheSourceChanges(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/copies", "admin", `{"rclass":"local","packageType":"generic"}`, 200)
	c := cachedPackages(t)[0]
	w.publish(c)
	w.served("while shared", c)
	remote := "/artifactory/api/repositories/" + c.remote()

	w.unshare(c.producer())
	w.want("POST", remote, "admin", `{"offline":true}`, 200)
	w.withheld("offline", c)
	w.want("POST", remote, "admin", `{"offline":false}`, 200)
	// The API refuses a period under 30 seconds, so the copy expires through
	// the store.
	expiring, err := w.store.Repos().Get(t.Context(), c.remote())
	if err != nil {
		t.Fatal(err)
	}
	expiring.RetrievalCachePeriodSecs = new(0)
	if err = w.store.Repos().Update(t.Context(), expiring); err != nil {
		t.Fatal(err)
	}
	w.withheld("expired", c)
	w.want("POST", remote, "admin", `{"retrievalCachePeriodSecs":7200}`, 200)

	w.share(c.producer(), "READ_ONLY")
	w.withheld("shared directly", c)
	w.unshare(c.producer())
	w.share(c.producer(), "READ_ONLY_PROXIED")
	w.served("shared in a proxied mode again", c)

	attach := "/access/api/v1/projects/_/attach/repositories/" + c.producer() + "/"
	w.want("PUT", attach+"beta?force=true", "admin", "", 204)
	w.withheld("owned by the reading project", c)
	w.unshare(c.producer())
	w.want("PUT", attach+"alpha?force=true", "admin", "", 204)
	w.share(c.producer(), "READ_ONLY_PROXIED")
	w.served("owned by alpha again", c)

	w.want("DELETE", "/artifactory/api/repositories/"+c.producer(), "admin", "", 200)
	w.withheld("the shared repository deleted", c)
	// How an administrator empties a remote's cache by hand.
	w.want("DELETE", "/artifactory/"+c.remote()+"-cache/", "admin", "", 204)
	w.absent("the cache emptied", c)
}

// TestAccProjectScopedRemoteOutlivesItsProject: the reading project deleted
// and created again is another project. Its share went with it, so nothing
// its remote cached is read, from the time the remote is detached for the
// deletion until after it is attached to the new project, and once that
// project is given a share of its own the remote's read fetches what the
// shared repository holds now.
func TestAccProjectScopedRemoteOutlivesItsProject(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/copies", "admin", `{"rclass":"local","packageType":"generic"}`, 200)
	c := cachedPackages(t)[0]
	w.publish(c)
	w.served("while shared", c)

	w.detach(c.remote(), c.virtual())
	w.withheld("the remote detached from the reading project", c)
	w.want("DELETE", "/access/api/v1/projects/beta", "admin", "", 204)
	w.withheld("the reading project deleted", c)
	// As in testProjectScopedRemoteRevoked, the new project needs the key
	// of the build-info repository the old one left behind.
	w.want("DELETE", "/artifactory/api/repositories/beta-build-info", "admin", "", 200)
	w.want("POST", "/access/api/v1/projects", "admin", `{"project_key":"beta","display_name":"Another beta"}`, 201)
	w.want("PUT", "/access/api/v1/projects/_/attach/repositories/"+c.remote()+"/beta", "admin", "", 204)
	w.withheld("attached to the new project", c)

	w.want("PUT", "/artifactory/"+c.producer()+"/"+c.path(), "admin", "bytes for the new project", 201)
	w.share(c.producer(), "READ_ONLY_PROXIED")
	for _, key := range []string{c.remote(), c.remote() + "-cache"} {
		if body := w.want("GET", "/artifactory/"+key+"/"+c.path(), "bob", "", 200); body != "bytes for the new project" {
			t.Errorf("%s gives the new project what the old one cached", key)
		}
	}
}

// put stores c's file in alpha's repository, a Maven one with its module
// and an npm one as its client publishes it.
func (w *projectSourceWorld) put(c cachedPackage) {
	w.t.Helper()
	if c.typ == "npm" {
		name, version := c.npm()
		w.want("PUT", c.native(c.producer())+name, "admin", support.NPMPublishBodyOf(name, version, []byte(c.content)), 201)
		return
	}
	if c.typ == "maven" {
		version := c.folder[strings.LastIndex(c.folder, "/")+1:]
		w.want("PUT", "/artifactory/"+c.producer()+"/"+c.folder+"/lib-"+version+".pom", "admin",
			"<project><modelVersion>4.0.0</modelVersion><groupId>org.acme</groupId><artifactId>lib</artifactId><version>"+version+"</version></project>", 201)
	}
	w.want("PUT", "/artifactory/"+c.producer()+"/"+c.path(), "admin", c.content, 201)
}

// anotherProject detaches repos from the project key, deletes it and creates it
// again with them. No route gives c's cached file once they are detached, nor
// once the project is gone.
func (w *projectSourceWorld) anotherProject(c cachedPackage, key string, repos ...string) {
	w.t.Helper()
	w.detach(repos...)
	w.absent("detached from "+key, c)
	w.want("DELETE", "/access/api/v1/projects/"+key, "admin", "", 204)
	w.absent(key+" deleted", c)
	// As in testProjectScopedRemoteRevoked, the new project needs the key of
	// the build-info repository the old one left behind.
	w.want("DELETE", "/artifactory/api/repositories/"+key+"-build-info", "admin", "", 200)
	w.want("POST", "/access/api/v1/projects", "admin", `{"project_key":"`+key+`","display_name":"Another `+key+`"}`, 201)
	for _, repo := range repos {
		w.want("PUT", "/access/api/v1/projects/_/attach/repositories/"+repo+"/"+key, "admin", "", 204)
	}
}

// drop deletes gone from alpha's repository, and c where its type refuses to
// store other bytes over a version.
func (w *projectSourceWorld) drop(c, gone cachedPackage) {
	w.t.Helper()
	w.want("DELETE", "/artifactory/"+c.producer()+"/"+gone.folder, "admin", "", 204)
	if c.typ == "npm" {
		w.want("DELETE", "/artifactory/"+c.producer()+"/"+c.folder, "admin", "", 204)
	}
}

// TestAccProjectScopedRemoteForgetsARecreatedSource holds #487's row
// "Source/consumer/project mutation" for the cache, for a generic, a Maven
// and an npm remote over SQLite and PostgreSQL. The shared repository, its project or the
// reading project is deleted, created again under the same key and shared
// again. No route gives a file cached before that, whoever asks and before
// anything is fetched anew. The first read through the remote then gets the
// new source's file, every route gives that one, and a file only the old
// source had is found nowhere. An npm virtual repository's packument, which
// the server keeps merged for hours, is the new source's too.
func TestAccProjectScopedRemoteForgetsARecreatedSource(t *testing.T) {
	changes := map[string]func(w *projectSourceWorld, c, gone cachedPackage){
		"repository": func(w *projectSourceWorld, c, _ cachedPackage) {
			w.want("DELETE", "/artifactory/api/repositories/"+c.producer(), "admin", "", 200)
			w.want("PUT", "/artifactory/api/repositories/"+c.producer(), "admin",
				`{"rclass":"local","packageType":"`+c.typ+`","projectKey":"alpha"}`, 200)
		},
		"owning project": func(w *projectSourceWorld, c, gone cachedPackage) {
			// The shares stay with the repository, as a detach leaves them
			// (testProjectScopedRemoteRevoked reads through such a one).
			w.anotherProject(c, "alpha", c.producer())
			w.unshare(c.producer())
			w.drop(c, gone)
		},
		"reading project": func(w *projectSourceWorld, c, gone cachedPackage) {
			w.anotherProject(c, "beta", c.remote(), c.virtual())
			w.drop(c, gone)
		},
	}
	for _, backend := range []string{"sqlite", "postgres"} {
		for name, change := range changes {
			for _, c := range cachedPackages(t) {
				t.Run(backend+"/"+name+"/"+c.typ, func(t *testing.T) {
					w := newProjectSourceWorldOn(t, backend)
					w.want("PUT", "/artifactory/api/repositories/copies", "admin", `{"rclass":"local","packageType":"generic"}`, 200)
					w.publish(c)
					gone := c.old(t)
					w.put(gone)
					own := c.native(c.remote())
					w.want("GET", own+gone.path(), "bob", "", 200)
					w.served("while shared", c)

					change(w, c, gone)
					renewed := c.noted(t, "entry of the new source")
					w.put(renewed)
					w.absent("before the new share", c)
					w.share(c.producer(), "READ_ONLY_PROXIED")
					w.absent("shared again", c)
					w.absent("shared again", gone)

					if body := w.want("GET", own+c.path(), "bob", "", 200); body != renewed.content {
						t.Error("the remote's first read does not give the new source's file")
					}
					w.served("once fetched again", renewed)
					w.absent("once fetched again", gone)
					for _, key := range []string{c.remote(), c.virtual()} {
						w.want("GET", c.native(key)+gone.path(), "bob", "", 404)
						if c.typ != "npm" {
							continue
						}
						for _, user := range []string{"bob", "admin"} {
							document := w.want("GET", c.native(key)+"left", user, "", 200)
							if !strings.Contains(document, sha1Hex(renewed.content)) || strings.Contains(document, sha1Hex(c.content)) {
								t.Errorf("%s gives %s the old source's packument: %s", key, user, document)
							}
						}
					}
					old := w.want("GET", "/artifactory/api/search/checksum?sha256="+sha256Hex(c.content)+"&repos="+c.remote(), "admin", "", 200)
					if strings.Contains(old, c.name) {
						t.Errorf("a search finds the old content: %s", old)
					}

					// The new source's share taken away and given back keeps
					// the new file, without another fetch.
					w.unshare(c.producer())
					w.withheld("after the unshare", renewed)
					w.share(c.producer(), "READ_ONLY_PROXIED")
					w.served("once shared again", renewed)
				})
			}
		}
	}
}

// TestAccProjectScopedRemoteForgetsARecreatedSourcesDocuments: a remote that
// has cached an upstream document and no file, over SQLite and PostgreSQL.
// Once the shared repository is another, neither the cache alias nor the
// remote's own route, offline too, gives the old one's document.
func TestAccProjectScopedRemoteForgetsARecreatedSourcesDocuments(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		for _, offline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/offline %v", backend, offline), func(t *testing.T) {
				w := newProjectSourceWorldOn(t, backend)
				c := cachedPackages(t)[1]
				producer := `{"rclass":"local","packageType":"maven","projectKey":"alpha"}`
				w.want("PUT", "/artifactory/api/repositories/"+c.producer(), "admin", producer, 200)
				w.put(c)
				w.share(c.producer(), "READ_ONLY_PROXIED")
				w.want("PUT", "/artifactory/api/repositories/"+c.remote(), "admin",
					`{"rclass":"remote","packageType":"maven","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"`+c.producer()+`"}`, 200)
				const document, before, after = "/org/acme/lib/maven-metadata.xml", "<version>1.0</version>", "<version>2.0</version>"
				own, alias := "/artifactory/"+c.remote()+document, "/artifactory/"+c.remote()+"-cache"+document
				for _, path := range []string{own, alias} {
					if body := w.want("GET", path, "bob", "", 200); !strings.Contains(body, before) {
						t.Fatalf("%s lacks the version: %s", path, body)
					}
				}
				if found := w.want("GET", "/artifactory/api/search/artifact?name=*&repos="+c.remote(), "admin", "", 200); strings.Contains(found, "maven-metadata.xml") {
					t.Fatalf("the document is an item: %s", found)
				}

				w.want("DELETE", "/artifactory/api/repositories/"+c.producer(), "admin", "", 200)
				w.want("PUT", "/artifactory/api/repositories/"+c.producer(), "admin", producer, 200)
				next := c
				next.folder, next.name = "org/acme/lib/2.0", "lib-2.0.jar"
				w.put(next)
				w.share(c.producer(), "READ_ONLY_PROXIED")
				paths := []string{alias}
				if offline {
					w.want("POST", "/artifactory/api/repositories/"+c.remote(), "admin", `{"offline":true}`, 200)
					paths = []string{own, alias}
				}
				for _, path := range paths {
					for _, user := range []string{"bob", "admin"} {
						if code, body := w.h.serve("GET", path, user, ""); code != 403 && code != 404 || strings.Contains(body, before) {
							t.Errorf("%s as %s: %d %s", path, user, code, body)
						}
					}
				}
				if offline {
					w.want("POST", "/artifactory/api/repositories/"+c.remote(), "admin", `{"offline":false}`, 200)
				}
				for _, path := range []string{own, alias} {
					if body := w.want("GET", path, "bob", "", 200); !strings.Contains(body, after) || strings.Contains(body, before) {
						t.Errorf("%s is not the new source's: %s", path, body)
					}
				}
			})
		}
	}
}

// TestAccProjectScopedRemoteForgetsItsSourceWhenGivenAURL: a remote that is
// given a URL after the share is gone does not open what it read through it,
// whether its cache's source was recorded or, as in a cache filled before it
// was, not.
func TestAccProjectScopedRemoteForgetsItsSourceWhenGivenAURL(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("recorded %v", recorded), func(t *testing.T) {
			w := newProjectSourceWorld(t)
			w.want("PUT", "/artifactory/api/repositories/copies", "admin", `{"rclass":"local","packageType":"generic"}`, 200)
			c := cachedPackages(t)[0]
			w.publish(c)
			w.served("while shared", c)
			w.unshare(c.producer())
			if !recorded {
				cache := w.store.RemoteCache()
				state, err := cache.State(t.Context(), c.remote())
				if err != nil || state.CacheOrigin == "" {
					t.Fatalf("the cache's source: %q %v", state.CacheOrigin, err)
				}
				state.CacheOrigin = ""
				if err := cache.PutState(t.Context(), c.remote(), state); err != nil {
					t.Fatal(err)
				}
			}
			w.want("POST", "/artifactory/api/repositories/"+c.remote(), "admin",
				`{"projectScopedReadUpstream":false,"url":"`+w.upstream.URL+`"}`, 200)
			w.absent("given a URL", c)
			// The upstream has no such file, and the remote's cache neither.
			w.want("GET", c.native(c.remote())+c.path(), "bob", "", 404)
		})
	}
}

// TestAccProjectScopedRemoteFiltersMetadataForEachCaller holds #487's row
// "Credentials and representation" over HTTP: bob may read both versions of
// each package through beta-npm and carol only the first, and neither is
// given the document the other's read filled, whoever reads first.
func TestAccProjectScopedRemoteFiltersMetadataForEachCaller(t *testing.T) {
	w := newProjectSourceWorld(t)
	w.want("PUT", "/artifactory/api/repositories/alpha-npm", "admin", `{"rclass":"local","packageType":"npm","projectKey":"alpha"}`, 200)
	for _, name := range []string{"left", "right"} {
		for _, version := range []string{"1.0.0", "2.0.0"} {
			w.want("PUT", "/artifactory/api/npm/alpha-npm/"+name, "admin", support.NPMPublishBody(name, version), 201)
		}
	}
	w.share("alpha-npm", "READ_ONLY_PROXIED")
	w.want("PUT", "/artifactory/api/repositories/beta-npm", "admin",
		`{"rclass":"remote","packageType":"npm","projectKey":"beta","projectScopedReadUpstream":true,"upstreamRepoKey":"alpha-npm"}`, 200)

	const npm = "/artifactory/api/npm/beta-npm/"
	for _, tc := range []struct {
		name  string
		users []string
	}{
		{"left", []string{"bob", "carol", "bob"}},
		{"right", []string{"carol", "bob", "carol"}},
	} {
		for n, user := range tc.users {
			body := w.want("GET", npm+tc.name, user, "", 200)
			if !strings.Contains(body, tc.name+"-1.0.0.tgz") {
				t.Errorf("%s, read %d as %s lacks 1.0.0: %s", tc.name, n, user, body)
			}
			if got := strings.Contains(body, "2.0.0"); got != (user == "bob") {
				t.Errorf("%s, read %d as %s names 2.0.0: %v: %s", tc.name, n, user, got, body)
			}
		}
		second := tc.name + "/-/" + tc.name + "-2.0.0.tgz"
		w.want("GET", npm+second, "bob", "", 200)
		w.want("GET", npm+second, "carol", "", 403)
		w.want("GET", "/artifactory/beta-npm-cache/"+second, "carol", "", 403)
		if code, _ := w.h.serve("GET", npm+tc.name+"/2.0.0", "carol", ""); code != 404 {
			t.Errorf("%s: carol asks for the version 2.0.0: %d", tc.name, code)
		}
	}
}
