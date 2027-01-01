package releases_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// sum is the SHA-256 of content, as a file's checksum is written.
func sum(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

// file names one artifact of a request, with the SHA-256 it must have when
// that is set.
type file struct{ path, sha256 string }

// named is the files at paths, none with a checksum.
func named(paths ...string) []file {
	out := make([]file, 0, len(paths))
	for _, p := range paths {
		out = append(out, file{path: p})
	}
	return out
}

// fromArtifacts is the body of a create of name/version from files.
func fromArtifacts(name, version string, files ...file) string {
	list := make([]map[string]string, 0, len(files))
	for _, f := range files {
		entry := map[string]string{"path": f.path}
		if f.sha256 != "" {
			entry["sha256"] = f.sha256
		}
		list = append(list, entry)
	}
	return createBody(name, version, "artifacts", map[string]any{"artifacts": list})
}

// fromAQL is the body of a create of name/version from a query.
func fromAQL(name, version, query string) string {
	return createBody(name, version, "aql", map[string]any{"aql": query})
}

func createBody(name, version, sourceType string, source any) string {
	// Marshal cannot fail: the body holds strings, lists and maps of them.
	b, _ := json.Marshal(map[string]any{
		"release_bundle_name": name, "release_bundle_version": version, "source_type": sourceType, "source": source,
	})
	return string(b)
}

func global(name, version string) model.VersionKey {
	return model.VersionKey{Repository: storing, Name: name, Version: version}
}

// created fails unless rec is status with the captured body of a create of
// k: the repository, the name, the version, draft false and a creation time
// in UTC with milliseconds, and nothing else. It returns the time.
func (w *world) created(step string, rec *httptest.ResponseRecorder, status int, k model.VersionKey) string {
	w.t.Helper()
	if rec.Code != status {
		w.t.Fatalf("%s: %d %s, want %d", step, rec.Code, rec.Body, status)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		w.t.Fatalf("%s: decode %s: %v", step, rec.Body, err)
	}
	at, _ := body["created"].(string)
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", at); err != nil || len(body) != 5 ||
		body["repository_key"] != k.Repository || body["release_bundle_name"] != k.Name ||
		body["release_bundle_version"] != k.Version || body["draft"] != false {
		w.t.Fatalf("%s: the answer is %s (%v)", step, rec.Body, err)
	}
	return at
}

// state reads the status of k as the administrator: the status word and the
// texts of its messages.
func (w *world) state(k model.VersionKey) (string, []string) {
	w.t.Helper()
	rec := w.must(w.status("admin", k.Name, k.Version, "repository_key="+k.Repository), http.StatusOK)
	var body struct {
		Status   string `json:"status"`
		Messages []struct {
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		w.t.Fatalf("decode %s: %v", rec.Body, err)
	}
	texts := make([]string, 0, len(body.Messages))
	for _, m := range body.Messages {
		texts = append(texts, m.Text)
	}
	return body.Status, texts
}

// wantState fails unless k has status and exactly the messages texts.
func (w *world) wantState(step string, k model.VersionKey, status string, texts ...string) {
	w.t.Helper()
	got, messages := w.state(k)
	if got != status || !slices.Equal(messages, texts) {
		w.t.Fatalf("%s: %s is %s %q, want %s %q", step, k, got, messages, status, texts)
	}
}

// stored returns the content at path of a storing repository, read through
// the port the releases module reads it with.
func (w *world) stored(repository, path string) string {
	w.t.Helper()
	rc, err := w.artifacts.BundleItems.Open(w.t.Context(), repository, path)
	if err != nil {
		w.t.Fatalf("open %s/%s: %v", repository, path, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// holds fails unless the version k keeps exactly the files given, each
// "<path without its repository>" mapped to its content, readable at
// <name>/<version>/artifacts/generic/<path>, beside its signed statement.
func (w *world) holds(step string, k model.VersionKey, files map[string]string) {
	w.t.Helper()
	w.holdsBeside(step, k, k.ManifestPath(), files)
}

// holdsBeside is holds for a version whose document is at path: the signed
// statement, or the unsigned document of a draft.
func (w *world) holdsBeside(step string, k model.VersionKey, path string, files map[string]string) {
	w.t.Helper()
	want := []string{path + " " + sum(w.stored(k.Repository, path))}
	for p, content := range files {
		at := k.Folder() + "/artifacts/generic/" + p
		if got := w.stored(k.Repository, at); got != content {
			w.t.Fatalf("%s: %s/%s holds %q, want %q", step, k.Repository, at, got, content)
		}
		want = append(want, at+" "+sum(content))
	}
	slices.Sort(want)
	got := slices.DeleteFunc(w.tree(k.Repository), func(entry string) bool { return !strings.HasPrefix(entry, k.Folder()+"/") })
	if !slices.Equal(got, want) {
		w.t.Fatalf("%s: %s holds %q, want %q", step, k, got, want)
	}
}

// fileRows is how many file rows the version k has.
func (w *world) fileRows(k model.VersionKey) int {
	w.t.Helper()
	_, total, err := w.rel.VersionFiles().List(w.t.Context(), k, port.Window{Limit: 1})
	if err != nil {
		w.t.Fatal(err)
	}
	return total
}

// TestAccBundleV2CreateFromArtifactsAndAQL: a create from named artifacts
// and one from an AQL query each make a version. With async=false the
// answer is 201 and the version is COMPLETED; without, it is 200, the
// version is STARTED with its signed statement already stored, and the
// queue's copy completes it. Either way the answer is the captured body,
// the statement verifies against the default key pair and lists the files
// in the order they were named with the caller and the request's source,
// and each file is stored under artifacts/<package type>/<path> with its
// source's bytes.
func TestAccBundleV2CreateFromArtifactsAndAQL(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.put("fed-local/web/c.txt", "gamma")

		app := global("app", "1.0.0")
		rec := w.create("releaser", "async=false", fromArtifacts("app", "1.0.0",
			file{"fed-local/web/c.txt", ""}, file{"libs-local/app/a.txt", sum("alpha")}))
		at := w.created("a create from artifacts", rec, http.StatusCreated, app)
		w.wantState("a create from artifacts", app, "COMPLETED")
		w.holds("a create from artifacts", app, map[string]string{"web/c.txt": "gamma", "app/a.txt": "alpha"})
		statement := w.statement(app)
		if got, want := subjects(statement), []string{
			"artifacts/generic/web/c.txt fed-local " + sum("gamma"),
			"artifacts/generic/app/a.txt libs-local " + sum("alpha"),
		}; !slices.Equal(got, want) {
			t.Fatalf("subjects %q, want %q", got, want)
		}
		p := statement.Predicate
		if p.Timestamp != at || p.CreatedBy != "releaser" || p.ServiceID != instanceID || p.Draft || len(p.Sources) != 1 ||
			p.Sources[0].ID != 1 || p.Sources[0].Type != bundlev2.SourceArtifacts ||
			!slices.Equal(p.Sources[0].Artifacts, []string{"fed-local/web/c.txt", "libs-local/app/a.txt"}) {
			t.Fatalf("predicate %+v, created %s", p, at)
		}
		v, err := w.rel.Versions().Get(t.Context(), app)
		if err != nil || v.KeyName != model.DefaultKeyName || v.CreatedBy != "releaser" || v.ArtifactCount != 2 ||
			v.ManifestSHA256 != sum(w.stored(storing, app.ManifestPath())) || w.fileRows(app) != 2 {
			t.Fatalf("the record is %+v (%v)", v, err)
		}

		const query = `items.find({"repo":"libs-local","path":"app"})`
		web := global("web", "2.0.0")
		at = w.created("a create from AQL", w.create("admin", "", fromAQL("web", "2.0.0", query)), http.StatusOK, web)
		w.wantState("before the copy", web, "STARTED")
		w.holds("before the copy", web, nil)
		statement = w.statement(web)
		w.drain()
		w.wantState("after the copy", web, "COMPLETED")
		w.holds("after the copy", web, map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"})
		got := subjects(statement)
		slices.Sort(got)
		if want := []string{
			"artifacts/generic/app/a.txt libs-local " + sum("alpha"),
			"artifacts/generic/app/b.txt libs-local " + sum("beta"),
		}; !slices.Equal(got, want) {
			t.Fatalf("subjects %q, want %q", got, want)
		}
		p = statement.Predicate
		if p.Timestamp != at || p.CreatedBy != "admin" || len(p.Sources) != 1 || p.Sources[0].Type != bundlev2.SourceAQL ||
			p.Sources[0].AQL != query {
			t.Fatalf("predicate %+v, created %s", p, at)
		}
		// The first version's copy was made by its request; its work item
		// found nothing to do.
		w.wantState("after the queue ran", app, "COMPLETED")
		if got, want := w.versions(), []string{storing + "/app/1.0.0 COMPLETED", storing + "/web/2.0.0 COMPLETED"}; !slices.Equal(got, want) {
			t.Fatalf("versions %q", got)
		}
		if got := w.keyPairs(); !slices.Equal(got, []string{model.DefaultKeyName}) {
			t.Fatalf("key pairs %q", got)
		}
	})
}

// TestAccBundleV2CreateRefusals: each refusal of a request's form answers
// with its status and text, the captured ones and those that follow their
// form, and so does an unknown key pair; none leaves a version, a storing
// repository or a key pair.
func TestAccBundleV2CreateRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		valid := fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)
		source := `"source_type":"artifacts","source":{"artifacts":[{"path":"libs-local/app/a.txt"}]}`
		long := strings.Repeat("a", 256)
		const (
			badName   = "Bad request: [`Release Bundle name must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | digits}`]"
			badSource = "Bad request: [`Supported values for 'source_type': {aql, builds, artifacts, release_bundles, packages}`]"
			badTag    = "Bad request: [`Release Bundle tag must not contain spaces or special characters`]"
			longTag   = "Bad request: [`Release Bundle tag must be less than or equal to 128 characters`]"
			badJSON   = "An error has occurred while attempting to parse the sent JSON"
		)
		for _, c := range []struct {
			name, query, body string
			headers           []string
			status            int
			text              string
		}{
			{"malformed JSON", "", `{"release_bundle_name":`, nil, 400, badJSON},
			{"a name that is no string", "", `{"release_bundle_name":7,"release_bundle_version":"1",` + source + `}`, nil, 400, badJSON},
			{"no name", "", `{"release_bundle_version":"1",` + source + `}`, nil, 400, "Bad request: [`The 'release_bundle_name' must be non-null`]"},
			{"no version", "", `{"release_bundle_name":"app",` + source + `}`, nil, 400, "Bad request: [`The 'release_bundle_version' must be non-null`]"},
			{"a blank query", "", fromAQL("app", "1", " "), nil, 400, "Bad request: [`The 'aql' must be non-blank`]"},
			{"a bad name", "", fromArtifacts("-app", "1", named("libs-local/app/a.txt")...), nil, 400, badName},
			{"a name with a space", "", fromArtifacts("my app", "1", named("libs-local/app/a.txt")...), nil, 400, badName},
			{"a name too long", "", fromArtifacts(long, "1", named("libs-local/app/a.txt")...), nil, 400, badName},
			{
				"a bad version", "", fromArtifacts("app", "1/0", named("libs-local/app/a.txt")...), nil, 400,
				"Bad request: [`Release Bundle version must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | + | digits}`]",
			},
			{"an unknown source type", "", createBody("app", "1", "files", map[string]any{}), nil, 400, badSource},
			{"no source type", "", `{"release_bundle_name":"app","release_bundle_version":"1"}`, nil, 400, badSource},
			{
				"an empty list of sources", "", `{"release_bundle_name":"app","release_bundle_version":"1","sources":[]}`, nil, 400,
				"Bad request: [`The 'sources' must not be empty`]",
			},
			{
				"a list of sources beside a source", "",
				`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"aql","aql":"items.find()"}],` + source + `}`,
				nil, 400, "Bad request: [`Only one of 'sources' and 'source_type' may be given`]",
			},
			{
				"a list with an unknown source type", "",
				`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"files"}]}`, nil, 400, badSource,
			},
			{
				"an unknown conflict resolution", "conflict_resolution=newest", valid, nil, 400,
				"Bad request: [`Supported values for the 'conflict_resolution' parameter include {automatic, manual}`]",
			},

			{"a bad tag", "", `{"release_bundle_name":"app","release_bundle_version":"1","tag":"a b",` + source + `}`, nil, 400, badTag},
			{
				"a tag too long", "",
				`{"release_bundle_name":"app","release_bundle_version":"1","tag":"` + long[:129] + `",` + source + `}`, nil, 400, longTag,
			},
			{"an unknown key pair", "async=false", valid, []string{"X-JFrog-Signing-Key-Name", "nope"}, 404, "Key-pair nope not found"},
			{"an unknown key pair, on a dry run", "dry_run=true", valid, []string{"X-JFrog-Signing-Key-Name", "nope"}, 404, "Key-pair nope not found"},
		} {
			w.refused(c.name, w.create("admin", c.query, c.body, c.headers...), c.status, c.text)
		}
		if got := w.versions(); len(got) != 0 {
			t.Fatalf("the refusals left the versions %q", got)
		}
		if got := w.storingRepositories(); len(got) != 0 {
			t.Fatalf("the refusals left the storing repositories %q", got)
		}
		if got := w.keyPairs(); len(got) != 0 {
			t.Fatalf("the refusals left the key pairs %q", got)
		}
	})
}

