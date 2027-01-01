package releases_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The captured refusals of an update and a finalize.
const (
	notUpdatable   = "Only draft Release Bundles can be updated"
	notFinalizable = "Only draft Release Bundles can be finalized"
	nothingLeft    = "Source artifacts not found"
	notParsed      = "An error has occurred while attempting to parse the sent JSON"
	noAddSources   = "Bad request: ['Missing or empty 'add_sources' field']"
)

// member returns the JSON object body with one more member, whose value is
// given as JSON.
func member(body, name, value string) string {
	return `{"` + name + `":` + value + `,` + body[1:]
}

// drafted is the create body with "draft": true.
func drafted(body string) string { return member(body, "draft", "true") }

// adding is the body of an update of name/version with the sources given,
// each as an entry of add_sources.
func adding(name, version string, sources ...map[string]any) string {
	// Marshal cannot fail: the body holds strings, lists and maps of them.
	b, _ := json.Marshal(map[string]any{"release_bundle_name": name, "release_bundle_version": version, "add_sources": sources})
	return string(b)
}

// artifactsOf is an artifacts source of the files at paths.
func artifactsOf(paths ...string) map[string]any {
	list := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		list = append(list, map[string]string{"path": p})
	}
	return map[string]any{"source_type": "artifacts", "artifacts": list}
}

// update sends an update as user. query is the query string without "?".
func (w *world) update(user, query, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := bundles
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodPatch, path, user, body, headers...)
}

// finalize sends a finalize of k as user, with body when it is not empty.
func (w *world) finalize(user string, k model.VersionKey, query, body string, headers ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := bundles + "/" + k.Name + "/" + k.Version + "/finalize?repository_key=" + k.Repository
	if query != "" {
		path += "&" + query
	}
	return w.send(http.MethodPost, path, user, body, headers...)
}

// decoded fails unless rec is status with a JSON object, and returns it.
func (w *world) decoded(step string, rec *httptest.ResponseRecorder, status int) map[string]any {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("%s: %d %s, want %d", step, rec.Code, rec.Body, status)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		w.t.Fatalf("%s: decode %s: %v", step, rec.Body, err)
	}
	return body
}

// moment fails unless value is a time in the wire form, and returns it.
func (w *world) moment(step string, value any) string {
	w.t.Helper()
	at, _ := value.(string)
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", at); err != nil {
		w.t.Fatalf("%s: %v is no time in UTC with milliseconds", step, value)
	}
	return at
}

// draftCreated fails unless rec is status with the captured body of the
// create of a draft k: as created checks it, with draft true. It returns
// the creation time.
func (w *world) draftCreated(step string, rec *httptest.ResponseRecorder, status int, k model.VersionKey) string {
	w.t.Helper()
	body := w.decoded(step, rec, status)
	at := w.moment(step, body["created"])
	if !reflect.DeepEqual(body, map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version, "draft": true, "created": at,
	}) {
		w.t.Fatalf("%s: the answer is %s", step, rec.Body)
	}
	return at
}

// updated fails unless rec is the captured 200 of an update of k: the
// repository, the name, the version, draft true and the time of the last
// change, with the number of files added when added is not negative and
// without that member when it is.
func (w *world) updated(step string, rec *httptest.ResponseRecorder, k model.VersionKey, added int) {
	w.t.Helper()
	body := w.decoded(step, rec, http.StatusOK)
	want := map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version, "draft": true,
		"updated": w.moment(step, body["updated"]),
	}
	if added >= 0 {
		want["added_artifacts_count"] = float64(added)
	}
	if !reflect.DeepEqual(body, want) {
		w.t.Fatalf("%s: the answer is %s, want %v", step, rec.Body, want)
	}
}

// finalized fails unless rec is the captured 200 of a finalize of k.
func (w *world) finalized(step string, rec *httptest.ResponseRecorder, k model.VersionKey) {
	w.t.Helper()
	body := w.decoded(step, rec, http.StatusOK)
	if !reflect.DeepEqual(body, map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version,
		"updated": w.moment(step, body["updated"]),
	}) {
		w.t.Fatalf("%s: the answer is %s", step, rec.Body)
	}
}

// previewed fails unless rec is the captured 200 of a create's dry run of
// k: no creation time, draft false, the tag when one was sent, and the
// files with their totals. files is "<source repository>/<path>" and the
// content, in pairs, in the order of the answer.
func (w *world) previewed(step string, rec *httptest.ResponseRecorder, k model.VersionKey, tag string, files ...string) {
	w.t.Helper()
	body := w.decoded(step, rec, http.StatusOK)
	artifacts := []any{}
	total := 0
	for i := 0; i+1 < len(files); i += 2 {
		total += len(files[i+1])
		artifacts = append(artifacts, map[string]any{
			"path": files[i], "sha256": sum(files[i+1]), "package_type": "generic", "size": float64(len(files[i+1])),
		})
	}
	want := map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version, "draft": false,
		"artifacts": artifacts, "summary": map[string]any{"artifact_count": float64(len(artifacts)), "total_size": float64(total)},
	}
	if tag != "" {
		want["tag"] = tag
	}
	if !reflect.DeepEqual(body, want) {
		w.t.Fatalf("%s: the answer is %s, want %v", step, rec.Body, want)
	}
}

// document is the unsigned document of the draft k, as stored.
func (w *world) document(k model.VersionKey) string {
	w.t.Helper()
	return w.stored(k.Repository, k.DraftPath())
}

// draftStatement is the statement in the unsigned document of the draft k.
func (w *world) draftStatement(k model.VersionKey) bundlev2.Statement {
	w.t.Helper()
	var doc struct {
		Statement json.RawMessage `json:"statement"`
	}
	if err := json.Unmarshal([]byte(w.document(k)), &doc); err != nil {
		w.t.Fatalf("the document of %s: %v", k, err)
	}
	st, err := bundlev2.ParseStatement(doc.Statement)
	if err != nil {
		w.t.Fatalf("the statement in the document of %s: %v", k, err)
	}
	return st
}

// lacks fails unless the storing repository has no file at path.
func (w *world) lacks(step, repository, path string) {
	w.t.Helper()
	rc, err := w.artifacts.BundleItems.Open(w.t.Context(), repository, path)
	if err == nil {
		_ = rc.Close()
	}
	if !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatalf("%s: %s/%s is there (%v)", step, repository, path, err)
	}
}

// draftHolds is holds for a draft: its files beside its unsigned document,
// and no signed statement.
func (w *world) draftHolds(step string, k model.VersionKey, files map[string]string) {
	w.t.Helper()
	w.holdsBeside(step, k, k.DraftPath(), files)
	w.lacks(step, k.Repository, k.ManifestPath())
}

// snapshot is everything a request could change of the draft k: its status
// and messages, its rows, its document and what its folder holds.
func (w *world) snapshot(k model.VersionKey) []string {
	w.t.Helper()
	status, messages := w.state(k)
	out := append([]string{status, strings.Join(messages, "|"), w.document(k)}, listed(w.rows(k))...)
	for _, entry := range w.tree(k.Repository) {
		if strings.HasPrefix(entry, k.Folder()+"/") {
			out = append(out, entry)
		}
	}
	return out
}

var (
	pairOnce sync.Once
	pairKey  *rsa.PrivateKey
	pairErr  error
)

// pair stores an RSA key pair under name, as the key pair API stores an
// uploaded one. One key serves every pair: the tests tell pairs apart by
// the name a statement is signed under.
func (w *world) pair(name string) {
	w.t.Helper()
	pairOnce.Do(func() { pairKey, pairErr = rsa.GenerateKey(rand.Reader, 2048) })
	if pairErr != nil {
		w.t.Fatal(pairErr)
	}
	private, err := x509.MarshalPKCS8PrivateKey(pairKey)
	if err != nil {
		w.t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&pairKey.PublicKey)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.access.KeypairEnsurer.EnsureKeypair(w.t.Context(), accessapi.Keypair{
		Name: name, Type: accessapi.KeypairRSA, Alias: name,
		PublicKey:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}); err != nil {
		w.t.Fatal(err)
	}
}

