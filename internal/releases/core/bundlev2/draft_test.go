package bundlev2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// draft creates a draft of the version from the named files.
func (w *createWorld) draft(t *testing.T, version string, paths ...string) model.VersionKey {
	t.Helper()
	in := artifacts(version, paths...)
	in.Draft = true
	v, err := w.svc.Create(caller(t), in)
	must(t, err)
	if !v.Draft() {
		t.Fatalf("a draft was created %s", v.Status)
	}
	return in.Key
}

// document is the stored bytes of a draft's unsigned document.
func (w *createWorld) document(t *testing.T, k model.VersionKey) []byte {
	t.Helper()
	p, ok := w.items.put[k.Repository+"/"+k.DraftPath()]
	if !ok {
		t.Fatalf("%s holds no draft document; put %q", k, w.items.order)
	}
	return p.Content
}

// drafted is the statement a draft's document holds.
func (w *createWorld) drafted(t *testing.T, k model.VersionKey) Statement {
	t.Helper()
	var doc draftDocument
	must(t, json.Unmarshal(w.document(t, k), &doc))
	return doc.Statement
}

// adding is an update of version with the named files.
func adding(version string, paths ...string) UpdateRequest {
	item := SourceItem{Type: TypeArtifacts}
	for _, p := range paths {
		item.Artifacts = append(item.Artifacts, SourceArtifact{Path: p})
	}
	return UpdateRequest{Key: bundleKey(version), Items: []SourceItem{item}, FailFast: true}
}

// hold keeps a transaction of the world's store open, as a request that is
// changing a draft does, until the function it returns is called.
func (w *createWorld) hold(t *testing.T) func() {
	t.Helper()
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx := context.WithoutCancel(t.Context())
	go func() {
		defer close(done)
		_ = w.store.Tx(ctx, func(context.Context) error {
			close(held)
			<-free
			return nil
		})
	}()
	<-held
	return func() {
		close(free)
		<-done
	}
}

// TestUnitBundleV2Filters: the Ant patterns of a filter's path, and how the
// members of a condition, the conditions of a list and the two lists
// combine. A member that is empty restricts nothing, a file of no package
// fails any package name, and a file of a source bundle is matched where
// that bundle stores it.
func TestUnitBundleV2Filters(t *testing.T) {
	const at = "libs-local/x/a.log"
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"**/*.log", at, true},
		{"libs-local/x/*", at, true},
		{"x/*", at, false},
		{"*.log", at, false},
		{"**", at, true},
		{"**", "a", true},
		{"libs-local/**", "libs-local", true},
		{"libs-local/**/a.log", "libs-local/a.log", true},
		{"libs-local/**/a.log", at, true},
		{"libs-local/**/b.log", at, false},
		{"**/x/**", at, true},
		{"libs-local/x/?.log", at, true},
		{"libs-local/x/?.log", "libs-local/x/ab.log", false},
		{"libs-local/X/a.log", at, false},
		{"libs-local/*/a*g", at, true},
		{"libs-local/x/a.log/", at, false},
		{"libs-local/x", at, false},
		{at, at, true},
		{"r/a*b*c", "r/abbc", true},
		{"r/a*b*c", "r/abb", false},
		{"r/a*", "r/a*b", true},
		{"r/a*c", "r/a*b", false},
		{"r/?.txt", "r/é.txt", true},
		{"r/*.txt*", "r/a.txt", true},
		// The captured slashes, over P/root.txt, P/x/f.txt and P/x/y/g.txt.
		{"P/x/", "P/x/f.txt", false},
		{"P/x", "P/x/f.txt", false},
		{"P/", "P/root.txt", false},
		{"P/", "P/x/f.txt", false},
		{"/P/x/f.txt", "P/x/f.txt", false},
		{"/P/x/**", "P/x/f.txt", false},
		{"/**", "P/x/f.txt", false},
		{"/", "P/root.txt", false},
		{"//", "P/root.txt", false},
		{"**/", "P/root.txt", true},
		{"**/", "P/x/f.txt", true},
		{"**/", "P/x/y/g.txt", true},
		{"P/**/", "P/root.txt", true},
		{"P/**/", "P/x/f.txt", true},
		{"P/**/", "P/x/y/g.txt", true},
		{"P/**//", "P/x/y/g.txt", true},
		{"Q/**/", "P/x/f.txt", false},
		{"P//x/f.txt", "P/x/f.txt", true},
		{"P//x/f.txt", "P/root.txt", false},
		{"P///x//f.txt", "P/x/f.txt", true},
		{"**/**/f.txt", "P/x/f.txt", true},
		{"**/**/f.txt", "P/x/y/g.txt", false},
		{"P/x/**/f.txt", "P/x/f.txt", true},
		{"P/x/**/f.txt", "P/root.txt", false},
		{"P/X/**", "P/x/f.txt", false},
		{"P/x/**", "P/x/f.txt", true},
		{"P/x/**", "P/x/y/g.txt", true},
		{"P/x/**", "P/root.txt", false},
		{"P/x/*/", "P/x/y/g.txt", false},
		{"**/**", "P", true},
		{"**/**/**", "P/x", true},
		{"**/x/**/g.txt", "P/x/y/g.txt", true},
		{"**/y/**/f.txt", "P/x/y/g.txt", false},
	} {
		if got := matchPath(c.pattern, c.path); got != c.want {
			t.Errorf("matchPath(%q, %q) = %v", c.pattern, c.path, got)
		}
	}
	// Many "**" that almost match: tried one by one they would take more
	// steps than could ever run, the table a few thousand.
	deep := strings.Repeat("a/", 40) + "b"
	if matchPath(strings.Repeat("**/a/", 30)+"c", deep) {
		t.Error("a pattern of many ** matched a path it does not")
	}
	if !matchPath(strings.Repeat("**/a/", 30)+"**/b", deep) || !matchPath(strings.Repeat("**/", 60)+"b", deep) {
		t.Error("a pattern of many ** did not match its path")
	}

	plain := candidate{file: source("libs-local", "x/a.log", "sha-1", 1)}
	pkg := plain
	pkg.packageName, pkg.packageVersion = "lib", "1.2"
	held := plain
	held.stored = "release-bundles-v2/app/1/artifacts/generic/x/a.log"
	for name, c := range map[string]struct {
		filters Filters
		file    candidate
		want    bool
	}{
		"no filter":                     {Filters{}, plain, true},
		"its package type":              {Filters{Included: []Filter{{PackageType: new("generic")}}}, plain, true},
		"its package type in capitals":  {Filters{Included: []Filter{{PackageType: new("Generic")}}}, plain, false},
		"another package type":          {Filters{Included: []Filter{{PackageType: new("npm")}}}, plain, false},
		"a package name, of no package": {Filters{Included: []Filter{{PackageName: new("lib")}}}, plain, false},
		"its package name":              {Filters{Included: []Filter{{PackageName: new("lib")}}}, pkg, true},
		"another package version":       {Filters{Included: []Filter{{PackageName: new("lib"), PackageVersion: new("2")}}}, pkg, false},
		"its package version":           {Filters{Included: []Filter{{PackageName: new("lib"), PackageVersion: new("1.2")}}}, pkg, true},
		"the second condition": {Filters{Included: []Filter{
			{PackageName: new("lib"), PackageVersion: new("2")}, {SHA256: new("sha-1")},
		}}, pkg, true},
		"another digest":                 {Filters{Included: []Filter{{SHA256: new("sha-2")}}}, plain, false},
		"excluded by its path":           {Filters{Included: []Filter{{}}, Excluded: []Filter{{Path: new("**/*.log")}}}, plain, false},
		"excluded by another":            {Filters{Excluded: []Filter{{Path: new("**/*.txt")}, {PackageType: new("npm")}}}, plain, true},
		"excluded by an empty condition": {Filters{Excluded: []Filter{{}}}, plain, false},
		"empty members":                  {Filters{Included: []Filter{{PackageName: new(""), Path: new("")}}}, plain, true},
		"a bundle's file, by its source": {Filters{Included: []Filter{{Path: new("libs-local/**")}}}, held, false},
		"a bundle's file, where stored":  {Filters{Included: []Filter{{Path: new("release-bundles-v2/app/1/**")}}}, held, true},
	} {
		if got := c.filters.keeps(c.file); got != c.want {
			t.Errorf("%s: kept = %v", name, got)
		}
	}
	if !(Filters{}).Empty() || (Filters{Excluded: []Filter{{}}}).Empty() || (Filters{Included: []Filter{{}}}).Empty() {
		t.Error("Empty is wrong about a list")
	}
}

