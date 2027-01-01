package releases_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const storingProperty = "Forbidden to create properties in Release Bundles repository"

// TestAccBundleV2Existence: a completed version and a draft exist, a FAILED
// one and one that is not recorded do not, as captured.
func TestAccBundleV2Existence(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/app/a.txt", "alpha")
		w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		w.failed("app", "bad", 1)
		w.draft("app", "next", 2)
		for version, exists := range map[string]bool{"1.0.0": true, "next": true, "bad": false, "9": false} {
			rec := w.get("releaser", bundles+"/existence/app/"+version)
			if doc := w.object(version, rec); !reflect.DeepEqual(doc, map[string]any{"exists": exists}) {
				t.Fatalf("the existence of %s is %s, want %v", version, rec.Body, exists)
			}
		}
		if doc := w.object("another name", w.get("releaser", bundles+"/existence/none/1.0.0")); doc["exists"] != false {
			t.Fatalf("a version of an unknown name exists: %v", doc)
		}
		if doc := w.object("a project", w.get("admin", bundles+"/existence/app/1.0.0?project=alpha")); doc["exists"] != false {
			t.Fatalf("the version exists in a project that has none: %v", doc)
		}
	})
}

// TestAccBundleV2SearchByArtifact: the search answers the versions that
// hold a file, drafts among them, by the file's path inside the repository
// it came from, matched whole, by its SHA-256, or by both on one file. The
// answer has no total and its offset is the one for what follows; orders,
// origins and the captured refusals are here.
func TestAccBundleV2SearchByArtifact(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.put("libs-local/x/f.txt", "one")
		w.put("libs-local/x/g.txt", "two")
		w.put("other-local/x/f.txt", "uno")
		w.put("libs-local/y/copy.txt", "one")
		search := bundles + "/search-by-artifact"

		w.page("an empty repository", w.object("an empty repository", w.get("releaser", search+"?artifact_path=x/f.txt")),
			"release_bundle_name", []string{}, map[string]int{"limit": 1000, "offset": 0})

		app := w.bundle("app", "1.0.0", 1, "libs-local/x/f.txt", "libs-local/x/g.txt")
		w.bundle("web", "1.0.0", 2, "other-local/x/f.txt")
		w.bundle("lib", "1.0.0", 3, "libs-local/y/copy.txt")
		w.draft("sketch", "0.1", 4, model.VersionFile{
			PackageType: "generic", Path: "x/f.txt", SourceRepository: "libs-local", SHA256: sum("one"), Size: 3,
			Role: "STANDALONE", SourceIDs: []int{1},
		})
		w.failed("bad", "v0", 5)
		w.edit(app, func(v *model.Version) { v.CurrentStage, v.CurrentPromotion = "PROD", tick(9) })

		one := "sha256=" + sum("one")
		for _, c := range []struct {
			step, query string
			want        []string
			limit, next int
		}{
			{"a path", "artifact_path=x/f.txt", []string{"app", "sketch", "web"}, 1000, 3},
			{"a path with its repository", "artifact_path=libs-local/x/f.txt", []string{}, 1000, 0},
			{"the path it is stored at", "artifact_path=app/1.0.0/artifacts/generic/x/f.txt", []string{}, 1000, 0},
			{"a file name alone", "artifact_path=f.txt", []string{}, 1000, 0},
			{"a pattern", "artifact_path=x/*", []string{}, 1000, 0},
			{"a path in another case", "artifact_path=X/F.TXT", []string{}, 1000, 0},
			{"a SHA-256", one, []string{"app", "lib", "sketch"}, 1000, 3},
			{"a path and the SHA-256 of the file there", "artifact_path=x/f.txt&" + one, []string{"app", "sketch"}, 1000, 2},
			{"a path and the SHA-256 of another file of the version", "artifact_path=x/g.txt&" + one, []string{}, 1000, 0},
			{"a SHA-256 that is no digest", "sha256=nonsense", []string{}, 1000, 0},
			{"one name", "artifact_path=x/f.txt&release_bundle_name=web", []string{"web"}, 1000, 1},
			{"created here", "artifact_path=x/f.txt&origin=source", []string{"app", "sketch", "web"}, 1000, 3},
			{"created here or received", "artifact_path=x/f.txt&origin=both", []string{"app", "sketch", "web"}, 1000, 3},
			{"received", "artifact_path=x/f.txt&origin=target", []string{}, 1000, 0},
			{"the first window", "artifact_path=x/f.txt&limit=2", []string{"app", "sketch"}, 2, 2},
			{"the next window", "artifact_path=x/f.txt&limit=2&offset=2", []string{"web"}, 2, 3},
			{"a window past the list", "artifact_path=x/f.txt&offset=5", []string{}, 1000, 5},
			{"by name, downwards", "artifact_path=x/f.txt&order_by=release_bundle_name&order_asc=false", []string{"web", "sketch", "app"}, 1000, 3},
			{"downwards", "artifact_path=x/f.txt&order_asc=false", []string{"web", "sketch", "app"}, 1000, 3},
			{"by version", "artifact_path=x/f.txt&order_by=release_bundle_version", []string{"sketch", "app", "web"}, 1000, 3},
			{
				"sorted by two members", "artifact_path=x/f.txt&sort=release_bundle_version:desc,release_bundle_name:desc",
				[]string{"web", "app", "sketch"},
				1000, 3,
			},
			{
				"a sort beside an order", "artifact_path=x/f.txt&sort=release_bundle_name:desc&order_by=release_bundle_name&order_asc=true",
				[]string{"web", "sketch", "app"},
				1000, 3,
			},
		} {
			w.page(c.step, w.object(c.step, w.get("releaser", search+"?"+c.query)), "release_bundle_name", c.want,
				map[string]int{"limit": c.limit, "offset": c.next})
		}

		rows := entries(t, "rows", w.object("rows", w.get("releaser", search+"?artifact_path=x/f.txt")), "release_bundles")
		if want := []map[string]any{
			{
				"release_bundle_name": "app", "release_bundle_version": "1.0.0", "status": "COMPLETED", "draft": false,
				"origin": "source", "project_key": "default", "created_by": "releaser", "created": tick(1).Format(wire),
				"release_status": "PRE_RELEASE", "current_stage": "PROD",
			},
			{
				"release_bundle_name": "sketch", "release_bundle_version": "0.1", "status": "DRAFT", "draft": true,
				"origin": "source", "project_key": "default", "created_by": "releaser", "created": tick(4).Format(wire),
				"release_status": "PRE_RELEASE",
			},
			{
				"release_bundle_name": "web", "release_bundle_version": "1.0.0", "status": "COMPLETED", "draft": false,
				"origin": "source", "project_key": "default", "created_by": "releaser", "created": tick(2).Format(wire),
				"release_status": "PRE_RELEASE",
			},
		}; !reflect.DeepEqual(rows, want) {
			t.Fatalf("the versions are %v, want %v", rows, want)
		}

		w.refused("neither a path nor a SHA-256", w.get("releaser", search), http.StatusBadRequest,
			"Either artifact_path or sha256 must be provided")
		for _, c := range []struct{ step, query, text string }{
			{"a limit of 0", "limit=0", noLimit},
			{"a limit above 1000", "limit=1001", overLimit},
			{"an offset below 0", "offset=-1", noOffset},
			{
				"an order the search does not have", "order_by=created",
				"Bad request: [`Supported value for the 'order_by' parameter is {release_bundle_name, release_bundle_version}`]",
			},
			{"an origin that is none", "origin=here", "Bad request: [`Supported value for the 'origin' parameter is {source, target}`]"},
			{"a sort that is a direction", "sort=asc", "Invalid order key/value: asc"},
			{"a sort without a direction", "sort=release_bundle_name", "Invalid order key/value: release_bundle_name"},
			{"a sort with a direction that is none", "sort=release_bundle_name:up", "Invalid order key/value: release_bundle_name:up"},
			{"a sort by another member", "sort=release_bundle_name:asc,created:desc", "Invalid filter option: created"},
		} {
			w.refused(c.step, w.get("releaser", search+"?artifact_path=x/f.txt&"+c.query), http.StatusBadRequest, c.text)
		}
	})
}

