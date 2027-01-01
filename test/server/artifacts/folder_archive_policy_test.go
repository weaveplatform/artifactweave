package artifacts_test

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

const archiveDownload = "/artifactory/api/archive/download/"

// archiveWorld is an item world whose folder download setting allows two
// files, with d/a.txt, d/s/b.txt and d/s/c.tmp deployed to libs-local and
// cached for the remote up.
func archiveWorld(t *testing.T) *itemWorld {
	t.Helper()
	w := newItemWorld(t, false)
	if err := w.db.Settings().Put(context.Background(), settings.SettingFolderDownload,
		artmodel.FolderDownloadSettings{Enabled: true, MaxFiles: 2}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"d/a.txt", "d/s/b.txt", "d/s/c.tmp"} {
		w.put("/artifactory/libs-local/"+p, p)
		w.cacheFile("up", p, p)
	}
	return w
}

// cacheFile caches body at p for the remote repository key, with the
// folders above it, as a fetch from its upstream would have.
func (w *itemWorld) cacheFile(key, p, body string) {
	w.t.Helper()
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		parent, name := path.Split(dir)
		if _, err := w.db.Items().Put(context.Background(), artmodel.Item{
			RepoKey: key, Cached: true, Path: strings.TrimSuffix(parent, "/"), Name: name,
			Folder: true,
		}); err != nil {
			w.t.Fatal(err)
		}
	}
	w.storeCached(key, p, body)
}

// archiveNames downloads the folder p as a zip archive, as an
// administrator, and returns the names of the files it holds.
func archiveNames(t *testing.T, w *itemWorld, p string) []string {
	t.Helper()
	rec := w.do(http.MethodGet, archiveDownload+p+"?archiveType=zip", "admin", "")
	wantStatus(t, rec, http.StatusOK)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	return names
}

// A blacked-out repository or remote cache is not downloaded as an
// archive (RTFACT-30253, fixed in 7.68.14 and 7.71.11; RTDEV-38679): after
// read permission, any folder of it answers the blackout's 404, a missing
// one too, because the policy is checked before anything is listed.
func TestAccFolderArchiveOfBlackedOutRepository(t *testing.T) {
	w := archiveWorld(t)
	w.patchRepo("libs-local", func(c *repo.Config) { c.BlackedOut = ptr(true) })
	w.patchRepo("up", func(c *repo.Config) { c.BlackedOut = ptr(true) })
	const msg = " is blacked out and cannot serve artifact "
	for _, c := range []struct{ path, msg string }{
		{"libs-local/d/s", "The repository 'libs-local'" + msg + "'libs-local:d/s'."},
		{"libs-local/", "The repository 'libs-local'" + msg + "'libs-local:'."},
		{"libs-local/missing", "The repository 'libs-local'" + msg + "'libs-local:missing'."},
		{"up-cache/d/s", "The repository 'up'" + msg + "'up:d/s'."},
	} {
		wantRefusal(t, w, http.MethodGet, archiveDownload+c.path+"?archiveType=zip", "admin", c.msg)
	}
	// A caller who may not read the folder is answered as before, without
	// learning how the repository is set (DV-057).
	rec := w.do(http.MethodGet, archiveDownload+"libs-local/d/s?archiveType=zip", "user", "")
	wantStatus(t, rec, http.StatusForbidden)

	w.patchRepo("libs-local", func(c *repo.Config) { c.BlackedOut = ptr(false) })
	w.patchRepo("up", func(c *repo.Config) { c.BlackedOut = ptr(false) })
	for _, key := range []string{"libs-local", "up-cache"} {
		got := archiveNames(t, w, key+"/d/s")
		if !slices.Equal(got, []string{"b.txt", "c.tmp"}) {
			t.Fatalf("%s archive holds %v", key, got)
		}
	}
}