// TestUnitBundleV2DraftCreate: a draft is recorded DRAFT with the pair that
// will sign it and no digest, and holds its unsigned document where a
// version holds its envelope: the statement with draft true and the
// request's filters as sent, and each file with its folder and name. No key
// pair is made and nothing is signed. A waited create copies the files and
// leaves the draft a draft. A draft whose sources fail is a FAILED version
// like any other, an unknown pair is refused before anything is recorded,
// and a preview answers the files after the filters and writes nothing.
func TestUnitBundleV2DraftCreate(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	in := artifacts("1.0.0", "libs-local/props.txt", "libs-local/app/a.txt")
	in.Draft, in.Tag = true, "rc"
	in.Filters = Filters{Included: []Filter{{Path: new("libs-local/**")}, {PackageName: new("")}}}
	v, err := w.svc.Create(ctx, in)
	must(t, err)
	stored := w.version(t, in.Key)
	if !v.Draft() || !stored.Draft() || stored.KeyName != model.DefaultKeyName || stored.ManifestSHA256 != "" ||
		stored.ArtifactCount != 2 || stored.Tag != "rc" || stored.CreatedBy != "alice" {
		t.Fatalf("recorded %+v, answered %+v", stored, v)
	}
	const path = "release-bundles-v2/app/1.0.0/release-bundle.json.draft"
	if !slices.Equal(w.items.order, []string{path}) || len(w.access.pairs(t)) != 0 ||
		!slices.Equal(w.work.keys, []string{"release-bundles-v2/app/1.0.0"}) {
		t.Fatalf("put %q, %d key pairs, queued %q", w.items.order, len(w.access.pairs(t)), w.work.keys)
	}
	raw := string(w.document(t, in.Key))
	for _, part := range []string{
		`{"statement":{"_type":"https://in-toto.io/Statement/v1","subject":[{"uri":"artifacts/generic/props.txt",`,
		`"origin":"RLM","draft":true,"sources":[{"sourceId":1,"sourceType":"ARTIFACTS","artifacts":[{"path":"libs-local/props.txt"},` +
			`{"path":"libs-local/app/a.txt"}],"upstreamSourceIds":[]}],` +
			`"filters":{"included":[{"path":"libs-local/**"},{"package_name":""}],"excluded":[]}}},"artifacts":[` +
			`{"path":"","name":"props.txt","packageType":"generic","packageArtifactRole":"STANDALONE","sourceRepoKey":"libs-local",` +
			`"sha256":"sha-p","size":5,"properties":[{"key":"a","values":["first","second"]},{"key":"z","values":["last"]}],` +
			`"sourceIds":[1],"sourceRepoPath":"libs-local/props.txt","pathAndName":"props.txt"},` +
			`{"path":"app","name":"a.txt","packageType":"generic","packageArtifactRole":"STANDALONE","sourceRepoKey":"libs-local",` +
			`"sha256":"sha-a","size":5,"properties":[],"sourceIds":[1],"sourceRepoPath":"libs-local/app/a.txt","pathAndName":"app/a.txt"}],` +
			`"created":"2026-12-30T19:24:33.091Z","createdMillis":1798658673091,"draft":true,"origin":"RLM","createdBy":"alice","serviceId":"jfrt@unit"}`,
	} {
		if !strings.Contains(raw, part) {
			t.Fatalf("the draft document lacks\n%s\nin\n%s", part, raw)
		}
	}
	if createdAt.UnixMilli() != 1798658673091 {
		t.Fatalf("the fixture's time is %d", createdAt.UnixMilli())
	}
	st := w.drafted(t, in.Key)
	if !st.Predicate.Draft || len(st.Subject) != 2 || len(st.Predicate.Filters.Included) != 2 ||
		st.Predicate.Filters.Included[1].PackageName == nil || st.Predicate.Filters.Included[1].Path != nil {
		t.Fatalf("the draft's statement %+v", st)
	}

	wait := artifacts("2.0.0", "libs-local/app/a.txt")
	wait.Draft, wait.Wait = true, true
	v, err = w.svc.Create(ctx, wait)
	must(t, err)
	if !v.Draft() || w.items.put["release-bundles-v2/app/2.0.0/artifacts/generic/app/a.txt"].SHA256 != "sha-a" {
		t.Fatalf("a waited draft answered %+v and put %q", v, w.items.order)
	}

	missing := artifacts("3.0.0", "libs-local/none.txt")
	missing.Draft = true
	_, err = w.svc.Create(ctx, missing)
	wantRefusal(t, "a draft of a missing file", err, http.StatusNotFound, "Release Bundle source artifact not found: libs-local:none.txt")
	if got := w.version(t, missing.Key); got.Status != model.VersionFailed || got.KeyName != "" {
		t.Fatalf("a draft whose source failed is %+v", got)
	}
	nothing := artifacts("4.0.0", "libs-local/app/a.txt")
	nothing.Filters = Filters{Included: []Filter{{PackageName: new("lib")}}}
	_, err = w.svc.Create(ctx, nothing)
	wantRefusal(t, "filters that leave no file", err, http.StatusNotFound, "Source artifacts not found")
	if got := w.version(t, nothing.Key); got.Status != model.VersionFailed || !slices.Equal(got.Messages, []string{"Source artifacts not found"}) {
		t.Fatalf("a create whose filters left nothing is %+v", got)
	}
	unknown := artifacts("5.0.0", "libs-local/app/a.txt")
	unknown.Draft, unknown.KeyName = true, "nope"
	_, err = w.svc.Create(ctx, unknown)
	wantRefusal(t, "a draft for an unknown pair", err, http.StatusNotFound, "Key-pair nope not found")
	w.absent(t, "a draft for an unknown pair", unknown.Key)

	preview := artifacts("6.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
	preview.Draft = true
	preview.Filters = Filters{Excluded: []Filter{{Path: new("**/b.txt")}}}
	puts, queued := len(w.items.order), len(w.work.keys)
	v, files, err := w.svc.Preview(ctx, preview)
	must(t, err)
	if v.Key != preview.Key || len(files) != 1 || files[0].Path != "app/a.txt" || files[0].SourceRepository != "libs-local" {
		t.Fatalf("a preview answered %+v with %+v", v, files)
	}
	w.absent(t, "a preview", preview.Key)
	_, _, err = w.svc.Preview(ctx, artifacts("6.0.0", "libs-local/none.txt"))
	wantRefusal(t, "a preview of a missing file", err, http.StatusNotFound, "Release Bundle source artifact not found: libs-local:none.txt")
	w.absent(t, "a preview of a missing file", preview.Key)
	if len(w.items.order) != puts || len(w.work.keys) != queued {
		t.Fatalf("a preview put %q and queued %q", w.items.order[puts:], w.work.keys[queued:])
	}
}

// TestUnitBundleV2ResolveDraftSource: a draft is no source of another
// bundle, in its own captured words, beside the text of a version that is
// not there. A filter's path is matched, for a file of a source bundle,
// against where that bundle stores it.
func TestUnitBundleV2ResolveDraftSource(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
	ref := func(version string) SourceBundleRef {
		return SourceBundleRef{Repository: k.Repository, Name: k.Name, Version: version}
	}
	resolve := func(failFast bool, filters Filters, refs ...SourceBundleRef) ([]model.VersionFile, error) {
		files, _, err := w.svc.Resolve(ctx, SourceRequest{
			Key: bundleKey("9.0.0"), FailFast: failFast, FirstID: 1, Filters: filters,
			Items: []SourceItem{{Type: TypeReleaseBundles, ReleaseBundles: refs}},
		})
		return files, err
	}
	const isDraft = "Cannot use a draft Release Bundle as a source bundle: release-bundles-v2/app/1.0.0"
	_, err := resolve(true, Filters{}, ref("1.0.0"), ref("8.0.0"))
	wantRefusal(t, "a draft as a source", err, http.StatusBadRequest, isDraft)
	_, err = resolve(false, Filters{}, ref("1.0.0"), ref("8.0.0"))
	const unknown = "Input source not found: release-bundles-v2/app/8.0.0"
	wantFailures(t, "a draft and an unknown version", err, "[400] "+isDraft+"; [404] "+unknown, entry{400, isDraft}, entry{404, unknown})

	whole := artifacts("2.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")
	whole.Wait = true
	_, err = w.svc.Create(ctx, whole)
	must(t, err)
	files, err := resolve(true, Filters{Included: []Filter{{Path: new("release-bundles-v2/app/2.0.0/artifacts/generic/app/a*")}}}, ref("2.0.0"))
	if err != nil || len(files) != 1 || files[0].Path != "app/a.txt" {
		t.Fatalf("a bundle's files by their stored path: %+v, %v", files, err)
	}
	_, err = resolve(true, Filters{Included: []Filter{{Path: new("libs-local/**")}}}, ref("2.0.0"))
	wantRefusal(t, "a bundle's files by their source path", err, http.StatusNotFound, "Source artifacts not found")
}

// TestUnitBundleV2Update: an update adds the files its draft does not hold,
// numbers its sources after the draft's, rewrites the document and queues
// the copy; with Wait the files are copied and the draft stays a draft. The
// same files again add nothing and record nothing. Other content at a held
// path is refused in both modes. The same content from another repository
// is refused with manual, naming the held file where the draft stores it,
// and otherwise the file created later is kept, the new one when the times
// are equal. Filters narrow what the request adds and collect in the
// statement; a dry run, and every refusal, leave the draft as it was.
func TestUnitBundleV2Update(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
	in := adding("1.0.0", "libs-local/app/b.txt", "libs-local/props.txt")
	in.Wait = true
	v, added, err := w.svc.Update(ctx, in)
	must(t, err)
	files := w.files(t, k)
	if added != 2 || v.ArtifactCount != 3 || !v.Draft() || !w.version(t, k).Draft() || len(files) != 3 ||
		files[0].Path != "app/a.txt" || files[1].Path != "app/b.txt" || files[2].Path != "props.txt" ||
		files[1].Position != 1 || files[2].Position != 2 || !slices.Equal(files[0].SourceIDs, []int{1}) ||
		!slices.Equal(files[1].SourceIDs, []int{2}) {
		t.Fatalf("added %d, answered %+v, files %+v", added, v, files)
	}
	st := w.drafted(t, k)
	if len(st.Subject) != 3 || len(st.Predicate.Sources) != 2 || st.Predicate.Sources[0].ID != 1 || st.Predicate.Sources[1].ID != 2 ||
		!slices.Equal(st.Predicate.Sources[1].Artifacts, []string{"libs-local/app/b.txt", "libs-local/props.txt"}) {
		t.Fatalf("the document after an update: %+v", st)
	}
	if len(w.work.keys) != 2 || w.items.put["release-bundles-v2/app/1.0.0/artifacts/generic/app/b.txt"].SHA256 != "sha-b" ||
		len(w.access.pairs(t)) != 0 {
		t.Fatalf("queued %q, put %q, %d key pairs", w.work.keys, w.items.order, len(w.access.pairs(t)))
	}
	if _, signed := w.items.put[k.Repository+"/"+k.ManifestPath()]; signed {
		t.Fatal("an update signed the draft")
	}

	// unchanged runs an update that must leave the draft as it is.
	unchanged := func(step string, in UpdateRequest, status int, text string) {
		t.Helper()
		before, queued, rows := string(w.document(t, in.Key)), len(w.work.keys), w.files(t, in.Key)
		_, n, err := w.svc.Update(ctx, in)
		switch {
		case status != 0:
			wantRefusal(t, step, err, status, text)
		case err != nil || n != 0:
			t.Fatalf("%s: added %d, %v", step, n, err)
		}
		after := w.version(t, in.Key)
		if string(w.document(t, in.Key)) != before || len(w.work.keys) != queued || !after.Draft() || len(after.Messages) != 0 ||
			len(w.files(t, in.Key)) != len(rows) {
			t.Fatalf("%s: the draft changed: %+v, queued %q", step, after, w.work.keys[queued:])
		}
	}
	unchanged("the same files again", adding("1.0.0", "libs-local/app/b.txt", "libs-local/props.txt"), 0, "")
	const twoRepositories = "Conflicting source artifacts: multiple source repositories for the same package type and path: " +
		"release-bundles-v2/app/1.0.0/artifacts/generic/app/a.txt vs other-local/app/a.txt"
	manual := adding("1.0.0", "other-local/app/a.txt")
	manual.Manual = true
	unchanged("the same content from another repository, manual", manual, http.StatusBadRequest, twoRepositories)
	unchanged("the same content, created earlier", adding("1.0.0", "other-local/app/a.txt"), 0, "")
	unchanged("a missing file", adding("1.0.0", "libs-local/none.txt"), http.StatusNotFound,
		"Release Bundle source artifact not found: libs-local:none.txt")

	const twoContents = "Conflicting source artifact: x/f.txt; multiple binaries for the same package type and path"
	w.draft(t, "2.0.0", "libs-local/x/f.txt")
	for _, mode := range []bool{false, true} {
		other := adding("2.0.0", "other-local/x/f.txt")
		other.Manual = mode
		unchanged("other content at a held path", other, http.StatusBadRequest, twoContents)
		other = adding("2.0.0", "other-local/x/f.txt", "libs-local/app/b.txt")
		other.Manual, other.FailFast = mode, false
		unchanged("other content, without fail_fast", other, http.StatusBadRequest, twoContents)
	}

	later := w.draft(t, "3.0.0", "other-local/app/a.txt")
	_, added, err = w.svc.Update(ctx, adding("3.0.0", "libs-local/app/a.txt"))
	must(t, err)
	if files = w.files(t, later); added != 1 || len(files) != 1 || files[0].SourceRepository != "libs-local" ||
		!slices.Equal(files[0].SourceIDs, []int{2}) || files[0].Position != 0 || w.version(t, later).ArtifactCount != 1 {
		t.Fatalf("the same content, created later: added %d, files %+v", added, files)
	}
	equal := w.draft(t, "4.0.0", "other-local/x/f.txt")
	_, added, err = w.svc.Update(ctx, adding("4.0.0", "third-local/x/f.txt"))
	must(t, err)
	if files = w.files(t, equal); added != 1 || len(files) != 1 || files[0].SourceRepository != "third-local" {
		t.Fatalf("the same content, created at the same time: added %d, files %+v", added, files)
	}

	filtered := w.draft(t, "5.0.0", "libs-local/app/a.txt")
	first := adding("5.0.0", "libs-local/app/b.txt", "libs-local/props.txt")
	first.Filters = Filters{Included: []Filter{{Path: new("**/b.txt")}}}
	_, added, err = w.svc.Update(ctx, first)
	must(t, err)
	if files = w.files(t, filtered); added != 1 || len(files) != 2 || files[1].Path != "app/b.txt" {
		t.Fatalf("an included path: added %d, files %+v", added, files)
	}
	second := adding("5.0.0", "libs-local/props.txt")
	second.Filters = Filters{Included: []Filter{{}}, Excluded: []Filter{{Path: new("**/none")}}}
	_, added, err = w.svc.Update(ctx, second)
	must(t, err)
	if added != 1 || !strings.Contains(string(w.document(t, filtered)),
		`"filters":{"included":[{"path":"**/b.txt"},{}],"excluded":[{"path":"**/none"}]}`) {
		t.Fatalf("the filters of two updates: added %d, %s", added, w.document(t, filtered))
	}
	third := adding("5.0.0", "libs-local/app/b.txt")
	third.Filters = Filters{Excluded: []Filter{{Path: new("libs-local/app/*")}}}
	unchanged("filters that leave no file", third, http.StatusNotFound, "Source artifacts not found")

	dry := adding("5.0.0", "libs-local/x/f.txt")
	dry.DryRun, dry.Wait = true, true
	before, puts := string(w.document(t, filtered)), len(w.items.order)
	_, added, err = w.svc.Update(ctx, dry)
	must(t, err)
	if added != 1 || string(w.document(t, filtered)) != before || len(w.files(t, filtered)) != 3 || len(w.items.order) != puts {
		t.Fatalf("a dry run: added %d, put %q", added, w.items.order[puts:])
	}

	_, _, err = w.svc.Update(ctx, adding("9.0.0", "libs-local/app/b.txt"))
	wantRefusal(t, "an unknown version", err, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 9.0.0")
	_, err = w.svc.Create(ctx, artifacts("6.0.0", "libs-local/app/a.txt"))
	must(t, err)
	if _, _, err = w.svc.Update(ctx, adding("6.0.0", "libs-local/app/b.txt")); !errors.Is(err, ErrNotDraft) {
		t.Fatalf("an update of a version that is no draft = %v", err)
	}
}

// TestUnitBundleV2UpdateFaults: a fault of the store, of the items port, of
// the queue or of a source read at any step of an update is a fault, not a
// refusal, and the draft's rows stay as they were; a caller whose
// permission went before the write is refused. A waited update whose copy
// fails answers the fault with the files recorded, for the queue to copy.
func TestUnitBundleV2UpdateFaults(t *testing.T) {
	const path = "release-bundles-v2/app/1.0.0/release-bundle.json.draft"
	for name, arm := range map[string]func(w *createWorld){
		"the first read fails":          func(w *createWorld) { w.store.fail["GetForUpdate"] = 1 },
		"the locked read fails":         func(w *createWorld) { w.store.fail["GetForUpdate"] = 2 },
		"the files' read fails":         func(w *createWorld) { w.store.fail["List"] = 1 },
		"the version's write fails":     func(w *createWorld) { w.store.fail["Update"] = 1 },
		"the files' write fails":        func(w *createWorld) { w.store.fail["Replace"] = 1 },
		"the document cannot be opened": func(w *createWorld) { w.items.openErr = errFault },
		"the document cannot be read":   func(w *createWorld) { w.items.reader = failingReader{Reader: noRead{}} },
		"the document cannot be closed": func(w *createWorld) {
			w.items.reader = failingReader{Reader: strings.NewReader("{}"), closeErr: errFault}
		},
		"the document is no JSON":         func(w *createWorld) { w.items.reader = io.NopCloser(strings.NewReader("{")) },
		"the document holds no statement": func(w *createWorld) { w.items.reader = io.NopCloser(strings.NewReader("{}")) },
		"the document is gone":            func(w *createWorld) { delete(w.items.put, path) },
		"the document's write fails":      func(w *createWorld) { w.items.failAt = 2 },
		"the queue fails":                 func(w *createWorld) { w.work.err = errFault },
		"a source read fails":             func(w *createWorld) { w.sources.fileErr = errFault },
	} {
		w := newCreateWorld(t)
		k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
		w.store.calls = nil
		arm(w)
		_, _, err := w.svc.Update(caller(t), adding("1.0.0", "libs-local/app/b.txt"))
		wantFault(t, name, err)
		if v := w.version(t, k); !v.Draft() || v.ArtifactCount != 1 || len(w.files(t, k)) != 1 {
			t.Fatalf("%s: the draft is now %+v", name, v)
		}
	}

	w := newCreateWorld(t)
	k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
	w.decider.Admin = false
	_, _, err := w.svc.Update(caller(t), adding("1.0.0", "libs-local/app/b.txt"))
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusForbidden || w.version(t, k).ArtifactCount != 1 {
		t.Fatalf("an update after the permission went = %v", err)
	}

	w = newCreateWorld(t)
	k = w.draft(t, "1.0.0", "libs-local/app/a.txt")
	// The document's put is the second; the copy's first is the third.
	w.items.failAt = 3
	waited := adding("1.0.0", "libs-local/app/b.txt")
	waited.Wait = true
	_, _, err = w.svc.Update(caller(t), waited)
	wantFault(t, "a waited update whose copy fails", err)
	if v := w.version(t, k); !v.Draft() || v.ArtifactCount != 2 || len(w.work.keys) != 2 {
		t.Fatalf("after a failed copy the draft is %+v, queued %q", v, w.work.keys)
	}
}

// TestUnitBundleV2UpdateWait: an update or a finalize that waits longer
// than UpdateWait for a draft another request holds answers 409 and changes
// nothing, wherever it waited: at its first read, for the transaction, or
// as the lock came. One whose own work takes longer than the wait, with the
// draft free, completes: the limit is on taking the lock alone. A request
// that ends while it waits is not told 409.
func TestUnitBundleV2UpdateWait(t *testing.T) {
	const busy = "Release Bundle release-bundles-v2/app/1.0.0 is being updated"
	const wait = 50 * time.Millisecond
	world := func() (*createWorld, model.VersionKey) {
		w := newCreateWorld(t)
		w.svc.UpdateWait = wait
		return w, w.draft(t, "1.0.0", "libs-local/app/a.txt")
	}
	if (Service{}).updateWait() != DefaultUpdateWait || DefaultUpdateWait != 30*time.Second {
		t.Fatalf("the default wait is %s", (Service{}).updateWait())
	}
	ctx := caller(t)
	same := func(step string, w *createWorld, k model.VersionKey, before string) {
		t.Helper()
		if v := w.version(t, k); !v.Draft() || v.ArtifactCount != 1 || string(w.document(t, k)) != before {
			t.Fatalf("%s: the draft is now %+v", step, v)
		}
	}

	w, k := world()
	before := string(w.document(t, k))
	release := w.hold(t)
	_, _, err := w.svc.Update(ctx, adding("1.0.0", "libs-local/app/b.txt"))
	wantRefusal(t, "an update at its first read", err, http.StatusConflict, busy)
	_, err = w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: k})
	wantRefusal(t, "a finalize at its first read", err, http.StatusConflict, busy)
	release()
	same("held at the first read", w, k, before)

	// The draft is taken while the update reads its sources, after its
	// first read: it waits for the transaction.
	w, k = world()
	release = nil
	w.svc.Sources = racingSources{BundleSources: w.sources, race: func() {
		if release == nil {
			release = w.hold(t)
		}
	}}
	_, _, err = w.svc.Update(ctx, adding("1.0.0", "libs-local/app/b.txt"))
	wantRefusal(t, "an update at its transaction", err, http.StatusConflict, busy)
	release()
	same("held at the transaction", w, k, before)

	w, k = world()
	w.store.onLock = func() { time.Sleep(3 * wait) }
	_, _, err = w.svc.Update(ctx, adding("1.0.0", "libs-local/app/b.txt"))
	wantRefusal(t, "an update whose wait ends as the lock comes", err, http.StatusConflict, busy)
	same("the wait ended as the lock came", w, k, before)

	w, k = world()
	ended, cancel := context.WithCancel(ctx)
	w.store.onLock = cancel
	_, _, err = w.svc.Update(ended, adding("1.0.0", "libs-local/app/b.txt"))
	wantFault(t, "an update whose request ends", err)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("an update whose request ends = %v", err)
	}
	same("the request ended", w, k, before)

	w, k = world()
	w.svc.Sources = racingSources{BundleSources: w.sources, race: func() { time.Sleep(3 * wait) }}
	_, added, err := w.svc.Update(ctx, adding("1.0.0", "libs-local/app/b.txt"))
	if err != nil || added != 1 || w.version(t, k).ArtifactCount != 2 {
		t.Fatalf("an update whose own work outlasts the wait: added %d, %v", added, err)
	}
}