// TestAccBundleV2CreateFailedVersion: a create whose sources cannot make a
// version answers the failure and leaves a FAILED version whose status
// read carries the text, with no file, no signed statement and no digest.
// That version blocks its name and version: a second create, with sources
// that would do, answers 409.
func TestAccBundleV2CreateFailedVersion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		valid := named("libs-local/app/a.txt")
		for i, c := range []struct {
			name, user, body string
			status           int
			text             string
		}{
			{
				"a missing artifact", "releaser", fromArtifacts("app", "v0", named("libs-local/app/none.txt")...), 404,
				"Release Bundle source artifact not found: libs-local:app/none.txt",
			},
			{
				"a missing repository", "releaser", fromArtifacts("app", "v1", named("nowhere/app/a.txt")...), 404,
				"Release Bundle source artifact not found: nowhere:app/a.txt",
			},
			{
				"another SHA-256", "releaser", fromArtifacts("app", "v2", file{"libs-local/app/a.txt", sum("beta")}), 400,
				"Invalid source artifact: libs-local/app/a.txt; mismatched checksums",
			},
			{
				"a query that matches nothing", "releaser", fromAQL("app", "v3", `items.find({"repo":"libs-local","name":"none.txt"})`), 404,
				"Source artifacts not found",
			},
			{"no artifact", "releaser", fromArtifacts("app", "v4"), 404, "Source artifacts not found"},
			{
				"a remote repository", "admin", fromArtifacts("app", "v5", named("up/x.txt")...), 400,
				"Invalid source artifact: up/x.txt; only local and federated repositories can be a source",
			},
			{
				"a folder", "releaser", fromArtifacts("app", "v6", named("libs-local/app")...), 404,
				"Release Bundle source artifact not found: libs-local:app",
			},
		} {
			k := global("app", "v"+string(rune('0'+i)))
			w.refused(c.name, w.create(c.user, "async=false", c.body), c.status, c.text)
			w.wantState(c.name, k, "FAILED", c.text)
			v, err := w.rel.Versions().Get(t.Context(), k)
			if err != nil || v.ManifestSHA256 != "" || v.KeyName != "" || v.ArtifactCount != 0 || w.fileRows(k) != 0 {
				t.Fatalf("%s: the record is %+v (%v) with %d files", c.name, v, err, w.fileRows(k))
			}
			w.refused(c.name+", created again", w.create("admin", "async=false", fromArtifacts(k.Name, k.Version, valid...)),
				http.StatusConflict, "Release Bundle version already exists: "+k.String())
			w.wantState(c.name+", created again", k, "FAILED", c.text)
		}

		// One text answers every query the engine refuses, and the version keeps it.
		k := global("app", "bad-query")
		w.refused("a query that does not parse", w.create("admin", "", fromAQL(k.Name, k.Version, `items.find(`)),
			http.StatusBadRequest, "Invalid AQL query for Release Bundle creation")
		w.wantState("a query that does not parse", k, "FAILED", "Invalid AQL query for Release Bundle creation")

		if got := w.tree(storing); len(got) != 0 {
			t.Fatalf("the failed versions left %q in the storing repository", got)
		}
		w.drain()
		if got := w.versions(); len(got) != 8 || slices.ContainsFunc(got, func(v string) bool { return !strings.HasSuffix(v, " FAILED") }) {
			t.Fatalf("versions %q", got)
		}
	})
}

