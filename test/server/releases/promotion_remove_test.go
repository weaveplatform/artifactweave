package releases_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nix"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// deployCancelled is what a refused write carries before the sentence.
const deployCancelled = "org.artifactory.exception.CancelException: "

// protectedBy is the captured sentence for the file at "<repository>/<path>"
// that a promotion of k holds.
func protectedBy(at string, k model.VersionKey) string {
	return "The artifact " + at + " is protected by Release Bundle v2 " + k.Name + ":" + k.Version +
		" and cannot be deleted directly. Delete that promotion."
}

// deletePromotion sends a delete of the promotion of k created at created,
// as the path carries it, as user. query is the query string without "?".
func (w *world) deletePromotion(user string, k model.VersionKey, created, query string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := promotionRoute + "/records/" + k.Name + "/" + k.Version + "/" + created
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodDelete, path, user, "")
}

func at(millis int64) string { return strconv.FormatInt(millis, 10) }

// rollback sends a rollback of k as user. query is the query string
// without "?".
func (w *world) rollback(user string, k model.VersionKey, query, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	path := promotionRoute + "/rollback/" + k.Name + "/" + k.Version
	if query != "" {
		path += "?" + query
	}
	return w.send(http.MethodPost, path, user, body)
}

// rolledBack fails unless rec is status with the captured body of a
// rollback of k from the stage from, which leaves it at the stage to.
func (w *world) rolledBack(step string, rec *httptest.ResponseRecorder, status int, k model.VersionKey, from, to string) {
	w.t.Helper()
	want := map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version,
		"rollback_from_environment": from, "rollback_from_stage": from,
		"rollback_to_environment": to, "rollback_to_stage": to,
	}
	if got := w.decoded(step, rec, status); !reflect.DeepEqual(got, want) {
		w.t.Fatalf("%s: the body is %v, want %v", step, got, want)
	}
}

// transfer sends a copy or a move, the verb, of from to to, both
// "<repository>/<path>", as the administrator.
func (w *world) transfer(verb, from, to string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(http.MethodPost, "/artifactory/api/"+verb+"/"+from+"?to=/"+to, "admin", "")
}

// transferRefused fails unless rec is 409 in the shape of a copy or move,
// with text as its one message, an error.
func (w *world) transferRefused(step string, rec *httptest.ResponseRecorder, text string) {
	w.t.Helper()
	w.transferErrors(step, rec, http.StatusConflict, text)
}

