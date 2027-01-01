package bundlev2

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

func (v faultyVersions) List(ctx context.Context, q port.VersionQuery) ([]model.Version, int, error) {
	if err := v.s.hit("Versions.List"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.List(ctx, q) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) Names(ctx context.Context, repository string, statuses []model.VersionStatus) ([]string, error) {
	if err := v.s.hit("Names"); err != nil {
		return nil, err
	}
	return v.VersionStore.Names(ctx, repository, statuses) //nolint:wrapcheck // the store's own error
}

func (v faultyVersions) Groups(ctx context.Context, q port.GroupQuery) ([]model.VersionGroup, int, error) {
	if err := v.s.hit("Groups"); err != nil {
		return nil, 0, err
	}
	return v.VersionStore.Groups(ctx, q) //nolint:wrapcheck // the store's own error
}

func (f faultyFiles) Containing(ctx context.Context, repository, sha256, sourceRepository, path string) ([]model.VersionKey, error) {
	if err := f.s.hit("Containing"); err != nil {
		return nil, err
	}
	return f.VersionFileStore.Containing(ctx, repository, sha256, sourceRepository, path) //nolint:wrapcheck // the store's own error
}

// readWorld is a create world with versions recorded as a create leaves
// them: app 1.0 and 2.0 COMPLETED, app 3.0 FAILED, app 4.0 a draft, web 1.0
// COMPLETED and received, and bad 1.0 FAILED. app 1.0, the draft and web
// hold x/f.txt with the content "one"; app 2.0 holds y/g.txt.
func readWorld(t *testing.T) *createWorld {
	t.Helper()
	w := newCreateWorld(t)
	ctx := t.Context()
	file := func(path, sha string) model.VersionFile {
		return model.VersionFile{PackageType: "generic", Path: path, SourceRepository: "libs-local", SHA256: sha, Size: 3, Role: "STANDALONE"}
	}
	for i, c := range []struct {
		name, version string
		status        model.VersionStatus
		origin        model.BundleOrigin
		files         []model.VersionFile
	}{
		{"app", "1.0", model.VersionCompleted, model.BundleSource, []model.VersionFile{file("x/f.txt", "one")}},
		{"app", "2.0", model.VersionCompleted, model.BundleSource, []model.VersionFile{file("y/g.txt", "two")}},
		{"app", "3.0", model.VersionFailed, model.BundleSource, nil},
		{"app", "4.0", model.VersionDraft, model.BundleSource, []model.VersionFile{file("x/f.txt", "one")}},
		{"web", "1.0", model.VersionCompleted, model.BundleReceived, []model.VersionFile{file("x/f.txt", "one")}},
		{"bad", "1.0", model.VersionFailed, model.BundleSource, nil},
	} {
		k := model.VersionKey{Repository: model.DefaultRepository, Name: c.name, Version: c.version}
		at := createdAt.Add(time.Duration(i) * time.Minute)
		if err := w.store.Store.Versions().Create(ctx, model.Version{
			Key: k, Origin: c.origin, Status: c.status, ServiceID: "jfrt@unit", CreatedBy: "alice",
			Created: at, Updated: at, ArtifactCount: len(c.files), ReleaseStatus: model.PreRelease,
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.files) > 0 {
			if err := w.store.Store.VersionFiles().Add(ctx, k, c.files); err != nil {
				t.Fatal(err)
			}
		}
	}
	return w
}

// only is a request context of alice with a decider that allows what may
// accepts of a release bundle path, for a file and for a folder alike.
func only(t *testing.T, may func(path string) bool) context.Context {
	t.Helper()
	return accessapi.WithCaller(t.Context(), kernel.Principal{Name: "alice"}, &accessapitest.Decider{
		AllowsFunc: func(_ accessapi.ResourceType, _ accessapi.Repo, path string, _ accessapi.Actions) bool {
			return may(path)
		},
		AllowsFolderFunc: func(_ accessapi.ResourceType, _ accessapi.Repo, path string, _ accessapi.Actions) bool {
			return may(path)
		},
	})
}

func wantStatus(t *testing.T, step string, err error, status int, text string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || typed.Message != text {
		t.Fatalf("%s: %v, want %d %q", step, err, status, text)
	}
}

func versionsOf(list []model.Version) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, v.Key.Name+"/"+v.Key.Version)
	}
	return out
}