// TestUnitBundleV2Finalize: a finalize signs the draft's statement with
// draft false and the draft's own creation time, stores the envelope,
// removes the unsigned document, records the pair and the digest, and
// queues the copy; with Wait the version is COMPLETED. The pair is the one
// the request names, or else the draft's; the default pair is made when it
// is first needed. A version that is no draft, a finalized one included,
// is ErrNotDraft from the three entry points; an unknown version and an
// unknown pair are 404, and the pair's leaves the draft as it was.
func TestUnitBundleV2Finalize(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	in := artifacts("1.0.0", "libs-local/app/a.txt", "libs-local/props.txt")
	in.Draft, in.Filters = true, Filters{Included: []Filter{{Path: new("**")}}}
	_, err := w.svc.Create(ctx, in)
	must(t, err)
	k := in.Key
	v, err := w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: k, Wait: true})
	must(t, err)
	stored := w.version(t, k)
	signed, ok := w.items.put[k.Repository+"/"+k.ManifestPath()]
	sum := sha256.Sum256(signed.Content)
	if v.Status != model.VersionCompleted || stored.Status != model.VersionCompleted || stored.KeyName != model.DefaultKeyName ||
		!ok || stored.ManifestSHA256 != hex.EncodeToString(sum[:]) || !stored.Created.Equal(createdAt) {
		t.Fatalf("finalized %+v, answered %+v", stored, v)
	}
	const draftPath = "release-bundles-v2/app/1.0.0/release-bundle.json.draft"
	if _, kept := w.items.put[draftPath]; kept || !slices.Equal(w.items.deleted, []string{draftPath}) ||
		len(w.access.pairs(t)) != 1 || len(w.work.keys) != 2 ||
		w.items.put["release-bundles-v2/app/1.0.0/artifacts/generic/props.txt"].SHA256 != "sha-p" {
		t.Fatalf("deleted %q, %d key pairs, queued %q, put %q", w.items.deleted, len(w.access.pairs(t)), w.work.keys, w.items.order)
	}
	env := open(t, signed.Content)
	st, err := ParseStatement(env.payload)
	must(t, err)
	if st.Predicate.Draft || st.Predicate.Timestamp != "2026-12-30T19:24:33.091Z" || len(st.Subject) != 2 ||
		len(st.Predicate.Sources) != 1 || len(st.Predicate.Filters.Included) != 1 || env.keyID != model.DefaultKeyName {
		t.Fatalf("the signed statement %+v, key %q", st, env.keyID)
	}

	if _, err = w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: k}); !errors.Is(err, ErrNotDraft) {
		t.Fatalf("a second finalize = %v", err)
	}
	if _, err = w.svc.Finalize(ctx, k, ""); !errors.Is(err, ErrNotDraft) {
		t.Fatalf("a second finalize in a transaction = %v", err)
	}
	if _, _, err = w.svc.Update(ctx, adding("1.0.0", "libs-local/app/b.txt")); !errors.Is(err, ErrNotDraft) {
		t.Fatalf("an update of a finalized version = %v", err)
	}
	const unknown = "Record not found, repository: release-bundles-v2, name: app, version: 9.0.0"
	_, err = w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: bundleKey("9.0.0")})
	wantRefusal(t, "a finalize of an unknown version", err, http.StatusNotFound, unknown)
	_, err = w.svc.Finalize(ctx, bundleKey("9.0.0"), "")
	wantRefusal(t, "a finalize of an unknown version in a transaction", err, http.StatusNotFound, unknown)

	second := w.draft(t, "2.0.0", "libs-local/app/a.txt")
	_, err = w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: second, KeyName: "nope"})
	wantRefusal(t, "a finalize for an unknown pair", err, http.StatusNotFound, "Key-pair nope not found")
	if got := w.version(t, second); !got.Draft() || len(w.document(t, second)) == 0 {
		t.Fatalf("after a finalize for an unknown pair the draft is %+v", got)
	}
	key, other := rsaKeys(t)
	w.access.store(t, rsaPair(t, "release-rsa", key))
	w.access.store(t, rsaPair(t, "other-rsa", other))
	v, err = w.svc.FinalizeDraft(ctx, FinalizeRequest{Key: second, KeyName: "release-rsa"})
	must(t, err)
	signed = w.items.put[second.Repository+"/"+second.ManifestPath()]
	if v.Status != model.VersionStarted || w.version(t, second).KeyName != "release-rsa" || open(t, signed.Content).keyID != "release-rsa" ||
		len(w.items.put["release-bundles-v2/app/2.0.0/artifacts/generic/app/a.txt"].SHA256) != 0 {
		t.Fatalf("a finalize with a named pair answered %+v, key %q", v, w.version(t, second).KeyName)
	}

	// The draft's own pair signs when the finalize names none, and the
	// one it names when it does.
	for version, c := range map[string]struct{ named, want string }{
		"3.0.0": {"", "release-rsa"}, "4.0.0": {"other-rsa", "other-rsa"},
	} {
		own := artifacts(version, "libs-local/app/a.txt")
		own.Draft, own.KeyName = true, "release-rsa"
		_, err = w.svc.Create(ctx, own)
		must(t, err)
		if got := w.version(t, own.Key); got.KeyName != "release-rsa" {
			t.Fatalf("a draft for a named pair records %q", got.KeyName)
		}
		v, err = w.svc.Finalize(ctx, own.Key, c.named)
		must(t, err)
		if v.Status != model.VersionStarted || w.version(t, own.Key).KeyName != c.want {
			t.Fatalf("a draft of release-rsa finalized with %q: %+v", c.named, w.version(t, own.Key))
		}
	}
	for _, c := range []struct{ named, own, want string }{
		{"", model.DefaultKeyName, ""}, {"", "mine", "mine"}, {"theirs", "mine", "theirs"}, {"theirs", model.DefaultKeyName, "theirs"},
	} {
		if got := signerName(c.named, c.own); got != c.want {
			t.Errorf("signerName(%q, %q) = %q", c.named, c.own, got)
		}
	}
}