// transferErrors fails unless rec is status in the shape of a copy or move,
// with texts as its messages, all errors.
func (w *world) transferErrors(step string, rec *httptest.ResponseRecorder, status int, texts ...string) {
	w.t.Helper()
	var doc struct {
		Messages []struct {
			Level   string `json:"level"`
			Message string `json:"message"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		w.t.Fatalf("%s: %d %s is no transfer answer: %v", step, rec.Code, rec.Body, err)
	}
	var got []string
	for _, m := range doc.Messages {
		got = append(got, m.Message)
		if m.Level != "ERROR" {
			w.t.Errorf("%s: the message %q is %s", step, m.Message, m.Level)
		}
	}
	if rec.Code != status || !slices.Equal(got, texts) {
		w.t.Fatalf("%s: %d %s, want %d with the errors %q", step, rec.Code, rec.Body, status, texts)
	}
}

// content is the SHA-256 of the file at path of the repository, "" when
// there is none.
func (w *world) content(repository, path string) string {
	w.t.Helper()
	for _, line := range w.tree(repository) {
		if sha, ok := strings.CutPrefix(line, path+" "); ok {
			return sha
		}
	}
	return ""
}

// wantFile fails unless the file at "<repository>/<path>" has content,
// or is absent when content is "".
func (w *world) wantFile(step, p, content string) {
	w.t.Helper()
	repository, path, _ := strings.Cut(p, "/")
	want := ""
	if content != "" {
		want = sum(content)
	}
	if got := w.content(repository, path); got != want {
		w.t.Fatalf("%s: %s holds %q, want %q (the content %q)", step, p, got, want, content)
	}
}

// stored lists the promotions of k as the store holds them, which a
// deleted version's routes no longer answer.
func (w *world) promotionsStored(k model.VersionKey) int {
	w.t.Helper()
	_, total, err := w.rel.Promotions().List(w.t.Context(), port.PromotionQuery{
		Repository: k.Repository, Name: k.Name, Version: k.Version, Window: port.Window{Limit: 10},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return total
}

// TestAccProtectedFileDelete: a file a promotion holds, whether the
// promotion placed it or found it there with the same content, cannot be
// deleted, and neither can a folder that holds one: 409 with the captured
// text, and nothing is removed. A file beside it and a folder without one
// are deleted as before.
func TestAccProtectedFileDelete(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		// dev-two holds a before any promotion.
		w.put("dev-two/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		millis := w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		w.put("dev-local/app/mine.txt", "mine")
		w.put("dev-local/free/x.txt", "x")

		for name, p := range map[string]string{
			"a file the promotion placed":                      "dev-local/app/a.txt",
			"a file that was there with the same content":      "dev-two/app/a.txt",
			"another file the promotion placed beside the one": "dev-two/app/b.txt",
		} {
			w.refused(name, w.send(http.MethodDelete, "/artifactory/"+p, "admin", ""), http.StatusConflict, protectedBy(p, k))
		}
		w.refused("a folder that holds one", w.send(http.MethodDelete, "/artifactory/dev-local/app", "admin", ""), http.StatusConflict,
			"Undeploy of path: 'dev-local/app' was canceled: "+protectedBy("dev-local/app/a.txt", k))
		w.wantTree("after the refusals", "dev-local", "app/a.txt", "a", "app/b.txt", "b", "app/mine.txt", "mine", "free/x.txt", "x")
		w.wantTree("after the refusals", "dev-two", "app/a.txt", "a", "app/b.txt", "b")
		if got := w.placed(k, millis); len(got) != 4 {
			t.Fatalf("after the refusals the promotion lists %q", got)
		}

		w.remove("dev-local/app/mine.txt")
		w.remove("dev-local/free")
		w.wantTree("after the deletes beside it", "dev-local", "app/a.txt", "a", "app/b.txt", "b")
	})
}

// TestAccProtectedFileDeploy: other bytes and the same bytes over a
// promoted file are both refused with the prefixed text, which names the
// newer of two promotions that hold the path, and the file keeps its bytes
// and properties. A property is set and deleted as on any file.
func TestAccProtectedFileDeploy(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		older := w.version("app", "1.0.0", "libs-local/app/a.txt")
		newer := w.version("web", "2.0.0", "libs-local/app/a.txt")
		body := `{"stage":"DEV","included_repository_keys":["dev-local"]}`
		w.promoted("the older promotion", w.promote("admin", older, "async=false", body), http.StatusCreated, older, "DEV", "", "dev-local")
		const file = "dev-local/app/a.txt"
		text := deployCancelled + protectedBy(file, older)
		w.refused("one promotion, other bytes", w.send(http.MethodPut, "/artifactory/"+file, "admin", "other"), http.StatusConflict, text)

		w.clock = w.clock.Add(time.Minute)
		w.promoted("the newer promotion", w.promote("admin", newer, "async=false", body), http.StatusCreated, newer, "DEV", "", "dev-local")
		w.setProperty(file, "kept", "yes")
		before := w.properties("dev-local", "app/a.txt")
		text = deployCancelled + protectedBy(file, newer)
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"other bytes":                 w.send(http.MethodPut, "/artifactory/"+file, "admin", "other"),
			"the same bytes":              w.send(http.MethodPut, "/artifactory/"+file, "admin", "a"),
			"other bytes with a property": w.send(http.MethodPut, "/artifactory/"+file+";added=now", "admin", "other"),
			"the same bytes by checksum": w.send(http.MethodPut, "/artifactory/"+file, "admin", "",
				"X-Checksum-Deploy", "true", "X-Checksum-Sha256", sum("a")),
		} {
			w.refused(name, rec, http.StatusConflict, text)
		}
		w.wantTree("after the refused deploys", "dev-local", "app/a.txt", "a")
		if got := w.properties("dev-local", "app/a.txt"); !reflect.DeepEqual(got, before) ||
			!reflect.DeepEqual(got, map[string][]string{"kept": {"yes"}}) {
			t.Fatalf("after the refused deploys the file has the properties %v, want %v", got, before)
		}

		// A property change is no deletion.
		w.setProperty(file, "team", "core")
		w.must(w.send(http.MethodDelete, "/artifactory/api/storage/"+file+"?properties=kept", "admin", ""), http.StatusNoContent)
		if got := w.properties("dev-local", "app/a.txt"); !reflect.DeepEqual(got, map[string][]string{"team": {"core"}}) {
			t.Fatalf("after the property changes the file has %v", got)
		}
		// A path no promotion lists is written and replaced as before.
		w.put("dev-local/app/mine.txt", "one")
		w.put("dev-local/app/mine.txt", "two")
	})
}

// TestAccProtectedFileTransfer: a promoted file cannot be moved away, on
// its own or with its folder, and nothing can be copied or moved onto it,
// the same bytes included: 409 in the shape of a copy or move. A copy from
// it, and a copy into its folder beside it, pass.
func TestAccProtectedFileTransfer(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("other-local/x/c.txt", "c")
		w.put("other-local/x/same.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`),
			http.StatusCreated, k, "DEV", "", "dev-local")
		const file = "dev-local/app/a.txt"
		sentence := protectedBy(file, k)
		failed := func(verb, from, to string) string {
			return "Failed to " + verb + " from src=" + from + " to target=/" + to + ": " + sentence
		}

		for _, row := range []struct {
			name, verb, from, to, text string
		}{
			{"move from", "move", file, "other-local/moved/a.txt", sentence},
			{"move of its folder", "move", "dev-local/app", "other-local/moved", failed("move", "dev-local/app", "other-local/moved")},
			{"move onto", "move", "other-local/x/c.txt", file, failed("move", "other-local/x/c.txt", file)},
			{"copy onto", "copy", "other-local/x/c.txt", file, failed("copy", "other-local/x/c.txt", file)},
			{"copy of the same bytes onto", "copy", "other-local/x/same.txt", file, failed("copy", "other-local/x/same.txt", file)},
		} {
			w.transferRefused(row.name, w.transfer(row.verb, row.from, row.to), row.text)
			w.wantTree(row.name, "dev-local", "app/a.txt", "a")
			w.wantTree(row.name, "other-local", "x/c.txt", "c", "x/same.txt", "a")
		}

		w.must(w.transfer("copy", file, "other-local/copied/a.txt"), http.StatusOK)
		w.wantTree("copy from", "other-local", "copied/a.txt", "a", "x/c.txt", "c", "x/same.txt", "a")
		w.must(w.transfer("copy", "other-local/x/c.txt", "dev-local/app/c.txt"), http.StatusOK)
		w.must(w.transfer("move", "other-local/x/same.txt", "dev-local/app/same.txt"), http.StatusOK)
		w.wantTree("a copy and a move beside it", "dev-local", "app/a.txt", "a", "app/c.txt", "c", "app/same.txt", "a")
		// What landed beside it is nobody's promotion's, and moves away.
		w.must(w.transfer("move", "dev-local/app/c.txt", "other-local/back/c.txt"), http.StatusOK)
		w.wantTree("a move of the file beside it", "dev-local", "app/a.txt", "a", "app/same.txt", "a")
	})
}

