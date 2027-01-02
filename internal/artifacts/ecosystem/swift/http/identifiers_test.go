package swifthttp_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	widgetURL    = "https://git.example/acme/widget.git"
	noMapping    = "Swift package identifier mapping not found"
	upstreamIDs  = "/swift/identifiers"
	declaresJSON = `{"repositoryURLs":["` + widgetURL + `"]}`
)

// release publishes name (<scope>/<name>) at version to key with metadata,
// or without a metadata part when it is empty.
func (f *fixture) release(key, name, version, metadata string) {
	f.t.Helper()
	parts := []publishPart{{name: "source-archive", body: archive(f.t, "Widget/")}}
	if metadata != "" {
		parts = append(parts, publishPart{name: "metadata", body: []byte(metadata)})
	}
	body, contentType := multipartRelease(f.t, parts...)
	rec := f.do(http.MethodPut, "/artifactory/api/swift/"+key+"/"+name+"/"+version, body, contentType, "admin")
	if rec.Code != http.StatusCreated {
		f.t.Fatalf("publish %s %s %s: %d %s", key, name, version, rec.Code, rec.Body)
	}
}

func (f *fixture) lookup(key, repositoryURL, user string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodGet, "/artifactory/api/swift/"+key+"/identifiers?url="+url.QueryEscape(repositoryURL),
		nil, "", user)
}

func wantIdentifiers(t *testing.T, rec *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	var body map[string][]string
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body) != 1 ||
		!slices.Equal(body["identifiers"], want) {
		t.Fatalf("identifiers: %d %s, want %v", rec.Code, rec.Body, want)
	}
	if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Content-Version") != "1" {
		t.Fatalf("identifiers headers: %v", rec.Header())
	}
}

func wantNoMapping(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantProblem(t, rec, http.StatusNotFound, noMapping)
	if rec.Header().Get("Content-Version") != "1" {
		t.Fatalf("problem headers: %v", rec.Header())
	}
}

func (f *fixture) config(key string) repo.Config {
	f.t.Helper()
	c, err := f.db.Repos().Get(f.t.Context(), key)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *fixture) create(configs ...repo.Config) {
	f.t.Helper()
	for _, c := range configs {
		c.PackageType = repo.Swift
		if err := f.db.Repos().Create(f.t.Context(), *repo.Defaults(&c)); err != nil {
			f.t.Fatal(err)
		}
	}
}

// grant gives user Read on the paths of each repository.
func (f *fixture) grant(user string, targets map[string]accesstest.Target) {
	f.t.Helper()
	if err := f.db.Permissions().Create(f.t.Context(), accesstest.Permission{
		Name: "read-" + user,
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{user: api.ActionRead}},
			Targets: targets,
		}},
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) remove(key, path string) {
	f.t.Helper()
	if _, err := f.items.Delete(f.t.Context(), item.Target{Repo: f.config(key), Path: path}, "admin"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) restore(key, path string) {
	f.t.Helper()
	entries, _, err := f.db.Trash().List(f.t.Context(), key, "", kernel.Page{})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Record.Item.FullPath() != path {
			continue
		}
		if _, err := f.items.Restore(f.t.Context(), item.Target{Repo: f.config(key), Path: path},
			entry.Record, "admin"); err != nil {
			f.t.Fatal(err)
		}
		return
	}
	f.t.Fatalf("%s is not in the trash", path)
}

func (f *fixture) transfer(move bool, from, to, path string) {
	f.t.Helper()
	res, err := f.items.Transfer(f.t.Context(), item.Transfer{
		From: item.Target{Repo: f.config(from), Path: path},
		To:   item.Target{Repo: f.config(to), Path: path},
		Move: move, By: "admin", CanOverwrite: true,
	})
	if err != nil || res.Failed != 0 || res.Files != 1 {
		f.t.Fatalf("transfer %s from %s to %s: %+v %v", path, from, to, res, err)
	}
}

func (f *fixture) stored(key, path string) artmodel.Item {
	f.t.Helper()
	it, err := f.db.Items().Get(f.t.Context(), key, false, path)
	if err != nil {
		f.t.Fatal(err)
	}
	return it
}