// TestAccBundleV2Tag: a caller with Annotate sets, replaces and removes a
// version's tag, of a FAILED version too, and the signed statement stays
// as it was. null, "" and a body without the member remove the tag; the
// removal answers 204 with a tag and without one. The two forms a tag may
// not have are the captured 400s, an unknown version the captured 404 of
// each of the two requests, and a caller who may read and not annotate is
// refused only after that 404.
func TestAccBundleV2Tag(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.user("annotator")
		w.grant("annotator-app", accessapi.ResourceReleaseBundle, storing, "app/**", "annotator",
			accessapi.ActionRead|accessapi.ActionAnnotate)
		w.put("libs-local/app/a.txt", "alpha")
		app := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		w.bundle("app", "2.0.0", 1, "libs-local/app/a.txt")
		bad := w.failed("app", "bad", 2)
		w.bundle("web", "1.0.0", 3, "libs-local/app/a.txt")
		signed := w.stored(storing, app.ManifestPath())
		path := func(k model.VersionKey) string { return bundles + "/records/" + k.Name + "/" + k.Version + "/tag" }
		tagOf := func(k model.VersionKey) string {
			t.Helper()
			v, err := w.rel.Versions().Get(t.Context(), k)
			if err != nil {
				t.Fatal(err)
			}
			return v.Tag
		}
		set := func(step string, k model.VersionKey, body, tag string) {
			t.Helper()
			rec := w.send(http.MethodPut, path(k), "annotator", body)
			want := map[string]any{"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version}
			if tag != "" {
				want["tag"] = tag
			}
			if doc := w.object(step, rec); !reflect.DeepEqual(doc, want) {
				t.Fatalf("%s: the answer is %s, want %v", step, rec.Body, want)
			}
			if got := tagOf(k); got != tag {
				t.Fatalf("%s: the tag is %q, want %q", step, got, tag)
			}
		}

		set("a first tag", app, `{"tag":"rc-1"}`, "rc-1")
		set("another tag", app, `{"tag":"rc_2.final"}`, "rc_2.final")
		set("the longest tag", app, `{"tag":"`+strings.Repeat("t", 128)+`"}`, strings.Repeat("t", 128))
		set("an empty tag", app, `{"tag":""}`, "")
		set("a tag again", app, `{"tag":"rc-1"}`, "rc-1")
		set("a null tag", app, `{"tag":null}`, "")
		set("a tag again", app, `{"tag":"rc-1"}`, "rc-1")
		set("a body without the member", app, `{}`, "")
		set("a tag with a member that is not known", app, `{"tag":"rc-1","exist":true}`, "rc-1")
		set("the same tag on another version", global("app", "2.0.0"), `{"tag":"rc-1"}`, "rc-1")
		set("a tag on a FAILED version", bad, `{"tag":"broken"}`, "broken")
		w.page("the versions with the tag", w.versionsOf("the versions with the tag", "annotator", "app", "tag=rc-1"),
			"release_bundle_version", []string{"2.0.0", "1.0.0"}, map[string]int{"total": 2, "limit": 1000, "offset": 0})

		for _, c := range []struct{ step, body, text string }{
			{"a tag with a space", `{"tag":"a b"}`, "Bad request: [`Release Bundle tag must not contain spaces or special characters`]"},
			{"a tag with a slash", `{"tag":"a/b"}`, "Bad request: [`Release Bundle tag must not contain spaces or special characters`]"},
			{
				"a tag of 129 characters", `{"tag":"` + strings.Repeat("t", 129) + `"}`,
				"Bad request: [`Release Bundle tag must be less than or equal to 128 characters`]",
			},
			{
				"a tag of 129 characters with a space", `{"tag":"` + strings.Repeat("t", 128) + ` "}`,
				"Bad request: [`Release Bundle tag must not contain spaces or special characters`, " +
					"`Release Bundle tag must be less than or equal to 128 characters`]",
			},
			{"a body that is no JSON", `{`, "An error has occurred while attempting to parse the sent JSON"},
		} {
			w.refused(c.step, w.send(http.MethodPut, path(app), "annotator", c.body), http.StatusBadRequest, c.text)
		}
		if got := tagOf(app); got != "rc-1" {
			t.Fatalf("the refused tags left %q", got)
		}

		none := global("app", "9")
		w.refused("a tag on an unknown version", w.send(http.MethodPut, path(none), "annotator", `{"tag":"x"}`), http.StatusNotFound,
			"Failed to update tag for Release Bundle, repository: "+storing+", name: app, version: 9")
		w.refused("a removal on an unknown version", w.send(http.MethodDelete, path(none), "annotator", ""), http.StatusNotFound,
			"Failed to remove tag for Release Bundle "+storing+"/app/9")

		// releaser may read every bundle and annotate none.
		w.must(w.send(http.MethodPut, path(app), "releaser", `{"tag":"mine"}`), http.StatusForbidden)
		w.must(w.send(http.MethodDelete, path(app), "releaser", ""), http.StatusForbidden)
		w.must(w.send(http.MethodPut, path(none), "releaser", `{"tag":"mine"}`), http.StatusNotFound)
		w.must(w.send(http.MethodDelete, path(none), "releaser", ""), http.StatusNotFound)
		// annotator holds nothing on web: the same refusal for a version
		// that exists and one that does not.
		for _, k := range []model.VersionKey{global("web", "1.0.0"), global("web", "9")} {
			w.must(w.send(http.MethodPut, path(k), "annotator", `{"tag":"mine"}`), http.StatusForbidden)
			w.must(w.send(http.MethodDelete, path(k), "annotator", ""), http.StatusForbidden)
			w.must(w.send(http.MethodPut, path(k), "", `{"tag":"mine"}`), http.StatusUnauthorized)
			w.must(w.send(http.MethodDelete, path(k), "", ""), http.StatusUnauthorized)
		}
		if got := []string{tagOf(app), tagOf(global("web", "1.0.0"))}; !slices.Equal(got, []string{"rc-1", ""}) {
			t.Fatalf("the refused requests left the tags %q", got)
		}

		for _, step := range []string{"a removal", "a removal of no tag"} {
			rec := w.must(w.send(http.MethodDelete, path(app), "annotator", ""), http.StatusNoContent)
			if rec.Body.Len() != 0 || tagOf(app) != "" {
				t.Fatalf("%s: the answer is %q and the tag %q", step, rec.Body, tagOf(app))
			}
		}
		if got := w.stored(storing, app.ManifestPath()); got != signed {
			t.Fatal("the tag changed the signed statement")
		}
		w.statement(app)
		w.wantState("after the tags", app, "COMPLETED")
	})
}

