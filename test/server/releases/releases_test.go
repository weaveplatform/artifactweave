package releases_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	// bundles is the create route, and the prefix of every other one.
	bundles = "/lifecycle/api/v2/release_bundle"
	// storing is the global storing repository.
	storing = "release-bundles-v2"
	// instanceID is the statement's serviceId in this world.
	instanceID = "jfrt@test-world"
	// platformURL is the configured base URL, which a promotion's evidence
	// names.
	platformURL = "https://platform.example.com"
)

// world is the production router over one store and a blob store, with a
// releases module built over the same store as the server builds it, a work
// queue the test runs by hand, and users whose permissions differ:
//
//   - admin, the seeded administrator;
//   - releaser, who may create and read every bundle of the global storing
//     repository and read all of libs-local, other-local and fed-local;
//   - partial, who may create bundles and read only open/** of libs-local;
//   - reader, who may read libs-local and holds nothing on release bundles.
type world struct {
	t         *testing.T
	store     harness.Store
	rel       releases.Store
	h         http.Handler
	blobs     blob.Store
	queue     *work.Queue
	auth      *authn.Authenticator
	access    accessapi.API
	artifacts artifactsapi.API
	// art is the artifacts module behind artifacts, for a test that runs
	// the derived work of a format.
	art    *artifacts.Module
	module *releases.Module
	// clock is the time the module deletes and purges at. It stands still
	// unless a test moves it, so a deletion's time is the test's.
	clock time.Time
}

func (w *world) now() time.Time { return w.clock }

// worldDeps is the releases module's dependencies in this world: the ports
// the release bundle v2 operations use, over the world's store. The tickets
// that serve more operations add their fields here.
func worldDeps(w *world) releases.Deps {
	return releases.Deps{
		Store: w.rel, Access: w.access,
		BundleItems: w.artifacts.BundleItems, BundleSources: w.artifacts.BundleSources,
		BundleRepositories: w.artifacts.ReleaseBundleRepositories,
		Repositories:       w.artifacts.Repositories,
		StoragePolicies:    w.artifacts.StoragePolicies,
		Work:               w.queue, InstanceID: instanceID,
		BaseURL: func(context.Context) string { return platformURL },
		Now:     w.now,
	}
}

