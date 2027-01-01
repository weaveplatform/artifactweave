package releaseshttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	relinmem "github.com/weaveplatform/artifactweave/internal/releases/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// bundlePorts stands in for the artifacts module's ports and the queue: one
// file, libs-local/app/a.txt, can be a source; every put and work item is
// taken; and each storing repository exists.
type bundlePorts struct {
	artifactsapi.BundleItems
	// BundleSources is nil: the handler's tests read no build, package or
	// manifest, which the server tests do against the real module.
	artifactsapi.BundleSources
	put, queued []string
	// content is what was put with its bytes, the signed statements.
	content map[string][]byte
	// more is the SHA-256 of each further source file, by
	// "<repository>/<path>".
	more map[string]string
	// stored is every content that was put with its bytes, by SHA-256: a
	// later put by that SHA-256 reads back the same bytes, as the blob
	// store gives them. held counts the holds on each SHA-256.
	stored map[string][]byte
	held   map[string]int
}

func (p *bundlePorts) Put(_ context.Context, in artifactsapi.BundlePut) error {
	p.put = append(p.put, in.Repository+"/"+in.Path)
	if p.content == nil {
		p.content, p.stored = map[string][]byte{}, map[string][]byte{}
	}
	if in.Content != nil {
		sum := sha256.Sum256(in.Content)
		p.stored[hex.EncodeToString(sum[:])] = in.Content
		p.content[in.Repository+"/"+in.Path] = in.Content
	} else if kept, ok := p.stored[in.SHA256]; ok {
		p.content[in.Repository+"/"+in.Path] = kept
	}
	return nil
}

// DeleteFolder removes what was put with its bytes below the folder.
func (p *bundlePorts) DeleteFolder(_ context.Context, repository, path string) error {
	maps.DeleteFunc(p.content, func(key string, _ []byte) bool { return strings.HasPrefix(key, repository+"/"+path+"/") })
	return nil
}

func (p *bundlePorts) Hold(_ context.Context, c artifactsapi.BundleContent) error {
	if p.held == nil {
		p.held = map[string]int{}
	}
	p.held[c.SHA256]++
	return nil
}

func (p *bundlePorts) Release(_ context.Context, sha256 string) error {
	if p.held[sha256]--; p.held[sha256] == 0 {
		delete(p.held, sha256)
	}
	return nil
}

// Properties knows no property of any file.
func (p *bundlePorts) Properties(context.Context, string, string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (p *bundlePorts) Open(_ context.Context, repository, path string) (io.ReadCloser, error) {
	content, ok := p.content[repository+"/"+path]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// Delete removes a file that was put with its bytes; nothing at the path is
// no error, as the port says.
func (p *bundlePorts) Delete(_ context.Context, repository, path string) error {
	delete(p.content, repository+"/"+path)
	return nil
}

// File knows libs-local/app/a.txt, and the files a test adds to more.
func (p *bundlePorts) File(_ context.Context, repository, path string) (artifactsapi.BundleSource, error) {
	sha, ok := p.more[repository+"/"+path]
	if repository+"/"+path == "libs-local/app/a.txt" {
		sha, ok = "sha-a", true
	}
	if !ok {
		return artifactsapi.BundleSource{}, fmt.Errorf("%s:%s: %w", repository, path, kernel.ErrNotFound)
	}
	return artifactsapi.BundleSource{
		BundleItem: artifactsapi.BundleItem{
			Repository: repository, Path: path, Size: 5, Checksums: kernel.Checksums{SHA256: sha},
		},
		PackageType: repo.Generic, Class: repo.Local,
	}, nil
}

func (p *bundlePorts) Query(context.Context, string) ([]artifactsapi.BundleSource, error) {
	return nil, nil
}

func (p *bundlePorts) Ensure(_ context.Context, project string) (repo.Config, error) {
	return repo.Config{
		Key: repo.StoringRepositoryKey(project), Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: project,
	}, nil
}

func (p *bundlePorts) Find(ctx context.Context, project string) (repo.Config, error) {
	return p.Ensure(ctx, project)
}

func (p *bundlePorts) Enqueue(_ context.Context, _, key string, _ []byte) error {
	p.queued = append(p.queued, key)
	return nil
}

// failingVersions is a store whose version reads fail.
type failingVersions struct{ port.Store }

func (failingVersions) Versions() port.VersionStore { return failingVersionStore{} }

type failingVersionStore struct{ port.VersionStore }

func (failingVersionStore) Get(context.Context, model.VersionKey) (model.Version, error) {
	return model.Version{}, errors.New("the store is unavailable")
}

// newBundles is the Lifecycle partial over a release bundle v2 service
// that works: a memory store, the key pairs of an access module, an
// authority that allows everything and bundlePorts.
func newBundles(t *testing.T) (LifecycleAPI, port.Store, *bundlePorts) {
	t.Helper()
	access := accesstest.New(t).API()
	store := relinmem.New(memtx.New())
	ports := &bundlePorts{}
	current := authority.Authority{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{Admin: true}, nil
		}},
	}
	now := func() time.Time { return time.Date(2026, 12, 30, 19, 24, 33, 91_000_000, time.UTC) }
	return LifecycleAPI{Authority: current, Bundles: &bundlev2.Service{
		Store: store, Authority: current,
		Signer:  bundlev2.Signer{Keys: access.Keys, Ensurer: access.KeypairEnsurer},
		Sources: ports, Items: ports, Storing: ports, Work: ports,
		Snapshot:   bundlev2.Snapshotter{Store: store, Items: ports},
		Deleter:    bundlev2.Deleter{Store: store, Items: ports, Work: ports, Now: now},
		InstanceID: "jfrt@unit",
		Now:        now,
	}}, store, ports
}