// TestAccBundleV2DraftCreate: a create with "draft": true answers 201 with
// async=false and 200 without, with draft true, and the version is DRAFT
// before and after its files are copied. A draft is not signed: its folder
// holds the unsigned document with the statement, draft true, and each
// file, and no signed statement, so the signature read is the captured
// 404; no key pair is made. A draft query parameter without the body's
// member makes a final version. An unknown key pair is refused before
// anything is recorded, and a draft whose source fails is a FAILED version.
func TestAccBundleV2DraftCreate(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")

		waited := global("app", "1.0.0")
		at := w.draftCreated("a draft that waits", w.create("releaser", "async=false",
			drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt", "libs-local/app/b.txt")...))), http.StatusCreated, waited)
		w.wantState("a draft that waits", waited, "DRAFT")
		w.draftHolds("a draft that waits", waited, map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"})
		w.refused("the signature of a draft", w.get("releaser", bundles+"/signatures/app/1.0.0"), http.StatusNotFound,
			"Path not found: "+storing+"/app/1.0.0/release-bundle.json.evd")
		statement := w.draftStatement(waited)
		if got, want := subjects(statement), []string{
			"artifacts/generic/app/a.txt libs-local " + sum("alpha"),
			"artifacts/generic/app/b.txt libs-local " + sum("beta"),
		}; !slices.Equal(got, want) {
			t.Fatalf("subjects %q, want %q", got, want)
		}
		p := statement.Predicate
		if !p.Draft || p.Timestamp != at || p.CreatedBy != "releaser" || p.ServiceID != instanceID || len(p.Sources) != 1 ||
			p.Sources[0].ID != 1 || !slices.Equal(p.Sources[0].Artifacts, []string{"libs-local/app/a.txt", "libs-local/app/b.txt"}) {
			t.Fatalf("predicate %+v, created %s", p, at)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(w.document(waited)), &doc); err != nil {
			t.Fatal(err)
		}
		created, err := time.Parse("2006-01-02T15:04:05.000Z", at)
		if err != nil {
			t.Fatal(err)
		}
		files, _ := doc["artifacts"].([]any)
		delete(doc, "statement")
		delete(doc, "artifacts")
		if !reflect.DeepEqual(doc, map[string]any{
			"created": at, "createdMillis": float64(created.UnixMilli()), "draft": true, "origin": "RLM",
			"createdBy": "releaser", "serviceId": instanceID,
		}) {
			t.Fatalf("the document's own members are %v", doc)
		}
		if len(files) != 2 || !reflect.DeepEqual(files[0], map[string]any{
			"path": "app", "name": "a.txt", "packageType": "generic", "packageArtifactRole": "STANDALONE", "sourceRepoKey": "libs-local",
			"sha256": sum("alpha"), "size": float64(5), "properties": []any{}, "sourceIds": []any{float64(1)},
			"sourceRepoPath": "libs-local/app/a.txt", "pathAndName": "app/a.txt",
		}) {
			t.Fatalf("the document's files are %v", files)
		}
		v, err := w.rel.Versions().Get(t.Context(), waited)
		if err != nil || v.KeyName != model.DefaultKeyName || v.ManifestSHA256 != "" || v.ArtifactCount != 2 || w.fileRows(waited) != 2 {
			t.Fatalf("the record is %+v (%v)", v, err)
		}
		if got := w.keyPairs(); len(got) != 0 {
			t.Fatalf("a draft made the key pairs %q", got)
		}

		queued := global("app", "2.0.0")
		w.draftCreated("a draft", w.create("releaser", "", drafted(fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...))),
			http.StatusOK, queued)
		w.wantState("before the copy", queued, "DRAFT")
		w.draftHolds("before the copy", queued, nil)
		w.drain()
		w.wantState("after the copy", queued, "DRAFT")
		w.draftHolds("after the copy", queued, map[string]string{"app/a.txt": "alpha"})

		final := global("app", "3.0.0")
		w.created("draft as a query parameter", w.create("releaser", "draft=true&async=false",
			fromArtifacts("app", "3.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated, final)
		w.wantState("draft as a query parameter", final, "COMPLETED")
		if w.statement(final).Predicate.Draft {
			t.Fatal("a draft query parameter made a draft")
		}

		w.refused("a draft for an unknown pair", w.create("releaser", "", drafted(fromArtifacts("app", "4.0.0", named("libs-local/app/a.txt")...)),
			"X-JFrog-Signing-Key-Name", "nope"), http.StatusNotFound, "Key-pair nope not found")
		const missing = "Release Bundle source artifact not found: libs-local:app/none.txt"
		w.refused("a draft of a missing file", w.create("releaser", "", drafted(fromArtifacts("app", "5.0.0", named("libs-local/app/none.txt")...))),
			http.StatusNotFound, missing)
		w.wantState("a draft of a missing file", global("app", "5.0.0"), "FAILED", missing)
		if got, want := w.versions(), []string{
			storing + "/app/1.0.0 DRAFT", storing + "/app/2.0.0 DRAFT", storing + "/app/3.0.0 COMPLETED", storing + "/app/5.0.0 FAILED",
		}; !slices.Equal(got, want) {
			t.Fatalf("versions %q, want %q", got, want)
		}

		// A file at the root of its repository has the path "", as captured.
		w.put("libs-local/root.txt", "root")
		rooted := global("app", "6.0.0")
		w.draftCreated("a draft of a root file", w.create("releaser", "async=false",
			drafted(fromArtifacts("app", "6.0.0", named("libs-local/root.txt")...))), http.StatusCreated, rooted)
		var top struct {
			Artifacts []map[string]any `json:"artifacts"`
		}
		if err := json.Unmarshal([]byte(w.document(rooted)), &top); err != nil {
			t.Fatal(err)
		}
		if len(top.Artifacts) != 1 || !reflect.DeepEqual(top.Artifacts[0], map[string]any{
			"path": "", "name": "root.txt", "packageType": "generic", "packageArtifactRole": "STANDALONE", "sourceRepoKey": "libs-local",
			"sha256": sum("root"), "size": float64(4), "properties": []any{}, "sourceIds": []any{float64(1)},
			"sourceRepoPath": "libs-local/root.txt", "pathAndName": "root.txt",
		}) {
			t.Fatalf("the document of a root file lists %v", top.Artifacts)
		}
		w.draftHolds("a draft of a root file", rooted, map[string]string{"root.txt": "root"})
	})
}

// TestAccBundleV2UpdateAddsSources: an update with a source of each of the
// five types answers 200 with draft true and, when it waited, the number of
// files it added; the draft then lists the old and the new files, and its
// document names every source, numbered on from the draft's own. Nothing
// is signed, and a signing header is not read, not even one that names a
// pair that does not exist.
func TestAccBundleV2UpdateAddsSources(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := packageWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.put("libs-local/q/c.txt", "gamma")
		w.put("libs-local/base/d.txt", "delta")
		w.put("libs-local/bin/a.bin;build.name=app;build.number=1", "artifact")
		w.publish("", "app", "1", runAt(0), []entry{{"a.bin", "artifact"}}, nil)
		w.created("the source bundle", w.create("admin", "async=false", fromArtifacts("base", "1.0.0", named("libs-local/base/d.txt")...)),
			http.StatusCreated, global("base", "1.0.0"))

		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("admin", "async=false", drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, k)
		want := []string{"libs-local/app/a.txt [1]"}
		for i, c := range []struct {
			name   string
			source map[string]any
			// waits is whether the update is sent with async=false, and so
			// answers its count.
			waits   bool
			headers []string
			row     string
		}{
			{"artifacts", artifactsOf("libs-local/app/b.txt"), true, nil, "libs-local/app/b.txt [2]"},
			{
				"aql",
				map[string]any{"source_type": "aql", "aql": `items.find({"repo":"libs-local","path":"q"})`},
				false,
				[]string{"X-JFrog-Signing-Key-Name", "nope"},
				"libs-local/q/c.txt [3]",
			},
			{"builds", map[string]any{"source_type": "builds", "builds": []map[string]any{build("app", "1")}}, true, nil, "libs-local/bin/a.bin [4]"},
			{
				"packages",
				map[string]any{"source_type": "packages", "packages": []map[string]any{pkg("npm-virtual", "npm", "lib", "1.0.0")}},
				true,
				[]string{"X-JFrog-Signing-Key-Name", "nope"},
				"npm-local/lib/-/lib-1.0.0.tgz [5]",
			},
			{
				"release_bundles",
				map[string]any{"source_type": "release_bundles", "release_bundles": []map[string]any{bundle("base", "1.0.0")}},
				false,
				nil, "libs-local/base/d.txt [6]",
			},
		} {
			before := w.fileRows(k)
			query, added := "", -1
			if c.waits {
				query = "async=false"
			}
			rec := w.update("admin", query, adding("app", "1.0.0", c.source), c.headers...)
			want = append(want, c.row)
			got := listed(w.rows(k))
			if c.waits {
				added = len(got) - before
			}
			w.updated("an update from "+c.name, rec, k, added)
			// The package may hold more than its tarball; the rest is as listed.
			got = slices.DeleteFunc(got, func(row string) bool { return strings.HasPrefix(row, "npm-local/") && !strings.Contains(row, ".tgz") })
			if !slices.Equal(got, want) || len(listed(w.rows(k))) <= before {
				t.Fatalf("after the update from %s the draft's files are %q, want %q", c.name, got, want)
			}
			w.wantState("after the update from "+c.name, k, "DRAFT")
			w.lacks("after the update from "+c.name, storing, k.ManifestPath())
			sources := w.draftStatement(k).Predicate.Sources
			if len(sources) != i+2 || sources[i+1].ID != i+2 {
				t.Fatalf("after the update from %s the sources are %+v", c.name, sources)
			}
		}
		w.drain()
		w.wantState("after the copies", k, "DRAFT")
		statement := w.draftStatement(k)
		var types []string
		for _, s := range statement.Predicate.Sources {
			types = append(types, s.Type)
		}
		if want := []string{
			bundlev2.SourceArtifacts, bundlev2.SourceArtifacts, bundlev2.SourceAQL, bundlev2.SourceBuilds, bundlev2.SourcePackages,
			bundlev2.SourceReleaseBundles,
		}; !slices.Equal(types, want) || len(statement.Subject) != w.fileRows(k) || !statement.Predicate.Draft {
			t.Fatalf("the sources are %q, want %q; %d subjects", types, want, len(statement.Subject))
		}
		for p, content := range map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta", "q/c.txt": "gamma", "bin/a.bin": "artifact", "base/d.txt": "delta"} {
			if got := w.stored(storing, k.Folder()+"/artifacts/generic/"+p); got != content {
				t.Fatalf("the draft stores %q at %s, want %q", got, p, content)
			}
		}
		if got := w.kept(k); !slices.Contains(got, "builds/"+buildInfo+"/"+artifactsapi.BuildDocumentPath("app", "1", runAt(0))) ||
			!slices.Contains(got, model.DraftName) || slices.Contains(got, model.ManifestName) {
			t.Fatalf("the draft keeps %q", got)
		}
		if v, err := w.rel.Versions().Get(t.Context(), k); err != nil || v.ManifestSHA256 != "" || v.ArtifactCount != w.fileRows(k) {
			t.Fatalf("the record is %+v (%v)", v, err)
		}
	})
}