// TestAccBundleV2Properties: the signed statement of a completed version
// takes properties through the storage API from a caller with Annotate on
// the bundle, whatever that caller holds on the repository as artifacts,
// and from nobody else; the file's content and the version stay as they
// were. Every other path of the storing repository, and AQL's property
// update, keep the repository's refusal.
func TestAccBundleV2Properties(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.user("annotator")
		w.grant("annotator-app", accessapi.ResourceReleaseBundle, storing, "app/**", "annotator",
			accessapi.ActionRead|accessapi.ActionAnnotate)
		// artifactual may annotate the repository's files as artifacts and
		// holds nothing on a bundle.
		w.user("artifactual")
		w.grant("artifactual-files", accessapi.ResourceArtifact, storing, "**", "artifactual",
			accessapi.ActionRead|accessapi.ActionAnnotate)
		w.put("libs-local/app/a.txt", "alpha")
		app := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		web := w.bundle("web", "1.0.0", 1, "libs-local/app/a.txt")
		signed := w.stored(storing, app.ManifestPath())
		const storage = "/artifactory/api/storage/" + storing + "/"
		manifest := storage + app.ManifestPath()
		properties := func(step string, want map[string]any) {
			t.Helper()
			rec := w.get("admin", manifest+"?properties")
			if want == nil {
				w.must(rec, http.StatusNotFound)
				return
			}
			if got := w.object(step, rec)["properties"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: the properties are %v, want %v", step, got, want)
			}
		}

		w.must(w.send(http.MethodPut, manifest+"?properties=team=core", "annotator", ""), http.StatusNoContent)
		w.must(w.send(http.MethodPut, manifest+"?properties=stage=qa", "annotator", ""), http.StatusNoContent)
		properties("a set", map[string]any{"team": []any{"core"}, "stage": []any{"qa"}})
		w.must(w.send(http.MethodPut, manifest+"?properties=team=platform", "annotator", ""), http.StatusNoContent)
		properties("a replacement", map[string]any{"team": []any{"platform"}, "stage": []any{"qa"}})
		w.must(w.send(http.MethodDelete, manifest+"?properties=stage", "annotator", ""), http.StatusNoContent)
		properties("a removal", map[string]any{"team": []any{"platform"}})

		// Annotate on the bundle decides, and only that.
		for user, status := range map[string]int{
			"releaser": http.StatusForbidden, "artifactual": http.StatusForbidden, "reader": http.StatusForbidden,
			"": http.StatusUnauthorized,
		} {
			w.must(w.send(http.MethodPut, manifest+"?properties=owner="+user+"x", user, ""), status)
			w.must(w.send(http.MethodDelete, manifest+"?properties=team", user, ""), status)
		}
		// annotator holds nothing on web: the same refusal for a version that
		// exists and one that does not.
		for _, k := range []model.VersionKey{web, global("web", "9")} {
			w.must(w.send(http.MethodPut, storage+k.ManifestPath()+"?properties=team=core", "annotator", ""), http.StatusForbidden)
			w.must(w.send(http.MethodDelete, storage+k.ManifestPath()+"?properties=team", "annotator", ""), http.StatusForbidden)
			w.must(w.send(http.MethodPut, storage+k.ManifestPath()+"?properties=team=core", "", ""), http.StatusUnauthorized)
		}
		properties("after the refused changes", map[string]any{"team": []any{"platform"}})

		// The metadata route's properties are the same edit. Its statistics
		// are no property: Annotate on the bundle does not cover them.
		const metadata = "/artifactory/api/metadata/" + storing + "/"
		w.must(w.send(http.MethodPatch, metadata+app.ManifestPath(), "annotator", `{"props":{"tier":"gold"}}`), http.StatusNoContent)
		properties("a set through the metadata route", map[string]any{"team": []any{"platform"}, "tier": []any{"gold"}})
		w.must(w.send(http.MethodPatch, metadata+app.ManifestPath(), "annotator", `{"props":{"tier":null}}`), http.StatusNoContent)
		for _, body := range []string{`{"stats":{"downloadCount":7}}`, `{"props":{"tier":"gold"},"stats":{"downloadCount":7}}`, `{"props":{}}`} {
			w.must(w.send(http.MethodPatch, metadata+app.ManifestPath(), "annotator", body), http.StatusForbidden)
		}
		properties("after the metadata route", map[string]any{"team": []any{"platform"}})

		// Every other path keeps the repository's refusal, for the
		// administrator too: a file of the version, its folder with and
		// without what is below it, and the name's folder.
		file := storage + app.Folder() + "/artifacts/generic/app/a.txt"
		for step, path := range map[string]string{
			"a file of the version":         file + "?properties=k=v",
			"the version's folder":          storage + app.Folder() + "?properties=k=v",
			"the version's folder alone":    storage + app.Folder() + "?properties=k=v&recursive=0",
			"the name's folder":             storage + "app?properties=k=v",
			"a removal on a file":           file + "?properties=k",
			"a removal on the folder":       storage + app.Folder() + "?properties=team",
			"a set by the bundle annotator": file + "?properties=k=v",
		} {
			method, user := http.MethodPut, "admin"
			if strings.HasPrefix(step, "a removal") {
				method = http.MethodDelete
			}
			if strings.HasSuffix(step, "annotator") {
				// annotator holds nothing on the file as an artifact.
				w.must(w.send(method, path, "annotator", ""), http.StatusForbidden)
				continue
			}
			w.refused(step, w.send(method, path, user, ""), http.StatusBadRequest, storingProperty)
		}
		w.refused("an AQL property update", w.send(http.MethodPost, "/artifactory/api/search/aql", "admin",
			`properties.update({"item.repo":"`+storing+`"}).keys("team").newValue("changed").dryRun("false")`),
			http.StatusBadRequest, storingProperty)
		properties("after the refused paths", map[string]any{"team": []any{"platform"}})

		// A version that is not completed: its statement is stored and not
		// yet open to properties.
		started := global("app", "2.0.0")
		w.created("an unfinished create", w.create("releaser", "", fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...)),
			http.StatusOK, started)
		w.wantState("before the copy", started, "STARTED")
		w.refused("a set on a version that is not completed",
			w.send(http.MethodPut, storage+started.ManifestPath()+"?properties=team=core", "annotator", ""),
			http.StatusBadRequest, "Properties can be set only on a completed Release Bundle version")
		w.drain()
		w.wantState("after the copy", started, "COMPLETED")
		w.must(w.send(http.MethodPut, storage+started.ManifestPath()+"?properties=team=core", "annotator", ""), http.StatusNoContent)

		// A FAILED version and an unknown one have no statement to annotate.
		bad := w.failed("app", "bad", 2)
		for _, k := range []model.VersionKey{bad, global("app", "9")} {
			w.must(w.send(http.MethodPut, storage+k.ManifestPath()+"?properties=team=core", "annotator", ""), http.StatusNotFound)
		}

		w.must(w.send(http.MethodDelete, manifest+"?properties=team", "annotator", ""), http.StatusNoContent)
		properties("the last removal", nil)
		if got := w.stored(storing, app.ManifestPath()); got != signed {
			t.Fatal("the properties changed the signed statement")
		}
		w.statement(app)
		w.wantState("after the properties", app, "COMPLETED")
		w.holds("after the properties", app, map[string]string{"app/a.txt": "alpha"})
	})
}