// A folder the repository's patterns reject answers their 404, as the item
// route answers it. A file they reject inside an accepted folder is left out
// of the archive, as a folder listing leaves it out, and does not count
// towards the folder download limits [I].
func TestAccFolderArchiveUnderPatterns(t *testing.T) {
	w := archiveWorld(t)
	// Without patterns, d holds three files, over the limit of two.
	rec := w.do(http.MethodGet, archiveDownload+"libs-local/d?archiveType=zip", "admin", "")
	wantStatus(t, rec, http.StatusBadRequest)
	const msg = " due to its include/exclude pattern settings."
	for _, c := range []struct{ repo, archive string }{
		{"libs-local", "libs-local"},
		{"up", "up-cache"},
	} {
		tmp, hidden := "**/*.tmp", "d/s/**"
		w.patchRepo(c.repo, func(r *repo.Config) { r.ExcludesPattern = &tmp })
		got := archiveNames(t, w, c.archive+"/d")
		if !slices.Equal(got, []string{"a.txt", "s/b.txt"}) {
			t.Fatalf("%s archive holds %v", c.archive, got)
		}
		w.patchRepo(c.repo, func(r *repo.Config) { r.ExcludesPattern = &hidden })
		wantRefusal(t, w, http.MethodGet, archiveDownload+c.archive+"/d/s?archiveType=zip", "admin",
			"The repository '"+c.repo+"' rejected the artifact '"+c.repo+":d/s'"+msg)
		got = archiveNames(t, w, c.archive+"/d")
		if !slices.Equal(got, []string{"a.txt"}) {
			t.Fatalf("%s archive holds %v", c.archive, got)
		}
	}
}