// TestAccBundleV2UpdateCollisionFilterAndFailure: other content at a path
// the draft holds is refused in both modes; the same content from another
// repository is refused with manual, naming the held file where the draft
// stores it, and otherwise the file created later is kept; the same file
// again adds nothing. A refused update, one that adds nothing and a dry run
// leave the draft's status, rows, document and stored files as they were.
// Filters narrow the files the request adds and never a held one; the
// statement collects the filters of every update that added a file, as
// they were sent, and lists each source as sent.
func TestAccBundleV2UpdateCollisionFilterAndFailure(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		// The pauses keep the creation times apart, so that the order does
		// not rest on two writes in one millisecond.
		pause := func() { time.Sleep(50 * time.Millisecond) }
		w.put("libs-local/x/f.txt", "one")
		w.put("other-local/x/f.txt", "two")
		w.put("other-local/x/g.txt", "same")
		pause()
		w.put("libs-local/x/g.txt", "same")
		pause()
		w.put("fed-local/x/g.txt", "same")
		for p, content := range map[string]string{"logs/a.log": "log", "logs/b.txt": "text", "x/h.txt": "h", "x/i.txt": "i"} {
			w.put("libs-local/"+p, content)
		}
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("admin", "async=false",
			drafted(fromArtifacts("app", "1.0.0", named("libs-local/x/f.txt", "libs-local/x/g.txt")...))), http.StatusCreated, k)
		add := func(paths ...string) string { return adding("app", "1.0.0", artifactsOf(paths...)) }

		const (
			twoContents     = "Conflicting source artifact: x/f.txt; multiple binaries for the same package type and path"
			twoRepositories = "Conflicting source artifacts: multiple source repositories for the same package type and path: " +
				storing + "/app/1.0.0/artifacts/generic/x/g.txt vs other-local/x/g.txt"
		)
		fiftyOne := `[` + strings.Repeat(`{"path":"**/none"},`, 50) + `{"path":"**/none"}]`
		for _, c := range []struct {
			name, query, body string
			// status is 200 for an update that must add nothing.
			status int
			text   string
		}{
			{"other content, automatic", "", add("other-local/x/f.txt"), 400, twoContents},
			{"other content, manual", "conflict_resolution=manual", add("other-local/x/f.txt"), 400, twoContents},
			{"other content, without fail_fast", "fail_fast=false", add("other-local/x/f.txt", "libs-local/x/h.txt"), 400, twoContents},
			{"the same content from another repository, manual", "conflict_resolution=manual", add("other-local/x/g.txt"), 400, twoRepositories},
			{"the same content, created earlier", "async=false", add("other-local/x/g.txt"), 200, ""},
			{"the same file again", "async=false", add("libs-local/x/f.txt", "libs-local/x/g.txt"), 200, ""},
			{"a missing file", "", add("libs-local/x/none.txt"), 404, "Release Bundle source artifact not found: libs-local:x/none.txt"},
			{"a dry run", "dry_run=true", add("libs-local/x/h.txt"), 200, ""},
			{
				"filters that leave no file", "", member(add("libs-local/x/h.txt"), "filters", `{"excluded":[{"path":"libs-local/x/*"}]}`),
				404, nothingLeft,
			},
			{
				"filters without sources", "", `{"release_bundle_name":"app","release_bundle_version":"1.0.0","filters":{"included":[{"path":"**"}]}}`,
				400, "Bad request: ['Missing or empty 'add_sources' field']",
			},
			{
				"an empty list of sources", "", `{"release_bundle_name":"app","release_bundle_version":"1.0.0","add_sources":[]}`,
				400, "Bad request: ['Missing or empty 'add_sources' field']",
			},
			{"filters that are strings", "", member(add("libs-local/x/h.txt"), "filters", `{"included":["**"]}`), 400, notParsed},
			{
				"too many filters", "", member(add("libs-local/x/h.txt"), "filters", `{"excluded":`+fiftyOne+`}`), 400,
				"Bad request: [`The 'excluded' must not contain more than 50 items`]",
			},
		} {
			before := w.snapshot(k)
			rec := w.update("admin", c.query, c.body)
			switch {
			case c.status != http.StatusOK:
				w.refused(c.name, rec, c.status, c.text)
			case c.name == "a dry run":
				w.updated(c.name, rec, k, 1)
			default:
				w.updated(c.name, rec, k, 0)
			}
			if after := w.snapshot(k); !slices.Equal(after, before) {
				t.Fatalf("%s changed the draft:\n got %q\nwant %q", c.name, after, before)
			}
		}

		// The same content from a repository whose file was created later
		// takes the held file's place, and counts as added.
		w.updated("the same content, created later", w.update("admin", "async=false", add("fed-local/x/g.txt")), k, 1)
		if got := w.stored(storing, k.Folder()+"/artifacts/generic/x/g.txt"); got != "same" {
			t.Fatalf("the draft stores %q at x/g.txt", got)
		}
		// Three updates in a row: with filters, without the member, and
		// with filters that are empty. Then one whose filters hold an
		// empty member.
		w.updated("an update with filters", w.update("admin", "async=false",
			member(add("libs-local/logs/a.log", "libs-local/logs/b.txt"), "filters", `{"included":[{"path":"**/*.log"}]}`)), k, 1)
		w.updated("an update without filters", w.update("admin", "async=false", add("libs-local/logs/b.txt")), k, 1)
		w.updated("an update with empty filters", w.update("admin", "async=false", member(add("libs-local/x/h.txt"), "filters", `{}`)), k, 1)
		w.updated("an update with an empty member", w.update("admin", "async=false", member(add("libs-local/x/i.txt"), "filters",
			`{"included":[{"package_type":"generic","package_name":""}],"excluded":[{"path":"**/zzz"}]}`)), k, 1)
		if got, want := listed(w.rows(k)), []string{
			"libs-local/x/f.txt [1]", "fed-local/x/g.txt [2]", "libs-local/logs/a.log [3]", "libs-local/logs/b.txt [4]",
			"libs-local/x/h.txt [5]", "libs-local/x/i.txt [6]",
		}; !slices.Equal(got, want) {
			t.Fatalf("the draft's files are %q, want %q", got, want)
		}
		const filters = `"filters":{"included":[{"path":"**/*.log"},{"package_type":"generic","package_name":""}],"excluded":[{"path":"**/zzz"}]}`
		if doc := w.document(k); !strings.Contains(doc, filters) {
			t.Fatalf("the document lacks %s in %s", filters, doc)
		}
		sources := w.draftStatement(k).Predicate.Sources
		if len(sources) != 6 || sources[5].ID != 6 ||
			!slices.Equal(sources[2].Artifacts, []string{"libs-local/logs/a.log", "libs-local/logs/b.txt"}) {
			t.Fatalf("the sources are %+v", sources)
		}
		w.wantState("after the updates", k, "DRAFT")
		w.draftHolds("after the updates", k, map[string]string{
			"x/f.txt": "one", "x/g.txt": "same", "logs/a.log": "log", "logs/b.txt": "text", "x/h.txt": "h", "x/i.txt": "i",
		})
	})
}