// TestAccBundleV2CreateConflict: a version that exists answers 409 to a
// create with the same content, with other content and with a source that
// does not exist, and is unchanged by each. Of two creates of one version
// made at once, one answers 201 and the other 409, and the version is the
// winner's.
func TestAccBundleV2CreateConflict(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		app := global("app", "1.0.0")
		w.created("the first create", w.create("releaser", "async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)),
			http.StatusCreated, app)
		envelope := w.stored(storing, app.ManifestPath())
		const exists = "Release Bundle version already exists: release-bundles-v2/app/1.0.0"
		for name, body := range map[string]string{
			"the same content":             fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...),
			"other content":                fromArtifacts("app", "1.0.0", named("libs-local/app/b.txt")...),
			"a source that does not exist": fromArtifacts("app", "1.0.0", named("libs-local/app/none.txt")...),
			"a query that matches nothing": fromAQL("app", "1.0.0", `items.find({"name":"none.txt"})`),
		} {
			for _, query := range []string{"", "async=false", "dry_run=true", "fail_fast=false"} {
				w.refused(name+" with "+query, w.create("releaser", query, body), http.StatusConflict, exists)
			}
		}
		w.wantState("after the refused creates", app, "COMPLETED")
		w.holds("after the refused creates", app, map[string]string{"app/a.txt": "alpha"})
		if w.stored(storing, app.ManifestPath()) != envelope {
			t.Fatal("a refused create changed the signed statement")
		}

		// Two creates of one version at once, with different content.
		pair := global("pair", "1.0.0")
		bodies := []string{
			fromArtifacts("pair", "1.0.0", named("libs-local/app/a.txt")...),
			fromArtifacts("pair", "1.0.0", named("libs-local/app/b.txt")...),
		}
		answers := make([]*httptest.ResponseRecorder, len(bodies))
		var wg sync.WaitGroup
		for i, body := range bodies {
			wg.Go(func() { answers[i] = w.create("releaser", "async=false", body) })
		}
		wg.Wait()
		winner := slices.IndexFunc(answers, func(rec *httptest.ResponseRecorder) bool { return rec.Code == http.StatusCreated })
		if winner < 0 {
			t.Fatalf("neither create won: %d %s and %d %s", answers[0].Code, answers[0].Body, answers[1].Code, answers[1].Body)
		}
		w.created("the winner", answers[winner], http.StatusCreated, pair)
		w.refused("the loser", answers[1-winner], http.StatusConflict, "Release Bundle version already exists: release-bundles-v2/pair/1.0.0")
		w.drain()
		w.wantState("the pair's version", pair, "COMPLETED")
		w.holds("the pair's version", pair, map[string]string{[]string{"app/a.txt", "app/b.txt"}[winner]: []string{"alpha", "beta"}[winner]})
		if got := subjects(w.statement(pair)); len(got) != 1 {
			t.Fatalf("the pair's version lists %q", got)
		}
	})
}