// An exclude names a cached NuGet, PyPI or VCS file by the path 7.184.0
// caches it at, or by its package route's own, and refuses it on the routes
// that read the cache by path too: the cache's own, a virtual repository's
// walk and a folder archive. A caller without Read keeps the 403, and the
// next file, which the pattern does not name, is served.
func TestAccCachedPackageFilesUnderExcludes(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct {
		name, held, other string
		packageType       repo.PackageType
		origin            string
		props             artmodel.Properties
		recorded          []string
		excludes          []string
	}{
		{
			name: "nuget", packageType: repo.NuGet,
			held: "acme.mixed/1.0.0/acme.mixed.1.0.0.nupkg", other: "other/1.0.0/other.1.0.0.nupkg",
			props:    artmodel.Properties{"nuget.id": {"Acme.Mixed"}},
			excludes: []string{"acme.mixed.1.*", "Acme.Mixed.1.*", "acme.mixed/**"},
		},
		{
			name: "pypi", packageType: repo.PyPI,
			held: "demo/1.0/demo-1.0.tar.gz", other: "other/1.0/other-1.0.tar.gz",
			origin:   "https://files.pythonhosted.org/packages/56/43/ab/demo-1.0.tar.gz",
			excludes: []string{"56/43/**", "packages/56/**"},
		},
		{
			// A mirror answered from another host, whose URL the item keeps.
			name: "pypi redirected", packageType: repo.PyPI,
			held: "demo/1.0/demo-1.0.tar.gz", other: "other/1.0/other-1.0.tar.gz",
			origin:   "https://storage.example/blob/1",
			recorded: []string{"files/ab/demo-1.0.tar.gz"},
			excludes: []string{"files/ab/**"},
		},
		{
			name: "vcs", packageType: repo.VCS,
			held:  "team/project/refs/tags/v1/project-" + commit + ".tar.gz",
			other: "team/project/refs/heads/main/project-" + commit + ".tar.gz",
			excludes: []string{
				"team/project/tags/**", "**/project-v1-" + commit + ".tar.gz",
				"team/project/releases/v1/project-v1.tar.gz", "team/project/refs/tags/**",
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newItemWorld(t, false)
			ctx := context.Background()
			if err := w.db.Settings().Put(ctx, settings.SettingFolderDownload,
				artmodel.FolderDownloadSettings{Enabled: true, MaxFiles: 10}); err != nil {
				t.Fatal(err)
			}
			for _, r := range []repo.Config{
				{Key: "pkg", Class: repo.Remote, PackageType: c.packageType, URL: "https://up.example"},
				{Key: "pkgs", Class: repo.Virtual, PackageType: c.packageType, Repositories: []string{"pkg"}},
			} {
				if c.packageType == repo.VCS && r.Class == repo.Virtual {
					// 7.x has no virtual VCS repository.
					continue
				}
				if err := w.db.Repos().Create(ctx, *repo.Defaults(&r)); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range []string{c.held, c.other} {
				w.cacheFile("pkg", p, p)
			}
			held := w.item("pkg", true, c.held)
			held.RemoteURL = c.origin
			held, err := w.db.Items().Put(ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			if c.props != nil {
				if err := w.db.Items().SetProperties(ctx, held.ID, c.props, held.Modified); err != nil {
					t.Fatal(err)
				}
			}
			if c.recorded != nil {
				token, err := w.db.RemoteCache().Begin(ctx, artmodel.RemoteCacheKey{RepoKey: "pkg", Path: c.held})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.db.RemoteCache().Put(ctx, token, artmodel.RemoteCacheEntry{
					Kind: artmodel.RemoteUnique, ItemID: held.ID, PolicyPaths: c.recorded,
				}); err != nil {
					t.Fatal(err)
				}
			}
			keys := []string{"pkg-cache", "pkg"}
			if c.packageType != repo.VCS {
				keys = append(keys, "pkgs")
			}
			for _, key := range keys {
				wantStatus(t, w.do(http.MethodGet, "/artifactory/"+key+"/"+c.held, "admin", ""), http.StatusOK)
			}
			folder, _, _ := strings.Cut(c.held, "/")
			for _, exclude := range c.excludes {
				w.patchRepo("pkg", func(r *repo.Config) { r.ExcludesPattern = &exclude })
				for _, key := range keys {
					for _, method := range []string{http.MethodGet, http.MethodHead} {
						for _, p := range []string{c.held, c.held + ".sha256"} {
							wantStatus(t, w.do(method, "/artifactory/"+key+"/"+p, "admin", ""), http.StatusNotFound)
						}
					}
					wantStatus(t, w.do(http.MethodGet, "/artifactory/"+key+"/"+c.other, "admin", ""), http.StatusOK)
				}
				wantStatus(t, w.do(http.MethodGet, "/artifactory/pkg-cache/"+c.held, "user", ""), http.StatusForbidden)
				for _, name := range archiveNames(t, w, "pkg-cache/"+folder) {
					if strings.HasSuffix(c.held, "/"+name) {
						t.Errorf("%s: the archive holds %s", exclude, name)
					}
				}
			}
			if c.packageType == repo.VCS {
				return
			}
			// The virtual repository's own patterns take the same paths.
			w.patchRepo("pkg", func(r *repo.Config) { r.ExcludesPattern = nil })
			w.patchRepo("pkgs", func(r *repo.Config) { r.ExcludesPattern = &c.excludes[0] })
			wantStatus(t, w.do(http.MethodGet, "/artifactory/pkgs/"+c.held, "admin", ""), http.StatusNotFound)
			wantStatus(t, w.do(http.MethodGet, "/artifactory/pkg-cache/"+c.held, "admin", ""), http.StatusOK)
		})
	}
}

// A file the item route would read from a NuGet or PyPI remote's upstream is
// judged at the same paths before the upstream is asked, by the remote's
// excludes and by those of a virtual repository that reads it.
func TestAccColdPackageFilesUnderExcludes(t *testing.T) {
	var calls int
	svc := &source.Service{
		Resolve: sourceIdentity,
		HTTP: sourceBackend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			calls++
			return source.Result{Stream: &source.Stream{
				Body: &sourceBody{Reader: strings.NewReader("fetched")}, Status: http.StatusOK,
				Representation: source.Representation{Size: 7, MediaType: "application/octet-stream"},
			}}, nil
		}),
	}
	w := newItemWorld(t, false, func(c *Config) { c.RemoteSources = svc })
	for _, r := range []repo.Config{
		{Key: "nuget", Class: repo.Remote, PackageType: repo.NuGet, URL: "https://up.example"},
		{Key: "nugets", Class: repo.Virtual, PackageType: repo.NuGet, Repositories: []string{"nuget"}},
		{Key: "pypi", Class: repo.Remote, PackageType: repo.PyPI, URL: "https://files.pythonhosted.org"},
		{Key: "pypis", Class: repo.Virtual, PackageType: repo.PyPI, Repositories: []string{"pypi"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&r)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ key, path, exclude string }{
		{"nuget", "acme/1.0.0/acme.1.0.0.nupkg", "acme.1.*"},
		{"pypi", "packages/56/43/ab/demo.whl", "56/43/**"},
	} {
		for _, key := range []string{c.key, c.key + "s"} {
			p := "/artifactory/" + key + "/" + c.path
			calls = 0
			wantStatus(t, w.do(http.MethodGet, p, "admin", ""), http.StatusOK)
			if calls != 1 {
				t.Fatalf("%s: %d upstream reads", p, calls)
			}
			for _, at := range []string{c.key, key} {
				w.patchRepo(at, func(r *repo.Config) { r.ExcludesPattern = &c.exclude })
				wantStatus(t, w.do(http.MethodGet, p, "admin", ""), http.StatusNotFound)
				w.patchRepo(at, func(r *repo.Config) { r.ExcludesPattern = nil })
			}
			if calls != 1 {
				t.Errorf("%s: a refused file reached upstream", p)
			}
		}
	}
}
