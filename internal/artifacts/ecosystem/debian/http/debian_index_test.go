package debianhttp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
)

// zeros reads as an endless run of zero bytes, an upstream body that
// never ends.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestAccDebianIndexRefusals: a Packages or Sources index asked for by a
// caller who may not read it is refused first, whatever the repository's
// settings (DV-057), with the download's refusal (#1599): 7.161.26's
// RealRepoBase.assertReadPermissions reason and the path, or 401
// "Unauthorized" to an anonymous caller. One in a blacked-out repository,
// or whose own path the patterns reject, answers the download policy's 404
// and message before it is read, an administrator included.
func TestAccDebianIndexRefusals(t *testing.T) {
	w := newOverlayWorld(t)
	w.debRepos(
		repo.Config{Key: "deb-local", Class: repo.Local},
		repo.Config{Key: "deb-dark", Class: repo.Local, BlackedOut: new(true)},
		repo.Config{Key: "deb-hidden", Class: repo.Local, ExcludesPattern: new("**/Packages*")},
	)
	for _, key := range []string{"deb-local", "deb-dark", "deb-hidden"} {
		w.publish(key, packagesIndex("alpha 1.0 "+debAlpha))
	}
	for _, tc := range []struct {
		name, key, path, as string
		status              int
		message             string
	}{
		{
			"caller who may not read", "deb-local", debPackages, "user",
			http.StatusForbidden, debRefusal("deb-local", "deb-local", debPackages, "user"),
		},
		{
			"anonymous caller who may not read", "deb-local", debSources, "",
			http.StatusUnauthorized, "Unauthorized",
		},
		{
			"caller who may not read a blacked-out index", "deb-dark", debPackages, "user",
			http.StatusForbidden, debRefusal("deb-dark", "deb-dark", debPackages, "user"),
		},
		{
			"blacked-out Packages", "deb-dark", debPackages, "admin",
			http.StatusNotFound, "The repository 'deb-dark' is blacked out and cannot serve " +
				"artifact 'deb-dark:" + debPackages + "'.; Path: 'deb-dark:" + debPackages + "'",
		},
		{
			"blacked-out Sources", "deb-dark", debSources, "admin",
			http.StatusNotFound, "The repository 'deb-dark' is blacked out and cannot serve " +
				"artifact 'deb-dark:" + debSources + "'.; Path: 'deb-dark:" + debSources + "'",
		},
		{
			"Packages the patterns reject", "deb-hidden", debPackages, "admin",
			http.StatusNotFound, "The repository 'deb-hidden' rejected the artifact " +
				"'deb-hidden:" + debPackages + "' due to its include/exclude pattern settings." +
				"; Path: 'deb-hidden:" + debPackages + "'",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := httptest.NewRecorder()
				w.kit.GetItem(rec, w.requestBy(method, tc.key, tc.path, tc.as))
				wantAnswer(t, rec, method, tc.status, tc.message)
			}
		})
	}
}