// newWorld builds the world. tune changes the module's dependencies before
// the module is built, for a store or a port that fails on demand.
func newWorld(t *testing.T, st harness.Store, tune ...func(*releases.Deps)) *world {
	t.Helper()
	ctx := t.Context()
	support.Seed(t, st)
	auth, err := authn.NewAuthenticator(st.Users(), st.Settings(), authn.Options{Hash: support.TestHash})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"releaser", "partial", "reader"} {
		if err := st.Users().Create(ctx, accesstest.User{Name: name, PasswordHash: support.CheapHash}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []repo.Config{
		{Key: "libs-local", Class: repo.Local, PackageType: repo.Generic},
		{Key: "other-local", Class: repo.Local, PackageType: repo.Generic},
		{Key: "fed-local", Class: repo.Federated, PackageType: repo.Generic},
		{Key: "up", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.invalid/"},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, store: st, blobs: blobs, auth: auth, clock: time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)}
	var ok bool
	if w.rel, ok = st.(releases.Store); !ok {
		t.Fatal("the composite store is not the releases module's")
	}
	queued, ok := st.(work.Store)
	if !ok {
		t.Fatal("the composite store is not the work queue's")
	}
	if w.queue, err = work.New(queued, work.Options{}); err != nil {
		t.Fatal(err)
	}
	artStore, ok := st.(artifacts.Store)
	if !ok {
		t.Fatal("the composite store is not the artifacts module's")
	}
	w.access = accesstest.Over(t, st, accesstest.WithProjectRepositories(support.ProjectRepositories(st))).API()
	art, err := artifacts.New(artifacts.Deps{
		Store: artStore, Blobs: blobs, Access: w.access, Work: w.queue, Settings: config.Default().Artifacts(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(art.Close)
	w.art, w.artifacts = art, art.API()
	deps := worldDeps(w)
	for _, f := range tune {
		f(&deps)
	}
	module, err := releases.New(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := module.RegisterWork(w.queue); err != nil {
		t.Fatal(err)
	}
	w.module = module
	// As the server does once both modules exist: the artifacts module's
	// own item services ask which files a promotion holds, and the
	// router's ask through Releases.
	if p := module.Protector(); p != nil {
		art.RegisterProtector(p)
	}
	w.h = harness.Router(harness.Config{Store: st, Blobs: blobs, Auth: auth, Releases: module})

	const all = "**"
	create := accessapi.ActionRead | accessapi.ActionWrite
	w.grant("releaser-bundles", accessapi.ResourceReleaseBundle, storing, all, "releaser", create)
	for _, key := range []string{"libs-local", "other-local", "fed-local"} {
		w.grant("releaser-reads-"+key, accessapi.ResourceArtifact, key, all, "releaser", accessapi.ActionRead)
	}
	w.grant("partial-bundles", accessapi.ResourceReleaseBundle, storing, all, "partial", create)
	w.grant("partial-reads", accessapi.ResourceArtifact, "libs-local", "open/**", "partial", accessapi.ActionRead)
	w.grant("reader-reads", accessapi.ResourceArtifact, "libs-local", all, "reader", accessapi.ActionRead)
	return w
}

// grant stores a permission that gives user actions on what include
// matches in target.
func (w *world) grant(name string, rt accessapi.ResourceType, target, include, user string, actions accessapi.Actions) {
	w.t.Helper()
	if err := w.store.Permissions().Create(w.t.Context(), accesstest.Permission{
		Name: name, Resources: map[accessapi.ResourceType]accesstest.Resource{rt: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{user: actions}},
			Targets: map[string]accesstest.Target{target: {Include: []string{include}}},
		}},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// send serves one request as user with the password "pw"; an empty user
// sends no credentials. A body that is a JSON object is sent as JSON.
func (w *world) send(method, path, user, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	h := map[string]string{}
	if user != "" {
		h = support.Basic(user, "pw")
	}
	if strings.HasPrefix(body, "{") {
		h["Content-Type"] = "application/json"
	}
	for i := 0; i+1 < len(headers); i += 2 {
		h[headers[i]] = headers[i+1]
	}
	return support.Do(w.t, w.h, method, path, h, body)
}

// must fails the test unless rec has status.
func (w *world) must(rec *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
	}
	return rec
}

// put deploys content at "<repository>/<path>" as the administrator.
func (w *world) put(p, content string) {
	w.t.Helper()
	w.must(w.send(http.MethodPut, "/artifactory/"+p, "admin", content), http.StatusCreated)
}

// remove deletes "<repository>/<path>" as the administrator.
func (w *world) remove(p string) {
	w.t.Helper()
	w.must(w.send(http.MethodDelete, "/artifactory/"+p, "admin", ""), http.StatusNoContent)
}

// create posts a create as user. query is the query string without "?".
func (w *world) create(user, query, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := bundles
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodPost, path, user, body, headers...)
}

// status reads the status of a version as user.
func (w *world) status(user, name, version, query string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := bundles + "/statuses/" + name + "/" + version
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodGet, path, user, "")
}

// drain runs the snapshot work that is due, to its end.
func (w *world) drain() {
	w.t.Helper()
	for range 100 {
		n, err := w.queue.RunDue(w.t.Context(), bundlev2.SnapshotKind)
		if err != nil {
			w.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	w.t.Fatal("the snapshot work did not end")
}

// versions is every version recorded for the global storing repository and
// for the project alpha's, whether or not the repository exists, as
// "<repository>/<name>/<version> <status>", in order.
func (w *world) versions() []string {
	w.t.Helper()
	out := []string{}
	for _, repository := range []string{storing, "alpha-" + storing} {
		list, _, err := w.rel.Versions().List(w.t.Context(), port.VersionQuery{
			Repository: repository, Window: port.Window{Limit: 1000},
		})
		if err != nil {
			w.t.Fatal(err)
		}
		for _, v := range list {
			out = append(out, v.Key.String()+" "+string(v.Status))
		}
	}
	slices.Sort(out)
	return out
}

// repositories is the key of every repository, in order.
func (w *world) repositories() []string {
	w.t.Helper()
	list, err := w.store.Repos().List(w.t.Context(), support.RepoFilter{})
	if err != nil {
		w.t.Fatal(err)
	}
	keys := make([]string, 0, len(list))
	for _, c := range list {
		keys = append(keys, c.Key)
	}
	slices.Sort(keys)
	return keys
}

// storingRepositories is the key of every release bundle v2 storing
// repository that exists.
func (w *world) storingRepositories() []string {
	w.t.Helper()
	return slices.DeleteFunc(w.repositories(), func(key string) bool { return !repo.IsStoringRepositoryKey(key) })
}

// tree lists what a repository holds: each file as "path sha256", in order.
func (w *world) tree(repoKey string) []string {
	w.t.Helper()
	out := []string{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.store.Items().Descendants(w.t.Context(), repoKey, false, "", page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, it := range batch {
			if !it.Folder {
				out = append(out, it.FullPath()+" "+it.Actual.SHA256)
			}
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// keyPairs is the name of every stored key pair.
func (w *world) keyPairs() []string {
	w.t.Helper()
	rec := w.must(w.send(http.MethodGet, "/artifactory/api/security/keypair", "admin", ""), http.StatusOK)
	var listed []struct {
		PairName string `json:"pairName"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		w.t.Fatalf("decode %s: %v", rec.Body, err)
	}
	names := make([]string, 0, len(listed))
	for _, k := range listed {
		names = append(names, k.PairName)
	}
	slices.Sort(names)
	return names
}

// statement verifies the signed statement of a version against the public
// key of the default pair, which must have signed it, and returns the
// statement.
func (w *world) statement(k model.VersionKey) bundlev2.Statement {
	w.t.Helper()
	return w.signedBy(k, model.DefaultKeyName)
}

// signedBy verifies the signed statement of a version against the public
// key of the pair named, trusted under the pair's name, which must be the
// one that signed it, and returns the statement.
func (w *world) signedBy(k model.VersionKey, pairName string) bundlev2.Statement {
	w.t.Helper()
	ctx := w.t.Context()
	envelope := []byte(w.stored(k.Repository, k.ManifestPath()))
	pair, err := w.access.Keys.Keypair(ctx, pairName)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, _, err := w.access.TrustedKeys.Ensure(ctx, pair.Name, pair.PublicKey); err != nil {
		w.t.Fatal(err)
	}
	keyName, payload, err := bundlev2.Verify(ctx, envelope, w.access.TrustedKeys)
	if err != nil {
		w.t.Fatalf("the statement of %s does not verify: %v", k, err)
	}
	if keyName != pairName {
		w.t.Fatalf("the statement of %s is signed by %q, want %q", k, keyName, pairName)
	}
	st, err := bundlev2.ParseStatement(payload)
	if err != nil {
		w.t.Fatal(err)
	}
	return st
}

// subjects is the statement's files as "<uri> <source repository> <sha256>",
// in its order.
func subjects(st bundlev2.Statement) []string {
	out := make([]string, 0, len(st.Subject))
	for _, s := range st.Subject {
		out = append(out, s.URI+" "+s.Annotations.SourceRepoKey+" "+s.Digest.SHA256)
	}
	return out
}

// message is the one message of an error answer.
func message(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var doc struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Errors) != 1 {
		t.Fatalf("%d %s is not an error document with one error", rec.Code, rec.Body)
	}
	return doc.Errors[0].Message
}

// answer is one entry of an error document.
type answer struct {
	status int
	text   string
}

// refusedEach fails unless rec is an error document with exactly entries,
// in their order, each with its own status, under the first one's HTTP
// status.
func (w *world) refusedEach(step string, rec *httptest.ResponseRecorder, entries ...answer) {
	w.t.Helper()
	var doc struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		w.t.Fatalf("%s: %d %s is no error document: %v", step, rec.Code, rec.Body, err)
	}
	got := make([]answer, 0, len(doc.Errors))
	for _, e := range doc.Errors {
		got = append(got, answer{e.Status, e.Message})
	}
	if rec.Code != entries[0].status || !slices.Equal(got, entries) {
		w.t.Fatalf("%s: %d %+v, want %d %+v", step, rec.Code, got, entries[0].status, entries)
	}
}

// refused fails unless rec is status with text as its one message.
func (w *world) refused(step string, rec *httptest.ResponseRecorder, status int, text string) {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("%s: %d %s, want %d %q", step, rec.Code, rec.Body, status, text)
	}
	if got := message(w.t, rec); got != text {
		w.t.Fatalf("%s: %d with %q, want %q", step, rec.Code, got, text)
	}
}

// overStores runs suite over the in-memory store and over SQLite and
// PostgreSQL.
func overStores(t *testing.T, suite func(*testing.T, harness.Store)) {
	t.Helper()
	t.Run("inmem", func(t *testing.T) { suite(t, inmem.New()) })
	// The composite store seals columns on every engine, as serve does.
	keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) { suite(t, newStore(t)) },
		sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}