// forget drops the stored repository URLs of a release, as one published
// before they were kept has none.
func (f *fixture) forget(key, path string) {
	f.t.Helper()
	it := f.stored(key, path)
	if err := f.db.Items().PatchProperties(f.t.Context(), it.ID, nil,
		[]string{swiftfmt.RepositoryURLProperty}, it.Updated); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) reindex(key string) {
	f.t.Helper()
	if err := f.items.Reindex(f.t.Context(), f.config(key)); err != nil {
		f.t.Fatal(err)
	}
}

// A release is found under exactly the URLs its metadata declares, for as
// long as an archive that declares them is stored, whichever way it got
// there (#2885, D1).
func TestAccSwiftIdentifiersLocal(t *testing.T) {
	for _, class := range []repo.Class{repo.Local, repo.Federated} {
		t.Run(string(class), func(t *testing.T) {
			f := newFixture(t, class)
			f.create(repo.Config{Key: "copies", Class: repo.Local})
			f.release("packages", "acme/Plain", "1.0.0", "")
			wantNoMapping(t, f.lookup("packages", widgetURL, "admin"))
			f.release("packages", "acme/Widget", "1.0.0", declaresJSON)
			f.release("packages", "acme/Widget", "2.0.0", declaresJSON)
			wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")
			head := f.do(http.MethodHead, base+"identifiers?url="+url.QueryEscape(widgetURL), nil, "", "admin")
			if head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Fatalf("HEAD: %d %q", head.Code, head.Body)
			}
			// Only the URL as it was declared: no other spelling of it, and no
			// value the store would read as a pattern or refuse as text.
			for _, other := range []string{
				strings.TrimSuffix(widgetURL, ".git"), widgetURL + "/", strings.ToUpper(widgetURL),
				"*", "https://git.example/*", "a\x00b", "\xff", strings.Repeat("u", artmodel.PropertyValueMax+1),
			} {
				wantNoMapping(t, f.lookup("packages", other, "admin"))
			}

			const first, second = "acme/Widget/Widget-1.0.0.zip", "acme/Widget/Widget-2.0.0.zip"
			f.remove("packages", first)
			wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")
			f.remove("packages", second)
			wantNoMapping(t, f.lookup("packages", widgetURL, "admin"))
			f.restore("packages", first)
			wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")

			f.forget("packages", first)
			wantNoMapping(t, f.lookup("packages", widgetURL, "admin"))
			f.reindex("packages")
			wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")

			// A copy derives the URLs of a release that was stored without them.
			f.forget("packages", first)
			f.transfer(false, "packages", "copies", first)
			wantIdentifiers(t, f.lookup("copies", widgetURL, "admin"), "acme.Widget")
			f.reindex("packages")
			f.remove("copies", first)
			f.transfer(true, "packages", "copies", first)
			wantNoMapping(t, f.lookup("packages", widgetURL, "admin"))
			wantIdentifiers(t, f.lookup("copies", widgetURL, "admin"), "acme.Widget")
		})
	}
}