// TestAccBundleV2CreateCollision: when two repositories supply one path,
// the version holds the file created later and the create answers 201:
// with different content, with equal content, with fail_fast=false and
// from an AQL query alike, in whichever order the files are named. With
// conflict_resolution=manual the create answers 400 naming both
// repositories, the kept one first, and leaves a FAILED version, with
// different content and with equal. A file that an AQL query selects from
// a remote repository's cache is refused by its name. A file that is
// deployed again keeps the time it was created, and so its place.
func TestAccBundleV2CreateCollision(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		// Later by more than any store's clock rounds to, so that the
		// order of creation decides and not the order of the names.
		w.put("libs-local/x/f.txt", "one")
		w.put("libs-local/y/g.txt", "same")
		time.Sleep(50 * time.Millisecond)
		w.put("other-local/x/f.txt", "two")
		w.put("other-local/y/g.txt", "same")

		const query = `items.find({"$or":[{"repo":"libs-local"},{"repo":"other-local"}],"path":"x","name":"f.txt"})`
		for i, c := range []struct {
			name, query, body string
			path, content     string
		}{
			{"different content", "", fromArtifacts("c", "0", named("other-local/x/f.txt", "libs-local/x/f.txt")...), "x/f.txt", "two"},
			{"the later one named last", "", fromArtifacts("c", "1", named("libs-local/x/f.txt", "other-local/x/f.txt")...), "x/f.txt", "two"},
			{"equal content", "", fromArtifacts("c", "2", named("other-local/y/g.txt", "libs-local/y/g.txt")...), "y/g.txt", "same"},
			{"fail_fast=false", "&fail_fast=false", fromArtifacts("c", "3", named("other-local/x/f.txt", "libs-local/x/f.txt")...), "x/f.txt", "two"},
			{"an AQL query", "", fromAQL("c", "4", query), "x/f.txt", "two"},
			{"automatic, when asked for", "&conflict_resolution=automatic", fromArtifacts("c", "5", named("other-local/x/f.txt", "libs-local/x/f.txt")...), "x/f.txt", "two"},
		} {
			k := global("c", string(rune('0'+i)))
			w.created(c.name, w.create("admin", "async=false"+c.query, c.body), http.StatusCreated, k)
			w.holds(c.name, k, map[string]string{c.path: c.content})
			want := []string{"artifacts/generic/" + c.path + " other-local " + sum(c.content)}
			if got := subjects(w.statement(k)); !slices.Equal(got, want) {
				t.Fatalf("%s: subjects %q, want %q", c.name, got, want)
			}
		}

		const conflict = "Conflicting source artifacts: multiple source repositories for the same package type and path: "
		for i, c := range []struct{ name, body, text string }{
			{
				"manual, different content", fromArtifacts("m", "0", named("libs-local/x/f.txt", "other-local/x/f.txt")...),
				conflict + "other-local/x/f.txt vs libs-local/x/f.txt",
			},
			{
				"manual, the later one named first", fromArtifacts("m", "1", named("other-local/x/f.txt", "libs-local/x/f.txt")...),
				conflict + "other-local/x/f.txt vs libs-local/x/f.txt",
			},
			{
				"manual, equal content", fromArtifacts("m", "2", named("libs-local/y/g.txt", "other-local/y/g.txt")...),
				conflict + "other-local/y/g.txt vs libs-local/y/g.txt",
			},
			{"manual, an AQL query", fromAQL("m", "3", query), conflict + "other-local/x/f.txt vs libs-local/x/f.txt"},
		} {
			k := global("m", string(rune('0'+i)))
			w.refused(c.name, w.create("admin", "async=false&conflict_resolution=manual", c.body), http.StatusBadRequest, c.text)
			w.wantState(c.name, k, "FAILED", c.text)
			if w.fileRows(k) != 0 {
				t.Fatalf("%s: the failed version has files", c.name)
			}
		}
		// manual changes nothing when no path is supplied twice.
		single := global("m", "single")
		w.created("manual without a collision", w.create("admin", "async=false&conflict_resolution=manual",
			fromArtifacts("m", "single", named("libs-local/x/f.txt", "other-local/y/g.txt")...)), http.StatusCreated, single)
		w.holds("manual without a collision", single, map[string]string{"x/f.txt": "one", "y/g.txt": "same"})

		// A redeploy moves the time a file was last deployed and not the
		// time it was created: libs-local's files, created first and now
		// deployed last, with other content and with the same, still lose.
		time.Sleep(50 * time.Millisecond)
		w.put("libs-local/x/f.txt", "three")
		w.put("libs-local/y/g.txt", "same")
		for i, c := range []struct{ name, path, content string }{
			{"the file created first, redeployed with other content", "x/f.txt", "two"},
			{"the file created first, redeployed with the same content", "y/g.txt", "same"},
		} {
			k := global("r", string(rune('0'+i)))
			w.created(c.name, w.create("admin", "async=false",
				fromArtifacts("r", k.Version, named("other-local/"+c.path, "libs-local/"+c.path)...)), http.StatusCreated, k)
			w.holds(c.name, k, map[string]string{c.path: c.content})
			if got, want := subjects(w.statement(k)), []string{"artifacts/generic/" + c.path + " other-local " + sum(c.content)}; !slices.Equal(got, want) {
				t.Fatalf("%s: subjects %q, want %q", c.name, got, want)
			}
		}
		w.refused("manual, after the redeploy", w.create("admin", "conflict_resolution=manual&dry_run=true",
			fromArtifacts("r", "manual", named("libs-local/x/f.txt", "other-local/x/f.txt")...)), http.StatusBadRequest,
			conflict+"other-local/x/f.txt vs libs-local/x/f.txt")

		// Nothing deploys into a cache, so the cached file is stored directly.
		if _, err := st.Items().Put(t.Context(), support.Item{
			RepoKey: "up", Cached: true, Path: kernel.RootPath, Name: "cached.txt",
		}); err != nil {
			t.Fatal(err)
		}
		cached := global("cached", "1.0.0")
		const refusal = "Invalid source artifact: up-cache/cached.txt; only local and federated repositories can be a source"
		w.refused("a cached file", w.create("admin", "async=false", fromAQL("cached", "1.0.0", `items.find({"repo":"up-cache"})`)),
			http.StatusBadRequest, refusal)
		w.wantState("a cached file", cached, "FAILED", refusal)
	})
}

// TestAccBundleV2CreateFailFastAndDryRun: a dry run answers 200 with the
// files a create would hold, for a request that would succeed, and the
// source's own refusal for one that would not; it stores no version, not
// even a FAILED one, no file, no storing repository and no key pair, and
// does not report an unknown project. With fail_fast=false each failing
// source is an entry of the answer, as it is of a create's; by default the
// first failure ends the request. Two files of one source that are not
// there answer the first alone, whatever fail_fast says.
func TestAccBundleV2CreateFailFastAndDryRun(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		before := w.repositories()
		nothing := func(step string) {
			t.Helper()
			if got := w.versions(); len(got) != 0 {
				t.Fatalf("%s left the versions %q", step, got)
			}
			if got := w.repositories(); !slices.Equal(got, before) {
				t.Fatalf("%s left the repositories %q, want %q", step, got, before)
			}
			if got := w.keyPairs(); len(got) != 0 {
				t.Fatalf("%s left the key pairs %q", step, got)
			}
			if _, err := w.queue.RunDue(t.Context(), bundlev2.SnapshotKind); err != nil {
				t.Fatal(err)
			}
		}
		good := fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)
		for _, query := range []string{"dry_run=true", "dry_run=true&async=false", "dry_run=true&fail_fast=false&conflict_resolution=manual"} {
			w.previewed("a dry run with "+query, w.create("releaser", query, good), global("app", "1.0.0"), "", "libs-local/app/a.txt", "alpha")
			nothing("a dry run with " + query)
		}
		w.previewed("a dry run for an unknown project", w.create("admin", "dry_run=true&project=nowhere", good),
			model.VersionKey{Repository: "nowhere-release-bundles-v2", Name: "app", Version: "1.0.0"}, "", "libs-local/app/a.txt", "alpha")
		nothing("a dry run for an unknown project")
		const missing = "Release Bundle source artifact not found: libs-local:app/none.txt"
		w.refused("a dry run of a missing artifact",
			w.create("releaser", "dry_run=true", fromArtifacts("app", "1.0.0", named("libs-local/app/none.txt")...)), http.StatusNotFound, missing)
		nothing("a dry run of a missing artifact")

		const mismatch = "Invalid source artifact: libs-local/app/a.txt; mismatched checksums"
		wrong := []file{{"libs-local/app/a.txt", sum("beta")}, {"libs-local/app/a.txt", sum("alpha")}, {"libs-local/app/a.txt", sum("gamma")}}
		w.refusedEach("every failure, on a dry run", w.create("releaser", "dry_run=true&fail_fast=false", fromArtifacts("app", "1.0.0", wrong...)),
			answer{400, mismatch}, answer{400, mismatch})
		nothing("a dry run of two failures")
		for _, query := range []string{"dry_run=true", "dry_run=true&fail_fast=true"} {
			w.refused("the first failure, on a dry run with "+query, w.create("releaser", query, fromArtifacts("app", "1.0.0", wrong...)),
				http.StatusBadRequest, mismatch)
			nothing("a dry run of the first failure")
		}
		// Two files of one source that are not there: one answer, whatever
		// fail_fast says.
		absent := named("libs-local/app/none.txt", "libs-local/app/gone.txt")
		for _, query := range []string{"dry_run=true", "dry_run=true&fail_fast=true", "dry_run=true&fail_fast=false"} {
			w.refused("two missing files with "+query, w.create("releaser", query, fromArtifacts("app", "1.0.0", absent...)), http.StatusNotFound, missing)
			nothing("a dry run of two missing files")
		}
	})
}