func adminCaller(t *testing.T) context.Context {
	t.Helper()
	return accessapi.WithCaller(t.Context(), kernel.Principal{Name: "admin"}, &accessapitest.Decider{Admin: true})
}

// createRequest is a create with body decoded as the generated server
// decodes it.
func createRequest(t *testing.T, body string, params lifecyclegen.CreateBundleVersionParams) lifecyclegen.CreateBundleVersionRequestObject {
	t.Helper()
	var decoded lifecyclegen.CreateBundleVersionJSONRequestBody
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return lifecyclegen.CreateBundleVersionRequestObject{Params: params, Body: &decoded}
}

const (
	fromArtifact = `"source_type":"artifacts","source":{"artifacts":[{"path":"libs-local/app/a.txt","sha256":"sha-a"}]}`
	validCreate  = `{"release_bundle_name":"app","release_bundle_version":"1.0.0",` + fromArtifact + `}`
)

// TestUnitLifecycleCreateForm: each refusal of a create's form has its
// status and text, comes before the caller's permission is asked and
// before the service is reached, and so records nothing. The forms a
// request may have are accepted.
func TestUnitLifecycleCreateForm(t *testing.T) {
	type params = lifecyclegen.CreateBundleVersionParams
	resolution := func(s string) params {
		r := lifecyclegen.CreateBundleVersionParamsConflictResolution(s)
		return params{ConflictResolution: &r}
	}
	named := func(name, version string) string {
		return `{"release_bundle_name":"` + name + `","release_bundle_version":"` + version + `",` + fromArtifact + `}`
	}
	const (
		badName    = "Bad request: [`Release Bundle name must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | digits}`]"
		badVersion = "Bad request: [`Release Bundle version must begin with a {letter | _ | digit} and consist of {letters | _ | . | - | + | digits}`]"
		badSource  = "Bad request: [`Supported values for 'source_type': {aql, builds, artifacts, release_bundles, packages}`]"
		badTag     = "Bad request: [`Release Bundle tag must not contain spaces or special characters`]"
		longTag    = "Bad request: [`Release Bundle tag must be less than or equal to 128 characters`]"
	)
	long := strings.Repeat("a", 256)
	of := func(sourceType, source string) string {
		return `{"release_bundle_name":"app","release_bundle_version":"1","source_type":"` + sourceType + `","source":` + source + `}`
	}
	missing := func(member string) string { return "Bad request: [`The '" + member + "' must be non-null`]" }
	// A caller who holds nothing, and a service that fails if it is reached.
	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	api := LifecycleAPI{Bundles: &bundlev2.Service{}}
	for name, c := range map[string]struct {
		body   string
		params params
		status int
		text   string
	}{
		"no query":                 {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"aql","source":{}}`, params{}, 400, "Bad request: [`The 'aql' must be non-blank`]"},
		"a blank query":            {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"aql","source":{"aql":"  "}}`, params{}, 400, "Bad request: [`The 'aql' must be non-blank`]"},
		"an empty query in a list": {`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"aql","aql":""}]}`, params{}, 400, "Bad request: [`The 'aql' must be non-blank`]"},
		"no name":                  {`{"release_bundle_version":"1",` + fromArtifact + `}`, params{}, 400, "Bad request: [`The 'release_bundle_name' must be non-null`]"},
		"a null name":              {`{"release_bundle_name":null,"release_bundle_version":"1",` + fromArtifact + `}`, params{}, 400, "Bad request: [`The 'release_bundle_name' must be non-null`]"},
		"no version":               {`{"release_bundle_name":"app",` + fromArtifact + `}`, params{}, 400, "Bad request: [`The 'release_bundle_version' must be non-null`]"},
		"a name from a hyphen":     {named("-app", "1"), params{}, 400, badName},
		"a name with a space":      {named("my app", "1"), params{}, 400, badName},
		"a name with a slash":      {named("a/b", "1"), params{}, 400, badName},
		"a name with a plus":       {named("a+b", "1"), params{}, 400, badName},
		"a name too long":          {named(long, "1"), params{}, 400, badName},
		"a version from a dot":     {named("app", ".1"), params{}, 400, badVersion},
		"a version with a colon":   {named("app", "1:0"), params{}, 400, badVersion},
		"a version too long":       {named("app", long), params{}, 400, badVersion},
		"no source type":           {`{"release_bundle_name":"app","release_bundle_version":"1"}`, params{}, 400, badSource},
		"an unknown source type":   {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"files"}`, params{}, 400, badSource},
		"a build without a name":   {of("builds", `{"builds":[{"build_number":"1"}]}`), params{}, 400, missing("build_name")},
		"a build without a number": {of("builds", `{"builds":[{"build_name":"b"}]}`), params{}, 400, missing("build_number")},
		"a build started in words": {of("builds", `{"builds":[{"build_name":"b","build_number":"1","build_started":"today"}]}`), params{}, 400, "Bad request: [`Invalid 'build_started': today`]"},
		"a build started in the far future": {
			of("builds", `{"builds":[{"build_name":"b","build_number":"1","build_started":"99999999999999999999"}]}`),
			params{},
			400,
			"Bad request: [`Invalid 'build_started': 99999999999999999999`]",
		},
		"a package without a name":       {of("packages", `{"packages":[{"package_version":"1","package_type":"npm","repository_key":"r"}]}`), params{}, 400, missing("package_name")},
		"a package without a version":    {of("packages", `{"packages":[{"package_name":"p","package_type":"npm","repository_key":"r"}]}`), params{}, 400, missing("package_version")},
		"a package without a type":       {of("packages", `{"packages":[{"package_name":"p","package_version":"1","repository_key":"r"}]}`), params{}, 400, missing("package_type")},
		"a package without a repository": {of("packages", `{"packages":[{"package_name":"p","package_version":"1","package_type":"npm"}]}`), params{}, 400, missing("repository_key")},
		"a source bundle without a name": {
			of("release_bundles", `{"release_bundles":[{"release_bundle_version":"1"}]}`), params{}, 400, missing("release_bundle_name"),
		},
		"a source bundle without a version": {
			of("release_bundles", `{"release_bundles":[{"release_bundle_name":"a"}]}`), params{}, 400, missing("release_bundle_version"),
		},
		"an empty list of sources": {
			`{"release_bundle_name":"app","release_bundle_version":"1","sources":[]}`, params{}, 400, "Bad request: [`The 'sources' must not be empty`]",
		},
		"a list of sources and a source type": {
			`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"aql","aql":"q"}],"source_type":"aql"}`,
			params{},
			400, "Bad request: [`Only one of 'sources' and 'source_type' may be given`]",
		},
		"a list of sources and a source": {
			`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"aql","aql":"q"}],"source":{"aql":"q"}}`,
			params{},
			400, "Bad request: [`Only one of 'sources' and 'source_type' may be given`]",
		},
		"a list with an unknown source type": {
			`{"release_bundle_name":"app","release_bundle_version":"1","sources":[{"source_type":"files"}]}`, params{}, 400, badSource,
		},
		"too many included filters": {
			`{"release_bundle_name":"app","release_bundle_version":"1","filters":{"included":[` + strings.Repeat("{},", 50) + `{}]},` + fromArtifact + `}`,
			params{},
			400, "Bad request: [`The 'included' must not contain more than 50 items`]",
		},
		"too many excluded filters": {
			`{"release_bundle_name":"app","release_bundle_version":"1","filters":{"excluded":[` + strings.Repeat("{},", 50) + `{}]},` + fromArtifact + `}`,
			params{},
			400, "Bad request: [`The 'excluded' must not contain more than 50 items`]",
		},
		"an unknown conflict resolution": {
			validCreate, resolution("newest"), 400,
			"Bad request: [`Supported values for the 'conflict_resolution' parameter include {automatic, manual}`]",
		},
		"a tag with a space": {`{"release_bundle_name":"app","release_bundle_version":"1","tag":"a b",` + fromArtifact + `}`, params{}, 400, badTag},
		"a tag too long": {
			`{"release_bundle_name":"app","release_bundle_version":"1","tag":"` + long[:129] + `",` + fromArtifact + `}`, params{}, 400, longTag,
		},
		"a tag too long with a space": {
			`{"release_bundle_name":"app","release_bundle_version":"1","tag":"` + long[:128] + ` ",` + fromArtifact + `}`,
			params{},
			400,
			"Bad request: [`Release Bundle tag must not contain spaces or special characters`, " +
				"`Release Bundle tag must be less than or equal to 128 characters`]",
		},
	} {
		_, err := api.CreateBundleVersion(nobody, createRequest(t, c.body, c.params))
		var typed *apierror.Error
		if !errors.As(err, &typed) || typed.Status != c.status || typed.Message != c.text {
			t.Errorf("%s: %v, want %d %q", name, err, c.status, c.text)
		}
	}
	_, err := api.CreateBundleVersion(nobody, lifecyclegen.CreateBundleVersionRequestObject{})
	wantAnswer(t, err, http.StatusBadRequest, "An error has occurred while attempting to parse the sent JSON")

	// What a form may be reaches the permission check, which refuses bob.
	for name, c := range map[string]struct {
		body   string
		params params
	}{
		"a name of every allowed character": {named("_App-1.x", "1.0.0-rc+build_7"), params{}},
		"a name of 255 characters":          {named(long[:255], long[:255]), params{}},
		"automatic":                         {validCreate, resolution("automatic")},
		"manual":                            {validCreate, resolution("manual")},
		"an AQL source":                     {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"aql","source":{"aql":"items.find()"}}`, params{}},
		"artifacts without a list":          {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"artifacts","source":{}}`, params{}},
		"a tag of 128 characters":           {`{"release_bundle_name":"app","release_bundle_version":"1","tag":"` + long[:128] + `",` + fromArtifact + `}`, params{}},
		"draft false":                       {`{"release_bundle_name":"app","release_bundle_version":"1","draft":false,` + fromArtifact + `}`, params{}},
		"a draft":                           {`{"release_bundle_name":"app","release_bundle_version":"1","draft":true,` + fromArtifact + `}`, params{}},
		"fifty filters": {
			`{"release_bundle_name":"app","release_bundle_version":"1","filters":{"included":[` + strings.Repeat("{},", 49) + `{}],"excluded":[]},` + fromArtifact + `}`,
			params{},
		},
		"builds without a list":          {`{"release_bundle_name":"app","release_bundle_version":"1","source_type":"builds"}`, params{}},
		"packages without a list":        {of("packages", `{}`), params{}},
		"release bundles without a list": {of("release_bundles", `{}`), params{}},
		"a list of every source type": {`{"release_bundle_name":"app","release_bundle_version":"1","sources":[
			{"source_type":"aql","aql":"q"},{"source_type":"artifacts","artifacts":[{"path":"r/p"}]},
			{"source_type":"builds","builds":[{"build_name":"b","build_number":"1"}],"skip_docker_manifest_resolution":true},
			{"source_type":"packages","packages":[{"package_name":"p","package_version":"1","package_type":"npm","repository_key":"r"}]},
			{"source_type":"release_bundles","release_bundles":[{"release_bundle_name":"a","release_bundle_version":"1"}]}]}`, params{}},
	} {
		_, err := api.CreateBundleVersion(nobody, createRequest(t, c.body, c.params))
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("%s: %v, want the permission's refusal", name, err)
		}
	}
	for name, ctx := range map[string]context.Context{
		"no caller": t.Context(),
		"anonymous": accessapi.WithCaller(t.Context(), kernel.Anonymous, &accessapitest.Decider{}),
	} {
		_, err := api.CreateBundleVersion(ctx, createRequest(t, validCreate, params{}))
		if !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("%s: %v, want 401", name, err)
		}
	}
	_, err = LifecycleAPI{}.CreateBundleVersion(adminCaller(t), createRequest(t, validCreate, params{}))
	wantAnswer(t, err, http.StatusNotImplemented, "")
}

// TestUnitLifecycleCreateAnswers: a create answers 200 once the version is
// recorded and 201 when async=false let the copy finish, with the captured
// body: the storing repository the query selects, the name, the version,
// draft false, the creation time and the tag when it has one. A dry run
// answers 200 whatever async says, with the files the version would hold
// and their totals in the place of a creation time. The key pair header,
// fail_fast and the project reach the service, whose refusals are the
// answer.
func TestUnitLifecycleCreateAnswers(t *testing.T) {
	type params = lifecyclegen.CreateBundleVersionParams
	yes, no := true, false
	str := func(s string) *string { return &s }
	answer := func(t *testing.T, got lifecyclegen.CreateBundleVersionResponseObject) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		if err := got.VisitCreateBundleVersionResponse(rec); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		return rec.Code, body
	}
	captured := func(repository string) map[string]any {
		return map[string]any{
			"repository_key": repository, "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"draft": false, "created": "2026-12-30T19:24:33.091Z",
		}
	}
	// previewed is the captured answer of a dry run.
	previewed := func(repository string) map[string]any {
		return map[string]any{
			"repository_key": repository, "release_bundle_name": "app", "release_bundle_version": "1.0.0", "draft": false,
			"artifacts": []any{map[string]any{
				"path": "libs-local/app/a.txt", "sha256": "sha-a", "package_type": "generic", "size": float64(5),
			}},
			"summary": map[string]any{"artifact_count": float64(1), "total_size": float64(5)},
		}
	}
	same := func(got, want map[string]any) bool { return reflect.DeepEqual(got, want) }
	for name, c := range map[string]struct {
		params     params
		status     int
		repository string
		put        int
	}{
		"the default":          {params{}, 200, "release-bundles-v2", 1},
		"async=true":           {params{Async: &yes, FailFast: &no}, 200, "release-bundles-v2", 1},
		"async=false":          {params{Async: &no, FailFast: &yes}, 201, "release-bundles-v2", 2},
		"a project":            {params{Project: str("alpha"), Async: &no}, 201, "alpha-release-bundles-v2", 2},
		"the default project":  {params{Project: str("default")}, 200, "release-bundles-v2", 1},
		"a dry run":            {params{DryRun: &yes}, 200, "release-bundles-v2", 0},
		"a dry run that waits": {params{DryRun: &yes, Async: &no}, 200, "release-bundles-v2", 0},
		"dry_run=false":        {params{DryRun: &no, XJFrogSigningKeyName: str("")}, 200, "release-bundles-v2", 1},
	} {
		api, store, ports := newBundles(t)
		got, err := api.CreateBundleVersion(adminCaller(t), createRequest(t, validCreate, c.params))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		status, body := answer(t, got)
		want := captured(c.repository)
		if c.put == 0 {
			want = previewed(c.repository)
		}
		if status != c.status || !same(body, want) {
			t.Fatalf("%s: %d %v, want %d %v", name, status, body, c.status, want)
		}
		if len(ports.put) != c.put {
			t.Fatalf("%s: put %q", name, ports.put)
		}
		key := model.VersionKey{Repository: c.repository, Name: "app", Version: "1.0.0"}
		v, err := store.Versions().Get(t.Context(), key)
		switch {
		case c.put == 0 && !errors.Is(err, kernel.ErrNotFound):
			t.Fatalf("%s: a dry run recorded %+v (%v)", name, v, err)
		case c.put == 1 && (err != nil || v.Status != model.VersionStarted || v.CreatedBy != "admin"):
			t.Fatalf("%s: recorded %+v (%v)", name, v, err)
		case c.put == 2 && (err != nil || v.Status != model.VersionCompleted):
			t.Fatalf("%s: recorded %+v (%v)", name, v, err)
		}
	}

	api, store, _ := newBundles(t)
	ctx := adminCaller(t)
	tagged := `{"release_bundle_name":"app","release_bundle_version":"1.0.0","tag":"rc-1",` + fromArtifact + `}`
	got, err := api.CreateBundleVersion(ctx, createRequest(t, tagged, params{}))
	if err != nil {
		t.Fatal(err)
	}
	want := captured("release-bundles-v2")
	want["tag"] = "rc-1"
	if status, body := answer(t, got); status != 200 || !same(body, want) {
		t.Fatalf("a tagged create answered %d %v", status, body)
	}
	// A dry run of a tagged draft with filters: the tag, draft false, and
	// the files the filters leave.
	dry := `{"release_bundle_name":"app","release_bundle_version":"7.0.0","tag":"rc-1","draft":true,` +
		`"filters":{"included":[{"package_type":"generic"}]},` + fromArtifact + `}`
	got, err = api.CreateBundleVersion(ctx, createRequest(t, dry, params{DryRun: &yes}))
	if err != nil {
		t.Fatal(err)
	}
	want = previewed("release-bundles-v2")
	want["tag"], want["release_bundle_version"] = "rc-1", "7.0.0"
	if status, body := answer(t, got); status != 200 || !same(body, want) {
		t.Fatalf("a dry run of a tagged draft answered %d %v", status, body)
	}
	none := strings.Replace(dry, `"generic"`, `"npm"`, 1)
	_, err = api.CreateBundleVersion(ctx, createRequest(t, none, params{DryRun: &yes}))
	wantAnswer(t, err, http.StatusNotFound, "Source artifacts not found")
	if _, err := store.Versions().Get(t.Context(), model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "7.0.0"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a dry run left a record (%v)", err)
	}

	_, err = api.CreateBundleVersion(ctx, createRequest(t, validCreate, params{}))
	wantAnswer(t, err, http.StatusConflict, "Release Bundle version already exists: release-bundles-v2/app/1.0.0")
	other := strings.Replace(validCreate, "1.0.0", "2.0.0", 1)
	_, err = api.CreateBundleVersion(ctx, createRequest(t, other, params{XJFrogSigningKeyName: str("nope")}))
	wantAnswer(t, err, http.StatusNotFound, "Key-pair nope not found")
	if _, err := store.Versions().Get(t.Context(), model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "2.0.0"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unknown key pair left a record (%v)", err)
	}
	wrong := strings.Replace(strings.Replace(validCreate, "1.0.0", "3.0.0", 1), `"sha256":"sha-a"`, `"sha256":"sha-b"`, 1)
	_, err = api.CreateBundleVersion(ctx, createRequest(t, wrong, params{}))
	wantAnswer(t, err, http.StatusBadRequest, "Invalid source artifact: libs-local/app/a.txt; mismatched checksums")
}

// TestUnitLifecycleStatus: the status read answers a version's status, with
// its messages when it has any, from the storing repository the query
// names; an unknown version is the captured 404; a caller without Read is
// refused the same way for a version that exists and for one that does
// not; and a fault names no cause.
func TestUnitLifecycleStatus(t *testing.T) {
	api, store, _ := newBundles(t)
	ctx := adminCaller(t)
	str := func(s string) *string { return &s }
	for _, v := range []model.Version{
		{Key: model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "1.0.0"}, Status: model.VersionCompleted},
		{
			Key:    model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "2.0.0"},
			Status: model.VersionFailed, Messages: []string{"Source artifacts not found", "another"},
		},
		{Key: model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "3.0.0"}, Status: model.VersionStarted},
		{Key: model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "4.0.0"}, Status: model.VersionDeleting},
		{
			Key:    model.VersionKey{Repository: "release-bundles-v2", Name: "app", Version: "5.0.0"},
			Status: model.VersionDeleting, Messages: []string{"Source artifacts not found"},
		},
	} {
		if err := store.Versions().Create(t.Context(), v); err != nil {
			t.Fatal(err)
		}
	}
	request := func(version string, p lifecyclegen.GetBundleVersionStatusParams) lifecyclegen.GetBundleVersionStatusRequestObject {
		return lifecyclegen.GetBundleVersionStatusRequestObject{Name: "app", Version: version, Params: p}
	}
	type params = lifecyclegen.GetBundleVersionStatusParams
	for name, c := range map[string]struct {
		version string
		params  params
		want    string
	}{
		"completed":                      {"1.0.0", params{}, `{"status":"COMPLETED"}`},
		"failed":                         {"2.0.0", params{}, `{"messages":[{"text":"Source artifacts not found"},{"text":"another"}],"status":"FAILED"}`},
		"in a project":                   {"3.0.0", params{Project: str("alpha")}, `{"status":"STARTED"}`},
		"by its repository":              {"3.0.0", params{RepositoryKey: str("alpha-release-bundles-v2")}, `{"status":"STARTED"}`},
		"the default project":            {"1.0.0", params{Project: str("default")}, `{"status":"COMPLETED"}`},
		"being deleted":                  {"4.0.0", params{}, `{"status":"DELETING"}`},
		"a failed version being deleted": {"5.0.0", params{}, `{"messages":[{"text":"Source artifacts not found"}],"status":"DELETING"}`},
	} {
		got, err := api.GetBundleVersionStatus(ctx, request(c.version, c.params))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rec := httptest.NewRecorder()
		if err := got.VisitGetBundleVersionStatusResponse(rec); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != c.want {
			t.Fatalf("%s: %d %s, want %s", name, rec.Code, rec.Body, c.want)
		}
	}

	_, err := api.GetBundleVersionStatus(ctx, request("3.0.0", params{}))
	wantAnswer(t, err, http.StatusNotFound, "Record not found, repository: release-bundles-v2, name: app, version: 3.0.0")
	_, err = api.GetBundleVersionStatus(ctx, request("1.0.0", params{Project: str("alpha")}))
	wantAnswer(t, err, http.StatusNotFound, "Record not found, repository: alpha-release-bundles-v2, name: app, version: 1.0.0")

	nobody := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "bob"}, &accessapitest.Decider{})
	for _, version := range []string{"1.0.0", "9.9.9"} {
		_, err := api.GetBundleVersionStatus(nobody, request(version, params{}))
		wantAnswer(t, err, http.StatusForbidden, "")
	}
	if _, err := api.GetBundleVersionStatus(t.Context(), request("1.0.0", params{})); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("no caller: %v, want 401", err)
	}
	_, err = LifecycleAPI{}.GetBundleVersionStatus(ctx, request("1.0.0", params{}))
	wantAnswer(t, err, http.StatusNotImplemented, "")

	api.Bundles.Store = failingVersions{Store: store}
	_, err = api.GetBundleVersionStatus(ctx, request("1.0.0", params{}))
	wantAnswer(t, err, http.StatusInternalServerError, "internal error")
}

// TestUnitLifecycleCreateBindingError: the refusal a create gets while its
// request is bound, for a body that is not JSON, has the captured text; a
// body that is too large or too slow, a typed refusal, a parameter's error,
// any other error and every other route's errors reach the next handler
// unchanged.
func TestUnitLifecycleCreateBindingError(t *testing.T) {
	var seen error
	handler := CreateBindingError(func(_ http.ResponseWriter, _ *http.Request, err error) { seen = err })
	create := httptest.NewRequest(http.MethodPost, "/lifecycle/api/v2/release_bundle?async=maybe", nil)
	decode := fmt.Errorf("can't decode JSON body: %w", errors.New("unexpected end of JSON input"))
	format := func(name string) error {
		return &lifecyclegen.InvalidParamFormatError{ParamName: name, Err: errors.New("not a boolean")}
	}
	tooLarge := fmt.Errorf("can't decode JSON body: %w", &http.MaxBytesError{Limit: 1})
	tooSlow := fmt.Errorf("can't decode JSON body: %w", &httpkit.BodyTimeoutError{After: time.Second})
	typed := fmt.Errorf("can't decode JSON body: %w", apierror.New(http.StatusTeapot, "typed"))
	other := errors.New("another failure")

	for name, c := range map[string]struct {
		err    error
		status int
		text   string
	}{
		"a body that is not JSON": {decode, 400, "An error has occurred while attempting to parse the sent JSON"},
	} {
		handler(httptest.NewRecorder(), create, c.err)
		var got *apierror.Error
		if !errors.As(seen, &got) || got.Status != c.status || got.Message != c.text {
			t.Errorf("%s: %v, want %d %q", name, seen, c.status, c.text)
		}
	}
	for name, err := range map[string]error{
		"a body too large": tooLarge, "a body too slow": tooSlow, "a typed refusal": typed,
		"another parameter": format("project"), "a boolean parameter": format("async"), "another failure": other,
	} {
		handler(httptest.NewRecorder(), create, err)
		if !errors.Is(seen, err) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("%s: %v reached the next handler as %v", name, err, seen)
		}
	}
	for name, r := range map[string]*http.Request{
		"another method":       httptest.NewRequest(http.MethodGet, "/lifecycle/api/v2/release_bundle", nil),
		"another route":        httptest.NewRequest(http.MethodPost, "/lifecycle/api/v2/release_bundle/records/app/1/tag", nil),
		"another route's POST": httptest.NewRequest(http.MethodPost, "/lifecycle/api/v2/promotion/app/1", nil),
	} {
		for _, err := range []error{decode, format("async")} {
			handler(httptest.NewRecorder(), r, err)
			if !errors.Is(seen, err) || errors.Is(seen, errMalformedJSON) {
				t.Errorf("%s: %v reached the next handler as %v", name, err, seen)
			}
		}
	}
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/lifecycle/api/v2/release_bundle/", nil), decode)
	if !errors.Is(seen, errMalformedJSON) {
		t.Errorf("the create route with a trailing slash: %v", seen)
	}
	// A promotion is bound as a create is, with or without the slash.
	for _, path := range []string{"/lifecycle/api/v2/promotion/records/app/1", "/lifecycle/api/v2/promotion/records/app/1/"} {
		handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil), decode)
		if !errors.Is(seen, errMalformedJSON) {
			t.Errorf("a promotion at %s that is not JSON: %v", path, seen)
		}
		handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil), tooLarge)
		if !errors.Is(seen, tooLarge) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("a promotion at %s that is too large: %v", path, seen)
		}
	}
	// An update is bound as a create is. A finalize and a delete of a
	// version read no body here, so nothing of theirs is rewritten.
	update := httptest.NewRequest(http.MethodPatch, "/lifecycle/api/v2/release_bundle", nil)
	handler(httptest.NewRecorder(), update, decode)
	if !errors.Is(seen, errMalformedJSON) {
		t.Errorf("an update that is not JSON: %v", seen)
	}
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/lifecycle/api/v2/release_bundle/app/1/finalize", nil),
		httptest.NewRequest(http.MethodDelete, "/lifecycle/api/v2/release_bundle/records/app/1", nil),
	} {
		handler(httptest.NewRecorder(), r, decode)
		if !errors.Is(seen, decode) || errors.Is(seen, errMalformedJSON) {
			t.Errorf("%s %s: the error reached the next handler as %v", r.Method, r.URL.Path, seen)
		}
	}
}

// TestUnitLifecycleCreateSources: the handler passes each source on as the
// request gave it. A build's start is read from the build-info form and
// from epoch milliseconds, and an empty one means the latest run; a source
// bundle's repository comes from repository_key, then project_key, then
// the member jf names project, then the default; a skip flag of an item is
// kept apart from the request's, so the service can tell unset from false;
// and the list form gives one item per member, in order.
func TestUnitLifecycleCreateSources(t *testing.T) {
	api := LifecycleAPI{}
	parse := func(body string) bundlev2.CreateRequest {
		t.Helper()
		in, err := api.createRequest(createRequest(t, body, lifecyclegen.CreateBundleVersionParams{}))
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return in
	}
	in := parse(`{"release_bundle_name":"app","release_bundle_version":"1","skip_docker_manifest_resolution":true,
		"source_type":"builds","source":{"builds":[
		{"build_name":"b","build_number":"1","build_started":"2026-12-30T19:24:33.091+0100","build_repository":"p1-build-info","include_dependencies":true},
		{"build_name":"b","build_number":"2","build_started":"1798654173091"},
		{"build_name":"b","build_number":"3","build_started":""}]}}`)
	at := time.Date(2026, 12, 30, 18, 24, 33, 91_000_000, time.UTC)
	builds := in.Items[0].Builds
	if len(in.Items) != 1 || in.Items[0].Type != bundlev2.TypeBuilds || len(builds) != 3 ||
		!builds[0].Started.Equal(at) || builds[0].Repository != "p1-build-info" || !builds[0].Dependencies ||
		builds[1].Started.UnixMilli() != 1798654173091 || builds[1].Repository != "" || builds[1].Dependencies ||
		!builds[2].Started.IsZero() || builds[2].Number != "3" {
		t.Fatalf("builds %+v", in.Items)
	}
	if !in.Items[0].SkipManifestResolution {
		t.Fatalf("the skip flag beside source_type is lost: %+v", in)
	}

	in = parse(`{"release_bundle_name":"app","release_bundle_version":"1","skip_oci_manifest_resolution":true,
		"source_type":"release_bundles","source":{"release_bundles":[
		{"release_bundle_name":"a","release_bundle_version":"1"},
		{"release_bundle_name":"a","release_bundle_version":"2","project_key":"p1"},
		{"release_bundle_name":"a","release_bundle_version":"3","project":"p2"},
		{"release_bundle_name":"a","release_bundle_version":"4","project_key":"p1","project":"p2"},
		{"release_bundle_name":"a","release_bundle_version":"5","project_key":"p1","repository_key":"mine"},
		{"release_bundle_name":"a","release_bundle_version":"6","project_key":"default"}]}}`)
	var from []string
	for _, b := range in.Items[0].ReleaseBundles {
		from = append(from, b.Repository+"/"+b.Name+"/"+b.Version)
	}
	want := []string{
		"release-bundles-v2/a/1", "p1-release-bundles-v2/a/2", "p2-release-bundles-v2/a/3", "p1-release-bundles-v2/a/4",
		"mine/a/5", "release-bundles-v2/a/6",
	}
	if strings.Join(from, " ") != strings.Join(want, " ") || in.Items[0].SkipManifestResolution {
		t.Fatalf("source bundles %q, want %q (%+v)", from, want, in)
	}

	in = parse(`{"release_bundle_name":"app","release_bundle_version":"1","skip_docker_manifest_resolution":true,"sources":[
		{"source_type":"packages","packages":[{"package_name":"p","package_version":"1.0.0","package_type":"npm","repository_key":"npm-local"}],
		 "skip_docker_manifest_resolution":false,"skip_oci_manifest_resolution":true},
		{"source_type":"aql","aql":"items.find()","skip_docker_manifest_resolution":true},
		{"source_type":"artifacts","artifacts":[{"path":"libs-local/app/a.txt","sha256":"sha-a"}]},
		{"source_type":"builds","builds":[{"build_name":"b","build_number":"1"}]},
		{"source_type":"release_bundles","release_bundles":[{"release_bundle_name":"a","release_bundle_version":"1"}]}]}`)
	if len(in.Items) != 5 {
		t.Fatalf("items %+v", in.Items)
	}
	first := in.Items[0]
	if first.Type != bundlev2.TypePackages || len(first.Packages) != 1 ||
		first.Packages[0] != (bundlev2.SourcePackageRef{Repository: "npm-local", Type: "npm", Name: "p", Version: "1.0.0"}) ||
		first.SkipManifestResolution {
		t.Fatalf("the packages item is %+v", first)
	}
	if in.Items[1].AQL != "items.find()" || !in.Items[1].SkipManifestResolution ||
		in.Items[2].Artifacts[0] != (bundlev2.SourceArtifact{Path: "libs-local/app/a.txt", SHA256: "sha-a"}) ||
		in.Items[3].Builds[0].Name != "b" ||
		in.Items[3].SkipManifestResolution ||
		in.Items[4].ReleaseBundles[0].Version != "1" {
		t.Fatalf("items %+v", in.Items)
	}
}