// The mapping follows the release's metadata, not the derived property: a
// client's value for it does not stay, and a change of the metadata counts
// from the next reindex. Metadata that is no JSON object declares no URL,
// and lets no client's value through (#2885).
func TestAccSwiftIdentifiersFollowTheMetadata(t *testing.T) {
	f := newFixture(t, repo.Local)
	const path, other = "acme/Widget/Widget-1.0.0.zip", "https://git.example/other.git"
	f.release("packages", "acme/Widget", "1.0.0", declaresJSON)
	annotate := func(set artmodel.Properties, remove ...string) {
		t.Helper()
		if err := f.items.Annotate(t.Context(), f.config("packages"), f.stored("packages", path), set, remove); err != nil {
			t.Fatal(err)
		}
	}
	annotate(artmodel.Properties{swiftfmt.RepositoryURLProperty: {other}})
	wantNoMapping(t, f.lookup("packages", other, "admin"))
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")
	annotate(nil, swiftfmt.RepositoryURLProperty)
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")

	annotate(artmodel.Properties{swiftfmt.MetadataProperty: {`{"repositoryURLs":["` + other + `"]}`}})
	wantNoMapping(t, f.lookup("packages", other, "admin"))
	f.reindex("packages")
	wantIdentifiers(t, f.lookup("packages", other, "admin"), "acme.Widget")
	wantNoMapping(t, f.lookup("packages", widgetURL, "admin"))

	broken := artmodel.Properties{
		swiftfmt.MetadataProperty: {`{"repositoryURLs":`}, swiftfmt.RepositoryURLProperty: {other},
	}
	annotate(broken)
	wantNoMapping(t, f.lookup("packages", other, "admin"))
	f.reindex("packages")
	wantNoMapping(t, f.lookup("packages", other, "admin"))

	// Nor does a deploy on the item route, with metadata it cannot read or
	// with none.
	for i, props := range []artmodel.Properties{broken, {swiftfmt.RepositoryURLProperty: {other}}} {
		if _, err := f.items.Deploy(t.Context(), item.Deploy{
			Target: item.Target{Repo: f.config("packages"), Path: fmt.Sprintf("acme/Forged/Forged-%d.0.0.zip", i)},
			Body:   bytes.NewReader(archive(t, "Forged/")), Properties: props, By: "admin",
		}); err != nil {
			t.Fatal(err)
		}
		wantNoMapping(t, f.lookup("packages", other, "admin"))
	}
}