// TestAccProtectedFileTransferRights: whether a copy or move onto a promoted
// file says so depends on the caller, as captured on JFrog 7.184.0. Without
// Delete on the file, or on the folder above it, it is an ordinary refusal:
// 403, the promotion is not named and the other files go. With Delete it is
// 409, alone among the other refusals. Nothing is written then, where JFrog
// keeps what it wrote before it, and dry=1 answers the same, where JFrog
// answers 200. A promoted source refuses a move before the target's patterns
// do; a caller who may not delete it is refused for that, where JFrog names
// the promotion, and so is one who may delete its folder but not the file.
func TestAccProtectedFileTransferRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.staged("picky-local", "generic", "", "QA")
		w.must(w.send(http.MethodPost, "/artifactory/api/repositories/picky-local", "admin", `{"includesPattern":"other/**"}`), http.StatusOK)
		w.put("libs-local/f/b.txt", "held")
		k := w.version("app", "1.0.0", "libs-local/f/b.txt")
		w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`),
			http.StatusCreated, k, "DEV", "", "dev-local")
		for user, mayDelete := range map[string][]string{
			"none": nil, "folder": {"f"}, "others": {"f", "f/c.txt"}, "one": {"f", "f/b.txt"}, "all": {"**"},
		} {
			w.user(user)
			w.grant(user+"-source", accessapi.ResourceArtifact, "libs-local", "**", user,
				accessapi.ActionRead|accessapi.ActionWrite|accessapi.ActionDelete)
			for _, target := range []string{"dev-local", "qa-local", "picky-local"} {
				w.grant(user+"-"+target, accessapi.ResourceArtifact, target, "**", user, accessapi.ActionRead|accessapi.ActionWrite)
			}
			for i, include := range mayDelete {
				w.grant(user+"-delete-"+strconv.Itoa(i), accessapi.ResourceArtifact, "dev-local", include, user, accessapi.ActionDelete)
			}
		}
		denied := func(path string) string {
			return "User doesn't have permissions to override 'dev-local:" + path + "'. Needs delete permissions."
		}
		const file, folder = "libs-local/f/b.txt?to=/dev-local/f/b.txt", "libs-local/f?to=/dev-local/"
		cancelled := func(verb, from, to string) string {
			return "Failed to " + verb + " from src=" + from + " to target=/" + to + ": " + protectedBy("dev-local/f/b.txt", k)
		}
		for _, row := range []struct {
			name, user, request string
			texts               []string // of a 403; none is the 409
			lands               bool     // f/c.txt
		}{
			{"onto the file, without delete", "none", file, []string{denied("f/b.txt")}, false},
			{"onto the file, with delete", "all", file, nil, false},
			{"onto the folder, with delete on it and the other file", "others", folder, []string{denied("f/b.txt")}, true},
			{"onto the folder, without delete", "none", folder, []string{denied("f")}, false},
			{"onto the folder, with delete on it alone", "folder", folder, []string{denied("f/b.txt"), denied("f/c.txt")}, false},
			{"onto the folder, with delete on it and the promoted file", "one", folder, nil, false},
			{"onto the folder, with delete", "all", folder, nil, false},
		} {
			for _, verb := range []string{"copy", "move"} {
				for _, dry := range []string{"&dry=1", ""} {
					step := verb + " " + row.name + dry
					w.put("libs-local/f/b.txt", "new b")
					w.put("libs-local/f/c.txt", "new c")
					w.put("dev-local/f/c.txt", "old c")
					rec := w.send(http.MethodPost, "/artifactory/api/"+verb+"/"+row.request+dry, row.user, "")
					switch {
					case row.texts != nil:
						w.transferErrors(step, rec, http.StatusForbidden, row.texts...)
					case row.request == file:
						w.transferRefused(step, rec, cancelled(verb, "libs-local/f/b.txt", "dev-local/f/b.txt"))
					default:
						w.transferRefused(step, rec, cancelled(verb, "libs-local/f", "dev-local/"))
					}
					source, c := []string{"f/b.txt", "new b", "f/c.txt", "new c"}, "old c"
					if row.lands && dry == "" {
						c = "new c"
						if verb == "move" {
							source = source[:2]
						}
					}
					w.wantTree(step, "libs-local", source...)
					w.wantTree(step, "dev-local", "f/b.txt", "held", "f/c.txt", c)
				}
			}
		}

		for _, target := range []string{"qa-local", "picky-local"} {
			for _, dry := range []string{"&dry=1", ""} {
				step := "move of the file to " + target + dry
				request := "/artifactory/api/move/dev-local/f/b.txt?to=/" + target + "/f/b.txt" + dry
				w.transferRefused(step, w.send(http.MethodPost, request, "all", ""), protectedBy("dev-local/f/b.txt", k))
				w.refused(step+", without delete", w.send(http.MethodPost, request, "none", ""), http.StatusForbidden, "Forbidden")
				w.wantTree(step, target)
				w.wantFile(step, "dev-local/f/b.txt", "held")
			}
		}

		// Delete on the folder and on the other file in it is no right to
		// the promoted one: its folder's move answers as without the
		// promotion, whether picky-local rejects the folder or nothing
		// else refuses it.
		w.put("dev-local/f/c.txt", "old c")
		for _, target := range []string{"qa-local", "picky-local"} {
			for _, dry := range []string{"&dry=1", ""} {
				step := "move of the folder to " + target + dry
				request := "/artifactory/api/move/dev-local/f?to=/" + target + "/f" + dry
				w.transferRefused(step, w.send(http.MethodPost, request, "all", ""),
					"Failed to move from src=dev-local/f to target=/"+target+"/f: "+protectedBy("dev-local/f/b.txt", k))
				rec := w.send(http.MethodPost, request, "others", "")
				step += ", without delete on the file"
				switch {
				case target == "picky-local":
					w.transferErrors(step, rec, http.StatusBadRequest,
						"The repository 'picky-local' rejected the resolution of artifact in path 'f' due to a conflict with its include/exclude patterns.",
						"Cannot create/override the path 'picky-local:f'. Skipping this path and all its children.")
				case dry != "":
					w.must(rec, http.StatusOK)
				default:
					w.refused(step, rec, http.StatusForbidden, "Forbidden")
				}
				w.wantTree(step, target)
				w.wantTree(step, "dev-local", "f/b.txt", "held", "f/c.txt", "old c")
			}
		}
	})
}

// TestAccSourceFileNotProtected: the file a version was created from is
// in a repository no promotion targets, so no promotion lists it: it is
// replaced and deleted as before, and the version is promoted all the
// same, from its own copy.
func TestAccSourceFileNotProtected(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		w.promoted("the first promotion", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		w.put("libs-local/app/a.txt", "changed")
		w.remove("libs-local/app/a.txt")
		w.wantTree("the source", "libs-local")
		w.promoted("a promotion after the source went", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "DEV", "qa-local")
		w.wantTree("the new stage", "qa-local", "app/a.txt", "a")
	})
}

// TestAccProtectedPackageFile: a package manager's own routes meet the
// same refusal. npm cannot unpublish a promoted tarball or publish its
// version again, and Maven cannot deploy over a promoted POM. A Maven
// deploy beside a promoted maven-metadata.xml succeeds, and the metadata,
// which the server then rewrites itself, lists the new version. A Nix
// archive promoted before its narinfo is published stays where the
// promotion put it when it is, where one that no promotion holds moves to
// its store path's folder.
func TestAccProtectedPackageFile(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		ctx := t.Context()
		for _, c := range []repo.Config{
			{Key: "npm-src", Class: repo.Local, PackageType: repo.NPM},
			{Key: "mvn-src", Class: repo.Local, PackageType: repo.Maven},
			{Key: "nix-src", Class: repo.Local, PackageType: repo.Nix},
		} {
			if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
				t.Fatal(err)
			}
		}
		w.staged("npm-dev", "npm", "", "DEV")
		w.staged("mvn-dev", "maven", "", "DEV")
		w.staged("nix-dev", "nix", "", "DEV")

		w.sub("npm", func() {
			const tarball = "pkg/-/pkg-1.0.0.tgz"
			publish := func(repository string) *httptest.ResponseRecorder {
				return w.send(http.MethodPut, "/artifactory/api/npm/"+repository+"/pkg", "admin", support.NPMPublishBody("pkg", "1.0.0"))
			}
			w.must(publish("npm-src"), http.StatusCreated)
			k := w.version("pkg", "1.0.0", "npm-src/"+tarball)
			w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "npm-dev")
			held := w.content("npm-dev", tarball)
			if held == "" {
				w.t.Fatalf("the promotion placed %q", w.tree("npm-dev"))
			}
			sentence := protectedBy("npm-dev/"+tarball, k)
			for name, c := range map[string]struct {
				rec  *httptest.ResponseRecorder
				text string
			}{
				"unpublish of the tarball":  {w.send(http.MethodDelete, "/artifactory/api/npm/npm-dev/"+tarball+"/-rev/1-0", "admin", ""), sentence},
				"a publish of the version":  {publish("npm-dev"), deployCancelled + sentence},
				"a delete through the path": {w.send(http.MethodDelete, "/artifactory/npm-dev/"+tarball, "admin", ""), sentence},
			} {
				if c.rec.Code != http.StatusConflict || !strings.Contains(c.rec.Body.String(), c.text) {
					w.t.Fatalf("%s: %d %s, want 409 with %q", name, c.rec.Code, c.rec.Body, c.text)
				}
			}
			if got := w.content("npm-dev", tarball); got != held {
				w.t.Fatalf("after the refusals the tarball is %q, want %q", got, held)
			}
		})

		w.sub("nix", func() {
			const (
				hash    = "fyli4q2yj6vh01bs0jxqbvj5hir5zvqc"
				cache   = "internal/artifacts/ecosystem/nix/testdata/cache/"
				narinfo = hash + ".narinfo"
			)
			meta := repopath.Read(w.t, cache+narinfo)
			info, err := nix.Parse(meta, narinfo)
			if err != nil {
				w.t.Fatal(err)
			}
			native := func(repository, path string, body []byte) {
				w.t.Helper()
				w.must(w.send(http.MethodPut, "/artifactory/api/nix/"+repository+"/"+path, "admin", string(body)), http.StatusCreated)
			}
			native("nix-src", info.URL, repopath.Read(w.t, cache+info.URL))
			held := w.content("nix-src", info.URL)
			k := w.version("nar", "1.0.0", "nix-src/"+info.URL)
			w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "nix-dev")

			stored := "binary-cache/" + hash + "/" + strings.TrimPrefix(info.URL, "nar/")
			for repository, kept := range map[string]string{"nix-dev": held, "nix-src": ""} {
				native(repository, narinfo, meta)
				if got := w.content(repository, info.URL); held == "" || got != kept {
					w.t.Fatalf("after the narinfo %s holds %q at the upload's path, want %q", repository, got, kept)
				}
				if got := w.content(repository, stored); got != held {
					w.t.Fatalf("after the narinfo %s holds %q in the folder, want %q", repository, got, held)
				}
				w.must(w.get("admin", "/artifactory/api/nix/"+repository+"/"+narinfo), http.StatusOK)
			}
			w.refused("the promoted archive", w.send(http.MethodDelete, "/artifactory/nix-dev/"+info.URL, "admin", ""), http.StatusConflict,
				protectedBy("nix-dev/"+info.URL, k))
		})

		w.sub("maven", func() {
			// The derived work of a format runs on the queue, through the
			// artifacts module's own item service, which asks the protector.
			if err := w.art.RegisterWork(ctx); err != nil {
				w.t.Fatal(err)
			}
			derive := func() {
				w.t.Helper()
				for range 100 {
					n, err := w.queue.RunDue(ctx, maven.KindMetadata)
					if err != nil {
						w.t.Fatal(err)
					}
					if n == 0 {
						return
					}
				}
				w.t.Fatal("the metadata work did not end")
			}
			const (
				pom      = "org/acme/app/1.0/app-1.0.pom"
				metadata = "org/acme/app/maven-metadata.xml"
			)
			w.put("mvn-src/"+pom, "<project/>")
			derive()
			if w.content("mvn-src", metadata) == "" {
				w.t.Fatalf("the source has no metadata: %q", w.tree("mvn-src"))
			}
			k := w.version("mvn", "1.0.0", "mvn-src/"+pom, "mvn-src/"+metadata)
			w.promoted("the promotion", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated, k, "DEV", "", "mvn-dev")
			promoted := w.content("mvn-dev", metadata)
			if promoted == "" || promoted != w.content("mvn-src", metadata) {
				w.t.Fatalf("the promotion placed %q", w.tree("mvn-dev"))
			}

			w.refused("a deploy over the promoted POM", w.send(http.MethodPut, "/artifactory/mvn-dev/"+pom, "admin", "<project></project>"),
				http.StatusConflict, deployCancelled+protectedBy("mvn-dev/"+pom, k))
			w.wantFile("after the refused deploy", "mvn-dev/"+pom, "<project/>")

			w.put("mvn-dev/org/acme/app/1.1/app-1.1.pom", "<project/>")
			derive()
			rec := w.must(w.get("admin", "/artifactory/mvn-dev/"+metadata), http.StatusOK)
			if !strings.Contains(rec.Body.String(), "<version>1.1</version>") || !strings.Contains(rec.Body.String(), "<version>1.0</version>") {
				w.t.Fatalf("after a deploy beside it the metadata is:\n%s", rec.Body)
			}
			if got := w.content("mvn-dev", metadata); got == promoted {
				w.t.Fatal("the server did not rewrite the promoted metadata")
			}
			w.wantFile("the promoted POM", "mvn-dev/"+pom, "<project/>")
		})
	})
}

// TestAccPromotionDelete: deleting a promotion answers 200, and 204 with
// async=false, with the work done: the record is gone with the files it
// placed, a file another promotion holds stays and stays protected, a file
// that was there before stays and can then be deleted, and the version's
// stage follows its newest remaining COMPLETED promotion. After a
// replacement with the strategy "all", deleting the older promotion leaves
// the file and deleting the newer removes it.
func TestAccPromotionDelete(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		// dev-two holds a before any promotion.
		w.put("dev-two/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		other := w.version("web", "1.0.0", "libs-local/app/a.txt")
		dev := w.promoted("app to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		shared := w.promoted("web to DEV", w.promote("admin", other, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			other, "DEV", "", "dev-local", "dev-two")
		qa := w.promoted("app to QA", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated, k, "QA", "DEV", "qa-local")

		notFound := func(k model.VersionKey, created string) string {
			return "Promotion record not found, repository: " + k.Repository + ", name: " + k.Name + ", version: " + k.Version +
				", created: " + created
		}
		for _, query := range []string{"", "async=false"} {
			w.refused("an unknown promotion", w.deletePromotion("admin", k, "1", query), http.StatusNotFound, notFound(k, "1"))
			missing := global("app", "9.9.9")
			w.refused("an unknown version", w.deletePromotion("admin", missing, at(dev), query), http.StatusNotFound, notFound(missing, at(dev)))

			w.refused("a time that is no number", w.deletePromotion("admin", k, "yesterday", query), http.StatusNotFound, "Not Found")
		}

		// A promotion that is still placing its files.
		prod := w.promoted("app to PROD, not waited for", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK,
			k, "PROD", "QA", "prod-local")
		w.wantPromotion("before its work", k, prod, "STARTED")
		for _, query := range []string{"", "async=false"} {
			w.refused("a promotion in progress", w.deletePromotion("admin", k, at(prod), query), http.StatusConflict,
				"Promotion of Release Bundle release-bundles-v2/app/1.0.0 is in progress")
		}
		w.drainPromotions()
		w.wantPromotion("after its work", k, prod, "COMPLETED")
		if stage, release := w.current(k); stage != "PROD" || release != "RELEASED" {
			t.Fatalf("after the promotion to PROD the version is at %q, %s", stage, release)
		}
		if got := w.statuses(k); len(got) != 3 {
			t.Fatalf("the refusals changed the promotions: %q", got)
		}

		w.bodiless("the delete of the promotion to PROD", w.deletePromotion("admin", k, at(prod), "async=false"), http.StatusNoContent)
		w.wantTree("after the promotion to PROD went", "prod-local")
		if stage, release := w.current(k); stage != "QA" || release != "PRE_RELEASE" {
			t.Fatalf("after the promotion to PROD went the version is at %q, %s", stage, release)
		}
		w.refused("a second delete", w.deletePromotion("admin", k, at(prod), "async=false"), http.StatusNotFound, notFound(k, at(prod)))

		// An older promotion: the stage stays the newest one's.
		w.bodiless("the delete of the promotion to DEV", w.deletePromotion("admin", k, at(dev), ""), http.StatusOK)
		w.wantTree("a file the other promotion holds stays", "dev-local", "app/a.txt", "a")
		w.wantTree("a file that was there before stays", "dev-two", "app/a.txt", "a")
		if stage, _ := w.current(k); stage != "QA" {
			t.Fatalf("after the promotion to DEV went the version is at %q", stage)
		}
		for _, p := range []string{"dev-local/app/a.txt", "dev-two/app/a.txt"} {
			w.refused("a file the other promotion holds", w.send(http.MethodDelete, "/artifactory/"+p, "admin", ""), http.StatusConflict,
				protectedBy(p, other))
		}
		w.wantOpen("the promotions at the path", "admin", "dev-local/app/a.txt", 1, "web/1.0.0")

		w.bodiless("the delete of the promotion to QA", w.deletePromotion("admin", k, at(qa), "async=true"), http.StatusOK)
		w.wantTree("after the promotion to QA went", "qa-local")
		if stage, release := w.current(k); stage != "" || release != "PRE_RELEASE" {
			t.Fatalf("after its last promotion went the version is at %q, %s", stage, release)
		}
		if got := w.statuses(k); len(got) != 0 {
			t.Fatalf("the version still has the promotions %q", got)
		}

		// The other promotion found both files in place. The one in
		// dev-local was a promotion's, whose place it took, so it goes with
		// the last promotion that holds it. The one in dev-two was there
		// before any promotion: it stays, and nothing holds it any more.
		w.bodiless("the delete of the other promotion", w.deletePromotion("admin", other, at(shared), ""), http.StatusOK)
		w.wantTree("a file only promotions placed", "dev-local")
		w.wantTree("a file that was there before any promotion", "dev-two", "app/a.txt", "a")
		w.remove("dev-two/app/a.txt")

		// Two promotions of one path with different content.
		w.put("libs-local/ow/c.txt", "c1")
		first := w.version("ow", "1.0.0", "libs-local/ow/c.txt")
		older := w.promoted("the first content", w.promote("admin", first, "async=false", `{"stage":"PROD"}`), http.StatusCreated,
			first, "PROD", "", "prod-local")
		w.put("libs-local/ow/c.txt", "c2")
		second := w.version("ow", "2.0.0", "libs-local/ow/c.txt")
		newer := w.promoted("the replacement", w.promote("admin", second, "async=false", `{"stage":"PROD","overwrite_strategy":"all"}`),
			http.StatusCreated, second, "PROD", "", "prod-local")
		w.bodiless("the delete of the older promotion", w.deletePromotion("admin", first, at(older), ""), http.StatusOK)
		w.wantTree("after the older promotion went", "prod-local", "ow/c.txt", "c2")
		w.refused("the replaced file", w.send(http.MethodDelete, "/artifactory/prod-local/ow/c.txt", "admin", ""), http.StatusConflict,
			protectedBy("prod-local/ow/c.txt", second))
		w.bodiless("the delete of the newer promotion", w.deletePromotion("admin", second, at(newer), ""), http.StatusOK)
		w.wantTree("after the newer promotion went", "prod-local")
	})
}

// TestAccPromotionDeleteOfMove: deleting a move does not put back what the
// move took. The earlier promotion stays MOVED and lists no file, the
// version has no stage, and the emptied paths take a client's deploy.
func TestAccPromotionDeleteOfMove(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
		copied := w.promoted("the copy", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		moved := w.promoted("the move", w.promote("admin", k, "async=false&operation=move", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "DEV", "qa-local")
		w.wantTree("after the move", "dev-local")

		w.bodiless("the delete of the move", w.deletePromotion("admin", k, at(moved), "async=false"), http.StatusNoContent)
		for _, repository := range []string{"dev-local", "dev-two", "qa-local"} {
			w.wantTree("after the move went", repository)
		}
		w.wantPromotion("the earlier promotion", k, copied, "MOVED")
		if got := w.statuses(k); !slices.Equal(got, []string{"MOVED"}) {
			t.Fatalf("the promotions are %q", got)
		}
		if got := w.placed(k, copied); len(got) != 0 {
			t.Fatalf("the earlier promotion still lists %q", got)
		}
		if rows := w.rowsOf(k, copied); len(rows) != 0 {
			t.Fatalf("the earlier promotion keeps the rows %+v", rows)
		}
		if stage, release := w.current(k); stage != "" || release != "PRE_RELEASE" {
			t.Fatalf("after the move went the version is at %q, %s", stage, release)
		}
		w.wantOpen("a path the move took", "admin", "dev-local/app/a.txt", 0)
		w.wantOpen("the versions at DEV", "admin", "release-bundles-by-environment/DEV", 0)
		w.put("dev-local/app/a.txt", "mine")
		w.put("dev-local/app/a.txt", "mine again")
		w.remove("dev-local/app/a.txt")
	})
}

// TestAccPromotionRollback: a rollback reverses the version's latest
// promotion and no other: 201 with async=false and 200 otherwise, with the
// captured body; the record is gone with the files it placed, and the
// files an earlier promotion to the same stage placed stay, protected. It
// is refused with its captured 400 without a stage, for another stage than
// the latest promotion's, for an unknown version, a version never promoted
// and a strategy that is none, and with 409 while the promotion to the
// stage is placing its files.
func TestAccPromotionRollback(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		fresh := w.version("fresh", "1.0.0", "libs-local/app/a.txt")
		missing := global("app", "9.9.9")
		first := w.promoted("to DEV, one repository", w.promote("admin", k, "async=false",
			`{"stage":"DEV","included_repository_keys":["dev-local"]}`), http.StatusCreated, k, "DEV", "", "dev-local")
		w.promoted("to DEV again", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "DEV", "dev-local", "dev-two")
		w.promoted("to QA", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated, k, "QA", "DEV", "qa-local")

		const name = "release-bundles-v2/app/1.0.0"
		none := "No promotions found to rollback Release Bundle: release-bundles-v2/"
		for _, row := range []struct {
			name        string
			k           model.VersionKey
			query, body string
			text        string
		}{
			{"no stage", k, "", "", "Parameter from_stage must be provided"},
			{"no stage, async=false", k, "async=false", `{"overwrite_strategy":"all"}`, "Parameter from_stage must be provided"},
			{"another stage", k, "from_stage=DEV", "", "Invalid rollback request for Release Bundle " + name +
				": the latest promotion is at the stage QA, not DEV"},
			{"another stage, by its earlier name", k, "from_environment=PROD", "", "Invalid rollback request for Release Bundle " + name +
				": the latest promotion is at the stage QA, not PROD"},
			{"the stage in another case", k, "from_stage=qa", "", "Invalid rollback request for Release Bundle " + name +
				": the latest promotion is at the stage QA, not qa"},
			{"an unknown version", missing, "from_stage=QA", "", none + "app/9.9.9"},
			{"a version never promoted", fresh, "from_stage=QA", "", none + "fresh/1.0.0"},
			{
				"a strategy that is none", k, "from_stage=QA", `{"overwrite_strategy":"sometimes"}`,
				"Failed to rollback from QA Release Bundle: " + name,
			},
			{"a body that is not JSON", k, "from_stage=QA", `{`, "An error has occurred while attempting to parse the sent JSON"},
		} {
			w.refused(row.name, w.rollback("admin", row.k, row.query, row.body), http.StatusBadRequest, row.text)
		}
		if got := w.statuses(k); len(got) != 3 {
			t.Fatalf("the refusals changed the promotions: %q", got)
		}
		w.wantTree("after the refusals", "qa-local", "app/a.txt", "a")

		// A promotion to the stage that is still placing its files.
		w.promoted("to PROD, not waited for", w.promote("admin", k, "", `{"stage":"PROD"}`), http.StatusOK, k, "PROD", "QA", "prod-local")
		w.refused("a promotion in progress", w.rollback("admin", k, "from_stage=PROD&async=false", ""), http.StatusConflict,
			"Promotion of Release Bundle "+name+" is in progress")
		w.drainPromotions()
		if stage, release := w.current(k); stage != "PROD" || release != "RELEASED" {
			t.Fatalf("after the promotion to PROD the version is at %q, %s", stage, release)
		}

		w.rolledBack("from PROD", w.rollback("admin", k, "from_stage=PROD&async=false", ""), http.StatusCreated, k, "PROD", "QA")
		w.wantTree("after the rollback from PROD", "prod-local")
		if stage, release := w.current(k); stage != "QA" || release != "PRE_RELEASE" {
			t.Fatalf("after the rollback from PROD the version is at %q, %s", stage, release)
		}
		if got := w.statuses(k); len(got) != 3 {
			t.Fatalf("after the rollback from PROD the promotions are %q", got)
		}

		w.rolledBack("from QA, by the stage's earlier name", w.rollback("admin", k, "from_environment=QA", `{"overwrite_strategy":"skip"}`),
			http.StatusOK, k, "QA", "DEV")
		w.wantTree("after the rollback from QA", "qa-local")
		w.wantTree("the earlier stage", "dev-two", "app/a.txt", "a")

		// The newer of two promotions to DEV: what the older placed stays.
		w.rolledBack("from DEV", w.rollback("admin", k, "from_stage=DEV&async=true", `{"overwrite_strategy":"latest"}`),
			http.StatusOK, k, "DEV", "DEV")
		w.wantTree("a file only the newer promotion placed", "dev-two")
		w.wantTree("a file the older promotion placed", "dev-local", "app/a.txt", "a")
		w.refused("the file the older promotion placed", w.send(http.MethodDelete, "/artifactory/dev-local/app/a.txt", "admin", ""),
			http.StatusConflict, protectedBy("dev-local/app/a.txt", k))
		if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED"}) {
			t.Fatalf("after three rollbacks the promotions are %q", got)
		}
		w.wantPromotion("the promotion that is left", k, first, "COMPLETED")

		w.rolledBack("from DEV, the last promotion", w.rollback("admin", k, "from_stage=DEV&async=false", `{}`),
			http.StatusCreated, k, "DEV", "")
		w.wantTree("after the last rollback", "dev-local")
		if stage, release := w.current(k); stage != "" || release != "PRE_RELEASE" {
			t.Fatalf("after the last rollback the version is at %q, %s", stage, release)
		}
		w.refused("a rollback with nothing left", w.rollback("admin", k, "from_stage=DEV", ""), http.StatusBadRequest, none+"app/1.0.0")
	})
}

// TestAccPromotionRollbackOfMove: rolling a move back puts the files it
// took back at the earlier stage with their properties, the earlier
// promotion is COMPLETED and holds them again, and they are protected
// again. Other content at such a path stays under "skip" and "latest",
// where the earlier promotion then no longer lists the path, and is
// replaced under "all". A rollback restores nothing another move took.
func TestAccPromotionRollbackOfMove(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		for _, strategy := range []string{"", "skip", "latest", "all"} {
			// One bundle and one folder for each strategy, in one world.
			name := "move-" + strategy
			if strategy == "" {
				name = "move-default"
			}
			w.sub("strategy "+strategy, func() {
				a, b := name+"/a.txt", name+"/b.txt"
				w.put("libs-local/"+a, "a of "+name)
				w.put("libs-local/"+b, "b of "+name)
				k := w.version(name, "1.0.0", "libs-local/"+a, "libs-local/"+b)
				_, copied := w.promotion("the copy", w.promote("admin", k, "async=false",
					`{"stage":"DEV","included_repository_keys":["dev-local"],"artifact_additional_properties":[{"key":"added","values":["1"]}]}`),
					http.StatusCreated)
				w.promoted("the move", w.promote("admin", k, "async=false&operation=move", `{"stage":"QA"}`), http.StatusCreated,
					k, "QA", "DEV", "qa-local")
				w.wantFile("after the move", "dev-local/"+a, "")
				w.wantFile("after the move", "dev-local/"+b, "")
				w.wantPromotion("the copy after the move", k, copied, "MOVED")
				// Somebody deploys other content where a was.
				w.put("dev-local/"+a, "other")

				body := ""
				if strategy != "" {
					body = `{"overwrite_strategy":"` + strategy + `"}`
				}
				w.rolledBack("the rollback", w.rollback("admin", k, "from_stage=QA&async=false", body), http.StatusCreated, k, "QA", "DEV")
				w.wantFile("the new stage", "qa-local/"+a, "")
				w.wantFile("the new stage", "qa-local/"+b, "")
				w.wantFile("a file put back", "dev-local/"+b, "b of "+name)
				w.wantPromotion("the copy after the rollback", k, copied, "COMPLETED")
				if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED"}) {
					w.t.Fatalf("the promotions are %q", got)
				}
				if stage, _ := w.current(k); stage != "DEV" {
					w.t.Fatalf("after the rollback the version is at %q", stage)
				}
				if got := w.properties("dev-local", b); !reflect.DeepEqual(got, map[string][]string{"added": {"1"}}) {
					w.t.Fatalf("the file put back has the properties %v", got)
				}
				w.refused("the file put back", w.send(http.MethodDelete, "/artifactory/dev-local/"+b, "admin", ""), http.StatusConflict,
					protectedBy("dev-local/"+b, k))

				if strategy == "all" {
					w.wantFile("other content, replaced", "dev-local/"+a, "a of "+name)
					if got := w.placed(k, copied); !slices.Equal(got, []string{"dev-local/" + a, "dev-local/" + b}) {
						w.t.Fatalf("the copy lists %q", got)
					}
					if got := w.properties("dev-local", a); !reflect.DeepEqual(got, map[string][]string{
						"added": {"1"}, model.OverwrittenByProperty: {"default/" + name + ":1.0.0"},
					}) {
						w.t.Fatalf("the file that replaced other content has the properties %v", got)
					}
					w.refused("the file that replaced other content", w.send(http.MethodDelete, "/artifactory/dev-local/"+a, "admin", ""),
						http.StatusConflict, protectedBy("dev-local/"+a, k))
					return
				}
				w.wantFile("other content, kept", "dev-local/"+a, "other")
				if got := w.placed(k, copied); !slices.Equal(got, []string{"dev-local/" + b}) {
					w.t.Fatalf("the copy lists %q", got)
				}
				w.wantOpen("the kept path", "admin", "dev-local/"+a, 0)
				// Nobody's promotion holds the kept content.
				w.remove("dev-local/" + a)
			})
		}

		w.sub("a move after a deleted move", func() {
			w.put("libs-local/seq/a.txt", "a of seq")
			k := w.version("seq", "1.0.0", "libs-local/seq/a.txt")
			copied := w.promoted("the copy", w.promote("admin", k, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`),
				http.StatusCreated, k, "DEV", "", "dev-local")
			first := w.promoted("the first move", w.promote("admin", k, "async=false&operation=move", `{"stage":"QA"}`), http.StatusCreated,
				k, "QA", "DEV", "qa-local")
			w.bodiless("the delete of the first move", w.deletePromotion("admin", k, at(first), ""), http.StatusOK)
			w.promoted("the second move", w.promote("admin", k, "async=false&operation=move", `{"stage":"PROD"}`), http.StatusCreated,
				k, "PROD", "", "prod-local")
			w.wantFile("after the second move", "prod-local/seq/a.txt", "a of seq")
			w.rolledBack("the rollback of the second move", w.rollback("admin", k, "from_stage=PROD&async=false", `{"overwrite_strategy":"all"}`),
				http.StatusCreated, k, "PROD", "")
			for _, repository := range []string{"dev-local", "qa-local", "prod-local"} {
				w.wantFile("after the rollback", repository+"/seq/a.txt", "")
			}
			w.wantPromotion("the copy", k, copied, "MOVED")
			if got := w.placed(k, copied); len(got) != 0 {
				w.t.Fatalf("the copy lists %q", got)
			}
			if got := w.statuses(k); !slices.Equal(got, []string{"MOVED"}) {
				w.t.Fatalf("the promotions are %q", got)
			}
		})
	})
}