// TestAccBundleV2Finalize: a finalize answers 200 with the time of the
// change. With async=false the version is then COMPLETED; without, it is
// STARTED until the queue has run, also when the draft's own copy was
// still queued, and ends COMPLETED with every file in place. The signed
// statement says draft false, carries the draft's creation time and
// verifies against the pair the header names, or else the pair the draft
// was created for; the unsigned document is gone. A body is not read. An
// unknown pair is 404 and leaves the draft as it was.
func TestAccBundleV2Finalize(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.pair("release-key")
		w.pair("other-key")
		files := map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"}
		draft := func(version, query string, headers ...string) (model.VersionKey, string) {
			t.Helper()
			k := global("app", version)
			status := http.StatusOK
			if query == "async=false" {
				status = http.StatusCreated
			}
			at := w.draftCreated("the draft "+version, w.create("releaser", query,
				drafted(fromArtifacts("app", version, named("libs-local/app/a.txt", "libs-local/app/b.txt")...)), headers...), status, k)
			return k, at
		}
		// final checks a finalized version that is COMPLETED.
		final := func(step string, k model.VersionKey, at, pairName string) {
			t.Helper()
			w.wantState(step, k, "COMPLETED")
			w.holds(step, k, files)
			w.lacks(step, k.Repository, k.DraftPath())
			statement := w.signedBy(k, pairName)
			if p := statement.Predicate; p.Draft || p.Timestamp != at || p.CreatedBy != "releaser" || len(p.Sources) != 1 || len(statement.Subject) != 2 {
				t.Fatalf("%s: the signed predicate is %+v, created %s", step, p, at)
			}
			v, err := w.rel.Versions().Get(t.Context(), k)
			if err != nil || v.KeyName != pairName || v.ManifestSHA256 != sum(w.stored(k.Repository, k.ManifestPath())) || v.ArtifactCount != 2 {
				t.Fatalf("%s: the record is %+v (%v)", step, v, err)
			}
			w.must(w.get("releaser", bundles+"/signatures/"+k.Name+"/"+k.Version), http.StatusOK)
			w.must(w.get("admin", "/artifactory/"+k.Repository+"/"+k.DraftPath()), http.StatusNotFound)
		}

		waited, at := draft("1.0.0", "async=false")
		w.finalized("a finalize that waits", w.finalize("releaser", waited, "async=false", ""), waited)
		final("a finalize that waits", waited, at, model.DefaultKeyName)

		// The draft's copy has not run: the finalize comes before it.
		queued, at := draft("2.0.0", "")
		w.draftHolds("before the finalize", queued, nil)
		w.finalized("a finalize before the copy", w.finalize("releaser", queued, "", "", "X-JFrog-Signing-Key-Name", "release-key"), queued)
		w.wantState("before the queue ran", queued, "STARTED")
		w.holds("before the queue ran", queued, nil)
		w.signedBy(queued, "release-key")
		w.drain()
		final("after the queue ran", queued, at, "release-key")

		// The pair the draft was created for signs when the finalize names
		// none; the body is not read.
		own, at := draft("3.0.0", "async=false", "X-JFrog-Signing-Key-Name", "release-key")
		w.refused("a finalize for an unknown pair", w.finalize("releaser", own, "", "", "X-JFrog-Signing-Key-Name", "nope"),
			http.StatusNotFound, "Key-pair nope not found")
		w.wantState("after a finalize for an unknown pair", own, "DRAFT")
		w.draftHolds("after a finalize for an unknown pair", own, files)
		w.finalized("a finalize with a body", w.finalize("releaser", own, "", "{}"), own)
		w.wantState("a finalize by default, after the draft's copy", own, "STARTED")
		w.drain()
		final("a finalize with the draft's pair", own, at, "release-key")

		other, at := draft("4.0.0", "async=false", "X-JFrog-Signing-Key-Name", "release-key")
		w.finalized("a finalize with another pair", w.finalize("releaser", other, "async=false", "", "X-JFrog-Signing-Key-Name", "other-key"), other)
		final("a finalize with another pair", other, at, "other-key")
	})
}