// fromSources is the body of a create of name/version from a list of
// sources, each an entry as artifactsOf gives one.
func fromSources(name, version string, sources ...map[string]any) string {
	// Marshal cannot fail: the body holds strings, lists and maps of them.
	b, _ := json.Marshal(map[string]any{"release_bundle_name": name, "release_bundle_version": version, "sources": sources})
	return string(b)
}

// TestAccBundleV2FailFast: with fail_fast=false a create answers one entry
// for each failing source, each with its own status, under the first
// one's, and leaves a FAILED version with one message that holds every
// text after its status: for two source versions that are not there, two
// wrong checksums and two manual collisions. With fail_fast=true, and by
// default, it answers the first alone, and a single failure is told
// without its status before it. A named file or a build that is not there
// ends the check and is answered alone, whatever fail_fast says and
// whatever failed before it.
func TestAccBundleV2FailFast(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/x/f.txt", "one")
		w.put("libs-local/y/g.txt", "same")
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		// Later by more than any store's clock rounds to, so that the
		// collision names other-local first.
		time.Sleep(50 * time.Millisecond)
		w.put("other-local/x/f.txt", "two")
		w.put("other-local/y/g.txt", "same")

		bundlesOf := func(refs ...map[string]any) map[string]any {
			return map[string]any{"source_type": "release_bundles", "release_bundles": refs}
		}
		buildsOf := func(refs ...map[string]any) map[string]any {
			return map[string]any{"source_type": "builds", "builds": refs}
		}
		checked := func(path, sha string) map[string]any {
			return map[string]any{"source_type": "artifacts", "artifacts": []map[string]string{{"path": path, "sha256": sha}}}
		}
		const (
			noVersion = "Input source not found: " + storing + "/gone/"
			noFile    = "Release Bundle source artifact not found: libs-local:app/none"
			noBuild   = "Build not found, name: nope, number: 1, repository: artifactory-build-info, started: null"
			wrongSum  = "; mismatched checksums"
			collision = "Conflicting source artifacts: multiple source repositories for the same package type and path: "
		)
		missingVersions := bundlesOf(bundle("gone", "1"), bundle("gone", "2"))
		for i, c := range []struct {
			name, query string
			sources     []map[string]any
			// each is the answer with fail_fast=false. fast is the answer
			// with fail_fast=true and by default, when it is not each's
			// first entry: the first failure in the request's order.
			each []answer
			fast answer
		}{
			{
				"two source versions that are not there", "",
				[]map[string]any{missingVersions},
				[]answer{{404, noVersion + "1"}, {404, noVersion + "2"}},
				answer{},
			},
			{
				"two wrong checksums in two sources", "",
				[]map[string]any{checked("libs-local/app/a.txt", sum("zeta")), checked("libs-local/app/b.txt", sum("zeta"))},
				[]answer{
					{400, "Invalid source artifact: libs-local/app/a.txt" + wrongSum},
					{400, "Invalid source artifact: libs-local/app/b.txt" + wrongSum},
				},
				answer{},
			},
			{
				"two manual collisions", "conflict_resolution=manual",
				[]map[string]any{artifactsOf("libs-local/x/f.txt", "other-local/x/f.txt", "libs-local/y/g.txt", "other-local/y/g.txt")},
				[]answer{
					{400, collision + "other-local/x/f.txt vs libs-local/x/f.txt"},
					{400, collision + "other-local/y/g.txt vs libs-local/y/g.txt"},
				},
				answer{},
			},
			{
				"failures of two statuses, under the first one's", "",
				[]map[string]any{checked("libs-local/app/a.txt", sum("zeta")), bundlesOf(bundle("gone", "1"))},
				[]answer{{400, "Invalid source artifact: libs-local/app/a.txt" + wrongSum}, {404, noVersion + "1"}},
				answer{},
			},
			{"one failure", "", []map[string]any{bundlesOf(bundle("gone", "1"))}, []answer{{404, noVersion + "1"}}, answer{}},
			{
				"two files that are not there, in two sources", "",
				[]map[string]any{artifactsOf("libs-local/app/none1.txt"), artifactsOf("libs-local/app/none2.txt")},
				[]answer{{404, noFile + "1.txt"}},
				answer{},
			},
			{
				"three files that are not there, in one source", "",
				[]map[string]any{artifactsOf("libs-local/app/none1.txt", "libs-local/app/none2.txt", "libs-local/app/none3.txt")},
				[]answer{{404, noFile + "1.txt"}},
				answer{},
			},
			{
				"two builds that are not there", "",
				[]map[string]any{buildsOf(build("nope", "1"), build("nope", "2"))},
				[]answer{{404, noBuild}},
				answer{},
			},
			{
				"a file and a source version that are not there", "",
				[]map[string]any{artifactsOf("libs-local/app/none1.txt"), missingVersions},
				[]answer{{404, noFile + "1.txt"}},
				answer{},
			},
			{
				"a source version and a file that are not there", "",
				[]map[string]any{missingVersions, artifactsOf("libs-local/app/none1.txt")},
				[]answer{{404, noFile + "1.txt"}},
				answer{404, noVersion + "1"},
			},
			{
				"a wrong checksum and a build that is not there", "",
				[]map[string]any{checked("libs-local/app/a.txt", sum("zeta")), buildsOf(build("nope", "1"))},
				[]answer{{404, noBuild}},
				answer{400, "Invalid source artifact: libs-local/app/a.txt" + wrongSum},
			},
			{
				"a file, a source version and a build that are not there", "",
				[]map[string]any{artifactsOf("libs-local/app/none1.txt"), missingVersions, buildsOf(build("nope", "1"))},
				[]answer{{404, noFile + "1.txt"}},
				answer{},
			},
			{
				"a build, a source version and a file that are not there", "",
				[]map[string]any{buildsOf(build("nope", "1")), missingVersions, artifactsOf("libs-local/app/none1.txt")},
				[]answer{{404, noBuild}},
				answer{},
			},
		} {
			fast := c.each[0]
			if c.fast.text != "" {
				fast = c.fast
			}
			joined := c.each[0].text
			if len(c.each) > 1 {
				parts := make([]string, 0, len(c.each))
				for _, e := range c.each {
					parts = append(parts, "["+strconv.Itoa(e.status)+"] "+e.text)
				}
				joined = strings.Join(parts, "; ")
			}
			for j, run := range []struct {
				query   string
				entries []answer
				message string
			}{
				{"fail_fast=false", c.each, joined},
				{"fail_fast=true", []answer{fast}, fast.text},
				{"", []answer{fast}, fast.text},
			} {
				k := global("ff", strconv.Itoa(i)+"."+strconv.Itoa(j))
				query := strings.Trim(run.query+"&"+c.query, "&")
				step := c.name + " with " + query
				w.refusedEach(step, w.create("admin", query, fromSources(k.Name, k.Version, c.sources...)), run.entries...)
				w.wantState(step, k, "FAILED", run.message)
				w.refusedEach(step+", on a dry run", w.create("admin", strings.Trim(query+"&dry_run=true", "&"),
					fromSources(k.Name, k.Version+"-dry", c.sources...)), run.entries...)
			}
		}
		if got := w.tree(storing); len(got) != 0 {
			t.Fatalf("the failed creates stored %q", got)
		}
	})
}