// TestUnitBundleV2FinalizeFaults: a fault of the store, of the items port,
// of the queue or of a key pair read at any step of a finalize is a fault,
// and the version is still a draft. A waited finalize whose copy fails
// answers the fault with the version STARTED, for the queue to complete.
func TestUnitBundleV2FinalizeFaults(t *testing.T) {
	keysFailFrom := func(from int) func(w *createWorld) {
		return func(w *createWorld) { w.svc.Signer.Keys = &flakyKeys{Keys: w.svc.Signer.Keys, from: from} }
	}
	const path = "release-bundles-v2/app/1.0.0/release-bundle.json.draft"
	for name, arm := range map[string]func(w *createWorld){
		"the first read fails":           func(w *createWorld) { w.store.fail["GetForUpdate"] = 1 },
		"the locked read fails":          func(w *createWorld) { w.store.fail["GetForUpdate"] = 2 },
		"the files' read fails":          func(w *createWorld) { w.store.fail["List"] = 1 },
		"the version's write fails":      func(w *createWorld) { w.store.fail["Update"] = 1 },
		"the document cannot be opened":  func(w *createWorld) { w.items.openErr = errFault },
		"the document is gone":           func(w *createWorld) { delete(w.items.put, path) },
		"the envelope's write fails":     func(w *createWorld) { w.items.failAt = 2 },
		"the document's removal fails":   func(w *createWorld) { w.items.deleteErr = errFault },
		"the queue fails":                func(w *createWorld) { w.work.err = errFault },
		"the key pair's read to prepare": keysFailFrom(1),
		"the key pair's read to seal":    keysFailFrom(2),
	} {
		w := newCreateWorld(t)
		// The default pair exists, so that each read of it is one call.
		_, err := w.access.signer.Prepare(t.Context(), "")
		must(t, err)
		k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
		w.store.calls = nil
		arm(w)
		_, err = w.svc.FinalizeDraft(caller(t), FinalizeRequest{Key: k})
		wantFault(t, name, err)
		if v := w.version(t, k); !v.Draft() || v.ManifestSHA256 != "" || len(w.work.keys) != 1 {
			t.Fatalf("%s: the draft is now %+v, queued %q", name, v, w.work.keys)
		}
	}

	w := newCreateWorld(t)
	k := w.draft(t, "1.0.0", "libs-local/app/a.txt")
	w.store.fail["GetForUpdate"] = 1
	_, err := w.svc.Finalize(caller(t), k, "")
	wantFault(t, "a finalize in a transaction whose read fails", err)

	w = newCreateWorld(t)
	k = w.draft(t, "1.0.0", "libs-local/app/a.txt")
	w.decider.Admin = false
	_, err = w.svc.FinalizeDraft(caller(t), FinalizeRequest{Key: k})
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusForbidden || !w.version(t, k).Draft() {
		t.Fatalf("a finalize after the permission went = %v", err)
	}

	w = newCreateWorld(t)
	k = w.draft(t, "1.0.0", "libs-local/app/a.txt")
	// The envelope's put is the second; the copy's first is the third.
	w.items.failAt = 3
	_, err = w.svc.FinalizeDraft(caller(t), FinalizeRequest{Key: k, Wait: true})
	wantFault(t, "a waited finalize whose copy fails", err)
	if v := w.version(t, k); v.Status != model.VersionStarted || len(w.work.keys) != 2 {
		t.Fatalf("after a failed copy the version is %+v, queued %q", v, w.work.keys)
	}
}