// TestAccBundleV2DraftRefusals: an update and a finalize of a version that
// is no draft, a finalized one included, answer 403 with the captured
// texts, and of one that is not recorded 404; a finalized version is not
// changed by either. The refusals of an update's form have their texts. A
// draft is no source of another bundle, which leaves a FAILED version; its
// document takes no property, its missing statement is 404 to one, and a
// client's delete of the document is refused.
func TestAccBundleV2DraftRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		add := func(name, version string) string { return adding(name, version, artifactsOf("libs-local/app/b.txt")) }

		final := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		w.refused("an update of a final version", w.update("releaser", "", add("app", "1.0.0")), http.StatusForbidden, notUpdatable)
		w.refused("a finalize of a final version", w.finalize("releaser", final, "", ""), http.StatusForbidden, notFinalizable)

		k := global("app", "2.0.0")
		w.draftCreated("the draft", w.create("releaser", "async=false", drafted(fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, k)
		const storage = "/artifactory/api/storage/" + storing + "/"
		w.refused("a property on the document", w.send(http.MethodPut, storage+k.DraftPath()+"?properties=team=core", "admin", ""),
			http.StatusBadRequest, storingProperty)
		w.must(w.send(http.MethodPut, storage+k.ManifestPath()+"?properties=team=core", "admin", ""), http.StatusNotFound)
		w.must(w.send(http.MethodDelete, "/artifactory/"+storing+"/"+k.DraftPath(), "admin", ""), http.StatusBadRequest)
		w.refused("a client's deploy over the document", w.send(http.MethodPut, "/artifactory/"+storing+"/"+k.DraftPath(), "admin", "other"),
			http.StatusBadRequest, item.StoringDeploy)
		record := w.object("the record of a draft", w.get("releaser", bundles+"/records/app/2.0.0"))
		if got := entries(t, "the record of a draft", record, "artifacts"); len(got) != 1 || got[0]["path"] != "app/a.txt" {
			t.Fatalf("the record of a draft lists %v", got)
		}

		const isDraft = "Cannot use a draft Release Bundle as a source bundle: " + storing + "/app/2.0.0"
		w.refused("a draft as a source, on a dry run", w.create("releaser", "dry_run=true", fromBundles("from", "dry", bundle("app", "2.0.0"))),
			http.StatusBadRequest, isDraft)
		w.refused("a draft as a source", w.create("releaser", "", fromBundles("from", "1.0.0", bundle("app", "2.0.0"))),
			http.StatusBadRequest, isDraft)
		w.wantState("a draft as a source", global("from", "1.0.0"), "FAILED", isDraft)
		w.refused("a draft as an added source", w.update("releaser", "", adding("app", "2.0.0",
			map[string]any{"source_type": "release_bundles", "release_bundles": []map[string]any{bundle("app", "2.0.0")}})),
			http.StatusBadRequest, isDraft)

		unknown := "Record not found, repository: " + storing + ", name: app, version: 9"
		w.refused("an update of an unknown version", w.update("releaser", "", add("app", "9")), http.StatusNotFound, unknown)
		// The version is looked up before a source is read: a source that
		// is not there is not what the answer tells.
		for _, query := range []string{"", "fail_fast=false", "dry_run=true"} {
			w.refused("an update of an unknown version from a missing file, with "+query,
				w.update("releaser", query, adding("app", "9", artifactsOf("libs-local/app/none.txt"))), http.StatusNotFound, unknown)
		}
		w.refused("a finalize of an unknown version", w.finalize("releaser", global("app", "9"), "", ""), http.StatusNotFound, unknown)
		for _, c := range []struct {
			name, query, body string
			text              string
		}{
			{"malformed JSON", "", `{"release_bundle_name":`, notParsed},
			{"no name", "", `{"release_bundle_version":"2.0.0","add_sources":[{"source_type":"aql","aql":"items.find()"}]}`, "Bad request: [`The 'release_bundle_name' must be non-null`]"},
			{"no version", "", `{"release_bundle_name":"app","add_sources":[{"source_type":"aql","aql":"items.find()"}]}`, "Bad request: [`The 'release_bundle_version' must be non-null`]"},
			{
				"neither a name nor a version", "", `{"add_sources":[{"source_type":"aql","aql":"items.find()"}]}`,
				"Bad request: [`The 'release_bundle_version' must be non-null`, `The 'release_bundle_name' must be non-null`]",
			},
			// add_sources is asked for before the version is looked up.
			{"no add_sources, of a draft", "", `{"release_bundle_name":"app","release_bundle_version":"2.0.0"}`, noAddSources},
			{"no add_sources, of an unknown version", "", `{"release_bundle_name":"app","release_bundle_version":"9"}`, noAddSources},
			{"empty add_sources, of an unknown version", "", `{"release_bundle_name":"app","release_bundle_version":"9","add_sources":[]}`, noAddSources},
			{"no add_sources, of a final version", "", `{"release_bundle_name":"app","release_bundle_version":"1.0.0"}`, noAddSources},
			{
				"an unknown conflict resolution", "conflict_resolution=zz", add("app", "2.0.0"),
				"Bad request: [`Supported values for the 'conflict_resolution' parameter include {automatic, manual}`]",
			},
		} {
			w.refused(c.name, w.update("releaser", c.query, c.body), http.StatusBadRequest, c.text)
		}

		w.wantState("after the refusals", k, "DRAFT")
		w.draftHolds("after the refusals", k, map[string]string{"app/a.txt": "alpha"})

		w.finalized("the finalize", w.finalize("releaser", k, "async=false", ""), k)
		envelope := w.stored(storing, k.ManifestPath())
		w.refused("a second finalize", w.finalize("releaser", k, "async=false", ""), http.StatusForbidden, notFinalizable)
		w.refused("an update of a finalized version", w.update("releaser", "async=false", add("app", "2.0.0")), http.StatusForbidden, notUpdatable)
		w.wantState("after the refused changes", k, "COMPLETED")
		w.holds("after the refused changes", k, map[string]string{"app/a.txt": "alpha"})
		if w.stored(storing, k.ManifestPath()) != envelope || w.fileRows(k) != 1 {
			t.Fatal("a refused change wrote to a finalized version")
		}
	})
}

// TestAccBundleV2DraftHoldsDeletedSource: a draft copies its files when
// they are added, so a source deleted while the draft is open is in the
// finalized version, whether the file came with the create or an update.
func TestAccBundleV2DraftHoldsDeletedSource(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("other-local/app/b.txt", "beta")
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("releaser", "", drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusOK, k)
		w.drain()
		w.updated("the update", w.update("releaser", "async=false", adding("app", "1.0.0", artifactsOf("other-local/app/b.txt"))), k, 1)
		files := map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"}
		w.draftHolds("before the sources are deleted", k, files)

		w.remove("libs-local/app/a.txt")
		w.remove("other-local/app/b.txt")
		for _, p := range []string{"libs-local/app/a.txt", "other-local/app/b.txt"} {
			w.must(w.get("admin", "/artifactory/"+p), http.StatusNotFound)
		}
		w.wantState("after the sources are deleted", k, "DRAFT")
		w.draftHolds("after the sources are deleted", k, files)

		w.finalized("the finalize", w.finalize("releaser", k, "async=false", ""), k)
		w.wantState("after the finalize", k, "COMPLETED")
		w.holds("after the finalize", k, files)
		if got, want := subjects(w.statement(k)), []string{
			"artifacts/generic/app/a.txt libs-local " + sum("alpha"),
			"artifacts/generic/app/b.txt other-local " + sum("beta"),
		}; !slices.Equal(got, want) {
			t.Fatalf("subjects %q, want %q", got, want)
		}
	})
}

// TestAccBundleV2UpdateConcurrent: two updates of one draft at once both
// apply, one after the other: the draft holds the files of both, and its
// document both sources under their own numbers.
func TestAccBundleV2UpdateConcurrent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		for p, content := range map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta", "app/c.txt": "gamma"} {
			w.put("libs-local/"+p, content)
		}
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("releaser", "async=false", drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, k)
		paths := []string{"libs-local/app/b.txt", "libs-local/app/c.txt"}
		answers := make([]*httptest.ResponseRecorder, len(paths))
		var wg sync.WaitGroup
		for i, p := range paths {
			wg.Go(func() { answers[i] = w.update("releaser", "async=false", adding("app", "1.0.0", artifactsOf(p))) })
		}
		wg.Wait()
		for i, rec := range answers {
			w.updated("the update of "+paths[i], rec, k, 1)
		}
		got := listed(w.rows(k))
		first := []string{"libs-local/app/a.txt [1]", "libs-local/app/b.txt [2]", "libs-local/app/c.txt [3]"}
		second := []string{"libs-local/app/a.txt [1]", "libs-local/app/c.txt [2]", "libs-local/app/b.txt [3]"}
		if !slices.Equal(got, first) && !slices.Equal(got, second) {
			t.Fatalf("the draft's files are %q, want %q or %q", got, first, second)
		}
		statement := w.draftStatement(k)
		sources := statement.Predicate.Sources
		if len(statement.Subject) != 3 || len(sources) != 3 || sources[0].ID != 1 || sources[1].ID != 2 || sources[2].ID != 3 ||
			len(sources[1].Artifacts) != 1 || len(sources[2].Artifacts) != 1 || sources[1].Artifacts[0] == sources[2].Artifacts[0] {
			t.Fatalf("the document's sources are %+v, with %d subjects", sources, len(statement.Subject))
		}
		w.wantState("after both updates", k, "DRAFT")
		w.draftHolds("after both updates", k, map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta", "app/c.txt": "gamma"})
		if v, err := w.rel.Versions().Get(t.Context(), k); err != nil || v.ArtifactCount != 3 {
			t.Fatalf("the record is %+v (%v)", v, err)
		}
	})
}

