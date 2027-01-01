package artifacts_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// What a copy or move from libs-local to other-local reports of an item it
// refuses, in JFrog 7.184.0's words.
func rejectedByTarget(p string) string {
	return "The repository 'other-local' rejected the resolution of artifact in path '" + p +
		"' due to a conflict with its include/exclude patterns."
}

func skippedFolder(p string) string {
	return "Cannot create/override the path 'other-local:" + p + "'. Skipping this path and all its children."
}

func notReplaced(p string) string {
	return "User doesn't have permissions to override 'other-local:" + p + "'. Needs delete permissions."
}

// paths lists everything in a repository, a folder with a trailing slash.
func (w *itemWorld) paths(key string) []string {
	w.t.Helper()
	items, _, err := w.db.Items().Descendants(context.Background(), key, false, "", kernel.Page{})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		p := it.FullPath()
		if it.Folder {
			p += "/"
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// allow grants user the actions on the paths of key that include matches
// and exclude does not.
func allow(t *testing.T, w *itemWorld, name, key string, a api.Actions, include, exclude []string) {
	t.Helper()
	if err := w.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: name,
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"user": a}},
			Targets: map[string]accesstest.Target{key: {Include: include, Exclude: exclude}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

// refusedTransfer is a copy and a move of from in libs-local to to, by a
// caller with every right but Delete on other-local, which mayDelete and
// notDelete grant it there, or by an administrator. A file there holds
// other content than the source's unless same is set.
type refusedTransfer struct {
	name                  string
	from, to              string
	failFast, admin, same bool
	source, target        []string
	include, exclude      string
	mayDelete, notDelete  []string
	status                int
	messages              []string
	// there is other-local afterwards, and left libs-local after the move.
	there, left []string
}

var refusedTransfers = []refusedTransfer{
	{
		name: "patterns reject a file", from: "f", to: "f",
		source: []string{"f/ok.txt", "f/s/x.txt", "f/s/y.txt"}, exclude: "**/x.txt",
		status: 403, messages: []string{rejectedByTarget("f/s/x.txt")},
		there: []string{"f/", "f/ok.txt", "f/s/", "f/s/y.txt"},
		left:  []string{"f/", "f/s/", "f/s/x.txt"},
	},
	{
		name: "patterns reject a folder's files", from: "f", to: "f",
		source: []string{"f/ok.txt", "f/sub/a.txt", "f/sub/b.txt"}, exclude: "**/sub/*",
		status: 403, messages: []string{rejectedByTarget("f/sub/a.txt"), rejectedByTarget("f/sub/b.txt")},
		there: []string{"f/", "f/ok.txt"},
		left:  []string{"f/", "f/sub/", "f/sub/a.txt", "f/sub/b.txt"},
	},
	{
		name: "patterns reject a folder", from: "f", to: "f",
		source: []string{"f/ok.txt", "f/sub/a.txt", "f/sub/b.txt"}, exclude: "**/sub/**",
		status: 400, messages: []string{rejectedByTarget("f/sub"), skippedFolder("f/sub")},
		there: []string{"f/", "f/ok.txt"},
		left:  []string{"f/", "f/sub/", "f/sub/a.txt", "f/sub/b.txt"},
	},
	{
		name: "patterns reject a folder, for an administrator", from: "f", to: "f", admin: true,
		source: []string{"f/ok.txt", "f/sub/a.txt", "f/sub/b.txt"}, exclude: "**/sub/**",
		status: 400, messages: []string{rejectedByTarget("f/sub"), skippedFolder("f/sub")},
		there: []string{"f/", "f/ok.txt"},
		left:  []string{"f/", "f/sub/", "f/sub/a.txt", "f/sub/b.txt"},
	},
	{
		name: "patterns reject an empty folder", from: "f", to: "f",
		source: []string{"f/emp/", "f/ok.txt"}, exclude: "**/emp",
		status: 400, messages: []string{rejectedByTarget("f/emp"), skippedFolder("f/emp")},
		there: []string{"f/", "f/ok.txt"}, left: []string{"f/", "f/emp/"},
	},
	{
		name: "patterns reject the source folder", from: "f/emp", to: "f/emp",
		source: []string{"f/emp/"}, exclude: "**/emp",
		status: 400, messages: []string{rejectedByTarget("f/emp"), skippedFolder("f/emp")},
		left: []string{"f/", "f/emp/"},
	},
	{
		name: "an accepted empty folder goes", from: "f", to: "f",
		source: []string{"f/ok.txt", "f/sub/"}, include: "**/*.txt",
		status: 200, there: []string{"f/", "f/ok.txt", "f/sub/"},
	},
	{
		name: "a folder, then a file", from: "f", to: "f",
		source: []string{"f/a.txt", "f/b/x.txt", "f/c.txt"}, exclude: "**/b/**,**/c.txt",
		status:   403,
		messages: []string{rejectedByTarget("f/b"), skippedFolder("f/b"), rejectedByTarget("f/c.txt")},
		there:    []string{"f/", "f/a.txt"}, left: []string{"f/", "f/b/", "f/b/x.txt", "f/c.txt"},
	},
	{
		name: "a file, then a folder", from: "f", to: "f",
		source: []string{"f/a.txt", "f/b/x.txt", "f/c.txt"}, exclude: "**/b/**,**/a.txt",
		status:   400,
		messages: []string{rejectedByTarget("f/a.txt"), rejectedByTarget("f/b"), skippedFolder("f/b")},
		there:    []string{"f/", "f/c.txt"}, left: []string{"f/", "f/a.txt", "f/b/", "f/b/x.txt"},
	},
	{
		// What a folder holds itself goes before what its folders hold, and
		// each of those by name, whichever store the server runs on.
		name: "failFast keeps what went before", from: "f", to: "f", failFast: true,
		source: []string{"f/a/one.txt", "f/b/x.txt", "f/b/y.txt", "f/c/two.txt", "f/d.txt"}, exclude: "**/x.txt",
		status: 403, messages: []string{rejectedByTarget("f/b/x.txt")},
		there: []string{"f/", "f/a/", "f/a/one.txt", "f/d.txt"},
		left:  []string{"f/", "f/b/", "f/b/x.txt", "f/b/y.txt", "f/c/", "f/c/two.txt"},
	},
	{
		name: "a whole repository", from: "", to: "all",
		source: []string{"f/x.txt", "f/y.txt"}, exclude: "**/x.txt",
		status: 403, messages: []string{rejectedByTarget("all/f/x.txt")},
		there: []string{"all/", "all/f/", "all/f/y.txt"}, left: []string{"f/", "f/x.txt"},
	},
	{
		name: "patterns reject the source file", from: "f/x.txt", to: "f/x.txt",
		source: []string{"f/x.txt"}, exclude: "**/x.txt",
		status: 403, messages: []string{rejectedByTarget("f/x.txt")}, left: []string{"f/", "f/x.txt"},
	},
	{
		name: "a folder exists", from: "g", to: "",
		source: []string{"g/a.txt", "g/b.txt"}, target: []string{"g/a.txt"},
		status: 403, messages: []string{notReplaced("g")},
		there: []string{"g/", "g/a.txt"}, left: []string{"g/", "g/a.txt", "g/b.txt"},
	},
	{
		name: "a folder with the same files exists", from: "g", to: "", same: true,
		source: []string{"g/a.txt", "g/b.txt"}, target: []string{"g/a.txt", "g/b.txt"},
		status: 403, messages: []string{notReplaced("g")},
		there: []string{"g/", "g/a.txt", "g/b.txt"}, left: []string{"g/", "g/a.txt", "g/b.txt"},
	},
	{
		name: "a file below with the same content exists", from: "g", to: "", same: true,
		source: []string{"g/a.txt", "g/b.txt"}, target: []string{"g/a.txt", "g/b.txt"},
		mayDelete: []string{"**"}, notDelete: []string{"g/b.txt"},
		status: 403, messages: []string{notReplaced("g/b.txt")},
		there: []string{"g/", "g/a.txt", "g/b.txt"}, left: []string{"g/", "g/b.txt"},
	},
	{
		// Without a slash the source lands inside the folder that exists,
		// where nothing is yet.
		name: "into a folder that exists", from: "g", to: "g",
		source: []string{"g/a.txt"}, target: []string{"g/a.txt"},
		status: 200, there: []string{"g/", "g/a.txt", "g/g/", "g/g/a.txt"},
	},
	{
		name: "an empty folder exists", from: "g", to: "",
		source: []string{"g/a.txt"}, target: []string{"g/"},
		status: 403, messages: []string{notReplaced("g")},
		there: []string{"g/"}, left: []string{"g/", "g/a.txt"},
	},
	{
		name: "a folder exists in a whole repository's target", from: "", to: "",
		source: []string{"g/a.txt", "h.txt"}, target: []string{"g/"},
		status: 403, messages: []string{notReplaced("g")},
		there: []string{"g/", "h.txt"}, left: []string{"g/", "g/a.txt"},
	},
	{
		// A right below the folder is none on the folder.
		name: "a folder below exists", from: "g", to: "",
		source: []string{"g/a.txt", "g/s/deep/c.txt"}, target: []string{"g/s/"},
		mayDelete: []string{"g/**"}, notDelete: []string{"g/s", "g/s/*"},
		status: 403, messages: []string{notReplaced("g/s")},
		there: []string{"g/", "g/a.txt", "g/s/"},
		left:  []string{"g/", "g/s/", "g/s/deep/", "g/s/deep/c.txt"},
	},
	{
		name: "a file below exists", from: "g", to: "",
		source: []string{"g/a.txt", "g/b.txt", "g/s/c.txt"}, target: []string{"g/a.txt", "g/b.txt"},
		mayDelete: []string{"**"}, notDelete: []string{"g/b.txt"},
		status: 403, messages: []string{notReplaced("g/b.txt")},
		there: []string{"g/", "g/a.txt", "g/b.txt", "g/s/", "g/s/c.txt"},
		left:  []string{"g/", "g/b.txt"},
	},
	{
		name: "failFast at the first file that exists", from: "g", to: "", failFast: true,
		source: []string{"g/a.txt", "g/b.txt", "g/c.txt"}, target: []string{"g/a.txt", "g/c.txt"},
		mayDelete: []string{"**"}, notDelete: []string{"g/*.txt"},
		status: 403, messages: []string{notReplaced("g/a.txt")},
		there: []string{"g/", "g/a.txt", "g/c.txt"},
		left:  []string{"g/", "g/a.txt", "g/b.txt", "g/c.txt"},
	},
	{
		name: "the file exists", from: "g/a.txt", to: "g/a.txt",
		source: []string{"g/a.txt"}, target: []string{"g/a.txt"},
		status: 403, messages: []string{notReplaced("g/a.txt")},
		there: []string{"g/", "g/a.txt"}, left: []string{"g/", "g/a.txt"},
	},
	{
		name: "no patterns and no folder there", from: "f", to: "f",
		source: []string{"f/ok.txt", "f/s/x.txt"},
		status: 200, there: []string{"f/", "f/ok.txt", "f/s/", "f/s/x.txt"},
	},
	{
		name: "a folder exists and may be replaced", from: "g", to: "",
		source: []string{"g/a.txt", "g/s/c.txt"}, target: []string{"g/a.txt", "g/s/"},
		mayDelete: []string{"**"},
		status:    200, there: []string{"g/", "g/a.txt", "g/s/", "g/s/c.txt"},
	},
}

// run makes the copy or move, or its dry run, and compares the answer and
// both repositories with what JFrog 7.184.0 does. A dry run answers as the
// request it stands for, which JFrog's does not for a folder [I].
func (c refusedTransfer) run(t *testing.T, verb string, dry bool) {
	t.Helper()
	w := newItemWorld(t, false)
	fill := func(key string, paths []string) {
		for _, p := range paths {
			body := key + " " + p
			if c.same {
				body = p
			}
			if strings.HasSuffix(p, "/") {
				body = ""
			}
			w.put("/artifactory/"+key+"/"+p, body)
		}
	}
	fill("libs-local", c.source)
	fill("other-local", c.target)
	w.patchRepo("other-local", func(r *repo.Config) {
		if c.include != "" {
			r.IncludesPattern = &c.include
		}
		r.ExcludesPattern = &c.exclude
	})
	all := []string{"**"}
	allow(t, w, "source", "libs-local", api.ActionRead|api.ActionWrite|api.ActionDelete, all, nil)
	allow(t, w, "target", "other-local", api.ActionRead|api.ActionWrite, all, nil)
	if len(c.mayDelete) > 0 {
		allow(t, w, "replace", "other-local", api.ActionDelete, c.mayDelete, c.notDelete)
	}
	source, target := w.paths("libs-local"), w.paths("other-local")

	query := "?to=/other-local/" + c.to
	if c.failFast {
		query += "&failFast=1"
	}
	if dry {
		query += "&dry=1"
	}
	as := "user"
	if c.admin {
		as = "admin"
	}
	rec := w.do(http.MethodPost, "/artifactory/api/"+verb+"/libs-local/"+c.from+query, as, "")
	wantStatus(t, rec, c.status)
	if got := rec.Header().Get("Content-Type"); got != copyOrMoveType {
		t.Errorf("content type %q", got)
	}
	var messages []string
	for _, m := range report(t, rec.Body.Bytes()) {
		if m["level"] == item.LevelError || c.status != http.StatusOK {
			messages = append(messages, m["message"])
		}
	}
	if !slices.Equal(messages, c.messages) {
		t.Errorf("messages %q, want %q", messages, c.messages)
	}
	if !dry {
		target = c.there
		if verb == "move" {
			source = c.left
		}
	}
	if got := w.paths("other-local"); !slices.Equal(got, target) {
		t.Errorf("target %q, want %q", got, target)
	}
	if got := w.paths("libs-local"); !slices.Equal(got, source) {
		t.Errorf("source %q, want %q", got, source)
	}
}

// A copy or move that the target's patterns refuse in part, or that would
// replace an item its caller may not delete, answers 403, or 400 when a
// folder's own path is rejected, with a message for each refusal and no
// summary, and writes the rest, as captured on JFrog 7.184.0 (#2883).
func TestAccCopyAndMoveRefusedInPart(t *testing.T) {
	for _, c := range refusedTransfers {
		t.Run(c.name, func(t *testing.T) {
			for _, verb := range []string{"copy", "move"} {
				t.Run(verb, func(t *testing.T) { c.run(t, verb, false) })
				t.Run(verb+" dry", func(t *testing.T) { c.run(t, verb, true) })
			}
		})
	}
}

// Each folder that exists is judged at its own path, as captured on JFrog
// 7.184.0: a right on something deeper does not count for the folder above
// it, and f/** covers f where f/* does not. Nothing here is replaced. Only a
// dry run that refuses the deeper folder differs, where JFrog answers 200.
func TestAccCopyAndMoveOntoExistingFolderRights(t *testing.T) {
	source := []string{"f/", "f/one.txt", "f/sub/", "f/sub/two.txt"}
	target := []string{"f/", "f/old.txt", "f/sub/", "f/sub/old2.txt"}
	for _, r := range []struct {
		name      string
		mayDelete []string
		refused   string // the folder the message names, if any
	}{
		{"on nothing", nil, "f"},
		{"on the folder below", []string{"f/sub/**"}, "f"},
		{"on all from the folder down", []string{"f/**"}, ""},
		{"on what the folder holds", []string{"f/*"}, "f"},
		{"on a file below", []string{"f/one.txt"}, "f"},
		{"on the folder alone", []string{"f"}, "f/sub"},
		{"on the folder and a deeper file", []string{"f", "f/sub/two.txt"}, "f/sub"},
		{"on both folders", []string{"f", "f/sub"}, ""},
	} {
		c := refusedTransfer{
			name: r.name, from: "f", to: "", mayDelete: r.mayDelete,
			source: []string{"f/one.txt", "f/sub/two.txt"}, target: []string{"f/old.txt", "f/sub/old2.txt"},
			status: http.StatusForbidden, there: target, left: source,
		}
		switch r.refused {
		case "":
			c.status, c.left = http.StatusOK, nil
			c.there = []string{"f/", "f/old.txt", "f/one.txt", "f/sub/", "f/sub/old2.txt", "f/sub/two.txt"}
		case "f/sub":
			c.there = []string{"f/", "f/old.txt", "f/one.txt", "f/sub/", "f/sub/old2.txt"}
			c.left = []string{"f/", "f/sub/", "f/sub/two.txt"}
		}
		if r.refused != "" {
			c.messages = []string{notReplaced(r.refused)}
		}
		t.Run(c.name, func(t *testing.T) {
			for _, verb := range []string{"copy", "move"} {
				t.Run(verb, func(t *testing.T) { c.run(t, verb, false) })
				t.Run(verb+" dry", func(t *testing.T) { c.run(t, verb, true) })
			}
		})
	}
}

// Delete and Write are asked on a file alone, not on the checksum file
// beside it.
func TestAccCopyAndMoveRefusedChecksumFile(t *testing.T) {
	for _, c := range []struct {
		mayDelete string
		status    int
	}{{"**/*.sha1", http.StatusForbidden}, {"**/*.jar", http.StatusOK}} {
		for _, verb := range []string{"copy", "move"} {
			t.Run(verb+" "+c.mayDelete, func(t *testing.T) {
				w := newItemWorld(t, false)
				for _, key := range []string{"libs-local", "other-local"} {
					w.put("/artifactory/"+key+"/a/x.jar", key)
					w.put("/artifactory/"+key+"/a/x.jar.sha1", sha1Hex(key))
				}
				allow(t, w, "source", "libs-local", api.ActionRead|api.ActionDelete, []string{"**"}, nil)
				allow(t, w, "target", "other-local", api.ActionRead|api.ActionWrite, []string{"**"}, nil)
				allow(t, w, "replace", "other-local", api.ActionDelete, []string{c.mayDelete}, nil)
				rec := w.do(http.MethodPost,
					"/artifactory/api/"+verb+"/libs-local/a/x.jar?to=/other-local/a/x.jar", "user", "")
				wantStatus(t, rec, c.status)
				if c.status == http.StatusForbidden &&
					!strings.Contains(rec.Body.String(), notReplaced("a/x.jar")) {
					t.Errorf("messages %s", rec.Body)
				}
			})
		}
	}
}

// A caller who may not write a checksum file's path still copies and moves
// the file it belongs to: a checksum is no item of its own.
func TestAccCopyAndMoveWithoutWriteOnChecksumFile(t *testing.T) {
	for _, verb := range []string{"copy", "move"} {
		t.Run(verb, func(t *testing.T) {
			w := newItemWorld(t, false)
			w.put("/artifactory/libs-local/a/x.jar", "jar")
			w.put("/artifactory/libs-local/a/x.jar.sha1", sha1Hex("jar"))
			allow(t, w, "source", "libs-local", api.ActionRead|api.ActionDelete, []string{"**"}, nil)
			allow(t, w, "target", "other-local", api.ActionRead|api.ActionWrite, []string{"**"}, []string{"**/*.sha1"})
			wantStatus(t, w.do(http.MethodPost,
				"/artifactory/api/"+verb+"/libs-local/a/x.jar?to=/other-local/a/x.jar", "user", ""), http.StatusOK)
			rec := w.do(http.MethodGet, "/artifactory/other-local/a/x.jar.sha1", "admin", "")
			wantStatus(t, rec, http.StatusOK)
			if rec.Body.String() != sha1Hex("jar") {
				t.Errorf("checksum %q", rec.Body)
			}
			if got := w.paths("other-local"); !slices.Equal(got, []string{"a/", "a/x.jar"}) {
				t.Errorf("target %q", got)
			}
		})
	}
}

// The source's own patterns refuse no copy, out of a remote repository's
// cache either.
func TestAccCopyOutOfRejectedPath(t *testing.T) {
	w := newItemWorld(t, false)
	w.put("/artifactory/libs-local/d/x.txt", "local")
	w.cacheFile("up", "d/x.txt", "cached")
	excluded := "d/**"
	for key, from := range map[string]string{"libs-local": "libs-local", "up": "up-cache"} {
		w.patchRepo(key, func(r *repo.Config) { r.ExcludesPattern = &excluded })
		to := "/other-local/" + key + "/x.txt"
		wantStatus(t, w.do(http.MethodPost, "/artifactory/api/copy/"+from+"/d/x.txt?to="+to, "admin", ""),
			http.StatusOK)
		wantStatus(t, w.do(http.MethodGet, "/artifactory"+to, "admin", ""), http.StatusOK)
	}
}

// A build promotion reports a file the target's patterns reject as it did:
// what a copy or move answers is the copy and move API's alone.
func TestAccBuildPromoteRejectedByPatterns(t *testing.T) {
	w := newItemWorld(t, false)
	w.put("/artifactory/libs-local/app/a.bin;build.name=app;build.number=1", "artifact")
	w.publish(artifactDoc("app", "1", testStarted, "artifact"))
	excluded := "app/**"
	w.patchRepo("other-local", func(r *repo.Config) { r.ExcludesPattern = &excluded })
	rec := w.do(http.MethodPost, buildsPath+"/promote/app/1", "admin",
		`{"targetRepo":"other-local","copy":true,"failFast":false}`, "Content-Type", promotionType)
	wantStatus(t, rec, http.StatusOK)
	lines := promotionLines(t, rec.Body.Bytes())
	const want = "ERROR Cannot transfer libs-local:app/a.bin to other-local:app/a.bin: " +
		"The repository 'other-local' rejected the artifact 'other-local:app/a.bin' due to its " +
		"include/exclude pattern settings."
	if !slices.Contains(lines, want) {
		t.Errorf("report %q", lines)
	}
	if got := w.paths("other-local"); len(got) != 0 {
		t.Errorf("target %q", got)
	}
}
