package maven_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

var update = flag.Bool("update", false, "rewrite the golden metadata files")

// metaWorld is a Maven repository behind the item service with the work
// queue: its handlers are registered, but no worker runs, so work is done
// only when a read asks for it, or by run.
type metaWorld struct {
	t     *testing.T
	ctx   context.Context
	db    item.Store
	blobs blob.Store
	c     repo.Config
	items *item.Service
	q     *work.Queue
	now   time.Time
}

func newMetaWorld(t *testing.T, tune func(*repo.Config)) *metaWorld {
	t.Helper()
	return newMetaWorldOn(t, inmem.New(), tune)
}

func newMetaWorldOn(t *testing.T, db item.Store, tune func(*repo.Config)) *metaWorld {
	t.Helper()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &metaWorld{
		t: t, ctx: context.Background(), db: db, blobs: blobs,
		now: time.Date(2026, 10, 17, 9, 30, 0, 0, time.UTC),
	}
	c := repo.Config{Key: "maven-local", Class: repo.Local, PackageType: repo.Maven}
	repo.Defaults(&c)
	if tune != nil {
		tune(&c)
	}
	if err := db.Repos().Create(w.ctx, c); err != nil {
		t.Fatal(err)
	}
	w.c = c
	clock := func() time.Time { return w.now }
	w.q, err = work.New(db, work.Options{Now: clock, Poll: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w.items = &item.Service{Store: db, Blobs: blobs, Now: clock, Work: w.q, Formats: ecosystem.For}
	if err := w.items.RegisterWork(w.q); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *metaWorld) deploy(p string, props model.Properties, body ...string) {
	w.t.Helper()
	// A POM must name its path's coordinates, or #278's checks refuse it.
	b := bodyOf(p)
	if len(body) > 0 {
		b = body[0]
	}
	if _, err := w.items.Deploy(w.ctx, item.Deploy{
		Target: item.Target{Repo: w.c, Path: p}, Body: strings.NewReader(b), Properties: props,
		By: "deployer",
	}); err != nil {
		w.t.Fatalf("deploy %s: %v", p, err)
	}
}

// deployAs deploys p as the repository would under another snapshot
// behaviour, which names it as that behaviour does, then goes back to its
// own.
func (w *metaWorld) deployAs(b repo.SnapshotVersionBehavior, p string) {
	w.t.Helper()
	own := w.c.SnapshotVersionBehavior
	w.c.SnapshotVersionBehavior = b
	defer func() { w.c.SnapshotVersionBehavior = own }()
	w.deploy(p, nil)
}

func (w *metaWorld) delete(p string) {
	w.t.Helper()
	if _, err := w.items.Delete(w.ctx, item.Target{Repo: w.c, Path: p}, "deployer"); err != nil {
		w.t.Fatalf("delete %s: %v", p, err)
	}
}

// get reads p as a download does: resolved, which brings its metadata up
// to date, then looked up. ok is false when nothing is there.
func (w *metaWorld) get(p string) (string, model.Item, bool) {
	w.t.Helper()
	p, err := w.items.Resolve(w.ctx, w.c, format.Download{Path: p})
	if err != nil {
		w.t.Fatalf("resolve %s: %v", p, err)
	}
	it, err := w.db.Items().Get(w.ctx, w.c.Key, false, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", model.Item{}, false
	}
	if err != nil {
		w.t.Fatal(err)
	}
	rc, _, err := w.blobs.Open(w.ctx, it.Actual.SHA256)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b), it, true
}

// queued counts the pending work of each kind.
func (w *metaWorld) queued() map[string]int64 {
	w.t.Helper()
	stats, err := w.db.WorkQueue().Stats(w.ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]int64{}
	for _, s := range stats {
		if n := s.Pending + s.Leased + s.Parked; n > 0 {
			out[s.Kind] = n
		}
	}
	return out
}

// golden compares got with testdata/name, or rewrites it with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s:\n got:\n%s\nwant:\n%s", name, got, want)
	}
}

const pomTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>%s</groupId>
  <artifactId>%s</artifactId>
  <version>%s</version>
  <packaging>%s</packaging>%s