// slowSources is the source reads with a read of a file that waits, once
// armed, until the channel it was armed with is closed.
type slowSources struct {
	artifactsapi.BundleSources
	mu   sync.Mutex
	wait chan struct{}
}

func (s *slowSources) arm(wait chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wait = wait
}

func (s *slowSources) File(ctx context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	s.mu.Lock()
	wait := s.wait
	s.mu.Unlock()
	if wait != nil {
		<-wait
	}
	return s.BundleSources.File(ctx, repository, path) //nolint:wrapcheck // the port's own error
}

// TestAccBundleV2UpdateWaitTimesOut: an update and a finalize that wait
// longer than the module's UpdateWait for a draft another transaction
// holds answer 409 and change nothing, on every store. An update whose own
// work takes longer than the wait, with the draft free, completes: the
// limit is on taking the draft alone.
//
// The held draft is asked of the handlers directly, with the caller a
// request's authentication would give them. Over HTTP the request would not
// reach them on the in-memory store or on a one-connection SQLite: its
// authentication reads the same store, and waits for the transaction the
// test holds with nothing to end its wait.
func TestAccBundleV2UpdateWaitTimesOut(t *testing.T) {
	const wait = 200 * time.Millisecond
	overStores(t, func(t *testing.T, st harness.Store) {
		slow := &slowSources{}
		w := newWorld(t, st, func(d *releases.Deps) {
			d.UpdateWait = wait
			slow.BundleSources = d.BundleSources
			d.BundleSources = slow
		})
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("admin", "async=false", drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, k)
		before := w.snapshot(k)
		body := adding("app", "1.0.0", artifactsOf("libs-local/app/b.txt"))

		held, free, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- w.rel.Tx(context.WithoutCancel(t.Context()), func(ctx context.Context) error {
				_, err := w.rel.Versions().GetForUpdate(ctx, k)
				close(held)
				<-free
				return err
			})
		}()
		<-held
		_, _, api := w.module.HTTP()
		ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
		var decoded lifecyclegen.UpdateBundleVersionJSONRequestBody
		if err := json.Unmarshal([]byte(body), &decoded); err != nil {
			t.Fatal(err)
		}
		busy := "Release Bundle " + k.String() + " is being updated"
		conflict := func(step string, err error) {
			t.Helper()
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != http.StatusConflict || typed.Message != busy {
				t.Errorf("%s = %v, want 409 %q", step, err, busy)
			}
		}
		_, err := api.UpdateBundleVersion(ctx, lifecyclegen.UpdateBundleVersionRequestObject{Body: &decoded})
		conflict("an update of a held draft", err)
		_, err = api.FinalizeBundleVersion(ctx, lifecyclegen.FinalizeBundleVersionRequestObject{Name: k.Name, Version: k.Version})
		conflict("a finalize of a held draft", err)
		close(free)
		if err := <-done; err != nil {
			t.Fatalf("the transaction that held the draft: %v", err)
		}
		if after := w.snapshot(k); !slices.Equal(after, before) {
			t.Fatalf("the refused requests changed the draft:\n got %q\nwant %q", after, before)
		}

		// The update's own read of its source outlasts the wait.
		gate := make(chan struct{})
		slow.arm(gate)
		timer := time.AfterFunc(2*wait, func() { close(gate) })
		defer timer.Stop()
		started := time.Now()
		rec := w.update("admin", "async=false", body)
		slow.arm(nil)
		w.updated("an update whose own work outlasts the wait", rec, k, 1)
		if took := time.Since(started); took < 2*wait {
			t.Fatalf("the update answered after %s, before its source was read", took)
		}
		w.draftHolds("after the slow update", k, map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"})
	})
}

// TestAccBundleV2FinalizeConcurrent: of two finalizes of one draft at once
// one answers 200 and the other the captured 403, and the version is
// signed once: its record holds the digest of the statement stored.
func TestAccBundleV2FinalizeConcurrent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		k := global("app", "1.0.0")
		at := w.draftCreated("the draft", w.create("releaser", "async=false", drafted(fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, k)
		answers := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		for i := range answers {
			wg.Go(func() { answers[i] = w.finalize("releaser", k, "async=false", "") })
		}
		wg.Wait()
		winner := slices.IndexFunc(answers, func(rec *httptest.ResponseRecorder) bool { return rec.Code == http.StatusOK })
		if winner < 0 {
			t.Fatalf("neither finalize won: %d %s and %d %s", answers[0].Code, answers[0].Body, answers[1].Code, answers[1].Body)
		}
		w.finalized("the winner", answers[winner], k)
		w.refused("the loser", answers[1-winner], http.StatusForbidden, notFinalizable)
		w.drain()
		w.wantState("after both", k, "COMPLETED")
		w.holds("after both", k, map[string]string{"app/a.txt": "alpha"})
		statement := w.statement(k)
		v, err := w.rel.Versions().Get(t.Context(), k)
		if err != nil || v.ManifestSHA256 != sum(w.stored(storing, k.ManifestPath())) || statement.Predicate.Draft ||
			statement.Predicate.Timestamp != at {
			t.Fatalf("the record is %+v (%v), the predicate %+v", v, err, statement.Predicate)
		}
		if got := w.keyPairs(); !slices.Equal(got, []string{model.DefaultKeyName}) {
			t.Fatalf("key pairs %q", got)
		}
	})
}

// TestAccBundleV2DraftRights: an update and a finalize need Create on the
// bundle, and refuse a caller without it with 403 for a draft that exists
// and a version that does not alike, and a request without credentials
// with 401. A source the caller may not read answers as one that is not
// there, and leaves the draft as it was.
func TestAccBundleV2DraftRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/open/o.txt", "open")
		w.put("libs-local/open/p.txt", "public")
		w.put("libs-local/secret/s.txt", "secret")
		// narrow may create and read the bundle all, and no other.
		w.user("narrow")
		w.grant("narrow-bundles", accessapi.ResourceReleaseBundle, storing, "all/**", "narrow", accessapi.ActionRead|accessapi.ActionWrite)
		w.grant("narrow-reads", accessapi.ResourceArtifact, "libs-local", "**", "narrow", accessapi.ActionRead)
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("partial", "async=false", drafted(fromArtifacts("app", "1.0.0", named("libs-local/open/o.txt")...))),
			http.StatusCreated, k)
		before := w.snapshot(k)

		for _, version := range []string{"1.0.0", "9"} {
			body := adding("app", version, artifactsOf("libs-local/open/p.txt"))
			for _, user := range []string{"reader", "narrow"} {
				for _, query := range []string{"", "async=false", "dry_run=true"} {
					if rec := w.update(user, query, body); rec.Code != http.StatusForbidden {
						t.Fatalf("an update of %s by %s, with %q: %d %s", version, user, query, rec.Code, rec.Body)
					}
				}
				if rec := w.finalize(user, global("app", version), "", ""); rec.Code != http.StatusForbidden {
					t.Fatalf("a finalize of %s by %s: %d %s", version, user, rec.Code, rec.Body)
				}
			}
			w.must(w.update("", "", body), http.StatusUnauthorized)
			w.must(w.finalize("", global("app", version), "", ""), http.StatusUnauthorized)
		}
		w.refused("a source the caller may not read", w.update("partial", "", adding("app", "1.0.0", artifactsOf("libs-local/secret/s.txt"))),
			http.StatusNotFound, "Release Bundle source artifact not found: libs-local:secret/s.txt")
		if after := w.snapshot(k); !slices.Equal(after, before) {
			t.Fatalf("the refused requests changed the draft:\n got %q\nwant %q", after, before)
		}

		w.updated("an update by a caller with Create", w.update("partial", "async=false", adding("app", "1.0.0", artifactsOf("libs-local/open/p.txt"))), k, 1)
		w.finalized("a finalize by a caller with Create", w.finalize("partial", k, "async=false", ""), k)
		w.wantState("after the finalize", k, "COMPLETED")
		w.holds("after the finalize", k, map[string]string{"open/o.txt": "open", "open/p.txt": "public"})
	})
}