// TestAccBundleV2ReadRights: a read that names a bundle needs Read on it
// and refuses a caller without it the same for what exists and what does
// not; a list holds only what the caller may read, in its total too; a
// read that names no bundle refuses a caller who may read none of the
// names there are, and nobody when there is none; and none answers a
// request without credentials.
func TestAccBundleV2ReadRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		// reader may read one version of app; nobody holds nothing at all.
		w.user("nobody")
		w.grant("reader-app-1", accessapi.ResourceReleaseBundle, storing, "app/1.0.0/**", "reader", accessapi.ActionRead)
		w.put("libs-local/app/a.txt", "alpha")
		const file = "libs-local/app/a.txt"
		records, names, groups := bundles+"/records", bundles+"/names", bundles+"/groups"
		search := bundles + "/search-by-artifact?sha256=" + sum("alpha")

		// No name yet: a read that names none answers its empty list.
		for _, user := range []string{"reader", "nobody"} {
			w.page(user+" reads the names of an empty repository", w.object(user, w.get(user, names)), "release_bundle_name", []string{}, nil)
			w.page(user+" reads the groups of an empty repository", w.object(user, w.get(user, groups)), "release_bundle_name",
				[]string{}, map[string]int{"total": 0, "limit": 10, "offset": 0})
			w.page(user+" searches an empty repository", w.object(user, w.get(user, search)), "release_bundle_name",
				[]string{}, map[string]int{"limit": 1000, "offset": 0})
		}

		w.bundle("app", "1.0.0", 1, file)
		w.bundle("app", "2.0.0", 2, file)
		w.bundle("web", "1.0.0", 3, file)

		byVersion := []struct{ method, path, body string }{
			{http.MethodGet, records + "/%s/%s", ""},
			{http.MethodGet, bundles + "/existence/%s/%s", ""},
			{http.MethodGet, bundles + "/statuses/%s/%s", ""},
			{http.MethodGet, bundles + "/signatures/%s/%s", ""},
			{http.MethodPut, records + "/%s/%s/tag", `{"tag":"mine"}`},
			{http.MethodDelete, records + "/%s/%s/tag", ""},
		}
		at := func(pattern, name, version string) string {
			return strings.Replace(strings.Replace(pattern, "%s", name, 1), "%s", version, 1)
		}
		for _, r := range byVersion {
			// reader holds nothing on web, nor on the other version of app.
			for _, k := range []model.VersionKey{global("web", "1.0.0"), global("web", "9"), global("app", "2.0.0"), global("app", "9")} {
				w.must(w.send(r.method, at(r.path, k.Name, k.Version), "reader", r.body), http.StatusForbidden)
				w.must(w.send(r.method, at(r.path, k.Name, k.Version), "nobody", r.body), http.StatusForbidden)
				w.must(w.send(r.method, at(r.path, k.Name, k.Version), "", r.body), http.StatusUnauthorized)
			}
		}
		for _, name := range []string{"web", "none"} {
			for _, user := range []string{"reader", "nobody"} {
				w.must(w.get(user, records+"/"+name), http.StatusForbidden)
				w.must(w.get(user, records+"/"+name+"/latest"), http.StatusForbidden)
			}
			w.must(w.get("", records+"/"+name), http.StatusUnauthorized)
			w.must(w.get("", records+"/"+name+"/latest"), http.StatusUnauthorized)
		}

		// What reader may read of app: its one version, in the list, as the
		// latest, and by itself.
		w.page("the versions a reader may read", w.versionsOf("reader", "reader", "app", ""), "release_bundle_version",
			[]string{"1.0.0"}, map[string]int{"total": 1, "limit": 1000, "offset": 0})
		w.page("a window past what a reader may read", w.versionsOf("reader", "reader", "app", "offset=1"), "release_bundle_version",
			[]string{}, map[string]int{"total": 1, "limit": 1000, "offset": 1})
		if doc := w.object("the latest a reader may read", w.get("reader", records+"/app/latest")); doc["created"] != tick(1).Format(wire) {
			t.Fatalf("the latest version a reader may read is %v", doc)
		}
		if doc := w.object("a version a reader may read", w.get("reader", records+"/app/1.0.0")); doc["total_artifacts_count"] != float64(1) {
			t.Fatalf("the version a reader may read is %v", doc)
		}
		if doc := w.object("its existence", w.get("reader", bundles+"/existence/app/1.0.0")); doc["exists"] != true {
			t.Fatalf("the version a reader may read exists: %v", doc)
		}

		// The reads that name no bundle: reader sees app alone, nobody is
		// refused, and without credentials there is no answer.
		w.page("the names a reader may read", w.object("names", w.get("reader", names)), "release_bundle_name", []string{"app"}, nil)
		w.page("the groups a reader may read", w.object("groups", w.get("reader", groups)), "release_bundle_name",
			[]string{"app"}, map[string]int{"total": 1, "limit": 10, "offset": 0})
		w.page("the versions a reader finds", w.object("search", w.get("reader", search)), "release_bundle_version",
			[]string{"1.0.0"}, map[string]int{"limit": 1000, "offset": 1})
		w.page("the names releaser may read", w.object("names", w.get("releaser", names)), "release_bundle_name", []string{"app", "web"}, nil)
		for _, path := range []string{names, groups, search} {
			w.must(w.get("nobody", path), http.StatusForbidden)
			w.must(w.get("", path), http.StatusUnauthorized)
			// A project without a storing repository has no name to refuse for.
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			if doc := w.object("nobody reads a project without bundles", w.get("nobody", path+sep+"project=nowhere")); len(entries(t, path, doc, "release_bundles")) != 0 {
				t.Fatalf("a project without bundles answers %v", doc)
			}
		}
	})
}