// TestUnitBundleV2Reads: what each read of the service answers, and that a
// version the caller may not read is in no list and counts in no total.
func TestUnitBundleV2Reads(t *testing.T) {
	w := readWorld(t)
	ctx := caller(t)
	repository := model.DefaultRepository

	v, err := w.svc.Described(ctx, bundleKey("1.0"))
	if err != nil || v.Key != bundleKey("1.0") {
		t.Fatalf("a completed version: %+v, %v", v, err)
	}
	if v, err = w.svc.Described(ctx, bundleKey("4.0")); err != nil || !v.Draft() {
		t.Fatalf("a draft: %+v, %v", v, err)
	}
	for _, version := range []string{"3.0", "9.0"} {
		_, err = w.svc.Described(ctx, bundleKey(version))
		wantStatus(t, version, err, http.StatusNotFound, "Path not found: release-bundles-v2/app/"+version+"/release-bundle.json.evd")
	}
	files, total, err := w.svc.Files(ctx, bundleKey("1.0"), port.Window{Limit: 10})
	if err != nil || total != 1 || len(files) != 1 || files[0].Path != "x/f.txt" {
		t.Fatalf("files %+v of %d, %v", files, total, err)
	}
	for version, want := range map[string]bool{"1.0": true, "4.0": true, "3.0": false, "9.0": false} {
		if got, err := w.svc.Exists(ctx, bundleKey(version)); err != nil || got != want {
			t.Fatalf("existence of %s: %v, %v", version, got, err)
		}
	}

	notTwo := only(t, func(path string) bool { return path != bundleKey("2.0").ManifestPath() })
	list, total, err := w.svc.List(notTwo, port.VersionQuery{Repository: repository, Name: "app", Window: port.Window{Limit: 2}})
	if err != nil || total != 3 || !slices.Equal(versionsOf(list), []string{"app/4.0", "app/3.0"}) {
		t.Fatalf("the versions a caller may read: %v of %d, %v", versionsOf(list), total, err)
	}
	if v, err = w.svc.Latest(ctx, port.VersionQuery{Repository: repository, Name: "app"}); err != nil || v.Key.Version != "2.0" {
		t.Fatalf("the latest version: %+v, %v", v, err)
	}
	if v, err = w.svc.Latest(notTwo, port.VersionQuery{Repository: repository, Name: "app"}); err != nil || v.Key.Version != "1.0" {
		t.Fatalf("the latest version a caller may read: %+v, %v", v, err)
	}
	for _, name := range []string{"bad", "none"} {
		_, err = w.svc.Latest(ctx, port.VersionQuery{Repository: repository, Name: name})
		wantStatus(t, name, err, http.StatusNotFound, "Records not found, repository: release-bundles-v2, name: "+name)
	}

	nothing := only(t, func(string) bool { return false })
	webOnly := only(t, func(path string) bool { return path == "web" || path == bundleKey("1.0").ManifestPath() })
	if err := w.svc.ScopeReadable(ctx, repository); err != nil {
		t.Fatalf("a caller who may read every name: %v", err)
	}
	if err := w.svc.ScopeReadable(webOnly, repository); err != nil {
		t.Fatalf("a caller who may read one name: %v", err)
	}
	if err := w.svc.ScopeReadable(nothing, repository); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller who may read no name: %v", err)
	}
	if err := w.svc.ScopeReadable(nothing, "alpha-release-bundles-v2"); err != nil {
		t.Fatalf("a repository without a name: %v", err)
	}
	// bad has only a FAILED version; a name with only a draft would be
	// left out as well, which app is not.
	if names, err := w.svc.Names(ctx, repository); err != nil || !slices.Equal(names, []string{"app", "web"}) {
		t.Fatalf("the names: %q, %v", names, err)
	}
	if names, err := w.svc.Names(webOnly, repository); err != nil || !slices.Equal(names, []string{"web"}) {
		t.Fatalf("the names a caller may read: %q, %v", names, err)
	}
	groups, total, err := w.svc.Groups(webOnly, port.GroupQuery{Repository: repository, Window: port.Window{Limit: 10}})
	if err != nil || total != 1 || len(groups) != 1 || groups[0].Name != "web" || groups[0].Versions != 1 {
		t.Fatalf("the groups a caller may read: %+v of %d, %v", groups, total, err)
	}
	if groups, total, err = w.svc.Groups(ctx, port.GroupQuery{Repository: repository, Window: port.Window{Limit: 10}}); err != nil ||
		total != 3 || groups[2].Name != "app" || groups[2].LatestVersion != "4.0" || !groups[2].Draft || groups[2].Versions != 4 {
		t.Fatalf("the groups: %+v of %d, %v", groups, total, err)
	}

	search := func(ctx context.Context, q ArtifactQuery) []string {
		t.Helper()
		q.Repository = repository
		if q.Limit == 0 {
			q.Limit = 10
		}
		found, err := w.svc.ByArtifact(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return versionsOf(found)
	}
	for step, c := range map[string]struct {
		q    ArtifactQuery
		want []string
	}{
		"a path":                         {ArtifactQuery{ArtifactPath: "x/f.txt"}, []string{"app/4.0", "app/1.0", "web/1.0"}},
		"a path with its repository":     {ArtifactQuery{ArtifactPath: "libs-local/x/f.txt"}, nil},
		"a SHA-256":                      {ArtifactQuery{SHA256: "two"}, []string{"app/2.0"}},
		"a path and another file's sum":  {ArtifactQuery{ArtifactPath: "x/f.txt", SHA256: "two"}, nil},
		"one name":                       {ArtifactQuery{ArtifactPath: "x/f.txt", Name: "web"}, []string{"web/1.0"}},
		"created here":                   {ArtifactQuery{ArtifactPath: "x/f.txt", Origin: model.BundleSource}, []string{"app/4.0", "app/1.0"}},
		"received":                       {ArtifactQuery{ArtifactPath: "x/f.txt", Origin: model.BundleReceived}, []string{"web/1.0"}},
		"by version, upwards":            {ArtifactQuery{ArtifactPath: "x/f.txt", Order: []Ordering{{By: SortVersion, Asc: true}}}, []string{"app/1.0", "web/1.0", "app/4.0"}},
		"by name, downwards":             {ArtifactQuery{ArtifactPath: "x/f.txt", Order: []Ordering{{By: SortName}}}, []string{"web/1.0", "app/1.0", "app/4.0"}},
		"a window":                       {ArtifactQuery{ArtifactPath: "x/f.txt", Window: port.Window{Offset: 1, Limit: 1}}, []string{"app/1.0"}},
		"a window past the versions":     {ArtifactQuery{ArtifactPath: "x/f.txt", Window: port.Window{Offset: 5, Limit: 1}}, nil},
		"a SHA-256 nothing has":          {ArtifactQuery{SHA256: "nothing"}, nil},
		"the default order of the names": {ArtifactQuery{SHA256: "one"}, []string{"app/4.0", "app/1.0", "web/1.0"}},
	} {
		if got := search(ctx, c.q); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", step, got, c.want)
		}
	}
	if got := search(webOnly, ArtifactQuery{ArtifactPath: "x/f.txt"}); !slices.Equal(got, []string{"app/1.0"}) {
		t.Fatalf("the versions a caller may read: %q", got)
	}
	if order := DefaultSearchOrder(); len(order) != 2 || order[0] != (Ordering{By: SortName, Asc: true}) || order[1] != (Ordering{By: SortVersion}) {
		t.Fatalf("the default order is %+v", order)
	}
}