// TestAccBundleV2FailFastLongMessage: a create that fails on so many
// sources that their texts together are longer than an event may be
// answers every one of them and leaves a FAILED version with all of them,
// as a short one does.
func TestAccBundleV2FailFastLongMessage(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		const n = 1300
		refs := make([]map[string]any, 0, n)
		each := make([]answer, 0, n)
		texts := make([]string, 0, n)
		for i := range n {
			version := strconv.Itoa(i)
			text := "Input source not found: " + storing + "/gone/" + version
			refs = append(refs, bundle("gone", version))
			each = append(each, answer{http.StatusNotFound, text})
			texts = append(texts, "[404] "+text)
		}
		joined := strings.Join(texts, "; ")
		if len(joined) <= outbox.MaxEventPayload {
			t.Fatalf("the texts are %d bytes, which an event holds", len(joined))
		}
		k := global("long", "1.0.0")
		w.refusedEach("many sources that are not there", w.create("admin", "fail_fast=false", fromSources(k.Name, k.Version,
			map[string]any{"source_type": "release_bundles", "release_bundles": refs})), each...)
		w.wantState("many sources that are not there", k, "FAILED", joined)
	})
}

// TestAccBundleV2CreateInProject: ?project=<key> stores the version in
// <key>-release-bundles-v2, which the first create makes as a local
// releasebundles repository of the project. The same name and version
// without project is another version, in the global repository; each is
// read only where it is, so a status read without project answers the
// captured 404 until the global one exists. A storing repository can also
// be named by its key, and one that does not exist is not created. An
// unknown project is 404 and gets no repository.
func TestAccBundleV2CreateInProject(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.must(w.send(http.MethodPost, "/access/api/v1/projects", "admin", `{"project_key":"alpha","display_name":"Alpha"}`), http.StatusCreated)
		const alphaRepo = "alpha-" + storing
		inAlpha := model.VersionKey{Repository: alphaRepo, Name: "app", Version: "1.0.0"}

		w.created("a create in a project", w.create("admin", "project=alpha&async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated, inAlpha)
		if got := w.storingRepositories(); !slices.Equal(got, []string{alphaRepo}) {
			t.Fatalf("storing repositories %q", got)
		}
		c, err := st.Repos().Get(t.Context(), alphaRepo)
		if err != nil || c.Class != repo.Local || c.PackageType != repo.ReleaseBundles || c.ProjectKey != "alpha" {
			t.Fatalf("the project's storing repository is %+v (%v)", c, err)
		}
		w.holds("a create in a project", inAlpha, map[string]string{"app/a.txt": "alpha"})
		v, err := w.rel.Versions().Get(t.Context(), inAlpha)
		if err != nil || v.ProjectKey != "alpha" || v.Status != model.VersionCompleted {
			t.Fatalf("the record is %+v (%v)", v, err)
		}

		read := func(step, query string, status int, want string) {
			t.Helper()
			rec := w.status("admin", "app", "1.0.0", query)
			if rec.Code != status {
				t.Fatalf("%s: %d %s, want %d", step, rec.Code, rec.Body, status)
			}
			if status == http.StatusOK {
				var body struct{ Status string }
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != want {
					t.Fatalf("%s: %s, want %s", step, rec.Body, want)
				}
				return
			}
			if got := message(t, rec); got != want {
				t.Fatalf("%s: %q, want %q", step, got, want)
			}
		}
		const absent = "Record not found, repository: release-bundles-v2, name: app, version: 1.0.0"
		read("with the project", "project=alpha", http.StatusOK, "COMPLETED")
		read("with the repository key", "repository_key="+alphaRepo, http.StatusOK, "COMPLETED")
		read("without the project", "", http.StatusNotFound, absent)
		read("with the default project", "project=default", http.StatusNotFound, absent)

		w.created("the same name and version without a project", w.create("admin", "async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/b.txt")...)), http.StatusCreated, global("app", "1.0.0"))
		read("without the project, once it exists", "", http.StatusOK, "COMPLETED")
		w.holds("the global version", global("app", "1.0.0"), map[string]string{"app/b.txt": "beta"})
		w.holds("the project's version, after the global one", inAlpha, map[string]string{"app/a.txt": "alpha"})
		if got := w.storingRepositories(); !slices.Equal(got, []string{alphaRepo, storing}) {
			t.Fatalf("storing repositories %q", got)
		}

		byKey := model.VersionKey{Repository: alphaRepo, Name: "app", Version: "2.0.0"}
		w.created("a create by repository key", w.create("admin", "async=false&repository_key="+alphaRepo,
			fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated, byKey)
		if v, err := w.rel.Versions().Get(t.Context(), byKey); err != nil || v.ProjectKey != "alpha" {
			t.Fatalf("the record by repository key is %+v (%v)", v, err)
		}

		before := w.repositories()
		good := fromArtifacts("app", "3.0.0", named("libs-local/app/a.txt")...)
		w.refused("an unknown project", w.create("admin", "project=nowhere", good), http.StatusNotFound, "Project 'nowhere' does not exist")
		w.refused("a repository key that is not there", w.create("admin", "repository_key=beta-"+storing, good),
			http.StatusNotFound, "Release Bundles repository beta-release-bundles-v2 not found")
		w.refused("a repository key of another kind", w.create("admin", "repository_key=libs-local", good),
			http.StatusNotFound, "Release Bundles repository libs-local not found")
		if got := w.repositories(); !slices.Equal(got, before) {
			t.Fatalf("the refused creates left the repositories %q, want %q", got, before)
		}
		if got, want := w.versions(), []string{
			alphaRepo + "/app/1.0.0 COMPLETED", alphaRepo + "/app/2.0.0 COMPLETED", storing + "/app/1.0.0 COMPLETED",
		}; !slices.Equal(got, want) {
			t.Fatalf("versions %q, want %q", got, want)
		}
	})
}

