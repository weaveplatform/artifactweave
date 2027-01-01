package conda_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	condafmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/conda"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

type condaUnreadableBlob struct {
	blob.Store
	sha string
}

func (b condaUnreadableBlob) Open(
	ctx context.Context,
	sha string,
) (io.ReadSeekCloser, blob.Info, error) {
	if sha == b.sha {
		return condaReadFailure{}, blob.Info{}, nil
	}
	return b.Store.Open(ctx, sha)
}

type condaReadFailure struct{}

func (condaReadFailure) Read([]byte) (int, error)       { return 0, io.ErrUnexpectedEOF }
func (condaReadFailure) Seek(int64, int) (int64, error) { return 0, nil }
func (condaReadFailure) Close() error                   { return nil }

func TestUnitCondaIndexReadFailureNeverServesMetadata(t *testing.T) {
	const raw = `{"info":{"subdir":"noarch"},"packages":{},"packages.conda":{},"removed":[],"repodata_version":1}`
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
	sources := &source.Service{Resolve: sourceIdentity, HTTP: sourceBackend(
		func(_ context.Context, q source.Request, _ source.Permit) (source.Result, error) {
			if q.Resource.Path != "noarch/repodata.json" {
				return source.Result{}, source.ErrInvalidRequest
			}
			return source.Result{Item: &artmodel.Item{
				RepoKey: q.Repo.Key, Path: "noarch", Name: "repodata.json", Cached: true,
				Size: int64(len(raw)), Actual: kernel.Checksums{SHA256: sha},
			}}, nil
		},
	)}
	w := newItemWorld(t, false, func(c *Config) {
		c.Blobs = condaUnreadableBlob{Store: c.Blobs, sha: sha}
		c.RemoteSources = sources
	})
	for _, c := range []repo.Config{
		{Key: "conda-unreadable-local", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-unreadable-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.db.Items().Put(t.Context(), artmodel.Item{
		RepoKey: "conda-unreadable-local", Path: "noarch", Name: "repodata.json",
		Size: int64(len(raw)), Actual: kernel.Checksums{SHA256: sha},
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"conda-unreadable-local", "conda-unreadable-remote"} {
		got := w.do(
			http.MethodGet,
			"/artifactory/api/conda/"+key+"/noarch/repodata.json",
			"admin",
			"",
		)
		if got.Code == http.StatusOK || bytes.Contains(got.Body.Bytes(), []byte(raw)) {
			t.Errorf(
				"%s served an unreadable channel index: status %d body %q",
				key,
				got.Code,
				got.Body.String(),
			)
		}
	}
}

func condaFixture(t *testing.T) []byte {
	t.Helper()
	return repopath.Read(
		t,
		"internal/artifacts/ecosystem/conda/testdata/artifactweave-conda-fixture-1.0.0-0.tar.bz2",
	)
}

// A virtual repository walks a cycle and a duplicate member once and
// answers from the members it reaches (decision 0008, R2), where main
// answered 400.
func TestUnitCondaChannelRejectsUnsafeRequestsAndWalksVirtualCycles(t *testing.T) {
	w := newItemWorld(t, false)
	excluded := "**/*.tar.bz2"
	for _, c := range []repo.Config{
		{Key: "conda-empty", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-empty-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-empty"}},
		{Key: "conda-excluded-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-empty"}, ExcludesPattern: &excluded},
		{Key: "conda-cycle-a", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-cycle-b"}},
		{Key: "conda-cycle-b", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-cycle-a"}},
		{Key: "conda-excluded", Class: repo.Local, PackageType: repo.Conda, ExcludesPattern: &excluded},
		{Key: "conda-duplicate", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-empty", "conda-empty"}},
		{Key: "conda-cycle", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"conda-cycle"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	base := "/artifactory/api/conda/conda-empty/noarch/"
	for _, tc := range []struct {
		path     string
		expected int
	}{
		{base + "notices.json", http.StatusOK},
		{base + "repodata.json.bz2", http.StatusNotFound},
		{base + "unrelated.json", http.StatusNotFound},
		{base + "repodata.json?unsafe=1", http.StatusBadRequest},
		{base + "missing-1.0-0.tar.bz2", http.StatusNotFound},
		{"/artifactory/api/conda/conda-empty-virtual/noarch/missing-1.0-0.tar.bz2", http.StatusNotFound},
		{"/artifactory/api/conda/conda-excluded-virtual/noarch/missing-1.0-0.tar.bz2", http.StatusNotFound},
		{"/artifactory/api/conda/conda-cycle-a/noarch/repodata.json", http.StatusOK},
		{base + "repodata.json", http.StatusOK},
		{"/artifactory/api/conda/conda-excluded/noarch/missing-1.0-0.tar.bz2", http.StatusNotFound},
		{"/artifactory/api/conda/conda-duplicate/noarch/repodata.json", http.StatusOK},
		{"/artifactory/api/conda/conda-cycle/noarch/repodata.json", http.StatusOK},
		{"/artifactory/api/conda/conda-duplicate/noarch/missing-1.0-0.tar.bz2", http.StatusNotFound},
		{"/artifactory/api/conda/conda-cycle/noarch/missing-1.0-0.tar.bz2", http.StatusNotFound},
	} {
		wantStatus(t, w.do(http.MethodGet, tc.path, "admin", ""), tc.expected)
	}
	wantStatus(t, w.do(http.MethodGet, base+"repodata.json", "user", ""), http.StatusForbidden)
	// A caller who may read the member alone reads the virtual repository's
	// index: no permission target can name a virtual repository (decision
	// 0006), so its members decide (decision 0008, R3).
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "conda-member-only",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}},
			Targets: map[string]accesstest.Target{"conda-empty": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	indexOnly := w.do(
		http.MethodGet,
		"/artifactory/api/conda/conda-empty-virtual/noarch/repodata.json",
		"user",
		"",
	)
	wantStatus(t, indexOnly, http.StatusOK)
	wantStatus(t, w.do(
		http.MethodGet,
		"/artifactory/api/conda/conda-empty-virtual/noarch/missing-1.0-0.tar.bz2",
		"user", "",
	), http.StatusNotFound)
	if got := w.do(
		http.MethodHead,
		base+"repodata.json.zst",
		"admin",
		"",
	); got.Code != http.StatusOK ||
		got.Body.Len() != 0 {
		t.Fatalf("HEAD returned %d with %d body bytes", got.Code, got.Body.Len())
	}
}

func TestUnitCondaRemoteModernPackageIsFilteredByCurrentSourceAuthority(t *testing.T) {
	const name = "ca-certificates-2026.7.22-hbd8a1cb_0.conda"
	body := repopath.Read(t, "internal/artifacts/ecosystem/conda/testdata/"+name)
	id, _ := condafmt.ParsePackagePath("noarch/" + name)
	rec, err := condafmt.ReadPackage(t.Context(), bytes.NewReader(body), int64(len(body)), id)
	if err != nil {
		t.Fatal(err)
	}
	rec.Size, rec.SHA256 = int64(len(body)), fmt.Sprintf("%x", sha256.Sum256(body))
	index := condafmt.EmptyRepodata("noarch")
	index.PackagesConda[name] = rec
	encoded, err := condafmt.EncodeRepodata(index, "", "noarch")
	if err != nil {
		t.Fatal(err)
	}
	authority := "available"
	sources := &source.Service{Resolve: sourceIdentity, HTTP: sourceBackend(
		func(ctx context.Context, q source.Request, _ source.Permit) (source.Result, error) {
			var data []byte
			switch q.Resource.Path {
			case "noarch/repodata.json":
				data = encoded["repodata.json"]
			case "noarch/" + name:
				if q.Resource.Checksums.SHA256 != rec.SHA256 || q.Resource.Validate == nil {
					t.Error("modern archive was not bound to metadata and parser")
				}
				if err := q.Resource.Validate(
					ctx,
					bytes.NewReader(body),
					int64(len(body)),
				); err != nil {
					t.Errorf("genuine modern archive rejected: %v", err)
				}
				data = body
			default:
				t.Errorf("unexpected modern source path %s", q.Resource.Path)
				return source.Result{}, source.ErrInvalidRequest
			}
			return source.Result{Stream: &source.Stream{
				Body: io.NopCloser(bytes.NewReader(data)), Status: http.StatusOK,
				Representation: source.Representation{Size: int64(len(data))},
			}}, nil
		},
	)}
	sources.Revalidate = func(_ context.Context, q source.Request, _ source.Permit) error {
		if q.Resource.Path == "noarch/"+name {
			switch authority {
			case "denied":
				return source.ErrDenied
			case "unavailable":
				return source.ErrUnavailable
			}
		}
		return nil
	}
	w := newItemWorld(t, false, func(c *Config) { c.RemoteSources = sources })
	c := *repo.Defaults(&repo.Config{Key: "conda-modern-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"})
	if err := w.db.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	base := "/artifactory/api/conda/" + c.Key + "/noarch/"
	wantStatus(t, w.do(http.MethodGet, base+name, "admin", ""), http.StatusOK)
	authority = "denied"
	response := w.do(http.MethodGet, base+"repodata.json", "admin", "")
	wantStatus(t, response, http.StatusOK)
	metadataPath, _ := condafmt.ParseMetadataPath("noarch/repodata.json")
	filtered, err := condafmt.DecodeRepodata(response.Body.Bytes(), metadataPath)
	if err != nil || len(filtered.PackagesConda) != 0 {
		t.Fatalf("revoked modern package remained in index: %+v %v", filtered, err)
	}
	if got := w.do(http.MethodGet, base+name, "admin", ""); got.Code == http.StatusOK {
		t.Fatal("revoked modern archive served")
	}
	authority = "unavailable"
	if got := w.do(http.MethodGet, base+"repodata.json", "admin", ""); got.Code == http.StatusOK {
		t.Fatal("channel index was served after modern package source revalidation failed")
	}
}

func TestUnitCondaLocalIndexRejectsCorruptionAndIncompatibleMember(t *testing.T) {
	w := newItemWorld(t, false)
	for _, c := range []repo.Config{
		{Key: "conda-broken", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-missing-blob", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-folder-index", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-wrong-member", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"other-local"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	bad := `{"info":{"subdir":"noarch"},"packages":{"../evil-1-0.tar.bz2":{}}}`
	wantStatus(
		t,
		w.do(http.MethodPut, "/artifactory/other-local/bad-conda-index", "admin", bad),
		http.StatusCreated,
	)
	_, err := w.db.Items().Put(t.Context(), artmodel.Item{
		RepoKey: "conda-broken", Path: "noarch", Name: "repodata.json", Size: int64(len(bad)),
		Actual: kernel.Checksums{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(bad)))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.do(
		http.MethodGet,
		"/artifactory/api/conda/conda-broken/noarch/repodata.json",
		"admin",
		"",
	); got.Code == http.StatusOK {
		t.Fatal("corrupt stored channel metadata was served")
	}
	if _, err := w.db.Items().Put(t.Context(), artmodel.Item{
		RepoKey: "conda-missing-blob", Name: "noarch/repodata.json", Size: 1,
		Actual: kernel.Checksums{SHA256: fmt.Sprintf("%064x", 0)},
	}); err != nil {
		t.Fatal(err)
	}
	if got := w.do(
		http.MethodGet,
		"/artifactory/api/conda/conda-missing-blob/noarch/repodata.json",
		"admin",
		"",
	); got.Code == http.StatusOK {
		t.Fatal("missing index blob was silently replaced with an empty channel")
	}
	if _, err := w.db.Items().
		Put(t.Context(), artmodel.Item{RepoKey: "conda-folder-index", Name: "noarch/repodata.json", Folder: true}); err != nil {
		t.Fatal(err)
	}
	wantStatus(
		t,
		w.do(
			http.MethodGet,
			"/artifactory/api/conda/conda-folder-index/noarch/repodata.json",
			"admin",
			"",
		),
		http.StatusNotFound,
	)
	// A member of another type is passed over (decision 0008, R11).
	wantStatus(t, w.do(http.MethodGet,
		"/artifactory/api/conda/conda-wrong-member/noarch/repodata.json", "admin", ""),
		http.StatusOK)
}

func TestUnitCondaRemoteIndexAndArchiveTrustBoundary(t *testing.T) {
	const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	body := condaFixture(t)
	id, _ := condafmt.ParsePackagePath("noarch/" + name)
	rec, err := condafmt.ReadPackage(t.Context(), bytes.NewReader(body), int64(len(body)), id)
	if err != nil {
		t.Fatal(err)
	}
	rec.SHA256, rec.Size = fmt.Sprintf("%x", sha256.Sum256(body)), int64(len(body))
	index := condafmt.EmptyRepodata("noarch")
	index.Packages[name] = rec
	encoded, err := condafmt.EncodeRepodata(index, "", "noarch")
	if err != nil {
		t.Fatal(err)
	}
	mode := "good"
	cachedSHA := ""
	metadataReads, packageReads := 0, 0
	sources := &source.Service{Resolve: sourceIdentity, HTTP: sourceBackend(
		func(ctx context.Context, q source.Request, _ source.Permit) (source.Result, error) {
			switch q.Resource.Path {
			case "noarch/repodata.json":
				metadataReads++
				if mode == "outage" {
					return source.Result{}, source.ErrUnavailable
				}
				if mode == "empty-result" {
					return source.Result{}, nil
				}
				if mode == "cached-index" || mode == "missing-cached-index" {
					sha := cachedSHA
					if mode == "missing-cached-index" {
						sha = fmt.Sprintf("%064x", 0)
					}
					return source.Result{Item: &artmodel.Item{
						RepoKey: "conda-remote",
						Path:    "noarch",
						Name:    "repodata.json",
						Cached:  true,
						Actual:  kernel.Checksums{SHA256: sha},
					}}, nil
				}
				if mode == "broken-stream" {
					return source.Result{
						Stream: &source.Stream{
							Body:   io.NopCloser(opkgReadError{}),
							Status: http.StatusOK,
						},
					}, nil
				}
				payload := encoded["repodata.json"]
				if mode == "bad-index" {
					payload = []byte(`{"packages":{"../evil-1-0.tar.bz2":{}}}`)
				}
				if q.Resource.ValidateMetadata == nil {
					t.Error("upstream metadata validator missing")
				} else {
					for _, size := range []int64{0, int64(len(payload)) + 1} {
						if err := q.Resource.ValidateMetadata(
							ctx,
							bytes.NewReader(payload),
							size,
							source.MetadataResponse{},
						); err == nil {
							t.Errorf("upstream index with declared size %d was trusted", size)
						}
					}
					if err := q.Resource.ValidateMetadata(
						ctx,
						bytes.NewReader(payload),
						int64(len(payload)),
						source.MetadataResponse{},
					); (err == nil) == (mode == "bad-index") {
						t.Errorf("upstream index validation: mode=%s error=%v", mode, err)
					}
				}
				result := source.Result{
					Stream: &source.Stream{
						Body:           io.NopCloser(bytes.NewReader(payload)),
						Status:         http.StatusOK,
						Representation: source.Representation{Size: int64(len(payload))},
					},
				}
				if mode == "revoked-index" {
					result.Revalidate = func(context.Context) error { return source.ErrDenied }
				}
				if mode == "late-revoked-index" {
					checks := 0
					result.Revalidate = func(context.Context) error {
						checks++
						if checks > 1 {
							return source.ErrDenied
						}
						return nil
					}
				}
				return result, nil
			case "noarch/" + name:
				packageReads++
				if q.Resource.Checksums.SHA256 != rec.SHA256 || q.Resource.Validate == nil {
					t.Errorf(
						"remote package not bound to index digest and archive validator: %+v",
						q.Resource,
					)
				}
				if mode == "bad-package" {
					if err := q.Resource.Validate(
						ctx,
						bytes.NewReader([]byte("bad")),
						3,
					); err == nil {
						t.Error("invalid package passed source validator")
					}
					return source.Result{}, source.ErrInvalidResult
				}
				if err := q.Resource.Validate(
					ctx,
					bytes.NewReader(body),
					int64(len(body))+1,
				); err == nil {
					t.Error("package whose size differs from signed index was accepted")
				}
				if err := q.Resource.Validate(
					ctx,
					bytes.NewReader(body),
					int64(len(body)),
				); err != nil {
					t.Errorf("valid package failed source validator: %v", err)
				}
				return source.Result{
					Stream: &source.Stream{
						Body:           io.NopCloser(bytes.NewReader(body)),
						Status:         http.StatusOK,
						Representation: source.Representation{Size: int64(len(body))},
					},
				}, nil
			default:
				t.Errorf("unexpected Conda source path %q", q.Resource.Path)
				return source.Result{}, source.ErrInvalidRequest
			}
		},
	)}
	sources.Revalidate = func(_ context.Context, q source.Request, _ source.Permit) error {
		if q.Resource.Path == "noarch/"+name {
			switch mode {
			case "denied-package":
				return source.ErrDenied
			case "failed-check":
				return source.ErrUnavailable
			}
		}
		return nil
	}
	w := newItemWorld(t, false, func(c *Config) { c.RemoteSources = sources })
	cachedSHA = fmt.Sprintf("%x", sha256.Sum256(encoded["repodata.json"]))
	wantStatus(
		t,
		w.do(
			http.MethodPut,
			"/artifactory/other-local/conda-cached-index",
			"admin",
			string(encoded["repodata.json"]),
		),
		http.StatusCreated,
	)
	remote := *repo.Defaults(&repo.Config{Key: "conda-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"})
	if err := w.db.Repos().Create(t.Context(), remote); err != nil {
		t.Fatal(err)
	}
	copy := *repo.Defaults(&repo.Config{Key: "conda-remote-copy", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"})
	if err := w.db.Repos().Create(t.Context(), copy); err != nil {
		t.Fatal(err)
	}
	// The virtual repository keeps no remote part, so each read below asks
	// the members' sources afresh.
	virtual := *repo.Defaults(&repo.Config{Key: "conda-remote-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"missing", remote.Key, copy.Key}})
	virtual.VirtualRetrievalCachePeriodSecs = new(-1)
	if err := w.db.Repos().Create(t.Context(), virtual); err != nil {
		t.Fatal(err)
	}
	base := "/artifactory/api/conda/conda-remote/noarch/"
	wantStatus(t, w.do(http.MethodGet, base+"repodata.json", "admin", ""), http.StatusOK)
	got := w.do(http.MethodGet, base+name, "admin", "")
	wantStatus(t, got, http.StatusOK)
	if !bytes.Equal(got.Body.Bytes(), body) || metadataReads < 2 || packageReads != 1 {
		t.Fatalf(
			"remote metadata/package mismatch: index=%d package=%d",
			metadataReads,
			packageReads,
		)
	}
	virtualBase := "/artifactory/api/conda/" + virtual.Key + "/noarch/"
	virtualIndex := w.do(http.MethodGet, virtualBase+"repodata.json", "admin", "")
	wantStatus(t, virtualIndex, http.StatusOK)
	virtualPath, _ := condafmt.ParseMetadataPath("noarch/repodata.json")
	combined, err := condafmt.DecodeRepodata(virtualIndex.Body.Bytes(), virtualPath)
	if err != nil || len(combined.Packages) != 1 {
		t.Fatalf("duplicate upstream package was not combined once: %+v %v", combined, err)
	}
	wantStatus(t, w.do(http.MethodGet, virtualBase+name, "admin", ""), http.StatusOK)
	mode = "outage"
	if got := w.do(http.MethodGet, base+"repodata.json", "admin", ""); got.Code == http.StatusOK {
		t.Fatal("upstream outage served as healthy index")
	}
	mode = "bad-index"
	if got := w.do(http.MethodGet, base+"repodata.json", "admin", ""); got.Code == http.StatusOK {
		t.Fatal("malicious upstream index served")
	}
	mode = "bad-package"
	if got := w.do(http.MethodGet, base+name, "admin", ""); got.Code == http.StatusOK {
		t.Fatal("corrupt upstream package served")
	}
	mode = "cached-index"
	wantStatus(t, w.do(http.MethodGet, base+"repodata.json", "admin", ""), http.StatusOK)
	mode = "missing-cached-index"
	if got := w.do(http.MethodGet, base+"repodata.json", "admin", ""); got.Code == http.StatusOK {
		t.Fatal("cached index with missing blob served")
	}
	mode = "denied-package"
	filtered := w.do(http.MethodGet, base+"repodata.json", "admin", "")
	wantStatus(t, filtered, http.StatusOK)
	metadataPath, _ := condafmt.ParseMetadataPath("noarch/repodata.json")
	filteredIndex, err := condafmt.DecodeRepodata(filtered.Body.Bytes(), metadataPath)
	if err != nil || len(filteredIndex.Packages) != 0 {
		t.Fatalf("revoked source package leaked through index: %+v %v", filteredIndex, err)
	}
	if got := w.do(http.MethodGet, base+name, "admin", ""); got.Code == http.StatusOK {
		t.Fatal("revoked source package served")
	}
	for _, modeUnderTest := range []string{"failed-check", "revoked-index", "empty-result", "broken-stream"} {
		mode = modeUnderTest
		if got := w.do(
			http.MethodGet,
			base+"repodata.json",
			"admin",
			"",
		); got.Code == http.StatusOK {
			t.Errorf("%s served a trusted index", modeUnderTest)
		}
	}
	mode = "revoked-index"
	if got := w.do(http.MethodGet, base+name, "admin", ""); got.Code == http.StatusOK {
		t.Fatal("package served after metadata source authority was revoked")
	}
	// A member whose source authority is withdrawn is refused, so the
	// virtual repository passes over it (decision 0008, R3) and lists none
	// of its packages.
	revoked := w.do(http.MethodGet, virtualBase+"repodata.json", "admin", "")
	wantStatus(t, revoked, http.StatusOK)
	if index, err := condafmt.DecodeRepodata(revoked.Body.Bytes(), virtualPath); err != nil ||
		len(index.Packages) != 0 {
		t.Fatalf("virtual channel listed a package after source authority was revoked: %+v %v", index, err)
	}
	if got := w.do(http.MethodGet, virtualBase+name, "admin", ""); got.Code == http.StatusOK {
		t.Fatal("virtual package served after source authority was revoked")
	}
	mode = "late-revoked-index"
	if got := w.do(http.MethodGet, virtualBase+"repodata.json", "admin", ""); got.Code == http.StatusOK {
		if index, err := condafmt.DecodeRepodata(got.Body.Bytes(), virtualPath); err != nil ||
			len(index.Packages) != 0 {
			t.Fatalf("virtual index leaked after source authority changed during delivery: %+v %v", index, err)
		}
	}
}

func TestUnitCondaLocalAndVirtualNativeChannel(t *testing.T) {
	var q *work.Queue
	w := newItemWorld(t, false, func(cfg *Config) {
		var err error
		q, err = work.New(cfg.Store, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		svc := &item.Service{Store: cfg.Store, Blobs: cfg.Blobs, Work: q, Formats: ecosystem.For}
		if err := svc.RegisterWork(q); err != nil {
			t.Fatal(err)
		}
		cfg.Work = q
	})
	for _, c := range []repo.Config{
		{Key: "conda-local", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-fed", Class: repo.Federated, PackageType: repo.Conda},
		{Key: "conda-folder-member", Class: repo.Local, PackageType: repo.Conda},
		{
			Key: "conda-fallback-virtual", Class: repo.Virtual, PackageType: repo.Conda,
			Repositories: []string{"conda-folder-member", "conda-local"},
		},
		{
			Key: "conda-virtual", Class: repo.Virtual, PackageType: repo.Conda,
			Repositories: []string{"conda-local", "conda-fed"},
		},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const filename = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	body := condaFixture(t)
	put := w.do(http.MethodPut, "/artifactory/conda-local/noarch/"+filename,
		"admin", string(body))
	wantStatus(t, put, http.StatusCreated)
	wantStatus(t, w.do(http.MethodPost,
		"/artifactory/api/conda/conda-local/reindex?async=true", "admin", ""), http.StatusOK)
	if err := q.EnsureFresh(t.Context(), condafmt.KindIndex, "conda-local"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Items().Put(t.Context(), artmodel.Item{
		RepoKey: "conda-folder-member", Name: "noarch/repodata.json", Folder: true,
	}); err != nil {
		t.Fatal(err)
	}
	fallbackBase := "/artifactory/api/conda/conda-fallback-virtual/noarch/"
	fallback := w.do(http.MethodGet, fallbackBase+"repodata.json", "admin", "")
	wantStatus(t, fallback, http.StatusOK)
	fallbackPath, _ := condafmt.ParseMetadataPath("noarch/repodata.json")
	fallbackIndex, err := condafmt.DecodeRepodata(fallback.Body.Bytes(), fallbackPath)
	if err != nil || fallbackIndex.Packages[filename].Name != "artifactweave-conda-fixture" {
		t.Fatalf("healthy member was lost after an invalid first index: %+v %v", fallbackIndex, err)
	}
	fallbackArchive := w.do(http.MethodGet, fallbackBase+filename, "admin", "")
	wantStatus(t, fallbackArchive, http.StatusOK)
	if !bytes.Equal(fallbackArchive.Body.Bytes(), body) {
		t.Fatal("virtual fallback changed package bytes")
	}
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "conda-index-only",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}},
			Targets: map[string]accesstest.Target{
				"conda-local":   {Include: []string{"**"}, Exclude: []string{"**/*.tar.bz2"}},
				"conda-virtual": {Include: []string{"**"}, Exclude: []string{"**/*.tar.bz2"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	hidden := w.do(http.MethodGet,
		"/artifactory/api/conda/conda-virtual/noarch/repodata.json", "user", "")
	wantStatus(t, hidden, http.StatusOK)
	id, _ := condafmt.ParseMetadataPath("noarch/repodata.json")
	hiddenIndex, err := condafmt.DecodeRepodata(hidden.Body.Bytes(), id)
	if err != nil || len(hiddenIndex.Packages) != 0 {
		t.Fatalf("unreadable package leaked through virtual index: %+v %v", hiddenIndex, err)
	}
	// The member decides Read on the package, so a caller who may not read
	// it there gets Conda's not-found (decision 0008, R3).
	wantStatus(t, w.do(http.MethodGet,
		"/artifactory/api/conda/conda-virtual/noarch/"+filename, "user", ""),
		http.StatusNotFound)
	const modernName = "ca-certificates-2026.7.22-hbd8a1cb_0.conda"
	modern := repopath.Read(t, "internal/artifacts/ecosystem/conda/testdata/"+modernName)
	wantStatus(t, w.do(http.MethodPut, "/artifactory/conda-fed/noarch/"+modernName,
		"admin", string(modern)), http.StatusCreated)
	if err := q.EnsureFresh(t.Context(), condafmt.KindIndex, "conda-fed"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"conda-local", "conda-virtual"} {
		for _, metadata := range []string{"repodata.json", "repodata.json.zst", "current_repodata.json"} {
			rec := w.do(http.MethodGet, "/artifactory/api/conda/"+key+"/noarch/"+metadata,
				"reader", "")
			wantStatus(t, rec, http.StatusOK)
			id, _ := condafmt.ParseMetadataPath("noarch/" + metadata)
			index, err := condafmt.DecodeRepodata(rec.Body.Bytes(), id)
			if err != nil || index.Packages[filename].Name != "artifactweave-conda-fixture" {
				t.Fatalf("%s %s: %+v, %v", key, metadata, index, err)
			}
			if key == "conda-virtual" && index.PackagesConda[modernName].Name != "ca-certificates" {
				t.Fatalf("virtual channel omitted modern package from %s: %+v", metadata, index)
			}
		}
		rec := w.do(http.MethodGet, "/artifactory/api/conda/"+key+"/noarch/"+filename,
			"reader", "")
		wantStatus(t, rec, http.StatusOK)
		if !bytes.Equal(rec.Body.Bytes(), body) {
			t.Fatalf("%s package bytes changed", key)
		}
	}
	modernDownload := w.do(http.MethodGet,
		"/artifactory/api/conda/conda-virtual/noarch/"+modernName, "reader", "")
	wantStatus(t, modernDownload, http.StatusOK)
	if !bytes.Equal(modernDownload.Body.Bytes(), modern) {
		t.Fatal("virtual modern package bytes changed")
	}
	missing := w.do(http.MethodGet, "/artifactory/api/conda/conda-local/linux-64/repodata.json",
		"reader", "")
	wantStatus(t, missing, http.StatusOK)
	var empty condafmt.Repodata
	if err := json.Unmarshal(missing.Body.Bytes(), &empty); err != nil ||
		len(empty.Packages) != 0 || empty.Info.Subdir != "linux-64" {
		t.Fatalf("empty platform index: %+v %v", empty, err)
	}
	deleteRec := w.do(http.MethodDelete, "/artifactory/conda-local/noarch/"+filename,
		"admin", "")
	wantStatus(t, deleteRec, http.StatusNoContent)
	after := w.do(http.MethodGet,
		"/artifactory/api/conda/conda-local/noarch/repodata.json", "reader", "")
	wantStatus(t, after, http.StatusOK)
	id, _ = condafmt.ParseMetadataPath("noarch/repodata.json")
	index, err := condafmt.DecodeRepodata(after.Body.Bytes(), id)
	if err != nil || len(index.Packages) != 0 {
		t.Fatalf("deleted package remains indexed: %+v %v", index, err)
	}
}

func newCondaShardWorld(t *testing.T, enabled bool, sources *source.Service) *itemWorld {
	t.Helper()
	return newItemWorld(t, false, func(cfg *Config) {
		cfg.FormatSettings.Conda.ShardsEnabled = enabled
		cfg.RemoteSources = sources
		q, err := work.New(cfg.Store, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		svc := &item.Service{
			Store:   cfg.Store,
			Blobs:   cfg.Blobs,
			Work:    q,
			Formats: cfg.FormatSettings.For,
		}
		if err := svc.RegisterWork(q); err != nil {
			t.Fatal(err)
		}
		cfg.Work = q
	})
}

func TestAccCondaShardsLocalFederatedVirtualLifecycleAndPermissions(t *testing.T) {
	sources := &source.Service{
		Resolve: sourceIdentity,
		HTTP: sourceBackend(
			func(context.Context, source.Request, source.Permit) (source.Result, error) {
				return source.Result{}, kernel.ErrNotFound
			},
		),
	}
	w := newCondaShardWorld(t, true, sources)
	for _, c := range []repo.Config{{Key: "shard-local", Class: repo.Local, PackageType: repo.Conda}, {Key: "shard-fed", Class: repo.Federated, PackageType: repo.Conda}, {Key: "shard-missing-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"}, {Key: "shard-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"shard-local", "shard-fed"}}, {Key: "shard-missing-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"shard-missing-remote", "shard-local", "shard-fed"}}} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	body := condaFixture(t)
	for _, key := range []string{"shard-local", "shard-fed"} {
		wantStatus(t, w.do("PUT", "/artifactory/"+key+"/noarch/"+name, "admin", string(body)), 201)
	}
	id, _ := condafmt.ParseMetadataPath("noarch/" + condafmt.ShardIndexFilename)
	var filename string
	for _, key := range []string{"shard-local", "shard-fed", "shard-virtual"} {
		base := "/artifactory/api/conda/" + key + "/noarch/"
		got := w.do("GET", base+condafmt.ShardIndexFilename, "admin", "")
		wantStatus(t, got, 200)
		index, err := condafmt.DecodeShardIndex(got.Body.Bytes())
		if err != nil || len(index.Shards) != 1 {
			t.Fatalf("%+v %v", index, err)
		}
		hash := fmt.Sprintf("%x", index.Shards["artifactweave-conda-fixture"])
		filename = hash + ".msgpack.zst"
		got = w.do("GET", base+filename, "admin", "")
		wantStatus(t, got, 200)
		records, err := condafmt.DecodeShard(
			got.Body.Bytes(),
			id,
			"artifactweave-conda-fixture",
			hash,
		)
		if err != nil || records.Packages[name].Name == "" {
			t.Fatalf("%+v %v", records, err)
		}
		if got.Header().Get("Cache-Control") != "private, max-age=0, must-revalidate, immutable" {
			t.Fatal(got.Header())
		}
		wantStatus(t, w.do("HEAD", base+filename, "admin", ""), 200)
		wantStatus(t, w.do("GET", base+strings.Repeat("0", 64)+".msgpack.zst", "admin", ""), 404)
		wantStatus(
			t,
			w.do("PUT", "/artifactory/"+key+"/noarch/"+filename, "admin", "forged"),
			map[bool]int{true: 409, false: 405}[key != "shard-virtual"],
		)
	}
	// JFrog's Conda page: "If any member in a virtual repository returns 404
	// for a shard index, the virtual repository also returns 404 for that
	// shard index and falls back to repodata.json".
	missingBase := "/artifactory/api/conda/shard-missing-virtual/noarch/"
	wantStatus(t, w.do("GET", missingBase+condafmt.ShardIndexFilename, "admin", ""), 404)
	wantStatus(t, w.do("GET", missingBase+"repodata.json", "admin", ""), 200)
	wantStatus(t, w.do("GET", missingBase+filename, "admin", ""), 200)
	// The member decides Read on each record (decision 0008, R3).
	if err := w.db.Permissions().
		Create(t.Context(), accesstest.Permission{Name: "shard-view", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}}, Targets: map[string]accesstest.Target{"shard-local": {Include: []string{"**"}, Exclude: []string{"**/*.tar.bz2"}}}}}}); err != nil {
		t.Fatal(err)
	}
	hidden := w.do(
		"GET",
		"/artifactory/api/conda/shard-virtual/noarch/"+condafmt.ShardIndexFilename,
		"user",
		"",
	)
	wantStatus(t, hidden, 200)
	index, err := condafmt.DecodeShardIndex(hidden.Body.Bytes())
	if err != nil || len(index.Shards) != 0 {
		t.Fatalf("permission leak: %+v %v", index, err)
	}
	wantStatus(
		t,
		w.do("GET", "/artifactory/api/conda/shard-virtual/noarch/"+filename, "user", ""),
		404,
	)
	wantStatus(t, w.do("DELETE", "/artifactory/shard-local/noarch/"+name, "admin", ""), 204)
	deleted := w.do(
		"GET",
		"/artifactory/api/conda/shard-local/noarch/"+condafmt.ShardIndexFilename,
		"admin",
		"",
	)
	wantStatus(t, deleted, 200)
	index, err = condafmt.DecodeShardIndex(deleted.Body.Bytes())
	if err != nil || len(index.Shards) != 0 {
		t.Fatalf("deleted package advertised: %+v %v", index, err)
	}
	wantStatus(
		t,
		w.do("GET", "/artifactory/api/conda/shard-local/noarch/"+filename, "admin", ""),
		404,
	)
	wantStatus(
		t,
		w.do(
			"POST",
			"/artifactory/api/trash/restore/shard-local/noarch/"+name+"?to=shard-local",
			"admin",
			"{}",
		),
		202,
	)
	wantStatus(t, w.do("POST", "/artifactory/api/conda/shard-local/reindex", "admin", ""), 200)
	wantStatus(
		t,
		w.do("GET", "/artifactory/api/conda/shard-local/noarch/"+filename, "admin", ""),
		200,
	)
	// The worker persists shards through the same transaction as classic indexes.
	if _, err := w.db.Items().
		Get(t.Context(), "shard-local", false, "noarch/"+filename); err != nil {
		t.Fatal(err)
	}
}

func TestAccCondaShardEndpointsAreOptIn(t *testing.T) {
	w := newCondaShardWorld(t, false, nil)
	c := *repo.Defaults(&repo.Config{Key: "shards-off", Class: repo.Local, PackageType: repo.Conda})
	if err := w.db.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{condafmt.ShardIndexFilename, strings.Repeat("a", 64) + ".msgpack.zst"} {
		wantStatus(
			t,
			w.do("GET", "/artifactory/api/conda/shards-off/noarch/"+name, "admin", ""),
			404,
		)
	}
	wantStatus(
		t,
		w.do("GET", "/artifactory/api/conda/shards-off/noarch/repodata.json", "admin", ""),
		200,
	)
}

func TestAccCondaShardsGenericPathsCannotDiscloseUnfilteredMetadata(t *testing.T) {
	upstreamReads := 0
	sources := &source.Service{Resolve: sourceIdentity, HTTP: sourceBackend(
		func(context.Context, source.Request, source.Permit) (source.Result, error) {
			upstreamReads++
			return source.Result{}, kernel.ErrNotFound
		},
	)}
	w := newCondaShardWorld(t, true, sources)
	targets := map[string]accesstest.Target{}
	for _, c := range []repo.Config{
		{Key: "raw-shard-local", Class: repo.Local, PackageType: repo.Conda},
		{Key: "raw-shard-fed", Class: repo.Federated, PackageType: repo.Conda},
		{Key: "raw-shard-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"},
		{Key: "raw-shard-virtual", Class: repo.Virtual, PackageType: repo.Conda, Repositories: []string{"raw-shard-local"}},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
		targets[c.Key] = accesstest.Target{
			Include: []string{"**"},
			Exclude: []string{"**/*.tar.bz2"},
		}
	}
	if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "raw-shards-metadata-only", Resources: map[api.ResourceType]accesstest.Resource{
			api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}},
				Targets: targets,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	body := condaFixture(t)
	for _, key := range []string{"raw-shard-local", "raw-shard-fed"} {
		wantStatus(t, w.do("PUT", "/artifactory/"+key+"/noarch/"+name, "admin", string(body)), 201)
	}
	base := "/artifactory/api/conda/raw-shard-local/noarch/"
	admin := w.do("GET", base+condafmt.ShardIndexFilename, "admin", "")
	wantStatus(t, admin, 200)
	index, err := condafmt.DecodeShardIndex(admin.Body.Bytes())
	if err != nil || len(index.Shards) != 1 {
		t.Fatalf("admin shard index: %+v %v", index, err)
	}
	filename := fmt.Sprintf("%x.msgpack.zst", index.Shards["artifactweave-conda-fixture"])
	for _, key := range []string{"raw-shard-local", "raw-shard-fed", "raw-shard-virtual", "raw-shard-remote", "raw-shard-remote-cache"} {
		for _, metadata := range []string{condafmt.ShardIndexFilename, filename} {
			for _, suffix := range []string{"", ".sha256", "!/metadata"} {
				for _, method := range []string{"GET", "HEAD"} {
					got := w.do(method, "/artifactory/"+key+"/noarch/"+metadata+suffix, "user", "")
					wantStatus(t, got, 404)
				}
			}
		}
		if key == "raw-shard-remote" || key == "raw-shard-remote-cache" {
			continue
		}
		filtered := w.do(
			"GET",
			"/artifactory/api/conda/"+key+"/noarch/"+condafmt.ShardIndexFilename,
			"user",
			"",
		)
		wantStatus(t, filtered, 200)
		index, err := condafmt.DecodeShardIndex(filtered.Body.Bytes())
		if err != nil || len(index.Shards) != 0 {
			t.Fatalf("native permission leak: %+v %v", index, err)
		}
	}
	if upstreamReads != 0 {
		t.Fatalf("generic raw requests fetched %d upstream documents", upstreamReads)
	}
	if err := w.db.Settings().Put(t.Context(), settings.SettingFolderDownload,
		artmodel.FolderDownloadSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"raw-shard-local", "raw-shard-fed"} {
		for _, user := range []string{"admin", "user"} {
			got := w.do(
				"GET",
				"/artifactory/api/archive/download/"+key+"/noarch?archiveType=zip&includeChecksumFiles=true",
				user,
				"",
			)
			wantStatus(t, got, 200)
			archive, err := zip.NewReader(bytes.NewReader(got.Body.Bytes()), int64(got.Body.Len()))
			if err != nil || len(archive.File) == 0 {
				t.Fatalf("folder archive: %v", err)
			}
			for _, file := range archive.File {
				if strings.HasPrefix(file.Name, condafmt.ShardIndexFilename) ||
					strings.HasPrefix(file.Name, filename) ||
					user == "user" && strings.HasPrefix(file.Name, name) {
					t.Fatalf("folder archive disclosed %s to %s", file.Name, user)
				}
			}
		}
	}
	wantStatus(t, w.do("GET", base+filename, "admin", ""), 200)
	wantStatus(t, w.do("GET", "/artifactory/raw-shard-local/noarch/"+name, "admin", ""), 200)
	// The filename has no special meaning in a generic repository.
	other := "/artifactory/other-local/noarch/" + condafmt.ShardIndexFilename
	wantStatus(t, w.do("PUT", other, "admin", "opaque"), 201)
	wantStatus(t, w.do("GET", other, "admin", ""), 200)
}

func TestAccCondaShardsCannotEscapeThroughTransfersOrChecksumReuse(t *testing.T) {
	for _, operation := range []string{"copy", "move"} {
		t.Run(operation, func(t *testing.T) {
			w := newCondaShardWorld(t, true, nil)
			c := *repo.Defaults(&repo.Config{Key: "shard-source", Class: repo.Local, PackageType: repo.Conda})
			if err := w.db.Repos().Create(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
				Name: "shard-transfer", Resources: map[api.ResourceType]accesstest.Resource{
					api.ResourceArtifact: {
						Actions: accesstest.Grants{
							Users: map[string]api.Actions{
								"user": api.ActionRead | api.ActionWrite | api.ActionDelete,
							},
						},
						Targets: map[string]accesstest.Target{
							c.Key: {
								Include: []string{"**"},
								Exclude: []string{"**/*.tar.bz2"},
							},
							"other-local": {Include: []string{"**"}},
						},
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
			body := condaFixture(t)
			wantStatus(
				t,
				w.do("PUT", "/artifactory/shard-source/noarch/"+name, "admin", string(body)),
				201,
			)
			response := w.do(
				"GET",
				"/artifactory/api/conda/shard-source/noarch/"+condafmt.ShardIndexFilename,
				"admin",
				"",
			)
			wantStatus(t, response, 200)
			index, err := condafmt.DecodeShardIndex(response.Body.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			filename := fmt.Sprintf("%x.msgpack.zst", index.Shards["artifactweave-conda-fixture"])
			for _, metadata := range []string{condafmt.ShardIndexFilename, filename} {
				stored, err := w.db.Items().Get(t.Context(), c.Key, false, "noarch/"+metadata)
				if err != nil {
					t.Fatal(err)
				}
				got := w.do(
					"POST",
					"/artifactory/api/"+operation+"/shard-source/noarch/"+metadata+"?to=/other-local/escaped",
					"user",
					"",
				)
				wantStatus(t, got, 200)
				if !strings.Contains(got.Body.String(), "ERROR") ||
					!strings.Contains(got.Body.String(), "native channel endpoint") {
					t.Fatalf("transfer did not refuse the shard: %s", got.Body)
				}
				wantStatus(t, w.do("GET", "/artifactory/other-local/escaped", "user", ""), 404)
				if _, err := w.db.Items().
					Get(t.Context(), c.Key, false, stored.FullPath()); err != nil {
					t.Fatalf("refused transfer removed source: %v", err)
				}
				wantStatus(t, w.do("PUT", "/artifactory/other-local/by-checksum", "user", "",
					"X-Checksum-Deploy", "true", "X-Checksum-Sha256", stored.Actual.SHA256), 404)
			}
			// Actual archives keep their ordinary copy and checksum-deploy behavior.
			wantStatus(
				t,
				w.do(
					"POST",
					"/artifactory/api/copy/shard-source/noarch/"+name+"?to=/other-local/package-copy",
					"admin",
					"",
				),
				200,
			)
			copied := w.do("GET", "/artifactory/other-local/package-copy", "admin", "")
			wantStatus(t, copied, 200)
			if !bytes.Equal(copied.Body.Bytes(), body) {
				t.Fatal("ordinary Conda package copy changed bytes")
			}
			wantStatus(t, w.do("PUT", "/artifactory/other-local/package-checksum", "admin", "",
				"X-Checksum-Deploy", "true", "X-Checksum-Sha256", sha256Hex(string(body))), 201)
			got := w.do(
				"POST",
				"/artifactory/api/"+operation+"/shard-source/noarch?to=/other-local/folder",
				"admin",
				"",
			)
			wantStatus(t, got, 200)
			if !strings.Contains(got.Body.String(), "native channel endpoint") {
				t.Fatalf("folder transfer did not report shard refusals: %s", got.Body)
			}
			for _, metadata := range []string{condafmt.ShardIndexFilename, filename} {
				wantStatus(
					t,
					w.do("GET", "/artifactory/other-local/folder/"+metadata, "admin", ""),
					404,
				)
			}
			wantStatus(t, w.do("GET", "/artifactory/other-local/folder/"+name, "admin", ""), 200)
		})
	}
}

func TestAccCondaShardTrashRestorePreservesNativeBoundary(t *testing.T) {
	for _, selection := range []string{"index", "shard", "folder"} {
		t.Run(selection, func(t *testing.T) {
			w := newCondaShardWorld(t, true, nil)
			c := *repo.Defaults(&repo.Config{Key: "shard-restore", Class: repo.Local, PackageType: repo.Conda})
			if err := w.db.Repos().Create(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			for _, grant := range []struct {
				name, key string
				actions   api.Actions
				exclude   []string
			}{
				{"restore-source-manage", c.Key, api.ActionManage | api.ActionDelete, nil},
				{"restore-source-metadata", c.Key, api.ActionRead, []string{"**/*.tar.bz2"}},
				// A restore needs Delete where the item lands (#2496).
				{"restore-generic", "other-local", api.ActionManage | api.ActionRead | api.ActionDelete, nil},
			} {
				if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
					Name: grant.name,
					Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
						Actions: accesstest.Grants{
							Users: map[string]api.Actions{"user": grant.actions},
						},
						Targets: map[string]accesstest.Target{
							grant.key: {Include: []string{"**"}, Exclude: grant.exclude},
						},
					}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
			wantStatus(
				t,
				w.do(
					"PUT",
					"/artifactory/"+c.Key+"/noarch/"+name,
					"admin",
					string(condaFixture(t)),
				),
				201,
			)
			wantStatus(
				t,
				w.do(
					"PUT",
					"/artifactory/"+c.Key+"/noarch/000-visible.txt",
					"admin",
					"first batch",
				),
				201,
			)
			native := "/artifactory/api/conda/" + c.Key + "/noarch/"
			wantStatus(t, w.do("GET", native+name, "user", ""), 403)
			got := w.do("GET", native+condafmt.ShardIndexFilename, "admin", "")
			wantStatus(t, got, 200)
			index, err := condafmt.DecodeShardIndex(got.Body.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			filename := fmt.Sprintf("%x.msgpack.zst", index.Shards["artifactweave-conda-fixture"])
			from := "noarch/" + condafmt.ShardIndexFilename
			if selection == "shard" {
				from = "noarch/" + filename
			} else if selection == "folder" {
				from = "noarch"
			}
			wantStatus(t, w.do("DELETE", "/artifactory/"+c.Key+"/"+from, "user", ""), 204)
			trashed := func() int {
				t.Helper()
				entries, _, err := w.db.Trash().List(t.Context(), c.Key, "", kernel.Page{})
				if err != nil {
					t.Fatal(err)
				}
				return len(entries)
			}
			before := trashed()
			if before == 0 {
				t.Fatal("fixture did not retain trash")
			}
			endpoint := "/artifactory/api/trash/restore/" + c.Key + "/" + from
			for _, target := range []string{"other-local/escaped.bin", c.Key + "/renamed.bin"} {
				wantStatus(
					t,
					w.do("POST", endpoint+"?to="+target+"&transaction-size=1", "user", ""),
					400,
				)
				if after := trashed(); after != before {
					t.Fatalf("refusal lost trash: %d -> %d", before, after)
				}
				wantStatus(t, w.do("GET", "/artifactory/"+target, "admin", ""), 404)
			}
			original := c.Key
			if selection == "shard" {
				original += "/" + from
			}
			// The folder holds the package, which the user may not read and so
			// does not see in the trash can: a restore of it is refused whole.
			restorer := "user"
			if selection == "folder" {
				wantStatus(t, w.do("POST", endpoint+"?to="+original+"&transaction-size=1", "user", ""), 400)
				if after := trashed(); after != before {
					t.Fatalf("refusal lost trash: %d -> %d", before, after)
				}
				restorer = "admin"
			}
			wantStatus(
				t,
				w.do("POST", endpoint+"?to="+original+"&transaction-size=1", restorer, ""),
				202,
			)
			if trashed() != 0 {
				t.Fatal("original-path restore left selected trash")
			}
			wantStatus(
				t,
				w.do("POST", "/artifactory/api/conda/"+c.Key+"/reindex", "admin", ""),
				200,
			)
			wantStatus(t, w.do("GET", native+filename, "admin", ""), 200)
			filtered := w.do("GET", native+condafmt.ShardIndexFilename, "user", "")
			wantStatus(t, filtered, 200)
			view, err := condafmt.DecodeShardIndex(filtered.Body.Bytes())
			if err != nil || len(view.Shards) != 0 {
				t.Fatalf("restored shard leaked packages: %+v %v", view, err)
			}
			// Ordinary package restores still support a different repository,
			// for a user who may read the package where it was.
			wantStatus(t, w.do("DELETE", "/artifactory/"+c.Key+"/noarch/"+name, "admin", ""), 204)
			before = trashed()
			elsewhere := "/artifactory/api/trash/restore/" + c.Key + "/noarch/" + name + "?to=other-local/package.bin"
			wantStatus(t, w.do("POST", elsewhere, "user", ""), 400)
			wantStatus(t, w.do("GET", "/artifactory/other-local/package.bin", "admin", ""), 404)
			if after := trashed(); after != before {
				t.Fatalf("refusal lost trash: %d -> %d", before, after)
			}
			if err := w.db.Permissions().Create(t.Context(), accesstest.Permission{
				Name: "restore-package-read",
				Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
					Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionRead}},
					Targets: map[string]accesstest.Target{c.Key: {Include: []string{"**"}}},
				}},
			}); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, w.do("POST", elsewhere, "user", ""), 202)
			wantStatus(t, w.do("GET", "/artifactory/other-local/package.bin", "user", ""), 200)
		})
	}
}

func TestAccCondaRemoteShardsValidateBeforeCacheAndDelivery(t *testing.T) {
	const name = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	archive := condaFixture(t)
	id, _ := condafmt.ParsePackagePath("noarch/" + name)
	rec, err := condafmt.ReadPackage(t.Context(), bytes.NewReader(archive), int64(len(archive)), id)
	if err != nil {
		t.Fatal(err)
	}
	rec.SHA256 = fmt.Sprintf("%x", sha256.Sum256(archive))
	rec.Size = int64(len(archive))
	index := condafmt.EmptyRepodata("noarch")
	index.Packages[name] = rec
	files, err := condafmt.EncodeShards(index, "", "noarch", "./")
	if err != nil {
		t.Fatal(err)
	}
	classic, err := condafmt.EncodeRepodata(index, "", "noarch")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"good", "index-absent", "index-error", "bad-index", "bad-index-base", "missing-shard", "bad-shard", "bad-shard-after-validation", "bad-index-after-validation", "broken-index-stream", "broken-shard-stream", "index-read-denied", "shard-read-denied", "index-revoked", "shard-revoked", "invalid-size"} {
		t.Run(mode, func(t *testing.T) {
			classicReads, shardReads := 0, 0
			sources := &source.Service{
				Resolve: sourceIdentity,
				HTTP: sourceBackend(
					func(ctx context.Context, q source.Request, _ source.Permit) (source.Result, error) {
						filename := path.Base(q.Resource.Path)
						data := files[filename]
						isIndex := filename == condafmt.ShardIndexFilename
						if filename == "repodata.json" {
							classicReads++
							data = classic[filename]
						}
						if isIndex && mode == "index-absent" {
							return source.Result{}, kernel.ErrNotFound
						}
						if isIndex && mode == "index-error" {
							return source.Result{}, source.ErrUnavailable
						}
						if !isIndex && filename != "repodata.json" {
							shardReads++
							if mode == "missing-shard" {
								return source.Result{}, kernel.ErrNotFound
							}
						}
						if isIndex && mode == "bad-index" || !isIndex && mode == "bad-shard" {
							data = []byte("corrupt")
						}
						metadata := source.MetadataResponse{
							BaseURL: "https://up.example/" + q.Resource.Path,
						}
						if isIndex && mode == "bad-index-base" {
							metadata.BaseURL = "https://other.example/"
						}
						if q.Resource.CheckURL != nil {
							target, parseErr := url.Parse(q.Resource.ExternalURL)
							if parseErr != nil {
								t.Fatal(parseErr)
							}
							if err := q.Resource.CheckURL(ctx, target); err != nil {
								t.Fatal(err)
							}
							evil, _ := url.Parse("https://evil.example/shard")
							if err := q.Resource.CheckURL(ctx, evil); err == nil {
								t.Fatal("external redirect allowed")
							}
						}
						size := int64(len(data))
						if mode == "invalid-size" {
							size++
						}
						if err := q.Resource.ValidateMetadata(
							ctx,
							bytes.NewReader(data),
							size,
							metadata,
						); err != nil {
							return source.Result{}, err
						}
						if isIndex && mode == "bad-index-after-validation" ||
							!isIndex && mode == "bad-shard-after-validation" {
							data = []byte("corrupt cached bytes")
						}
						var reader io.Reader = bytes.NewReader(data)
						if isIndex && mode == "broken-index-stream" ||
							!isIndex && mode == "broken-shard-stream" {
							reader = condaReadFailure{}
						}
						return source.Result{
							Stream:   &source.Stream{Body: io.NopCloser(reader), Status: 200},
							Metadata: metadata,
							CheckRead: func(context.Context, string) error {
								if isIndex && mode == "index-read-denied" ||
									!isIndex && mode == "shard-read-denied" {
									return source.ErrDenied
								}
								return nil
							},
							Revalidate: func(context.Context) error {
								if isIndex && mode == "index-revoked" ||
									!isIndex && mode == "shard-revoked" {
									return source.ErrDenied
								}
								return nil
							},
						}, nil
					},
				),
			}
			sources.Revalidate = func(_ context.Context, q source.Request, _ source.Permit) error {
				if q.Resource.Path == "noarch/"+name &&
					(mode == "index-read-denied" || mode == "shard-read-denied") {
					return source.ErrDenied
				}
				return nil
			}
			w := newCondaShardWorld(t, true, sources)
			c := *repo.Defaults(&repo.Config{Key: "shard-remote", Class: repo.Remote, PackageType: repo.Conda, URL: "https://up.example"})
			if err := w.db.Repos().Create(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			got := w.do(
				"GET",
				"/artifactory/api/conda/shard-remote/noarch/"+condafmt.ShardIndexFilename,
				"admin",
				"",
			)
			if mode == "good" || mode == "index-absent" || mode == "index-read-denied" ||
				mode == "shard-read-denied" {
				wantStatus(t, got, 200)
				decoded, err := condafmt.DecodeShardIndex(got.Body.Bytes())
				if err != nil {
					t.Fatal(err)
				}
				expected := 1
				if strings.HasSuffix(mode, "read-denied") {
					expected = 0
				}
				if len(decoded.Shards) != expected {
					t.Fatalf("%+v", decoded)
				}
			} else if got.Code == 200 {
				t.Fatalf("%s accepted: %s", mode, got.Body.String())
			}
			if mode != "index-absent" && classicReads != 0 {
				t.Fatal("failed shard silently fell back to classic")
			}
			if mode == "good" && shardReads == 0 {
				t.Fatal("no shard fetched")
			}
		})
	}
}

// wantRefusal asserts the download policy's 404 in the Artifactory error
// envelope, with message.
func wantRefusal(t *testing.T, rec *httptest.ResponseRecorder, message string) {
	t.Helper()
	var body struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	wantStatus(t, rec, http.StatusNotFound)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 ||
		body.Errors[0].Status != http.StatusNotFound || body.Errors[0].Message != message {
		t.Fatalf("body %s, want 404 %q", rec.Body, message)
	}
}

func condaBlackedOut(key, path string) string {
	return fmt.Sprintf("The repository '%s' is blacked out and cannot serve artifact '%s:%s'.",
		key, key, path)
}

func condaRejected(key, path string) string {
	return fmt.Sprintf("The repository '%s' rejected the artifact '%s:%s' due to its "+
		"include/exclude pattern settings.", key, key, path)
}

// condaListed decodes the noarch channel index rec holds and reports which
// of packages it lists.
func condaListed(
	t *testing.T,
	rec *httptest.ResponseRecorder,
	metadata string,
	packages ...string,
) map[string]bool {
	t.Helper()
	wantStatus(t, rec, http.StatusOK)
	id, _ := condafmt.ParseMetadataPath("noarch/" + metadata)
	index, err := condafmt.DecodeRepodata(rec.Body.Bytes(), id)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, name := range packages {
		_, legacy := index.Packages[name]
		_, modern := index.PackagesConda[name]
		listed[name] = legacy || modern
	}
	return listed
}

// 7.x calculates a local channel's index files and reads each through the
// download path at its own path (R1): a blackout, or a pattern on the
// document, refuses that document with 404 naming it, after Read
// permission, in place of 403 "Conda index is not readable". A pattern on
// a package's file leaves its record listed and refuses only its download
// (RTFACT-24940), and a package is checked at its own path, not its
// index's. A virtual channel merges its members without a blacked-out one
// or one whose patterns refuse the document (R5), passes over a member
// that refuses a package, and its own patterns refuse a document with "No
// repository found" (R5).
func TestAccCondaDownloadPolicyLocalAndVirtual(t *testing.T) {
	var q *work.Queue
	w := newItemWorld(t, false, func(cfg *Config) {
		var err error
		q, err = work.New(cfg.Store, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		svc := &item.Service{Store: cfg.Store, Blobs: cfg.Blobs, Work: q, Formats: ecosystem.For}
		if err := svc.RegisterWork(q); err != nil {
			t.Fatal(err)
		}
		cfg.Work = q
	})
	for _, c := range []repo.Config{
		{Key: "conda-local", Class: repo.Local, PackageType: repo.Conda},
		{Key: "conda-fed", Class: repo.Federated, PackageType: repo.Conda},
		{
			Key: "conda-virtual", Class: repo.Virtual, PackageType: repo.Conda,
			Repositories: []string{"conda-local", "conda-fed"},
		},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const legacy = "artifactweave-conda-fixture-1.0.0-0.tar.bz2"
	const modern = "ca-certificates-2026.7.22-hbd8a1cb_0.conda"
	wantStatus(t, w.do(http.MethodPut, "/artifactory/conda-local/noarch/"+legacy, "admin",
		string(condaFixture(t))), http.StatusCreated)
	wantStatus(t, w.do(http.MethodPut, "/artifactory/conda-fed/noarch/"+modern, "admin",
		string(repopath.Read(t, "internal/artifacts/ecosystem/conda/testdata/"+modern))),
		http.StatusCreated)
	for _, key := range []string{"conda-local", "conda-fed"} {
		if err := q.EnsureFresh(t.Context(), condafmt.KindIndex, key); err != nil {
			t.Fatal(err)
		}
	}
	patch := func(key string, change func(*repo.Config)) {
		t.Helper()
		c, err := w.db.Repos().Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		change(&c)
		if err := w.db.Repos().Update(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	get := func(key, path string) *httptest.ResponseRecorder {
		t.Helper()
		return w.do(http.MethodGet, "/artifactory/api/conda/"+key+"/noarch/"+path, "reader", "")
	}
	listed := func(key, metadata string, want map[string]bool) {
		t.Helper()
		got := condaListed(t, get(key, metadata), metadata, legacy, modern)
		if got[legacy] != want[legacy] || got[modern] != want[modern] {
			t.Fatalf("%s %s lists %v, want %v", key, metadata, got, want)
		}
	}
	notFound := func(key, name string) {
		t.Helper()
		rec := get(key, name)
		wantStatus(t, rec, http.StatusNotFound)
		if !strings.Contains(rec.Body.String(), "Conda package not found") ||
			strings.Contains(rec.Body.String(), "conda-local") {
			t.Fatalf("%s %s: %s, want the virtual's own not-found", key, name, rec.Body)
		}
	}
	both := map[string]bool{legacy: true, modern: true}

	patch("conda-local", func(c *repo.Config) { c.BlackedOut = new(true) })
	for _, metadata := range []string{"repodata.json", "current_repodata.json", "repodata.json.zst"} {
		wantRefusal(t, get("conda-local", metadata),
			condaBlackedOut("conda-local", "noarch/"+metadata))
	}
	wantRefusal(t, get("conda-local", legacy), condaBlackedOut("conda-local", "noarch/"+legacy))
	wantStatus(t, w.do(http.MethodGet,
		"/artifactory/api/conda/conda-local/noarch/repodata.json", "user", ""),
		http.StatusForbidden)
	// notices.json is no index document; it keeps main's answer (#216).
	if rec := get("conda-local", "notices.json"); rec.Code != http.StatusOK ||
		rec.Body.String() != `{"notices":[]}` {
		t.Fatalf("notices.json: %d %s", rec.Code, rec.Body)
	}
	listed("conda-virtual", "repodata.json", map[string]bool{modern: true})
	wantStatus(t, get("conda-virtual", modern), http.StatusOK)
	notFound("conda-virtual", legacy)

	patch("conda-local", func(c *repo.Config) {
		c.BlackedOut, c.ExcludesPattern = new(false), new("**/repodata.json")
	})
	wantRefusal(t, get("conda-local", "repodata.json"),
		condaRejected("conda-local", "noarch/repodata.json"))
	listed("conda-local", "current_repodata.json", map[string]bool{legacy: true})
	wantStatus(t, get("conda-local", legacy), http.StatusOK)
	listed("conda-virtual", "repodata.json", map[string]bool{modern: true})
	listed("conda-virtual", "current_repodata.json", both)
	wantStatus(t, get("conda-virtual", legacy), http.StatusOK)

	patch("conda-local", func(c *repo.Config) { c.ExcludesPattern = new("**/*.tar.bz2") })
	listed("conda-local", "repodata.json", map[string]bool{legacy: true})
	wantRefusal(t, get("conda-local", legacy), condaRejected("conda-local", "noarch/"+legacy))
	listed("conda-virtual", "repodata.json", both)
	notFound("conda-virtual", legacy)

	patch("conda-local", func(c *repo.Config) { c.ExcludesPattern = new("") })
	patch("conda-virtual", func(c *repo.Config) { c.ExcludesPattern = new("**/repodata.json") })
	wantRefusal(t, get("conda-virtual", "repodata.json"),
		"No repository found to serve the request for conda-virtual:noarch/repodata.json")
	listed("conda-virtual", "current_repodata.json", both)
	patch("conda-virtual", func(c *repo.Config) { c.ExcludesPattern = new("**/*.tar.bz2") })
	listed("conda-virtual", "repodata.json", both)
	wantRefusal(t, get("conda-virtual", legacy),
		"No repository found to serve the request for conda-virtual:noarch/"+legacy)
}