// TestAccBundleV2CreateFilters: filters on a create narrow the files of all
// its sources together, and the statement holds them as sent beside the
// sources as sent. The members of a condition must all match, the
// conditions of a list are alternatives, exclusion wins, and an empty
// condition matches every file. A path is an Ant pattern over the source
// repository and the path, and for a file of a source bundle over where
// that bundle stores it. Filters that leave no file answer 404 and leave a
// FAILED version; a list that is too long or holds strings is refused
// before anything is recorded.
func TestAccBundleV2CreateFilters(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.log", "log")
		w.put("other-local/web/c.txt", "gamma")
		w.created("the source bundle", w.create("admin", "async=false", fromArtifacts("base", "1.0.0", named("libs-local/app/a.txt", "libs-local/app/b.log")...)),
			http.StatusCreated, global("base", "1.0.0"))
		all := named("libs-local/app/a.txt", "libs-local/app/b.log", "other-local/web/c.txt")
		filtered := func(version, filters string) string {
			return member(fromArtifacts("app", version, all...), "filters", filters)
		}

		k := global("app", "1.0.0")
		sent := `{"included":[{"path":"libs-local/**"},{"sha256":"` + sum("gamma") + `","package_name":""}],"excluded":[{"path":"**/*.log","package_type":"generic"}]}`
		w.created("a create with filters", w.create("releaser", "async=false", filtered("1.0.0", sent)), http.StatusCreated, k)
		if got, want := listed(w.rows(k)), []string{"libs-local/app/a.txt [1]", "other-local/web/c.txt [1]"}; !slices.Equal(got, want) {
			t.Fatalf("the version's files are %q, want %q", got, want)
		}
		w.holds("a create with filters", k, map[string]string{"app/a.txt": "alpha", "web/c.txt": "gamma"})
		statement := w.statement(k)
		kept, err := json.Marshal(statement.Predicate.Filters)
		// The members of a condition are written in the statement's order.
		want := `{"included":[{"path":"libs-local/**"},{"package_name":"","sha256":"` + sum("gamma") + `"}],"excluded":[{"package_type":"generic","path":"**/*.log"}]}`
		if err != nil || string(kept) != want {
			t.Fatalf("the statement's filters are %s (%v), want %s", kept, err, want)
		}
		if got := statement.Predicate.Sources; len(got) != 1 ||
			!slices.Equal(got[0].Artifacts, []string{"libs-local/app/a.txt", "libs-local/app/b.log", "other-local/web/c.txt"}) ||
			len(statement.Subject) != 2 {
			t.Fatalf("the statement's sources are %+v", got)
		}

		every := []string{"libs-local/app/a.txt", "alpha", "libs-local/app/b.log", "log", "other-local/web/c.txt", "gamma"}
		dry := global("app", "dry")
		for name, c := range map[string]struct {
			filters string
			files   []string
		}{
			"an empty condition":            {`{"included":[{}]}`, every},
			"an empty path":                 {`{"included":[{"path":""}],"excluded":[]}`, every},
			"no condition":                  {`{}`, every},
			"the package type":              {`{"included":[{"package_type":"generic"}]}`, every},
			"a path below a repository":     {`{"included":[{"path":"libs-local/app/*"}]}`, every[:4]},
			"a path without its repository": {`{"excluded":[{"path":"app/*"},{"path":"*.log"}]}`, every},
			"a pattern in other case":       {`{"excluded":[{"path":"**/*.LOG"}]}`, every},
			"all members of a condition":    {`{"included":[{"path":"**/*.txt","sha256":"` + sum("alpha") + `"}]}`, every[:2]},
			"exclusion wins":                {`{"included":[{"path":"libs-local/**"}],"excluded":[{"path":"**/a.txt"}]}`, every[2:4]},
		} {
			w.previewed(name, w.create("releaser", "dry_run=true", filtered("dry", c.filters)), dry, "", c.files...)
		}
		fromBase := func(filters string) string {
			return member(fromBundles("app", "dry", bundle("base", "1.0.0")), "filters", filters)
		}
		w.previewed("a bundle's files, where it stores them",
			w.create("releaser", "dry_run=true", fromBase(`{"included":[{"path":"`+storing+`/base/1.0.0/artifacts/generic/app/*.txt"}]}`)),
			dry, "", "libs-local/app/a.txt", "alpha")
		w.refused("a bundle's files, by their source", w.create("releaser", "dry_run=true", fromBase(`{"included":[{"path":"libs-local/**"}]}`)),
			http.StatusNotFound, nothingLeft)
		for name, filters := range map[string]string{
			"a package type in capitals":    `{"included":[{"package_type":"Generic"}]}`,
			"a package name, of no package": `{"included":[{"package_name":"a"}]}`,
			"everything excluded":           `{"excluded":[{}]}`,
		} {
			w.refused(name, w.create("releaser", "dry_run=true", filtered("dry", filters)), http.StatusNotFound, nothingLeft)
		}
		w.refused("filters that leave no file", w.create("releaser", "", filtered("2.0.0", `{"included":[{"path":"**/none"}]}`)),
			http.StatusNotFound, nothingLeft)
		w.wantState("filters that leave no file", global("app", "2.0.0"), "FAILED", nothingLeft)

		fiftyOne := `[` + strings.Repeat(`{"path":"**/none"},`, 50) + `{"path":"**/none"}]`
		w.refused("too many included", w.create("releaser", "", filtered("3.0.0", `{"included":`+fiftyOne+`}`)), http.StatusBadRequest,
			"Bad request: [`The 'included' must not contain more than 50 items`]")
		w.refused("too many excluded", w.create("releaser", "", filtered("3.0.0", `{"excluded":`+fiftyOne+`}`)), http.StatusBadRequest,
			"Bad request: [`The 'excluded' must not contain more than 50 items`]")
		w.refused("filters that are strings", w.create("releaser", "", filtered("3.0.0", `{"included":["**"]}`)), http.StatusBadRequest, notParsed)
		if got, want := w.versions(), []string{
			storing + "/app/1.0.0 COMPLETED", storing + "/app/2.0.0 FAILED", storing + "/base/1.0.0 COMPLETED",
		}; !slices.Equal(got, want) {
			t.Fatalf("versions %q, want %q", got, want)
		}
	})
}

// TestAccBundleV2CreateDryRun: a create with dry_run=true answers 200 with
// the files the version would hold after the filters, each at its source,
// and their totals, with draft false whatever the request asks, the tag
// when one is sent and no creation time; the same whatever async says. It
// writes nothing: no version, no storing repository and no key pair. An
// existing version is 409, a missing source its 404 with nothing recorded,
// and an unknown key pair 404.
func TestAccBundleV2CreateDryRun(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("other-local/web/b.txt", "bravo!")
		before := w.repositories()
		k := global("app", "1.0.0")
		body := fromArtifacts("app", "1.0.0", named("other-local/web/b.txt", "libs-local/app/a.txt")...)
		both := []string{"other-local/web/b.txt", "bravo!", "libs-local/app/a.txt", "alpha"}
		for name, c := range map[string]struct {
			query, body, tag string
			files            []string
		}{
			"a dry run":              {"dry_run=true", body, "", both},
			"a dry run that waits":   {"dry_run=true&async=false", body, "", both},
			"a dry run of a draft":   {"dry_run=true", drafted(body), "", both},
			"a dry run with a tag":   {"dry_run=true", member(body, "tag", `"rc-1"`), "rc-1", both},
			"a dry run with filters": {"dry_run=true", member(body, "filters", `{"excluded":[{"path":"other-local/**"}]}`), "", both[2:]},
			"a dry run, manual":      {"dry_run=true&conflict_resolution=manual&fail_fast=false", body, "", both},
		} {
			w.previewed(name, w.create("releaser", c.query, c.body), k, c.tag, c.files...)
		}
		w.refused("a dry run for an unknown pair", w.create("releaser", "dry_run=true", body, "X-JFrog-Signing-Key-Name", "nope"),
			http.StatusNotFound, "Key-pair nope not found")
		w.refused("a dry run of a missing file", w.create("releaser", "dry_run=true", fromArtifacts("app", "1.0.0", named("libs-local/app/none.txt")...)),
			http.StatusNotFound, "Release Bundle source artifact not found: libs-local:app/none.txt")
		w.refused("a dry run whose filters leave no file",
			w.create("releaser", "dry_run=true", member(body, "filters", `{"included":[{"path":"**/none"}]}`)), http.StatusNotFound, nothingLeft)
		if got := w.versions(); len(got) != 0 {
			t.Fatalf("the dry runs left the versions %q", got)
		}
		if got := w.repositories(); !slices.Equal(got, before) {
			t.Fatalf("the dry runs left the repositories %q, want %q", got, before)
		}
		if got := w.keyPairs(); len(got) != 0 {
			t.Fatalf("the dry runs left the key pairs %q", got)
		}

		w.created("the version", w.create("releaser", "async=false", body), http.StatusCreated, k)
		w.refused("a dry run of a version that exists", w.create("releaser", "dry_run=true", body), http.StatusConflict,
			"Release Bundle version already exists: "+storing+"/app/1.0.0")
		w.wantState("after the dry run", k, "COMPLETED")
	})
}