// TestAccDebianIndexServedWithUnreadablePackage: a caller who may read an
// index but not a package it lists gets the index with that package named,
// its bytes unchanged from a local or remote repository, and is refused the
// package alone, as captured on JFrog 7.184.0. A caller without Read on the
// index path is refused the index. A virtual repository refuses a path that
// the caller may read in no member (decision 0008, R3), and where another
// member is readable takes nothing from the one that is not.
func TestAccDebianIndexServedWithUnreadablePackage(t *testing.T) {
	index := packagesIndex("alpha 1.0 "+debAlpha, "beta 1.0 "+debBeta)
	w := newOverlayWorld(t, withSources(upstream(map[string]func() (source.Result, error){
		debRelease:  streamed(releaseFor(index), nil),
		debPackages: streamed(index, nil),
		debAlpha:    streamed(debBody, nil),
	})))
	w.debRepos(
		repo.Config{Key: "deb-local", Class: repo.Local},
		repo.Config{Key: "deb-remote", Class: repo.Remote},
		repo.Config{Key: "deb-over-local", Class: repo.Virtual, Repositories: []string{"deb-local"}},
		repo.Config{Key: "deb-over-remote", Class: repo.Virtual, Repositories: []string{"deb-remote"}},
		repo.Config{Key: "deb-open", Class: repo.Local},
		repo.Config{
			Key: "deb-over-open", Class: repo.Virtual,
			Repositories: []string{"deb-local", "deb-remote", "deb-open"},
		},
	)
	w.publish("deb-local", index)
	w.put("deb-local", debAlpha, false, debBody)
	const debOpen = "pool/open_1.0_amd64.deb"
	w.publish("deb-open", packagesIndex("open 1.0 "+debOpen))
	// without refuses the path refused in every repository but those open.
	without := func(refused string, open ...string) accessapi.Decider {
		return &accessapitest.Decider{Admin: true, AllowsFunc: func(
			_ accessapi.ResourceType, r accessapi.Repo, path string, _ accessapi.Actions,
		) bool {
			return path != refused || slices.Contains(open, r.Key)
		}}
	}
	for key, checked := range map[string]string{"deb-local": "deb-local", "deb-remote": "deb-remote-cache"} {
		rec := w.getAs(key, debPackages, without(debAlpha))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), index) {
			t.Errorf("%s index answered %d %s, want the index as it is", key, rec.Code, rec.Body)
		}
		if rec := w.getAs(key, debAlpha, without(debAlpha)); rec.Code != http.StatusForbidden {
			t.Errorf("%s package answered %d %s, want 403", key, rec.Code, rec.Body)
		}
		wantError(t, w.getAs(key, debPackages, without(debPackages)), http.StatusForbidden,
			debRefusal(key, checked, debPackages, "reader"))
	}
	for _, key := range []string{"deb-over-local", "deb-over-remote"} {
		rec := w.getAs(key, debPackages, without(debAlpha))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s index answered %d %s, want 200", key, rec.Code, rec.Body)
		}
		if got := filenames(t, rec.Body.Bytes()); !slices.Equal(got, []string{debAlpha, debBeta}) {
			t.Errorf("%s index lists %v, want both packages", key, got)
		}
		for _, path := range []string{debAlpha, debPackages} {
			wantError(t, w.getAs(key, path, without(path)), http.StatusForbidden, "Forbidden")
		}
	}
	// The readable member lets the caller past the virtual repository's own
	// check, so each answer is the walk's.
	rec := w.getAs("deb-over-open", debPackages, without(debPackages, "deb-open"))
	if rec.Code != http.StatusOK {
		t.Fatalf("index over two unreadable indexes answered %d %s, want 200", rec.Code, rec.Body)
	}
	if got := filenames(t, rec.Body.Bytes()); !slices.Equal(got, []string{debOpen}) {
		t.Errorf("index over two unreadable indexes lists %v, want the readable member's alone", got)
	}
	wantError(t, w.getAs("deb-over-open", debAlpha, without(debAlpha, "deb-open")),
		http.StatusNotFound, "Could not find resource")
}