// TestUnitBundleV2SnapshotDraft: a DRAFT is copied and stays DRAFT, a
// STARTED version is completed. The documents a draft's build sources name
// are read from its unsigned document, which must be there. A draft that
// is finalized while a run copies it is not completed by that run, which
// may have listed its files before an update added one: the next run
// completes it. Collected content fails a draft as it fails any version.
func TestUnitBundleV2SnapshotDraft(t *testing.T) {
	ctx := t.Context()
	// drafted turns the world's version into a draft that holds its
	// document beside the envelope it will have once finalized.
	drafted := func(w *snapshotWorld) string {
		v := w.version(t)
		v.Status = model.VersionDraft
		must(t, w.store.Store.Versions().Update(ctx, v))
		files, _, err := w.store.Store.VersionFiles().List(ctx, w.key, port.Window{Limit: 1000})
		must(t, err)
		content, err := draftContent(v, files, nil, Filters{})
		must(t, err)
		path := w.key.Repository + "/" + w.key.DraftPath()
		w.items.put[path] = artifactsapi.BundlePut{Content: content}
		return path
	}

	w := newSnapshotWorld(t)
	drafted(w)
	must(t, w.snap.Run(ctx, w.key))
	if v := w.version(t); !v.Draft() || !slices.Equal(w.items.order, allStored) || !v.Updated.Equal(createdAt) {
		t.Fatalf("a draft after its copy is %+v; put %q", v, w.items.order)
	}
	started := newSnapshotWorld(t)
	must(t, started.snap.Run(ctx, started.key))
	if v := started.version(t); v.Status != model.VersionCompleted || !slices.Equal(started.items.order, allStored) {
		t.Fatalf("a started version after its copy is %+v; put %q", v, started.items.order)
	}

	w = newSnapshotWorld(t)
	delete(w.items.put, drafted(w))
	if err := w.snap.Run(ctx, w.key); !errors.Is(err, errNoDraft) || !w.version(t).Draft() {
		t.Fatalf("a draft without its document = %v, %s", err, w.version(t).Status)
	}

	w = newSnapshotWorld(t)
	drafted(w)
	w.items.onPut = func(ctx context.Context, calls int) {
		if calls == 5 {
			v, err := w.store.Store.Versions().Get(ctx, w.key)
			must(t, err)
			v.Status = model.VersionStarted
			must(t, w.store.Store.Versions().Update(ctx, v))
		}
	}
	must(t, w.snap.Run(ctx, w.key))
	if v := w.version(t); v.Status != model.VersionStarted {
		t.Fatalf("a draft finalized during its copy is %s after that run", v.Status)
	}
	w.items.onPut, w.items.order = nil, nil
	must(t, w.snap.Run(ctx, w.key))
	if v := w.version(t); v.Status != model.VersionCompleted || !slices.Equal(w.items.order, allStored) {
		t.Fatalf("after the next run the version is %s; put %q", v.Status, w.items.order)
	}

	w = newSnapshotWorld(t)
	drafted(w)
	w.items.gone = map[string]bool{"sha1": true}
	if err := w.snap.Run(ctx, w.key); !errors.Is(err, work.ErrPermanent) || w.version(t).Status != model.VersionFailed {
		t.Fatalf("a draft whose content was collected = %v, %s", err, w.version(t).Status)
	}
}