// TestAccBundleV2FilterPaths: the slashes of a filter's path, as captured
// over a root file, a file in a folder and one below it. A pattern that
// starts with "/" matches nothing, an empty segment is dropped, and a
// pattern that ends in "/" matches only when what comes before the slash
// ends in "**". A pattern of many "**" is answered like any other.
func TestAccBundleV2FilterPaths(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/root.txt", "r")
		w.put("libs-local/x/f.txt", "ff")
		w.put("libs-local/x/y/g.txt", "ggg")
		body := fromArtifacts("app", "1.0.0", named("libs-local/root.txt", "libs-local/x/f.txt", "libs-local/x/y/g.txt")...)
		root, f, g := []string{"libs-local/root.txt", "r"}, []string{"libs-local/x/f.txt", "ff"}, []string{"libs-local/x/y/g.txt", "ggg"}
		every := slices.Concat(root, f, g)
		k := global("app", "1.0.0")
		for _, c := range []struct {
			pattern string
			files   []string
		}{
			{"libs-local/x/", nil},
			{"libs-local/x", nil},
			{"libs-local/", nil},
			{"/libs-local/x/f.txt", nil},
			{"/libs-local/x/**", nil},
			{"**/", every},
			{"libs-local/**/", every},
			{"libs-local//x/f.txt", f},
			{"**/**/f.txt", f},
			{"libs-local/x/**/f.txt", f},
			{"libs-local/X/**", nil},
			{"libs-local/x/**", slices.Concat(f, g)},
			{"libs-local/*", root},
			{strings.Repeat("**/x/", 40) + "none.txt", nil},
			{strings.Repeat("**/", 40) + "g.txt", g},
		} {
			step := "the path " + c.pattern
			filters, err := json.Marshal(map[string]any{"included": []map[string]string{{"path": c.pattern}}})
			if err != nil {
				t.Fatal(err)
			}
			rec := w.create("releaser", "dry_run=true", member(body, "filters", string(filters)))
			if c.files == nil {
				w.refused(step, rec, http.StatusNotFound, nothingLeft)
				continue
			}
			w.previewed(step, rec, k, "", c.files...)
		}
	})
}

// TestAccBundleV2FiltersBeforeCollisions: the filters are applied before
// two files of one path are compared. A create whose sources name one path
// in two repositories, one of them filtered out, is no collision, with
// automatic and with manual resolution; and a file an update adds at a
// path the draft holds with other content is no clash when the filters
// leave it out. Without the filters each is refused. Two clashes of an
// update with held files are answered one entry each with fail_fast=false
// and the first alone with fail_fast=true, and leave the draft as it was.
func TestAccBundleV2FiltersBeforeCollisions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/x/f.txt", "one")
		w.put("libs-local/y/g.txt", "uno")
		// Later by more than any store's clock rounds to, so that the
		// collision names other-local first.
		time.Sleep(50 * time.Millisecond)
		w.put("other-local/x/f.txt", "two")
		w.put("other-local/y/g.txt", "due")
		w.put("other-local/x/n1.txt", "new one")
		w.put("other-local/x/n2.txt", "new two")
		const (
			withoutOther = `{"excluded":[{"path":"other-local/x/f.txt"}]}`
			collision    = "Conflicting source artifacts: multiple source repositories for the same package type and path: " +
				"other-local/x/f.txt vs libs-local/x/f.txt"
			clashF = "Conflicting source artifact: x/f.txt; multiple binaries for the same package type and path"
			clashG = "Conflicting source artifact: y/g.txt; multiple binaries for the same package type and path"
		)

		// A create.
		both := func(version string) string {
			return fromArtifacts("made", version, named("libs-local/x/f.txt", "other-local/x/f.txt")...)
		}
		w.refused("a manual create without filters", w.create("releaser", "conflict_resolution=manual&dry_run=true", both("dry")),
			http.StatusBadRequest, collision)
		for i, query := range []string{"", "conflict_resolution=manual"} {
			k := global("made", strconv.Itoa(i))
			w.created("a create with "+query, w.create("releaser", strings.Trim("async=false&"+query, "&"), member(both(k.Version), "filters", withoutOther)),
				http.StatusCreated, k)
			if got, want := listed(w.rows(k)), []string{"libs-local/x/f.txt [1]"}; !slices.Equal(got, want) {
				t.Fatalf("a create with %q holds %q, want %q", query, got, want)
			}
			w.holds("a create with "+query, k, map[string]string{"x/f.txt": "one"})
		}

		// An update.
		k := global("app", "1.0.0")
		w.draftCreated("the draft", w.create("releaser", "async=false",
			drafted(fromArtifacts("app", "1.0.0", named("libs-local/x/f.txt", "libs-local/y/g.txt")...))), http.StatusCreated, k)
		held := []string{"libs-local/x/f.txt [1]", "libs-local/y/g.txt [1]"}
		stored := map[string]string{"x/f.txt": "one", "y/g.txt": "uno"}
		unchanged := func(step string) {
			t.Helper()
			if got := listed(w.rows(k)); !slices.Equal(got, held) {
				t.Fatalf("%s: the draft holds %q, want %q", step, got, held)
			}
			w.wantState(step, k, "DRAFT")
			w.draftHolds(step, k, stored)
		}
		clashing := adding("app", "1.0.0", artifactsOf("other-local/x/f.txt", "other-local/y/g.txt"))
		w.refusedEach("two clashes with fail_fast=false", w.update("releaser", "fail_fast=false", clashing), answer{400, clashF}, answer{400, clashG})
		unchanged("two clashes with fail_fast=false")
		for _, query := range []string{"fail_fast=true", "", "fail_fast=true&conflict_resolution=manual"} {
			w.refusedEach("two clashes with "+query, w.update("releaser", query, clashing), answer{400, clashF})
			unchanged("two clashes with " + query)
		}
		w.refusedEach("two clashes on a dry run", w.update("releaser", "fail_fast=false&dry_run=true", clashing), answer{400, clashF}, answer{400, clashG})

		for i, query := range []string{"", "conflict_resolution=manual"} {
			added := "other-local/x/n" + strconv.Itoa(i+1) + ".txt"
			body := adding("app", "1.0.0", artifactsOf("other-local/x/f.txt", added))
			w.refused("an update without filters, with "+query, w.update("releaser", query, body), http.StatusBadRequest, clashF)
			unchanged("an update without filters, with " + query)
			w.updated("an update with filters, with "+query, w.update("releaser", strings.Trim("async=false&"+query, "&"),
				member(body, "filters", withoutOther)), k, 1)
			held = append(held, added+" ["+strconv.Itoa(i+2)+"]")
			stored["x/n"+strconv.Itoa(i+1)+".txt"] = []string{"new one", "new two"}[i]
			if got := listed(w.rows(k)); !slices.Equal(got, held) {
				t.Fatalf("an update with filters, with %q: the draft holds %q, want %q", query, got, held)
			}
		}
	})
}