// TestUnitBundleV2Project: the project a storing repository's answers
// show, with the default one for a repository of no project and the key in
// place of a name that is not set or not known.
func TestUnitBundleV2Project(t *testing.T) {
	w := newCreateWorld(t)
	ctx := caller(t)
	const alpha, beta, gone = "alpha-release-bundles-v2", "beta-release-bundles-v2", "gone-release-bundles-v2"
	want := func(step, repository, key, name string) {
		t.Helper()
		if gotKey, gotName, err := w.svc.Project(ctx, repository); err != nil || gotKey != key || gotName != name {
			t.Fatalf("%s: %q %q, %v; want %q %q", step, gotKey, gotName, err, key, name)
		}
	}
	want("a service that reads no repositories", alpha, DefaultProject, DefaultProjectName)
	w.svc.Repositories = fakeRepositories{configs: map[string]repo.Config{
		model.DefaultRepository: {Key: model.DefaultRepository},
		alpha:                   {Key: alpha, ProjectKey: "alpha"},
		beta:                    {Key: beta, ProjectKey: "beta"},
		gone:                    {Key: gone, ProjectKey: "gone"},
	}}
	want("the global repository", model.DefaultRepository, DefaultProject, DefaultProjectName)
	want("a repository that is not there", "none-release-bundles-v2", DefaultProject, DefaultProjectName)
	want("a service that reads no projects", alpha, "alpha", "alpha")
	projects := &accessapitest.Projects{Projects: map[string]accessapitest.Project{
		"alpha": {DisplayName: "Alpha"}, "beta": {},
	}}
	w.svc.Authority.Projects = projects
	want("a project with a name", alpha, "alpha", "Alpha")
	want("a project without a name", beta, "beta", "beta")
	want("a project that is not known", gone, "gone", "gone")
	projects.Err = errFault
	_, _, err := w.svc.Project(ctx, alpha)
	wantFault(t, "a project that cannot be read", err)
	w.svc.Repositories = fakeRepositories{err: errFault}
	_, _, err = w.svc.Project(ctx, alpha)
	wantFault(t, "a repository that cannot be read", err)
}