// A release bundle promotion lands a file as a deploy by checksum, not as a
// copy, and its release is found in the target repository too.
func TestAccSwiftIdentifiersAfterBundlePromotion(t *testing.T) {
	f := newFixture(t, repo.Local)
	f.create(repo.Config{Key: "promoted", Class: repo.Local})
	const path = "acme/Widget/Widget-1.0.0.zip"
	f.release("packages", "acme/Widget", "1.0.0", declaresJSON)
	source := f.stored("packages", path)
	props, err := f.db.Items().Properties(t.Context(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The target derives the URL itself.
	delete(props, swiftfmt.RepositoryURLProperty)
	if _, err := f.items.PutBundle(t.Context(), item.BundlePut{
		Repo: f.config("promoted"), Path: path, SHA256: source.Actual.SHA256, Properties: props,
	}); err != nil {
		t.Fatal(err)
	}
	wantIdentifiers(t, f.lookup("promoted", widgetURL, "admin"), "acme.Widget")
}

// The lookup names only packages the caller may read, and answers one it may
// not read exactly as an unknown URL (#2885, D2).
func TestAccSwiftIdentifiersPermissions(t *testing.T) {
	f := newFixture(t, repo.Local)
	f.release("packages", "acme/Gadget", "1.0.0", declaresJSON)
	f.release("packages", "acme/Widget", "1.0.0", declaresJSON)
	f.release("packages", "acme/Widget", "2.0.0", declaresJSON)
	f.grant("partial", map[string]accesstest.Target{"packages": {Include: []string{"acme/Widget/Widget-2.0.0.zip"}}})
	f.grant("elsewhere", map[string]accesstest.Target{"packages": {Include: []string{"other/**"}}})

	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Gadget", "acme.Widget")
	wantIdentifiers(t, f.lookup("packages", widgetURL, "partial"), "acme.Widget")
	unknown := f.lookup("packages", "https://git.example/unknown.git", "admin")
	wantNoMapping(t, unknown)
	for _, user := range []string{"elsewhere", "nobody"} {
		hidden := f.lookup("packages", widgetURL, user)
		wantNoMapping(t, hidden)
		if hidden.Body.String() != unknown.Body.String() {
			t.Fatalf("%s is told %s, unlike %s", user, hidden.Body, unknown.Body)
		}
	}
	if rec := f.lookup("packages", widgetURL, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous caller without Read: %d %s", rec.Code, rec.Body)
	}

	// A blacked-out repository refuses it as it refuses the release list, to
	// a caller who may read something in it.
	f.patch("packages", blackOut)
	wantProblem(t, f.lookup("packages", widgetURL, "admin"), http.StatusNotFound,
		fmt.Sprintf(blackedOut, "packages", "identifiers"))
	wantNoMapping(t, f.lookup("packages", widgetURL, "nobody"))
}

// A virtual repository joins its members' identifiers in the walk's order,
// and passes over a member that fails (#2885, D3).
func TestAccSwiftIdentifiersVirtual(t *testing.T) {
	f := newRemoteFixture(t)
	f.seed(t, "correct")
	f.create(
		repo.Config{Key: "first", Class: repo.Local},
		repo.Config{Key: "second", Class: repo.Local},
		repo.Config{Key: "virtual", Class: repo.Virtual, Repositories: []string{"first", "second", "packages"}},
	)
	f.release("first", "acme/Widget", "3.0.0", declaresJSON)
	f.release("second", "acme/Gadget", "1.0.0", declaresJSON)
	f.release("second", "acme/Widget", "4.0.0", declaresJSON)
	f.grant("member", map[string]accesstest.Target{"second": {Include: []string{"acme/Gadget/**"}}})

	f.up.Set(upstreamIDs, upstreamResource("application/json", []byte(`{"identifiers":["acme.Remote"]}`)))
	wantIdentifiers(t, f.lookup("virtual", widgetURL, "admin"), "acme.Widget", "acme.Gadget", "acme.Remote")
	wantIdentifiers(t, f.lookup("virtual", widgetURL, "member"), "acme.Gadget")
	for _, user := range []string{"nobody", ""} {
		wantNoMapping(t, f.lookup("virtual", widgetURL, user))
	}

	const unseen = "https://git.example/unseen.git"
	f.up.Set(upstreamIDs, fakeupstream.Resource{Status: http.StatusServiceUnavailable})
	wantNoMapping(t, f.lookup("virtual", unseen, "admin"))
	wantSwiftWarned(t, f.fixture, "identifiers")
	wantReleases(t, f.do(http.MethodGet, "/artifactory/api/swift/virtual/acme/Widget", nil, "", "admin"),
		"1.0.0", "2.0.0", "3.0.0", "4.0.0")
}

// A failing remote member does not spoil what the others answer.
func TestAccSwiftIdentifiersVirtualPassesOverAFailingMember(t *testing.T) {
	f := newRemoteFixture(t)
	f.create(
		repo.Config{Key: "local", Class: repo.Local},
		repo.Config{Key: "virtual", Class: repo.Virtual, Repositories: []string{"packages", "local"}},
	)
	f.release("local", "acme/Widget", "1.0.0", declaresJSON)
	f.up.Set(upstreamIDs, upstreamResource("application/json", []byte(`{"broken":`)))
	wantIdentifiers(t, f.lookup("virtual", widgetURL, "admin"), "acme.Widget")
	wantSwiftWarned(t, f.fixture, "identifiers")
}

// A remote repository asks its upstream, trusts nothing in the answer but
// valid identifiers the caller may read, and answers from its cache, warm
// and offline (#2885, D4).
func TestAccSwiftIdentifiersRemote(t *testing.T) {
	f := newRemoteFixture(t)
	f.grant("elsewhere", map[string]accesstest.Target{"packages": {Include: []string{"other/**"}}})
	f.up.Set(upstreamIDs, upstreamResource("application/json", []byte(
		`{"identifiers":["acme.Widget","acme.Secret","-bad.Widget","nodot","a/b.c","acme.Widget.x",7,null,"acme.Widget"]}`)))

	wantNoMapping(t, f.lookup("packages", widgetURL, "nobody"))
	if rec := f.lookup("packages", widgetURL, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous caller without Read: %d %s", rec.Code, rec.Body)
	}
	if n := f.up.Count("", upstreamIDs); n != 0 {
		t.Fatalf("a caller without Read reached the upstream %d times", n)
	}

	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Secret", "acme.Widget")
	asked := f.up.Requests()
	if got := asked[len(asked)-1].Query["url"]; !slices.Equal(got, []string{widgetURL}) {
		t.Fatalf("the upstream was asked for %q", got)
	}
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Secret", "acme.Widget")
	wantIdentifiers(t, f.lookup("packages", widgetURL, "reader"), "acme.Widget")
	for _, user := range []string{"elsewhere", "nobody"} {
		wantNoMapping(t, f.lookup("packages", widgetURL, user))
	}
	if n := f.up.Count(http.MethodGet, upstreamIDs); n != 1 {
		t.Fatalf("a warm lookup reached the upstream: %d requests", n)
	}

	// The upstream's 404 is remembered as its answers are.
	answer := upstreamResource("application/json", []byte(`{"identifiers":["acme.Widget","acme.Secret"]}`))
	f.up.Delete(upstreamIDs)
	const unknown = "https://git.example/unknown.git"
	before := f.up.Count("", upstreamIDs)
	wantNoMapping(t, f.lookup("packages", unknown, "admin"))
	once := f.up.Count("", upstreamIDs)
	wantNoMapping(t, f.lookup("packages", unknown, "admin"))
	if n := f.up.Count("", upstreamIDs); once == before || n != once {
		t.Fatalf("an unknown URL reached the upstream %d times, then %d", once-before, n-once)
	}
	f.up.Set(upstreamIDs, answer)

	// The patterns hide a package here as they refuse its release list.
	f.patch("packages", excludes("acme/Secret/**"))
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Widget")
	f.patch("packages", restorePolicy)
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Secret", "acme.Widget")

	f.up.Delete(upstreamIDs)
	offline := true
	f.patch("packages", func(c *repo.Config) { c.Offline = &offline })
	wantIdentifiers(t, f.lookup("packages", widgetURL, "admin"), "acme.Secret", "acme.Widget")
	wantNoMapping(t, f.lookup("packages", "https://git.example/never-asked.git", "admin"))
}

// Filling the cache asks Deploy/Cache at the path the lookup is cached at,
// as for any remote document. A caller with rights on the package's scope
// alone gets the one 404 until the answer is cached, and its package then;
// with the right on the lookup's folder as well it fills the cache itself.
func TestAccSwiftIdentifiersRemoteColdForAPartialReader(t *testing.T) {
	f := newRemoteFixture(t)
	for user, include := range map[string][]string{
		"scoped": {"acme/**"}, "filler": {"acme/**", ".swift-identifiers/**"},
	} {
		if err := f.db.Permissions().Create(t.Context(), accesstest.Permission{
			Name: user,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{user: api.ActionRead | api.ActionWrite}},
				Targets: map[string]accesstest.Target{"packages": {Include: include}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.up.Set(upstreamIDs, upstreamResource("application/json",
		[]byte(`{"identifiers":["acme.Widget","other.Gadget"]}`)))
	wantNoMapping(t, f.lookup("packages", widgetURL, "scoped"))
	if n := f.up.Count(http.MethodGet, upstreamIDs); n != 0 {
		t.Fatalf("a caller who may not fill the cache fetched the answer %d times", n)
	}
	wantIdentifiers(t, f.lookup("packages", widgetURL, "filler"), "acme.Widget")
	wantIdentifiers(t, f.lookup("packages", widgetURL, "scoped"), "acme.Widget")
}

// An upstream answer the registry cannot use is a 502, and an empty one the
// registry's 404.
func TestAccSwiftIdentifiersRemoteUnusableAnswers(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"identifiers":[]}`, http.StatusNotFound},
		{`{"identifiers":["nodot"]}`, http.StatusNotFound},
		{`{}`, http.StatusBadGateway},
		{`{"identifiers":"acme.Widget"}`, http.StatusBadGateway},
	} {
		t.Run(tc.body, func(t *testing.T) {
			f := newRemoteFixture(t)
			f.up.Set(upstreamIDs, upstreamResource("application/json", []byte(tc.body)))
			rec := f.lookup("packages", widgetURL, "admin")
			if rec.Code != tc.status {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.status == http.StatusNotFound {
				wantNoMapping(t, rec)
			}
		})
	}
}