// TestAccDebianIndexKeepsAPackageThePatternsReject: a local or remote
// Packages index is served unchanged, listing a package whose file the
// repository's patterns reject, as 7.x keeps such a package in its Debian
// metadata (RTFACT-30830); only that file's GET answers the policy's 404,
// with the path (#1630).
func TestAccDebianIndexKeepsAPackageThePatternsReject(t *testing.T) {
	index := packagesIndex("alpha 1.0 "+debAlpha, "beta 1.0 "+debBeta)
	w := newOverlayWorld(t, withSources(upstream(map[string]func() (source.Result, error){
		debPackages: streamed(index, nil),
		debBeta:     streamed(debBody, nil),
	})))
	w.debRepos(
		repo.Config{Key: "deb-local", Class: repo.Local, ExcludesPattern: new("pool/beta*")},
		repo.Config{Key: "deb-remote", Class: repo.Remote, ExcludesPattern: new("pool/beta*")},
	)
	w.publish("deb-local", index)
	w.put("deb-local", debAlpha, false, debBody)
	w.put("deb-local", debBeta, false, debBody)
	for _, key := range []string{"deb-local", "deb-remote"} {
		t.Run(key, func(t *testing.T) {
			rec := w.get(key, debPackages, "admin")
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), index) {
				t.Errorf("Packages answered %d %q, want the index as it is", rec.Code, rec.Body)
			}
			wantError(t, w.get(key, debBeta, "admin"), http.StatusNotFound,
				"The repository '"+key+"' rejected the artifact '"+key+":"+debBeta+
					"' due to its include/exclude pattern settings.; Path: '"+key+":"+debBeta+"'")
		})
	}
	if rec := w.get("deb-local", debAlpha, "admin"); rec.Code != http.StatusOK {
		t.Errorf("accepted package answered %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestAccDebianRemoteIndexRefusedByThePolicy: a remote repository's index,
// and the same index through its -cache alias, answers the policy's 404 and
// message when the remote is blacked out or its patterns reject that path,
// before its source is asked, with the path asked for after it (#1630). The
// message names the repository the request named, the cache for its alias,
// as 7.x's cache repository checks the remote's settings under its own key.
func TestAccDebianRemoteIndexRefusedByThePolicy(t *testing.T) {
	w := newOverlayWorld(t, refuseSources(t))
	w.debRepos(
		repo.Config{Key: "deb-dark", Class: repo.Remote, BlackedOut: new(true)},
		repo.Config{Key: "deb-hidden", Class: repo.Remote, ExcludesPattern: new("**/Packages*")},
	)
	blackedOut := func(key string) string {
		return "The repository '" + key + "' is blacked out and cannot serve artifact '" +
			key + ":" + debPackages + "'."
	}
	rejected := func(key string) string {
		return "The repository '" + key + "' rejected the artifact '" + key + ":" + debPackages +
			"' due to its include/exclude pattern settings."
	}
	for _, tc := range []struct {
		key     string
		message func(string) string
	}{
		{"deb-dark", blackedOut},
		{"deb-dark-cache", blackedOut},
		{"deb-hidden", rejected},
		{"deb-hidden-cache", rejected},
	} {
		t.Run(tc.key, func(t *testing.T) {
			wantError(t, w.get(tc.key, debPackages, "admin"), http.StatusNotFound,
				tc.message(tc.key)+"; Path: '"+tc.key+":"+debPackages+"'")
		})
	}
}

// TestUnitDebianIndexOfARepositoryWithoutOne: the index read answers not
// found, without asking the source, for a local repository's cache, for a
// virtual repository, whose indexes the virtual view serves, and for a
// remote index path the source cannot name. The item route and the overlay
// never pass these, so only a direct call reaches the refusals. Outside the
// virtual repository each is the download's miss (#1599): "File not found."
// for a cache, the upstream's "Not Found" for a remote.
func TestUnitDebianIndexOfARepositoryWithoutOne(t *testing.T) {
	w := newOverlayWorld(t, withSources(func(
		context.Context, source.Request, source.Permit,
	) (source.Result, error) {
		t.Error("the source was asked for an index the read should refuse first")
		return source.Result{}, source.ErrUnavailable
	}))
	w.debRepos(
		repo.Config{Key: "deb-local", Class: repo.Local},
		repo.Config{Key: "deb-remote", Class: repo.Remote},
		repo.Config{Key: "deb-virtual", Class: repo.Virtual, Repositories: []string{"deb-local"}},
	)
	w.publish("deb-local", packagesIndex("alpha 1.0 "+debAlpha))
	for _, tc := range []struct {
		name, key string
		cached    bool
		path      string
		message   string
	}{
		{
			"local repository's cache", "deb-local", true, debPackages,
			"File not found.; Path: 'deb-local-cache:" + debPackages + "'",
		},
		{"virtual repository", "deb-virtual", false, debPackages, "Could not find resource"},
		{
			"remote index the source cannot name", "deb-remote", false, debPackages + ".lz4",
			"Not Found; Path: 'deb-remote:" + debPackages + ".lz4'",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			key := tc.key
			if tc.cached {
				key += "-cache"
			}
			req := itemkit.ItemRequest{Key: key, Path: tc.path}
			DebianAPI{w.kit}.serveDebianIndex(rec, w.request(key, tc.path, "admin"), w.db,
				w.debRepo(tc.key), tc.cached, req, kittest.Admin, kittest.AdminAccess())
			wantError(t, rec, http.StatusNotFound, tc.message)
		})
	}
}

// TestAccDebianLocalIndexFailsClosed: a local index is served only from a
// file whose stored content parses as the index its path names. A folder at
// the path is not found, as before #1599 (7.161.26 would redirect to the
// folder's listing, which the overlay does not make); content that cannot
// be read, or a Packages or Sources index that does not parse, is a server
// fault, so apt is never handed an index whose packages were not checked.
func TestAccDebianLocalIndexFailsClosed(t *testing.T) {
	index := packagesIndex("alpha 1.0 " + debAlpha)
	t.Run("parsed index", func(t *testing.T) {
		w := newOverlayWorld(t)
		w.debRepos(repo.Config{Key: "deb-local", Class: repo.Local})
		w.publish("deb-local", index)
		rec := w.get("deb-local", debPackages, "admin")
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), index) ||
			rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("answered %d %q as %q, want the stored index as text",
				rec.Code, rec.Body, rec.Header().Get("Content-Type"))
		}
	})
	brokenStore := func(c *overlayConfig) { c.Blobs = brokenBlobs{c.Blobs} }
	for _, tc := range []struct {
		name    string
		tune    []func(*overlayConfig)
		path    string
		seed    func(*overlayWorld)
		status  int
		message string
	}{
		{
			name: "folder at the index path", path: debPackages,
			seed:   func(w *overlayWorld) { w.folderAt("deb-local", debPackages) },
			status: http.StatusNotFound, message: "Could not find resource",
		},
		{
			name: "Packages that does not parse", path: debPackages,
			seed: func(w *overlayWorld) {
				w.put("deb-local", debPackages, false, []byte("not an index"))
			},
			status: http.StatusInternalServerError, message: "internal error",
		},
		{
			name: "Sources that does not parse", path: debSources,
			seed: func(w *overlayWorld) {
				w.put("deb-local", debSources, false, []byte("not an index"))
			},
			status: http.StatusInternalServerError, message: "internal error",
		},
		{
			name: "content unreadable", path: debPackages,
			tune:   []func(*overlayConfig){brokenStore},
			seed:   func(w *overlayWorld) { w.publish("deb-local", index) },
			status: http.StatusInternalServerError, message: "internal error",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOverlayWorld(t, tc.tune...)
			w.debRepos(repo.Config{Key: "deb-local", Class: repo.Local})
			tc.seed(w)
			wantError(t, w.get("deb-local", tc.path, "admin"), tc.status, tc.message)
		})
	}
}