// TestUnitBundleV2SetTag: the tag is written under Annotate, an unknown
// version is kernel.ErrNotFound before the permission is asked, and the
// signed statement and the time of the last update stay as they were.
func TestUnitBundleV2SetTag(t *testing.T) {
	w := readWorld(t)
	ctx := caller(t)
	k := bundleKey("1.0")
	before := w.version(t, k)
	v, err := w.svc.SetTag(ctx, k, "rc-1")
	if err != nil || v.Tag != "rc-1" || v.Key != k {
		t.Fatalf("a tag: %+v, %v", v, err)
	}
	after := w.version(t, k)
	if after.Tag != "rc-1" || !after.Updated.Equal(before.Updated) || after.ManifestSHA256 != before.ManifestSHA256 || w.items.calls != 0 {
		t.Fatalf("the record after a tag is %+v, before %+v", after, before)
	}
	if v, err = w.svc.SetTag(ctx, k, ""); err != nil || v.Tag != "" || w.version(t, k).Tag != "" {
		t.Fatalf("a removal: %+v, %v", v, err)
	}
	if v, err = w.svc.SetTag(ctx, bundleKey("3.0"), "broken"); err != nil || v.Tag != "broken" {
		t.Fatalf("a tag on a FAILED version: %+v, %v", v, err)
	}

	w.decider.Admin = false
	if _, err = w.svc.SetTag(ctx, k, "mine"); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller who may not annotate: %v", err)
	}
	if _, err = w.svc.SetTag(ctx, bundleKey("9.0"), "mine"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unknown version, for a caller who may not annotate: %v", err)
	}
	if got := w.version(t, k).Tag; got != "" {
		t.Fatalf("the refused tag left %q", got)
	}
}