// TestAccPromotionDeleteWithVersion: deleting a version removes every
// promotion of it and the files they placed, and leaves a file another
// version's promotion holds and one that was there before. The emptied
// paths take a client's deploy. A restored version has no promotion.
func TestAccPromotionDeleteWithVersion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		// dev-two holds a before any promotion.
		w.put("dev-two/app/a.txt", "a")
		k := global("app", "1.0.0")
		created := w.created("the create", w.create("admin", "async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt", "libs-local/app/b.txt")...)), http.StatusCreated, k)
		other := w.version("web", "1.0.0", "libs-local/app/a.txt")
		w.promoted("app to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		w.promoted("app to QA, a move", w.promote("admin", k, "async=false&operation=move", `{"stage":"QA"}`), http.StatusCreated,
			k, "QA", "DEV", "qa-local")
		w.promoted("app to DEV again", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "QA", "dev-local", "dev-two")
		w.promoted("web to DEV", w.promote("admin", other, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`),
			http.StatusCreated, other, "DEV", "", "dev-local")
		if got := w.promotionsStored(k); got != 3 {
			t.Fatalf("%d promotions before the delete, want 3", got)
		}

		w.bodiless("the delete of the version", w.del("admin", k, "async=false"), http.StatusNoContent)
		if got := w.promotionsStored(k); got != 0 {
			t.Fatalf("%d promotions are left of the deleted version", got)
		}
		w.wantTree("a stage only the version was at", "qa-local")
		w.wantTree("a file the other version's promotion holds", "dev-local", "app/a.txt", "a")
		w.wantTree("a file that was there before", "dev-two", "app/a.txt", "a")
		w.wantOpen("the versions at QA", "admin", "release-bundles-by-environment/QA", 0)
		w.wantOpen("the promotions at a path", "admin", "dev-local/app/a.txt", 1, "web/1.0.0")
		w.refused("the other version's file", w.send(http.MethodDelete, "/artifactory/dev-local/app/a.txt", "admin", ""),
			http.StatusConflict, protectedBy("dev-local/app/a.txt", other))

		// The paths are nobody's now.
		w.put("qa-local/app/a.txt", "mine")
		w.put("dev-local/app/b.txt", "mine")
		w.put("dev-local/app/b.txt", "mine again")
		w.remove("dev-two/app/a.txt")

		w.restored("the restore", w.restore("admin", k), k, created)
		if got := w.statuses(k); len(got) != 0 {
			t.Fatalf("the restored version has the promotions %q", got)
		}
		if stage, release := w.current(k); stage != "" || release != "PRE_RELEASE" {
			t.Fatalf("the restored version is at %q, %s", stage, release)
		}
		w.wantTree("after the restore", "qa-local", "app/a.txt", "mine")
		w.remove("qa-local/app/a.txt")
	})
}

// TestAccPromotionDeleteAndRollbackPermissions: deleting a promotion needs
// Delete on the bundle, and a rollback Read, distribute and Delete, asked
// in that order; both need delete on each path they remove. Each refusal
// is 403 with its captured text, the same for a version that exists and
// one that does not, 401 without credentials, and changes nothing.
func TestAccPromotionDeleteAndRollbackPermissions(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt")
		missing := global("app", "9.9.9")
		const (
			read       = accessapi.ActionRead
			write      = accessapi.ActionWrite
			annotate   = accessapi.ActionAnnotate
			remove     = accessapi.ActionDelete
			distribute = accessapi.ActionExecute
		)
		targets := []string{"dev-local", "dev-two", "qa-local", "prod-local"}
		// Each of the first three lacks one action on bundles and holds
		// every right on the targets; nopath holds every action on bundles
		// and cannot delete in qa-local.
		for name, actions := range map[string]accessapi.Actions{
			"noread":       write | annotate | remove | distribute,
			"nodistribute": read | write | annotate | remove,
			"nodelete":     read | write | annotate | distribute,
			"nopath":       read | write | annotate | remove | distribute,
			"full":         read | remove | distribute,
		} {
			w.user(name)
			w.grant(name+"-bundles", accessapi.ResourceReleaseBundle, storing, "**", name, actions)
			for _, repository := range targets {
				rights := read | write | annotate | remove
				if name == "nopath" && repository == "qa-local" {
					rights = read | write | annotate
				}
				w.grant(name+"-on-"+repository, accessapi.ResourceArtifact, repository, "**", name, rights)
			}
		}
		dev := w.promoted("to DEV", w.promote("admin", k, "async=false", `{"stage":"DEV"}`), http.StatusCreated,
			k, "DEV", "", "dev-local", "dev-two")
		qa := w.promoted("to QA", w.promote("admin", k, "async=false", `{"stage":"QA"}`), http.StatusCreated, k, "QA", "DEV", "qa-local")
		untouched := func(step string) {
			t.Helper()
			if got := w.statuses(k); !slices.Equal(got, []string{"COMPLETED", "COMPLETED"}) {
				t.Fatalf("%s: the promotions are %q", step, got)
			}
			w.wantTree(step, "qa-local", "app/a.txt", "a")
			w.wantTree(step, "dev-local", "app/a.txt", "a")
			if stage, _ := w.current(k); stage != "QA" {
				t.Fatalf("%s: the version is at %q", step, stage)
			}
		}
		const bundle = "release-bundles-v2/app"
		texts := map[string]string{
			"noread":       "No permission to read a Release Bundle in path: " + bundle,
			"nodistribute": "No permission to distribute a Release Bundle in path: " + bundle,
			"nodelete":     "No permission to delete a Release Bundle in path: " + bundle,
		}

		for _, version := range []model.VersionKey{k, missing} {
			for _, created := range []string{at(qa), "1", "yesterday"} {
				step := "a delete of " + version.Version + "/" + created
				// Delete on the bundle is Read and Delete.
				for _, user := range []string{"noread", "nodelete"} {
					w.refused(step+" by "+user, w.deletePromotion(user, version, created, ""), http.StatusForbidden, texts["nodelete"])
				}
				w.refused(step+" by reader", w.deletePromotion("reader", version, created, "async=false"), http.StatusForbidden,
					texts["nodelete"])
				if rec := w.deletePromotion("", version, created, ""); rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s without credentials: %d %s", step, rec.Code, rec.Body)
				}
			}
			for _, query := range []string{"", "from_stage=QA", "from_stage=QA&async=false"} {
				step := "a rollback of " + version.Version + " with " + query
				for user, text := range texts {
					w.refused(step+" by "+user, w.rollback(user, version, query, ""), http.StatusForbidden, text)
				}
				w.refused(step+" by reader", w.rollback("reader", version, query, ""), http.StatusForbidden, texts["noread"])
				if rec := w.rollback("", version, query, ""); rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s without credentials: %d %s", step, rec.Code, rec.Body)
				}
			}
		}
		untouched("after the refusals for the bundle")

		// The rights on the paths that would be removed.
		w.refused("a delete without delete on a path", w.deletePromotion("nopath", k, at(qa), "async=false"), http.StatusForbidden,
			"No permission to delete an artifact in path: qa-local/app/a.txt")
		w.refused("a rollback without delete on a path", w.rollback("nopath", k, "from_stage=QA&async=false", ""), http.StatusForbidden,
			"Failed to rollback from QA Release Bundle: release-bundles-v2/app/1.0.0")
		untouched("after the refusals for a path")

		w.rolledBack("a rollback with every right", w.rollback("full", k, "from_stage=QA&async=false", ""), http.StatusCreated, k, "QA", "DEV")
		w.wantTree("after the rollback", "qa-local")
		// nopath may delete in the repositories of DEV.
		w.bodiless("a delete with every right it needs", w.deletePromotion("nopath", k, at(dev), "async=false"), http.StatusNoContent)
		w.wantTree("after the delete", "dev-local")
		w.wantTree("after the delete", "dev-two")
		if got := w.statuses(k); len(got) != 0 {
			t.Fatalf("the promotions are %q", got)
		}
	})
}