// TestAccDebianRemoteIndex: a remote index comes from the source's stream
// or the item it cached, and is served only within the size bound and
// once the source has rechecked each listed package. A server with no
// remote sources, an index over the bound and a package check that cannot
// be made are server faults; a refused package is refused.
func TestAccDebianRemoteIndex(t *testing.T) {
	index := packagesIndex("alpha 1.0 " + debAlpha)
	checkFails := func(err error) func() func(context.Context) error {
		return func() func(context.Context) error { return failsOnCall(2, err) }
	}
	for _, tc := range []struct {
		name    string
		sources bool
		answer  func(*overlayWorld) (source.Result, error)
		status  int
		message string
	}{
		{
			name:   "no remote sources",
			status: http.StatusInternalServerError, message: "internal error",
		},
		{
			name: "cached index", sources: true,
			answer: func(w *overlayWorld) (source.Result, error) {
				it := w.put("deb-remote", debPackages, true, index)
				return source.Result{Item: &it}, nil
			},
			status: http.StatusOK,
		},
		{
			name: "index over the size bound", sources: true,
			answer: func(*overlayWorld) (source.Result, error) {
				return source.Result{Stream: &source.Stream{
					Body:           io.NopCloser(io.LimitReader(zeros{}, debianIndexLimit+1)),
					Status:         http.StatusOK,
					Representation: source.Representation{Size: debianIndexLimit + 1},
				}}, nil
			},
			status: http.StatusInternalServerError, message: "internal error",
		},
		{
			name: "listed package refused", sources: true,
			answer: func(*overlayWorld) (source.Result, error) {
				return streamed(index, checkFails(source.ErrDenied))()
			},
			status: http.StatusForbidden,
			message: debRefusal("deb-remote", "deb-remote-cache", debPackages,
				kittest.Admin.Name),
		},
		{
			name: "listed package cannot be checked", sources: true,
			answer: func(*overlayWorld) (source.Result, error) {
				return streamed(index, checkFails(source.ErrUnavailable))()
			},
			status: http.StatusInternalServerError, message: "internal error",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w *overlayWorld
			var tune []func(*overlayConfig)
			if tc.sources {
				tune = append(tune, withSources(func(
					context.Context, source.Request, source.Permit,
				) (source.Result, error) {
					return tc.answer(w)
				}))
			}
			w = newOverlayWorld(t, tune...)
			w.debRepos(repo.Config{Key: "deb-remote", Class: repo.Remote})
			rec := w.get("deb-remote", debPackages, "admin")
			if tc.status != http.StatusOK {
				wantError(t, rec, tc.status, tc.message)
				return
			}
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), index) {
				t.Errorf("answered %d %q, want the cached index", rec.Code, rec.Body)
			}
		})
	}
}