// TestAccBundleV2CreateSurvivesSourceDeletion: after every source file is
// deleted, a version's status, signed statement and stored files are what
// they were, and a version whose copy had not run yet is still completed
// from the content the blob store holds.
func TestAccBundleV2CreateSurvivesSourceDeletion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("other-local/app/b.txt", "beta")
		sources := named("libs-local/app/a.txt", "other-local/app/b.txt")
		files := map[string]string{"app/a.txt": "alpha", "app/b.txt": "beta"}

		copied := global("app", "copied")
		w.created("a create that waits", w.create("releaser", "async=false", fromArtifacts("app", "copied", sources...)), http.StatusCreated, copied)
		queued := global("app", "queued")
		w.created("a create that does not", w.create("releaser", "", fromArtifacts("app", "queued", sources...)), http.StatusOK, queued)
		envelope := w.stored(storing, copied.ManifestPath())
		tree := w.tree(storing)

		w.remove("libs-local/app/a.txt")
		w.remove("other-local/app/b.txt")
		for _, p := range []string{"libs-local/app/a.txt", "other-local/app/b.txt"} {
			w.must(w.send(http.MethodGet, "/artifactory/"+p, "admin", ""), http.StatusNotFound)
		}

		w.wantState("after the sources are deleted", copied, "COMPLETED")
		w.holds("after the sources are deleted", copied, files)
		if w.stored(storing, copied.ManifestPath()) != envelope || !slices.Equal(w.tree(storing), tree) {
			t.Fatalf("the storing repository holds %q, held %q", w.tree(storing), tree)
		}
		if got := subjects(w.statement(copied)); len(got) != 2 {
			t.Fatalf("subjects %q", got)
		}

		w.wantState("before the copy", queued, "STARTED")
		w.drain()
		w.wantState("a copy made after the sources are deleted", queued, "COMPLETED")
		w.holds("a copy made after the sources are deleted", queued, files)
		w.holds("the first version, after the queue ran", copied, files)

		// The deleted sources can no longer be named.
		w.refused("a create from a deleted source", w.create("releaser", "", fromArtifacts("app", "late", sources...)),
			http.StatusNotFound, "Release Bundle source artifact not found: libs-local:app/a.txt")
	})
}

// TestAccBundleV2CreateRights: a caller without Create on the bundle is
// refused with 403, for no project, a project that exists and one that
// does not alike, and a request without credentials with 401; none of
// them creates a storing repository, a version or a key pair. A source the
// caller may not read answers exactly as one that is not there, and an AQL
// query selects only what the caller may read. The status read needs Read
// on the bundle, and refuses the same way whether the version exists.
func TestAccBundleV2CreateRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/open/o.txt", "open")
		w.put("libs-local/secret/s.txt", "secret")
		w.must(w.send(http.MethodPost, "/access/api/v1/projects", "admin", `{"project_key":"alpha","display_name":"Alpha"}`), http.StatusCreated)
		before := w.repositories()
		good := fromArtifacts("app", "1.0.0", named("libs-local/open/o.txt")...)

		for _, query := range []string{"", "async=false", "project=alpha", "project=nowhere", "repository_key=alpha-" + storing, "dry_run=true"} {
			if rec := w.create("reader", query, good); rec.Code != http.StatusForbidden {
				t.Fatalf("a create by a user without Create, with %q: %d %s", query, rec.Code, rec.Body)
			}
			if rec := w.create("", query, good); rec.Code != http.StatusUnauthorized {
				t.Fatalf("a create without credentials, with %q: %d %s", query, rec.Code, rec.Body)
			}
		}
		// A user who may create in the global repository holds nothing on a
		// project's.
		for _, query := range []string{"project=alpha", "project=nowhere"} {
			if rec := w.create("releaser", query, good); rec.Code != http.StatusForbidden {
				t.Fatalf("a create in a project by a user without Create there, with %q: %d %s", query, rec.Code, rec.Body)
			}
		}
		if got := w.repositories(); !slices.Equal(got, before) {
			t.Fatalf("the refused creates left the repositories %q, want %q", got, before)
		}
		if got := w.versions(); len(got) != 0 {
			t.Fatalf("the refused creates left the versions %q", got)
		}
		if got := w.keyPairs(); len(got) != 0 {
			t.Fatalf("the refused creates left the key pairs %q", got)
		}

		// partial reads open/** of libs-local and nothing else.
		unreadable := w.create("partial", "", fromArtifacts("p", "hidden", named("libs-local/secret/s.txt")...))
		w.refused("a source the caller may not read", unreadable, http.StatusNotFound,
			"Release Bundle source artifact not found: libs-local:secret/s.txt")
		w.refused("a source that is not there", w.create("partial", "", fromArtifacts("p", "absent", named("libs-local/secret/none.txt")...)),
			http.StatusNotFound, "Release Bundle source artifact not found: libs-local:secret/none.txt")
		w.refused("a repository the caller reads nothing in", w.create("partial", "", fromArtifacts("p", "remote", named("up/x.txt")...)),
			http.StatusNotFound, "Release Bundle source artifact not found: up:x.txt")
		w.refused("a query over what the caller may not read",
			w.create("partial", "", fromAQL("p", "none", `items.find({"repo":"libs-local","path":"secret"})`)),
			http.StatusNotFound, "Source artifacts not found")

		readable := global("p", "1.0.0")
		w.created("a query by a caller who reads a part", w.create("partial", "async=false", fromAQL("p", "1.0.0", `items.find({"repo":"libs-local"})`)),
			http.StatusCreated, readable)
		w.holds("a query by a caller who reads a part", readable, map[string]string{"open/o.txt": "open"})
		if got := w.statement(readable).Predicate.CreatedBy; got != "partial" {
			t.Fatalf("created by %q", got)
		}
		byName := global("p", "2.0.0")
		w.created("a file the caller may read", w.create("partial", "async=false", fromArtifacts("p", "2.0.0", file{path: "libs-local/open/o.txt"})),
			http.StatusCreated, byName)

		for _, version := range []string{"1.0.0", "9.9.9"} {
			if rec := w.status("reader", "p", version, ""); rec.Code != http.StatusForbidden {
				t.Fatalf("a status read of %s by a user without Read: %d %s", version, rec.Code, rec.Body)
			}
			if rec := w.status("", "p", version, ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("a status read of %s without credentials: %d %s", version, rec.Code, rec.Body)
			}
		}
		if rec := w.status("partial", "p", "1.0.0", ""); rec.Code != http.StatusOK {
			t.Fatalf("a status read by a user with Read: %d %s", rec.Code, rec.Body)
		}
		w.refused("a status read of no version", w.status("partial", "p", "9.9.9", ""), http.StatusNotFound,
			"Record not found, repository: release-bundles-v2, name: p, version: 9.9.9")
	})
}

// TestAccBundleV2CreateFirstKeyConcurrent: on an instance with no default
// key pair and no storing repository, creates made at once all succeed,
// one pair and one repository are made, and every version's statement
// verifies against that pair.
func TestAccBundleV2CreateFirstKeyConcurrent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		if got := w.keyPairs(); len(got) != 0 {
			t.Fatalf("key pairs before the first create: %q", got)
		}
		versions := []string{"1.0.0", "2.0.0", "3.0.0"}
		answers := make([]*httptest.ResponseRecorder, len(versions))
		var wg sync.WaitGroup
		for i, version := range versions {
			wg.Go(func() {
				answers[i] = w.create("releaser", "async=false", fromArtifacts("first", version, named("libs-local/app/a.txt")...))
			})
		}
		wg.Wait()
		for i, version := range versions {
			k := global("first", version)
			w.created("the create of "+version, answers[i], http.StatusCreated, k)
			w.wantState("the create of "+version, k, "COMPLETED")
			w.holds("the create of "+version, k, map[string]string{"app/a.txt": "alpha"})
			if got := subjects(w.statement(k)); len(got) != 1 {
				t.Fatalf("version %s lists %q", version, got)
			}
		}
		if got := w.keyPairs(); !slices.Equal(got, []string{model.DefaultKeyName}) {
			t.Fatalf("key pairs %q", got)
		}
		if got := w.storingRepositories(); !slices.Equal(got, []string{storing}) {
			t.Fatalf("storing repositories %q", got)
		}
	})
}