</project>
`

func pomOf(g, a, v, packaging, name string) string {
	if name != "" {
		name = "\n  <name>" + name + "</name>"
	}
	return fmt.Sprintf(pomTemplate, g, a, v, packaging, name)
}

// The artifact level lists the version folders that hold a POM in Mercury
// order, latest and version the highest, release the highest release, and
// a read straight after a deploy sees it.
func TestUnitArtifactMetadata(t *testing.T) {
	w := newMetaWorld(t, nil)
	dir := "com/acme/app/"
	for _, v := range []string{"1.10", "1.0", "2.0-alpha-1", "1.9"} {
		w.deploy(dir+v+"/app-"+v+".pom", nil)
		w.deploy(dir+v+"/app-"+v+".jar", nil)
	}
	w.deploy(dir+"1.0-SNAPSHOT/app-1.0-20261017.090000-1.pom", nil)
	// A version folder without a POM is no version of the metadata.
	w.deploy(dir+"3.0/app-3.0.jar", nil)
	if got := w.queued(); got[maven.KindMetadata] != 1 || len(got) != 1 {
		t.Fatalf("queued %v; want one package's metadata", got)
	}
	body, it, ok := w.get(dir + "maven-metadata.xml")
	if !ok {
		t.Fatal("no artifact-level metadata")
	}
	golden(t, "artifact.xml", body)
	// The server wrote it, so its computed checksums are the client's.
	if it.ModifiedBy != maven.Deriver || it.Original != it.Actual {
		t.Errorf("written by %q with client checksums %+v", it.ModifiedBy, it.Original)
	}
	if got := w.queued(); len(got) != 0 {
		t.Errorf("work left after the read: %v", got)
	}

	// Each deploy is seen by the next read.
	w.now = w.now.Add(time.Hour)
	w.deploy(dir+"2.0/app-2.0.pom", nil)
	body, _, _ = w.get(dir + "maven-metadata.xml")
	if !strings.Contains(body, "<release>2.0</release>") ||
		!strings.Contains(body, "<lastUpdated>20261017103000</lastUpdated>") {
		t.Errorf("after deploying 2.0:\n%s", body)
	}
}

// With only snapshots, the metadata has no release.
func TestUnitArtifactMetadataSnapshotsOnly(t *testing.T) {
	w := newMetaWorld(t, nil)
	w.deploy("org/example/lib/1.0-SNAPSHOT/lib-1.0-20261017.090000-1.pom", nil)
	body, _, _ := w.get("org/example/lib/maven-metadata.xml")
	if strings.Contains(body, "<release>") ||
		!strings.Contains(body, "<latest>1.0-SNAPSHOT</latest>") {
		t.Errorf("%s", body)
	}
}

// A snapshot folder's metadata names its newest unique POM's build and the
// newest build of each extension and classifier.
func TestUnitSnapshotMetadata(t *testing.T) {
	w := newMetaWorld(t, nil)
	dir := "com/acme/app/1.0-beta-SNAPSHOT/"
	b1, b2 := "app-1.0-beta-20261017.090000-1", "app-1.0-beta-20261017.100000-2"
	for _, p := range []string{
		b1 + ".pom", b1 + ".jar", b1 + "-sources.jar",
		b2 + ".jar", b2 + ".pom", "notes.txt",
	} {
		w.deploy(dir+p, nil)
	}
	// Neither notes.txt nor a -SNAPSHOT file is a unique build. Under
	// unique a -SNAPSHOT name is stored only from before the behaviour
	// changed: deployer keeps the name as sent.
	w.deployAs(repo.Deployer, dir+"app-1.0-beta-SNAPSHOT-tests.jar")
	body, _, ok := w.get(dir + "maven-metadata.xml")
	if !ok {
		t.Fatal("no snapshot metadata")
	}
	golden(t, "snapshot.xml", body)
	// The artifact level was written by the same run.
	if body, _, _ := w.get("com/acme/app/maven-metadata.xml"); !strings.Contains(body,
		"<version>1.0-beta-SNAPSHOT</version>") {
		t.Errorf("artifact level:\n%s", body)
	}
}

// Under non-unique, a snapshot folder's metadata names build 1 with no
// timestamp; under unique with no unique POM, it names none.
func TestUnitSnapshotMetadataBuilds(t *testing.T) {
	w := newMetaWorld(t, func(c *repo.Config) { c.SnapshotVersionBehavior = repo.NonUnique })
	w.deploy("com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.pom", nil)
	body, _, _ := w.get("com/acme/app/1.0-SNAPSHOT/maven-metadata.xml")
	golden(t, "snapshot-nonunique.xml", body)

	w = newMetaWorld(t, nil)
	w.deployAs(repo.NonUnique, "com/acme/app/1.0-SNAPSHOT/app-1.0-SNAPSHOT.pom")
	body, _, _ = w.get("com/acme/app/1.0-SNAPSHOT/maven-metadata.xml")
	if !strings.Contains(body, "    <snapshot/>\n") || strings.Contains(body, "snapshotVersions") {
		t.Errorf("%s", body)
	}
}

// Metadata goes with the last POM it describes: a snapshot folder's
// whoever wrote it, the artifact level only when the server wrote it.
func TestUnitMetadataRemoved(t *testing.T) {
	w := newMetaWorld(t, nil)
	dir := "com/acme/app/"
	w.deploy(dir+"1.0/app-1.0.pom", nil)
	w.deploy(dir+"1.0-SNAPSHOT/app-1.0-20261017.090000-1.pom", nil)
	w.deploy(dir+"1.0-SNAPSHOT/app-1.0-20261017.090000-1.jar", nil)
	if _, _, ok := w.get(dir + "1.0-SNAPSHOT/maven-metadata.xml"); !ok {
		t.Fatal("no snapshot metadata")
	}
	w.delete(dir + "1.0-SNAPSHOT/app-1.0-20261017.090000-1.pom")
	if _, _, ok := w.get(dir + "1.0-SNAPSHOT/maven-metadata.xml"); ok {
		t.Error("the snapshot folder kept its metadata without a POM")
	}
	body, _, _ := w.get(dir + "maven-metadata.xml")
	if strings.Contains(body, "SNAPSHOT") {
		t.Errorf("the artifact level kept the snapshot:\n%s", body)
	}
	w.delete(dir + "1.0")
	if _, _, ok := w.get(dir + "maven-metadata.xml"); ok {
		t.Error("the artifact level outlived the last POM")
	}

	// The client's own artifact-level metadata stays while no POM can
	// replace it, and the server's replaces it once one can.
	client := "<metadata><versioning/></metadata>"
	w.deploy("org/example/lib/maven-metadata.xml", nil, client)
	if body, _, _ := w.get("org/example/lib/maven-metadata.xml"); body != client {
		t.Errorf("client metadata became:\n%s", body)
	}
	w.deploy("org/example/lib/2.0/lib-2.0.pom", nil)
	body, it, _ := w.get("org/example/lib/maven-metadata.xml")
	if !strings.Contains(body, "<version>2.0</version>") || it.ModifiedBy != maven.Deriver {
		t.Errorf("by %s:\n%s", it.ModifiedBy, body)
	}
}

// A group's plugin metadata lists one plugin per artifactId among the POMs
// marked as plugins, named by the highest version's POM.
func TestUnitPluginMetadata(t *testing.T) {
	w := newMetaWorld(t, nil)
	plugin := model.Properties{maven.PluginProperty: {"true"}}
	g := "com.acme.plugins"
	dir := "com/acme/plugins/"
	suppress := true
	w.deploy(dir+"maven-foo-plugin/1.0/maven-foo-plugin-1.0.pom", plugin,
		pomOf(g, "maven-foo-plugin", "1.0", "maven-plugin", "Old Foo"))
	w.deploy(dir+"maven-foo-plugin/1.1/maven-foo-plugin-1.1.pom", plugin,
		pomOf(g, "maven-foo-plugin", "1.1", "maven-plugin", "Foo &amp; more"))
	w.deploy(dir+"bar-maven-plugin/2.0/bar-maven-plugin-2.0.pom", plugin,
		pomOf(g, "bar-maven-plugin", "2.0", "maven-plugin", ""))
	w.deploy(dir+"maven-plugin-plugin/3.0/maven-plugin-plugin-3.0.pom", plugin,
		pomOf(g, "maven-plugin-plugin", "3.0", "maven-plugin", "Plugin Plugin"))
	// Not marked, or not a POM, or not in the group's folder: no plugin.
	w.deploy(dir+"lib/1.0/lib-1.0.pom", nil, pomOf(g, "lib", "1.0", "jar", "Lib"))
	w.deploy(dir+"baz-plugin/1.0/baz-plugin-1.0.jar", plugin)
	w.deploy(dir+"nested/qux-plugin/1.0/qux-plugin-1.0.pom", plugin,
		pomOf(g+".nested", "qux-plugin", "1.0", "maven-plugin", ""))
	// A marked POM that does not parse names no plugin. Only with the POM
	// checks off can one be stored (#278).
	w.c.SuppressPomConsistencyChecks = &suppress
	w.deploy(dir+"broken-plugin/1.0/broken-plugin-1.0.pom", plugin, "not a POM")
	body, it, ok := w.get(dir + "maven-metadata.xml")
	if !ok {
		t.Fatal("no plugin metadata")
	}
	golden(t, "plugins.xml", body)

	// Unchanged plugins leave the file as it is.
	modified := it.Modified
	w.now = w.now.Add(time.Hour)
	w.deploy(dir+"bar-maven-plugin/2.0/bar-maven-plugin-2.0.pom", plugin,
		pomOf(g, "bar-maven-plugin", "2.0", "maven-plugin", ""))
	if _, it, _ := w.get(dir + "maven-metadata.xml"); !it.Modified.Equal(modified) {
		t.Error("unchanged plugin metadata was rewritten")
	}

	// Unmarking and deleting the plugins removes the file.
	for _, p := range []string{
		"maven-foo-plugin/1.0/maven-foo-plugin-1.0.pom",
		"maven-foo-plugin/1.1/maven-foo-plugin-1.1.pom",
		"maven-plugin-plugin/3.0/maven-plugin-plugin-3.0.pom",
	} {
		pom, err := w.db.Items().Get(w.ctx, w.c.Key, false, dir+p)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.items.Annotate(
			w.ctx,
			w.c,
			pom,
			nil,
			[]string{maven.PluginProperty},
		); err != nil {
			t.Fatal(err)
		}
	}
	if body, _, _ := w.get(dir + "maven-metadata.xml"); strings.Contains(body, "foo") {
		t.Errorf("unmarked plugins listed:\n%s", body)
	}
	w.delete(dir + "bar-maven-plugin")
	if _, _, ok := w.get(dir + "maven-metadata.xml"); ok {
		t.Error("plugin metadata outlived the last plugin")
	}
}

// Under deployer a deployed version derives the artifact level, and a
// client's own file stands until the next one (captured on JFrog 7.184.0).
// A delete of other files recalculates it, as JFrog says of 7.x
// (RTFACT-26651), so the metadata no longer lists what was deleted and still
// lists every other snapshot (RTFACT-26126). A delete of the metadata itself
// writes nothing back, and a snapshot folder's metadata is only ever the
// client's.
func TestUnitDeployerMetadata(t *testing.T) {
	w := newMetaWorld(t, func(c *repo.Config) { c.SnapshotVersionBehavior = repo.Deployer })
	dir := "com/acme/app/"
	plugin := model.Properties{maven.PluginProperty: {"true"}}
	w.deploy(dir+"1.0/app-1.0.pom", plugin)
	w.deploy(dir+"1.0/app-1.0.jar", nil)
	w.deploy(dir+"2.0/app-2.0.pom", nil)
	w.deploy(dir+"1.0-SNAPSHOT/app-1.0-SNAPSHOT.pom", nil)
	w.deploy(dir+"1.0-SNAPSHOT/app-1.0-SNAPSHOT.jar", nil)
	w.deploy(dir+"2.0-SNAPSHOT/app-2.0-20261017.090000-1.pom", nil)
	w.deploy(dir+"2.0-SNAPSHOT/app-2.0-20261017.090000-1.jar", nil)
	w.deploy(dir+"2.0-SNAPSHOT/maven-metadata.xml", nil, "client snapshot")
	if got := w.queued(); got[maven.KindMetadata] != 1 || got[maven.KindPlugins] != 1 || len(got) != 2 {
		t.Fatalf("a deploy queued %v", got)
	}
	derived, by, _ := w.get(dir + "maven-metadata.xml")
	if by.ModifiedBy != maven.Deriver ||
		!strings.Contains(derived, "<latest>2.0</latest>") ||
		!strings.Contains(derived, "<release>2.0</release>") ||
		!strings.Contains(derived, "<version>1.0-SNAPSHOT</version>") {
		t.Fatalf("artifact level after the deploys:\n%s", derived)
	}
	w.deploy(dir+"maven-metadata.xml", nil, "client")
	w.deploy("com/acme/maven-metadata.xml", nil, "client plugins")
	if got := w.queued(); len(got) != 0 {
		t.Fatalf("a client's metadata queued %v", got)
	}
	if body, _, _ := w.get(dir + "maven-metadata.xml"); body != "client" {
		t.Fatalf("%q", body)
	}
	if _, _, ok := w.get(dir + "1.0-SNAPSHOT/maven-metadata.xml"); ok {
		t.Fatal("snapshot metadata derived on a deploy")
	}

	w.delete(dir + "maven-metadata.xml")
	if got := w.queued(); len(got) != 0 {
		t.Fatalf("deleting the metadata queued %v", got)
	}
	w.deploy(dir+"maven-metadata.xml", nil, "client")

	w.delete(dir + "1.0/app-1.0.jar")
	w.delete(dir + "2.0")
	w.delete(dir + "1.0/app-1.0.pom")
	if got := w.queued(); got[maven.KindMetadata] != 1 || got[maven.KindPlugins] != 1 {
		t.Fatalf("a delete queued %v", got)
	}
	body, it, _ := w.get(dir + "maven-metadata.xml")
	if it.ModifiedBy != maven.Deriver || strings.Contains(body, "<version>1.0</version>") ||
		strings.Contains(body, "<version>2.0</version>") ||
		!strings.Contains(body, "<version>1.0-SNAPSHOT</version>") ||
		!strings.Contains(body, "<version>2.0-SNAPSHOT</version>") {
		t.Errorf("artifact level after the deletes:\n%s", body)
	}
	if _, _, ok := w.get(dir + "1.0-SNAPSHOT/maven-metadata.xml"); ok {
		t.Error("snapshot metadata derived on a delete")
	}
	if body, _, _ = w.get(dir + "2.0-SNAPSHOT/maven-metadata.xml"); body != "client snapshot" {
		t.Errorf("the client's snapshot metadata: %q", body)
	}
	// The run found no plugin, and keeps a group file it did not write.
	if body, _, _ := w.get("com/acme/maven-metadata.xml"); body != "client plugins" {
		t.Errorf("plugin level after the deletes: %q", body)
	}
}

// A client's own artifact-level or group-level metadata stands under
// deployer when it follows a POM whose work has not run: that work runs
// before the file is stored, and the next version replaces both.
func TestUnitDeployerMetadataAfterUnreadDeploy(t *testing.T) {
	w := newMetaWorld(t, func(c *repo.Config) { c.SnapshotVersionBehavior = repo.Deployer })
	const g, dir = "com.acme", "com/acme/"
	pom := func(v string) {
		w.deploy(dir+"foo-maven-plugin/"+v+"/foo-maven-plugin-"+v+".pom", nil,
			pomOf(g, "foo-maven-plugin", v, "maven-plugin", "Foo"))
	}
	pom("1.0")
	paths := []string{dir + "foo-maven-plugin/maven-metadata.xml", dir + "maven-metadata.xml"}
	for _, p := range paths {
		w.deploy(p, nil, "client")
	}
	for _, p := range paths {
		if body, _, _ := w.get(p); body != "client" {
			t.Errorf("%s: %q", p, body)
		}
	}
	pom("2.0")
	for p, want := range map[string]string{paths[0]: "<latest>2.0</latest>", paths[1]: "<prefix>foo</prefix>"} {
		if body, it, _ := w.get(p); it.ModifiedBy != maven.Deriver || !strings.Contains(body, want) {
			t.Errorf("%s after the next version: %q", p, body)
		}
	}
}

// Work asked for a repository that is gone, or no longer of the Maven
// group, owes nothing.
func TestUnitWorkForChangedRepository(t *testing.T) {
	w := newMetaWorld(t, nil)
	w.deploy("com/acme/app/1.0/app-1.0.pom", nil)
	c := w.c
	c.PackageType = repo.Generic
	if err := w.db.Repos().Update(w.ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := w.q.EnsureFresh(w.ctx, maven.KindMetadata, "maven-local/com.acme:app"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := w.get("com/acme/app/maven-metadata.xml"); ok {
		t.Error("metadata derived after the repository turned generic")
	}
	for _, key := range []string{"gone/com.acme:app", "no-slash"} {
		if err := w.db.WorkQueue().Enqueue(w.ctx, maven.KindMetadata, key, nil, w.now); err != nil {
			t.Fatal(err)
		}
		if err := w.q.EnsureFresh(w.ctx, maven.KindMetadata, key); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
}

// Concurrent deploys of one package, with the workers running, lose no
// version: work asked for during a run runs again.
func TestUnitConcurrentDeploys(t *testing.T) {
	w := newMetaWorld(t, nil)
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() { _ = w.q.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			v := fmt.Sprintf("1.%d", i)
			if _, err := w.items.Deploy(w.ctx, item.Deploy{
				Target: item.Target{Repo: w.c, Path: "com/acme/app/" + v + "/app-" + v + ".pom"},
				Body:   strings.NewReader(bodyOf("com/acme/app/" + v + "/app-" + v + ".pom")),
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	wctx, wcancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer wcancel()
	if err := w.q.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	it, err := w.db.Items().Get(w.ctx, w.c.Key, false, "com/acme/app/maven-metadata.xml")
	if err != nil {
		t.Fatal(err)
	}
	rc, _, err := w.blobs.Open(w.ctx, it.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(rc)
	for i := range 12 {
		if !bytes.Contains(b, fmt.Appendf(nil, "<version>1.%d</version>", i)) {
			t.Errorf("1.%d missing:\n%s", i, b)
		}
	}
}

// A download of metadata waits for the work that may write it.
func TestUnitOwed(t *testing.T) {
	h := maven.Handler{}
	local := repo.Config{Key: "m", Class: repo.Local}
	pkg := func(name string) format.WorkRef { return format.WorkRef{Kind: maven.KindMetadata, Key: "m/" + name} }
	plugins := func(g string) format.WorkRef { return format.WorkRef{Kind: maven.KindPlugins, Key: "m/" + g} }
	for _, tc := range []struct {
		c        repo.Config
		cached   bool
		path     string
		expected []format.WorkRef
	}{
		{local, false, "com/acme/app/1.0-SNAPSHOT/maven-metadata.xml", []format.WorkRef{pkg("com.acme:app")}},
		{local, false, "com/acme/app/maven-metadata.xml", []format.WorkRef{pkg("com.acme:app"), plugins("com.acme.app")}},
		{local, false, "acme/maven-metadata.xml", []format.WorkRef{plugins("acme")}},
		{local, false, "app/1.0-SNAPSHOT/maven-metadata.xml", nil},
		{local, false, "maven-metadata.xml", nil},
		{local, false, "com/acme/app/1.0/app-1.0.jar", nil},
		{local, true, "com/acme/app/maven-metadata.xml", nil},
		{repo.Config{Key: "r", Class: repo.Remote}, false, "com/acme/app/maven-metadata.xml", nil},

		{
			repo.Config{Key: "m", Class: repo.Local, SnapshotVersionBehavior: repo.Deployer},
			false, "com/acme/app/maven-metadata.xml",
			[]format.WorkRef{
				{Kind: maven.KindMetadata, Key: "m/com.acme:app"},
				{Kind: maven.KindPlugins, Key: "m/com.acme.app"},
			},
		},
	} {
		if got := h.Owed(tc.c, tc.cached, tc.path); !slices.Equal(got, tc.expected) {
			t.Errorf("%s: %v; want %v", tc.path, got, tc.expected)
		}
	}
	if !slices.Equal(h.WorkKinds(), []string{
		maven.KindMetadata, maven.KindPlugins, maven.KindSnapshots,
	}) {
		t.Errorf("kinds %v", h.WorkKinds())
	}
}

// Metadata of the Maven group's other layouts follows their folders: a
// Gradle repository's package folder, and none for Maven 1, whose layout
// files every version of a group together.
func TestUnitMetadataLayouts(t *testing.T) {
	w := newMetaWorld(t, func(c *repo.Config) {
		c.PackageType, c.RepoLayoutRef = repo.Gradle, repo.LayoutGradle
		// Gradle's default (internal/artifacts/api/repo/defaults.go): its
		// paths are no Maven paths, which the POM checks would refuse.
		suppress := true
		c.SuppressPomConsistencyChecks = &suppress
	})
	w.deploy("org.example/app/1.0/app-1.0.pom", nil)
	if body, _, _ := w.get("org.example/app/maven-metadata.xml"); !strings.Contains(body,
		"<groupId>org.example</groupId>") {
		t.Errorf("gradle:\n%s", body)
	}

	w = newMetaWorld(t, func(c *repo.Config) { c.RepoLayoutRef = "maven-1-default" })
	w.deploy("org.example/poms/app-1.0.pom", nil)
	if got := w.queued(); got[maven.KindMetadata] != 1 {
		t.Fatalf("queued %v", got)
	}
	if err := w.q.EnsureFresh(
		w.ctx,
		maven.KindMetadata,
		"maven-local/org.example:app",
	); err != nil {
		t.Fatal(err)
	}
	hits, err := w.db.Items().Search(w.ctx, metadataFiles(w.c), aql.Options{})
	if err != nil || len(hits) != 0 {
		t.Errorf("maven-1 metadata %v: %v", hits, err)
	}

	// A layout that is not defined reads no path, so there is nothing to
	// derive.
	w = newMetaWorld(t, func(c *repo.Config) { c.RepoLayoutRef = "absent" })
	w.deploy("a/b/1.0/b-1.0.pom", nil)
	if err := w.db.WorkQueue().
		Enqueue(w.ctx, maven.KindMetadata, "maven-local/a:b", nil, w.now); err != nil {
		t.Fatal(err)
	}
	if err := w.q.EnsureFresh(w.ctx, maven.KindMetadata, "maven-local/a:b"); err != nil {
		t.Fatal(err)
	}
	if hits, _ := w.db.Items().Search(w.ctx, metadataFiles(w.c), aql.Options{}); len(hits) != 0 {
		t.Errorf("metadata %v", hits)
	}
}

func metadataFiles(c repo.Config) *aql.Query {
	return &aql.Query{Criteria: aql.And{
		aql.RepoSet{Refs: []aql.RepoRef{{Key: c.Key}}},
		&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: maven.MetadataFile},
	}}
}

// A property change queues plugin metadata only for a POM whose plugin
// mark changed; removing a POM that was never marked queues none.
func TestUnitPluginWorkQueued(t *testing.T) {
	w := newMetaWorld(t, nil)
	w.deploy("com/acme/x/1.0/x-1.0.pom", nil)
	w.deploy("com/acme/x/1.0/x-1.0.jar", model.Properties{maven.PluginProperty: {"true"}})
	pom, err := w.db.Items().Get(w.ctx, w.c.Key, false, "com/acme/x/1.0/x-1.0.pom")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.items.Annotate(w.ctx, w.c, pom, model.Properties{"other": {"1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.items.MakeFolder(w.ctx, item.Target{Repo: w.c, Path: "com/acme/x"},
		model.Properties{maven.PluginProperty: {"true"}}, "deployer"); err != nil {
		t.Fatal(err)
	}
	w.delete("com/acme/x/1.0/x-1.0.pom")
	if got := w.queued(); got[maven.KindPlugins] != 0 {
		t.Errorf("queued %v", got)
	}
}

// Every deploy and delete in a group recalculates its plugin metadata, as
// Artifactory has since 7.10.1: a package's metadata run rebuilds its
// group's plugins, and a marked POM's redeploy queues them for its readers.
func TestUnitPluginMetadataOnEveryWrite(t *testing.T) {
	w := newMetaWorld(t, nil)
	g, dir := "com.acme.plugins", "com/acme/plugins/"
	pom := dir + "maven-foo-plugin/1.0/maven-foo-plugin-1.0.pom"
	// Deployed as a jar, which #278 does not mark, then marked behind the
	// format's back, as an import might leave it.
	w.deploy(pom, nil, pomOf(g, "maven-foo-plugin", "1.0", "jar", "Foo"))
	it, err := w.db.Items().Get(w.ctx, w.c.Key, false, pom)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.db.Items().PatchProperties(w.ctx, it.ID,
		model.Properties{maven.PluginProperty: {"true"}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := w.queued(); got[maven.KindPlugins] != 0 {
		t.Fatalf("queued %v", got)
	}
	// Any write to the group's packages brings the plugin in.
	w.deploy(dir+"lib/1.0/lib-1.0.jar", nil)
	if _, _, ok := w.get(dir + "lib/maven-metadata.xml"); ok {
		t.Fatal("a package without a POM got metadata")
	}
	if body, _, _ := w.get(
		dir + "maven-metadata.xml",
	); !strings.Contains(
		body,
		"<name>Foo</name>",
	) {
		t.Fatalf("after a write to the group:\n%s", body)
	}
	// A marked POM redeployed without its mark in the request is read
	// fresh by the next read of the group's metadata.
	w.deploy(pom, nil, pomOf(g, "maven-foo-plugin", "1.0", "maven-plugin", "Foo Two"))
	if body, _, _ := w.get(
		dir + "maven-metadata.xml",
	); !strings.Contains(
		body,
		"<name>Foo Two</name>",
	) {
		t.Errorf("after the redeploy:\n%s", body)
	}
}

func TestUnitArchiveSnapshotRefreshesMavenMetadata(t *testing.T) {
	for _, tc := range []struct {
		name         string
		wholeVersion bool
	}{
		{name: "single POM queues surviving metadata"},
		{name: "whole version withdraws the index", wholeVersion: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := inmem.New()
			w := newMetaWorldOn(t, db, nil)
			const (
				pkg      = "com.acme:app"
				version  = "1.0-SNAPSHOT"
				prefix   = "com/acme/app/1.0-SNAPSHOT/app-1.0-20261017.090000-"
				catalog  = "com/acme/app/maven-metadata.xml"
				metadata = "com/acme/app/1.0-SNAPSHOT/maven-metadata.xml"
			)
			for _, build := range []struct{ path, name string }{
				{prefix + "1.pom", "First build"},
				{prefix + "2.pom", "Second build"},
			} {
				w.deploy(build.path, nil, pomXML("com.acme", "app", version, "<name>"+build.name+"</name>"))
			}
			if body, _, ok := w.get(metadata); !ok || !strings.Contains(body, "<buildNumber>2</buildNumber>") {
				t.Fatalf("expected metadata for build 2, got %q", body)
			}
			older := w.item(prefix + "1.pom")
			newer := w.item(prefix + "2.pom")
			index := db.Packages()
			p, err := index.Find(w.ctx, w.c.Key, pkg)
			if err != nil {
				t.Fatal(err)
			}
			readPOMName := func() string {
				t.Helper()
				pv, err := index.Version(w.ctx, p.ID, version)
				if err != nil {
					t.Fatal(err)
				}
				var meta struct {
					Name string `json:"name"`
				}
				if err := json.Unmarshal(pv.Metadata, &meta); err != nil {
					t.Fatal(err)
				}
				return meta.Name
			}
			if got := readPOMName(); got != "Second build" {
				t.Fatalf("initial snapshot metadata names %q", got)
			}
			req := artapi.ArchiveRequest{Repository: w.c.Key, Namespace: "namespace", PolicyKey: "policy", ExecutionID: 1}
			wantFiles := int64(1)
			if tc.wholeVersion {
				pv, err := index.Version(w.ctx, p.ID, version)
				if err != nil {
					t.Fatal(err)
				}
				ref := artapi.IndexVersion{ID: pv.ID, Version: version, Package: artapi.IndexPackage{
					ID: p.ID, Name: pkg, Repository: artapi.IndexRepository{Key: w.c.Key, Class: w.c.Class, PackageType: w.c.PackageType},
				}}
				selected, err := index.(port.PackageIndexPages).IndexVersion(w.ctx, ref, 0)
				if err != nil {
					t.Fatal(err)
				}
				req.Version = &selected
				wantFiles = 2
			} else {
				req.Item = &artapi.ArchiveItemRef{ID: newer.ID, Path: newer.FullPath(), SHA256: newer.Actual.SHA256, Updated: newer.Updated}
			}
			cold, err := fs.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			result, err := item.NewArchiveMover(db, w.items, cold, nil).Move(w.ctx, req, true, artapi.ArchiveChecks{
				Authorize: func(context.Context) error { return nil },
				Record:    func(context.Context, artapi.ArchiveResult) error { return nil },
			})
			if err != nil || result.Files != wantFiles || result.Skipped {
				t.Fatalf("archive = %+v, %v, want %d files", result, err, wantFiles)
			}
			queued := w.queued()
			if queued[maven.KindMetadata] != 1 {
				t.Fatalf("archive should queue Maven catalog work, got %v", queued)
			}
			if tc.wholeVersion {
				if queued[format.KindArchiveReindex] != 0 {
					t.Fatalf("whole version queued a reindex: %v", queued)
				}
				if _, err := index.Version(w.ctx, p.ID, version); !errors.Is(err, kernel.ErrNotFound) {
					t.Fatalf("whole version remains indexed: %v", err)
				}
				for _, path := range []string{catalog, metadata} {
					if _, _, ok := w.get(path); ok {
						t.Fatalf("removed version kept catalog %s", path)
					}
				}
				return
			}
			if queued[format.KindArchiveReindex] != 1 {
				t.Fatalf("archiving the latest POM should queue one reindex, got %v", queued)
			}
			if got := readPOMName(); got != "Second build" {
				t.Fatalf("archive publication refreshed the indexed POM before the worker: %q", got)
			}
			if err := w.q.EnsureFresh(w.ctx, format.KindArchiveReindex, w.c.Key); err != nil {
				t.Fatal(err)
			}
			if got := readPOMName(); got != "First build" {
				t.Fatalf("rebuilt snapshot metadata names %q, want the surviving POM", got)
			}
			if body, _, ok := w.get(metadata); !ok || !strings.Contains(body, "<buildNumber>1</buildNumber>") {
				t.Fatalf("expected metadata for surviving build 1, got %q", body)
			}
			if _, err := db.Items().GetByID(w.ctx, older.ID); err != nil {
				t.Fatalf("surviving POM did not stay hot: %v", err)
			}
		})
	}
}