// vanished is a store whose versions are gone by the time they are read.
type vanished struct{ port.Store }

func (s vanished) Versions() port.VersionStore { return vanishedVersions{s.Store.Versions()} }

type vanishedVersions struct{ port.VersionStore }

func (vanishedVersions) Get(context.Context, model.VersionKey) (model.Version, error) {
	return model.Version{}, kernel.ErrNotFound
}

// TestUnitBundleV2ReadFaults: a store that fails is a fault of every read
// and of the tag, never a version that is not there; a version deleted
// after its files were listed is passed over by the search.
func TestUnitBundleV2ReadFaults(t *testing.T) {
	ctx := caller(t)
	k := bundleKey("1.0")
	repository := model.DefaultRepository
	for step, c := range map[string]struct {
		method string
		call   func(*createWorld) error
	}{
		"the record": {"Get", func(w *createWorld) error { _, err := w.svc.Described(ctx, k); return err }},
		"the files":  {"List", func(w *createWorld) error { _, _, err := w.svc.Files(ctx, k, port.Window{Limit: 1}); return err }},
		"existence":  {"Get", func(w *createWorld) error { _, err := w.svc.Exists(ctx, k); return err }},
		"the list": {"Versions.List", func(w *createWorld) error {
			_, _, err := w.svc.List(ctx, port.VersionQuery{Repository: repository, Window: port.Window{Limit: 1}})
			return err
		}},
		"the latest version": {"Versions.List", func(w *createWorld) error {
			_, err := w.svc.Latest(ctx, port.VersionQuery{Repository: repository, Name: "app"})
			return err
		}},
		"the scope": {"Names", func(w *createWorld) error { return w.svc.ScopeReadable(ctx, repository) }},
		"the names": {"Names", func(w *createWorld) error { _, err := w.svc.Names(ctx, repository); return err }},
		"the groups": {"Groups", func(w *createWorld) error {
			_, _, err := w.svc.Groups(ctx, port.GroupQuery{Repository: repository, Window: port.Window{Limit: 1}})
			return err
		}},
		"the holders": {"Containing", func(w *createWorld) error {
			_, err := w.svc.ByArtifact(ctx, ArtifactQuery{Repository: repository, SHA256: "one", Window: port.Window{Limit: 1}})
			return err
		}},
		"a holder": {"Get", func(w *createWorld) error {
			_, err := w.svc.ByArtifact(ctx, ArtifactQuery{Repository: repository, SHA256: "one", Window: port.Window{Limit: 1}})
			return err
		}},
		"the tag's lookup": {"Get", func(w *createWorld) error { _, err := w.svc.SetTag(ctx, k, "t"); return err }},
		"the tag's lock":   {"GetForUpdate", func(w *createWorld) error { _, err := w.svc.SetTag(ctx, k, "t"); return err }},
		"the tag's write":  {"Update", func(w *createWorld) error { _, err := w.svc.SetTag(ctx, k, "t"); return err }},
	} {
		w := readWorld(t)
		w.store.fail[c.method] = everyCall
		err := c.call(w)
		wantFault(t, step, err)
		if !errors.Is(err, errFault) || errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s: %v", step, err)
		}
		if got := w.version(t, k).Tag; got != "" {
			t.Fatalf("%s left the tag %q", step, got)
		}
	}

	w := readWorld(t)
	w.svc.Store = vanished{w.store}
	found, err := w.svc.ByArtifact(ctx, ArtifactQuery{Repository: repository, SHA256: "one", Window: port.Window{Limit: 10}})
	if err != nil || len(found) != 0 {
		t.Fatalf("versions deleted since their files were listed: %v, %v", versionsOf(found), err)
	}
}