// TestAccBundleV2BooleanParameters: no boolean query parameter of a
// release bundle operation is refused. "true" in any letter case is true,
// an empty value is the parameter's default and anything else is false,
// "1" and "t" included: for async on a create, an update, a finalize and a
// delete, for dry_run and fail_fast, and for order_asc on the version list
// and the deleted list.
func TestAccBundleV2BooleanParameters(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		for _, name := range []string{"a", "b", "c"} {
			w.put("libs-local/app/"+name+".txt", name)
		}
		body := func(version string) string { return fromArtifacts("app", version, named("libs-local/app/a.txt")...) }

		// A create waits unless async is true, which is also its default.
		for i, c := range []struct {
			query  string
			status int
		}{
			{"async=1", http.StatusCreated},
			{"async=t", http.StatusCreated},
			{"async=yes", http.StatusCreated},
			{"async=zz", http.StatusCreated},
			{"async=0", http.StatusCreated},
			{"async=false", http.StatusCreated},
			{"async=FALSE", http.StatusCreated},
			{"async=true", http.StatusOK},
			{"async=TRUE", http.StatusOK},
			{"async=True", http.StatusOK},
			{"async=", http.StatusOK},
			{"", http.StatusOK},
		} {
			k := global("app", "1."+strconv.Itoa(i))
			step := "a create with " + c.query
			w.created(step, w.create("releaser", c.query, body(k.Version)), c.status, k)
			state := "STARTED"
			if c.status == http.StatusCreated {
				state = "COMPLETED"
			}
			w.wantState(step, k, state)
		}
		w.drain()

		// dry_run: only "true" stores nothing.
		for _, query := range []string{"dry_run=true", "dry_run=TRUE", "dry_run=tRuE&async=1"} {
			k := global("app", "dry")
			w.previewed("a create with "+query, w.create("releaser", query, body(k.Version)), k, "", "libs-local/app/a.txt", "a")
			w.must(w.status("releaser", k.Name, k.Version, ""), http.StatusNotFound)
		}
		for i, query := range []string{"dry_run=1", "dry_run=t", "dry_run=yes", "dry_run=", "dry_run=false"} {
			k := global("app", "2."+strconv.Itoa(i))
			w.created("a create with "+query, w.create("releaser", query+"&async=false", body(k.Version)), http.StatusCreated, k)
		}

		// fail_fast: only "true", and its default, ends at the first failure.
		const mismatch = "Invalid source artifact: libs-local/app/a.txt; mismatched checksums"
		wrong := []file{{"libs-local/app/a.txt", sum("x")}, {"libs-local/app/a.txt", sum("y")}}
		for _, query := range []string{"fail_fast=1", "fail_fast=t", "fail_fast=never", "fail_fast=false"} {
			w.refusedEach("a create with "+query, w.create("releaser", query+"&dry_run=true", fromArtifacts("app", "ff", wrong...)),
				answer{400, mismatch}, answer{400, mismatch})
		}
		for _, query := range []string{"fail_fast=true", "fail_fast=TRUE", "fail_fast=", ""} {
			w.refusedEach("a create with "+query, w.create("releaser", strings.Trim(query+"&dry_run=true", "&"), fromArtifacts("app", "ff", wrong...)),
				answer{400, mismatch})
		}

		// order_asc on the version list, whose default is false.
		versions := func(query string) []string {
			doc := w.versionsOf("the versions with "+query, "releaser", "app", strings.Trim("order_by=release_bundle_version&limit=1000&"+query, "&"))
			return column(entries(t, "the versions with "+query, doc, "release_bundles"), "release_bundle_version")
		}
		up := versions("order_asc=true")
		down := slices.Clone(up)
		slices.Reverse(down)
		if len(up) != 17 || slices.Equal(up, down) {
			t.Fatalf("the versions, upwards, are %q", up)
		}
		for query, want := range map[string][]string{
			"order_asc=TRUE": up, "order_asc=True": up,
			"order_asc=1": down, "order_asc=t": down, "order_asc=yes": down, "order_asc=0": down, "order_asc=false": down, "order_asc=": down, "": down,
		} {
			if got := versions(query); !slices.Equal(got, want) {
				t.Fatalf("the versions with %q are %q, want %q", query, got, want)
			}
		}

		// An update and a finalize.
		draft := global("dr", "1.0.0")
		w.draftCreated("the draft", w.create("releaser", "async=false", drafted(fromArtifacts("dr", "1.0.0", named("libs-local/app/a.txt")...))),
			http.StatusCreated, draft)
		w.updated("an update with async=0 and dry_run=yes", w.update("releaser", "async=0&dry_run=yes", adding("dr", "1.0.0", artifactsOf("libs-local/app/b.txt"))), draft, 1)
		w.draftHolds("after the update", draft, map[string]string{"app/a.txt": "a", "app/b.txt": "b"})
		w.must(w.update("releaser", "dry_run=TRUE&async=1", adding("dr", "1.0.0", artifactsOf("libs-local/app/c.txt"))), http.StatusOK)
		w.draftHolds("after a dry run with dry_run=TRUE", draft, map[string]string{"app/a.txt": "a", "app/b.txt": "b"})
		w.updated("an update with dry_run= and async=maybe", w.update("releaser", "dry_run=&async=maybe", adding("dr", "1.0.0", artifactsOf("libs-local/app/c.txt"))), draft, 1)
		w.finalized("a finalize with async=maybe", w.finalize("releaser", draft, "async=maybe", ""), draft)
		w.wantState("after a finalize with async=maybe", draft, "COMPLETED")

		// A delete waits unless async is true, which is also its default.
		for i, c := range []struct {
			query  string
			status int
		}{
			{"async=perhaps", http.StatusNoContent},
			{"async=1", http.StatusNoContent},
			{"async=t", http.StatusNoContent},
			{"async=false&is_remote_delete_by_distribution=zz", http.StatusNoContent},
			{"async=TRUE", http.StatusOK},
			{"async=", http.StatusOK},
		} {
			k := global("app", "1."+strconv.Itoa(i))
			step := "a delete with " + c.query
			w.bodiless(step, w.del("remover", k, c.query), c.status)
			if c.status == http.StatusOK {
				w.wantState(step, k, "DELETING")
				continue
			}
			w.gone(step, k)
		}
		w.runDeletes()

		// order_asc on the deleted list, whose default is false.
		deleted := func(query string) []string {
			doc := w.deletedAs("the deleted list with "+query, "remover", strings.Trim("order_by=version&"+query, "&"))
			return column(entries(t, "the deleted list with "+query, doc, "release_bundles"), "release_bundle_version")
		}
		up = []string{"1.0", "1.1", "1.2", "1.3", "1.4", "1.5"}
		down = []string{"1.5", "1.4", "1.3", "1.2", "1.1", "1.0"}
		for query, want := range map[string][]string{
			"order_asc=true": up, "order_asc=TRUE": up, "order_asc=1": down, "order_asc=t": down, "order_asc=": down, "": down,
		} {
			if got := deleted(query); !slices.Equal(got, want) {
				t.Fatalf("the deleted list with %q is %q, want %q", query, got, want)
			}
		}
	})
}
