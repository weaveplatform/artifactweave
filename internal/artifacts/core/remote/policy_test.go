package remote_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/upstreamtest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

type policyWorld struct {
	t      *testing.T
	db     *inmem.Store
	blobs  blob.Store
	clock  *fakeupstream.Clock
	up     *fakeupstream.Server
	p      *remote.Policy
	pool   interface{ Remove(string) }
	c      repo.Config
	permit source.Permit
}

func policyFixture(t *testing.T) *policyWorld {
	t.Helper()
	return policyFixtureOn(t, inmem.New())
}

// policyFixtureOn is policyFixture over db.
func policyFixtureOn(t *testing.T, db *inmem.Store) *policyWorld {
	t.Helper()
	clock := fakeupstream.NewClock(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	up := fakeupstream.New(t, fakeupstream.Options{Now: clock.Now})
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := *repo.Defaults(&repo.Config{Key: "remote", Class: repo.Remote, PackageType: repo.Generic, URL: up.URL})
	c.RetrievalCachePeriodSecs = ptr(30)
	c.MissedRetrievalCachePeriodSecs = ptr(5)
	if err = db.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	identity, err := db.RemoteCache().Source(t.Context(), c.Key)
	if err != nil {
		t.Fatal(err)
	}
	pool := upstreamtest.NewPool(t)
	p := &remote.Policy{
		Store: db,
		Blobs: blobs,
		Items: &item.Service{Store: db, Blobs: blobs, Now: clock.Now},
		Pool:  pool,
		Now:   clock.Now,
		Key: []byte(
			"test-only-query-identity",
		),
		Options: func(context.Context, repo.Config) (remote.Options, error) {
			return remote.Options{Revision: "credential-1"}, nil
		},
	}
	return &policyWorld{
		t:     t,
		db:    db,
		blobs: blobs,
		clock: clock,
		up:    up,
		p:     p,
		pool:  pool,
		c:     c,
		permit: source.Permit{
			Identity:               identity,
			Intent:                 source.RetrievalIntentMayFetch,
			UpstreamNetworkAllowed: true,
		},
	}
}

// request reads path as an administrator, who may fill the cache
// (source.AuthorizeFill); a test of a caller who may not sets Access.
func (w *policyWorld) request(path string, kind source.ResourceKind) source.Request {
	return source.Request{
		Repo:     w.c,
		Subject:  accessapi.Subject{Name: "admin"},
		Access:   &accessapitest.Decider{Admin: true},
		Resource: source.Resource{Kind: kind, Path: path, Method: "GET"},
	}
}

func (w *policyWorld) read(q source.Request) (source.Result, error) {
	return w.p.Read(w.t.Context(), q, w.permit)
}

func (w *policyWorld) bytes(result source.Result) string {
	w.t.Helper()
	var r io.ReadCloser
	if result.Stream != nil {
		r = result.Stream.Body
	} else {
		var err error
		r, _, err = w.blobs.Open(w.t.Context(), result.Item.Actual.SHA256)
		if err != nil {
			w.t.Fatal(err)
		}
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

func (w *policyWorld) mustRead(q source.Request, want string) source.Result {
	w.t.Helper()
	r, err := w.read(q)
	if err != nil {
		w.t.Fatal(err)
	}
	if got := w.bytes(r); got != want {
		w.t.Fatalf("got %q want %q", got, want)
	}
	return r
}

func TestAccPolicyUniqueCacheOnlyOfflineAndNoStore(t *testing.T) {
	w := policyFixture(t)
	w.up.Set("/file.txt", fakeupstream.Resource{Body: []byte("original")})
	q := w.request("file.txt", source.ResourceKindArtifact)
	w.mustRead(q, "original") // R1
	w.clock.Advance(24 * time.Hour)
	w.up.Set("/file.txt", fakeupstream.Resource{Body: []byte("changed")})
	w.mustRead(q, "original") // R2
	if w.up.Count("", "") != 2 {
		t.Fatal(w.up.Requests())
	}
	cachePermit := w.permit
	cachePermit.Intent = source.RetrievalIntentCacheOnly
	cachePermit.UpstreamNetworkAllowed = false
	r, err := w.p.Read(t.Context(), q, cachePermit)
	if err != nil || w.bytes(r) != "original" {
		t.Fatal(err)
	} // R8
	missing := w.request("missing", source.ResourceKindArtifact)
	if _, err = w.p.Read(t.Context(), missing, cachePermit); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	q.Repo.Offline = ptr(true)
	q.Repo.HardFail = ptr(true)
	w.mustRead(q, "original") // R9
	q.Repo.Offline = ptr(false)
	q.Repo.StoreArtifactsLocally = ptr(false)
	w.mustRead(q, "changed")
	w.mustRead(q, "changed") // R13
	if w.up.Count("GET", "/file.txt") != 3 {
		t.Fatal(w.up.Requests())
	}
	kept, err := w.db.Items().Get(t.Context(), w.c.Key, true, "file.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := w.blobs.Open(t.Context(), kept.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(b)
	b.Close()
	if string(content) != "original" {
		t.Fatal("no-store replaced prior cache")
	}
}

func TestAccPolicyMetadataRevalidationAndNegativeExpiry(t *testing.T) {
	w := policyFixture(t)
	w.up.Set(
		"/index.json",
		fakeupstream.Resource{
			Body:   []byte(`{"version":1}`),
			ETag:   `"v1"`,
			Header: http.Header{"Content-Type": {"application/json"}},
		},
	)
	q := w.request("index.json", source.ResourceKindMetadata)
	w.mustRead(q, `{"version":1}`) // R3
	w.mustRead(q, `{"version":1}`) // R4
	if w.up.Count("", "") != 2 {
		t.Fatal(w.up.Requests())
	}
	w.clock.Advance(30 * time.Second)
	w.mustRead(q, `{"version":1}`) // R5, HEAD304
	if w.up.Count("HEAD", "") != 2 || w.up.Count("GET", "") != 1 {
		t.Fatal(w.up.Requests())
	}
	w.up.Set(
		"/index.json",
		fakeupstream.Resource{
			Body:   []byte(`{"version":2}`),
			ETag:   `"v2"`,
			Header: http.Header{"Content-Type": {"application/json"}},
		},
	)
	w.clock.Advance(30 * time.Second)
	w.mustRead(q, `{"version":2}`)
	missing := w.request("new.txt", source.ResourceKindArtifact)
	if _, err := w.read(missing); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	w.up.Set("/new.txt", fakeupstream.Resource{Body: []byte("arrived")})
	if _, err := w.read(missing); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	} // R7
	if w.up.Count("HEAD", "/new.txt") != 1 {
		t.Fatal(w.up.Requests())
	}
	w.clock.Advance(5 * time.Second)
	w.mustRead(missing, "arrived")
	if w.up.Count("HEAD", "/new.txt") != 2 {
		t.Fatal(w.up.Requests())
	}
}

func TestAccPolicyFailureClassesPreserveGoodMetadata(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		hard     bool
		expected int
	}{
		{"temporary stale", 503, false, 200},
		{"temporary hard", 503, true, 200},
		{"auth denied", 401, false, 401},
		{"forbidden", 403, false, 403},
		{"throttled stale", 429, false, 200},
		{"throttled hard", 429, true, 200},
		{"origin missing retained copy", 404, false, 200},
		{"origin missing hard retained copy", 404, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := policyFixture(t)
			w.up.Set("/meta.txt", fakeupstream.Resource{Body: []byte("good"), ETag: `"old"`})
			q := w.request("meta.txt", source.ResourceKindMetadata)
			q.Resource.RepositoryFile = true
			q.Repo.HardFail = ptr(tc.hard)
			w.mustRead(q, "good")
			w.clock.Advance(31 * time.Second)
			w.up.Set(
				"/meta.txt",
				fakeupstream.Resource{Status: tc.status, Body: []byte("secret upstream error")},
			)
			r, err := w.read(q)
			if tc.expected == 200 {
				if err != nil || w.bytes(r) != "good" {
					t.Fatal(err)
				}
			} else if tc.expected == 404 {
				if !errors.Is(err, kernel.ErrNotFound) {
					t.Fatal(err)
				}
			} else {
				var f *source.HTTPError
				if !errors.As(err, &f) || f.Status != tc.expected ||
					strings.Contains(err.Error(), "secret") {
					t.Fatal(err)
				}
			}
			entry, err := w.db.RemoteCache().Read(t.Context(), w.p.CacheKey(q, "credential-1"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == http.StatusNotFound {
				if !entry.ValidatedAt.Equal(w.clock.Now()) || !entry.NegativeUntil.IsZero() {
					t.Fatal("origin miss did not unexpire retained file", entry)
				}
			} else if !entry.ValidatedAt.Equal(w.clock.Now().Add(-31 * time.Second)) {
				t.Fatal("failure refreshed clock")
			}
		})
	}
}

func TestAccPolicyConcurrentMissCancellationAndIsolation(t *testing.T) {
	w := policyFixture(t)
	barrier := new(fakeupstream.Barrier)
	w.up.Set(
		"/file.txt",
		fakeupstream.Resource{
			Body:  []byte("complete"),
			Fault: fakeupstream.Fault{BeforeBody: barrier},
		},
	)
	q := w.request("file.txt", source.ResourceKindArtifact)
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := w.p.Read(ctx, q, w.permit); first <- err }()
	<-barrier.Reached()
	second := make(chan error, 1)
	go func() { _, err := w.read(q); second <- err }()
	key := w.p.FlightKey(w.p.CacheKey(q, "credential-1"), w.permit.Identity)
	waitFor(t, func() bool { return w.p.FlightWaiters(key) == 2 })
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	barrier.Release()
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if w.up.Count("HEAD", "") != 1 || w.up.Count("GET", "") != 1 {
		t.Fatal(w.up.Requests())
	} // R14
	w.p.Options = func(context.Context, repo.Config) (remote.Options, error) {
		return remote.Options{Revision: "credential-2"}, nil
	}
	w.up.Set("/file.txt", fakeupstream.Resource{Body: []byte("new credential content")})
	w.mustRead(q, "new credential content")
	if w.up.Count("GET", "") != 2 {
		t.Fatal("credential revisions shared cache")
	}
}

// A repository that stores nothing fetches each read on its own and keeps
// no entry. An upstream Cache-Control: no-store on the same file does not
// stop a storing repository from keeping it: 6.20's remote fetch never reads
// the upstream's Cache-Control, and a 7.x remote over a 7.x upstream, which
// sends no-store on manifests and metadata, still caches them (RTFACT-30785).
func TestAccPolicyNoStoreLeavesNoEntriesAndUpstreamNoStoreIsKept(t *testing.T) {
	w := policyFixture(t)
	w.up.Set(
		"/private.txt",
		fakeupstream.Resource{
			Body:   []byte("private"),
			Header: http.Header{"Cache-Control": {"no-store"}},
		},
	)
	q := w.request("private.txt", source.ResourceKindArtifact)
	q.Repo.StoreArtifactsLocally = ptr(false)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			r, err := w.read(q)
			if err != nil {
				t.Error(err)
				return
			}
			if w.bytes(r) != "private" {
				t.Error("body")
			}
		})
	}
	wg.Wait()
	if w.up.Count("GET", "") != 3 {
		t.Fatal(w.up.Requests())
	}
	if _, err := w.db.Items().
		Get(t.Context(), w.c.Key, true, "private.txt"); !errors.Is(
		err,
		kernel.ErrNotFound,
	) {
		t.Fatal(err)
	}
	if _, err := w.db.RemoteCache().
		Read(t.Context(), w.p.CacheKey(q, "credential-1")); !errors.Is(
		err,
		kernel.ErrNotFound,
	) {
		t.Fatal("no-store cache record", err)
	}
	q.Repo.StoreArtifactsLocally = ptr(true)
	w.mustRead(q, "private")
	if _, err := w.db.Items().Get(t.Context(), w.c.Key, true, "private.txt"); err != nil {
		t.Fatal("upstream no-store not kept", err)
	}
	calls := w.up.Count("GET", "")
	w.mustRead(q, "private")
	if w.up.Count("GET", "") != calls {
		t.Fatal("a kept no-store answer fetched again", w.up.Requests())
	}
}

func TestAccPolicyAdapterTargetsAndPreparation(t *testing.T) {
	w := policyFixture(t)
	w.up.Set("/actual/file.txt", fakeupstream.Resource{Body: []byte("first")})
	w.up.Set("/different/file.txt", fakeupstream.Resource{Body: []byte("second")})
	q := w.request("canonical/file.txt", source.ResourceKindArtifact)
	q.Resource.UpstreamPath = "actual/file.txt"
	prepared := 0
	w.p.PrepareUpload = func(ctx context.Context, got source.Request, _ source.Permit, _ remote.Options, u *item.CacheUpload) error {
		prepared++
		outside := false
		w.db.AfterCommit(ctx, func() { outside = true })
		if !outside || got.Resource.Path != "canonical/file.txt" ||
			u.Token.Key.Path != got.Resource.Path {
			t.Fatal("lost canonical path or preparation in SQL")
		}
		return nil
	}
	result := w.mustRead(q, "first")
	if result.Item.FullPath() != q.Resource.Path || prepared != 1 {
		t.Fatal(result, prepared)
	}
	w.mustRead(q, "first")
	if prepared != 1 {
		t.Fatal("warm lookup prepared upstream")
	}
	q.Resource.UpstreamPath = "different/file.txt"
	w.mustRead(q, "second")
	if prepared != 2 {
		t.Fatal("target identity reused previous bytes")
	}
	oldKey := w.p.CacheKey(q, "credential-1")
	q.Resource.Checksums.SHA256 = strings.Repeat("0", 64)
	if w.p.CacheKey(q, "credential-1") == oldKey {
		t.Fatal("pin absent from identity")
	}
	if _, err := w.read(q); err == nil {
		t.Fatal("mismatching pin admitted")
	}
	q.Repo.Offline = ptr(true)
	if _, err := w.read(q); err == nil {
		t.Fatal("offline bytes violated metadata pin")
	}
	q.Resource.Checksums = result.Item.Actual
	if _, err := w.read(q); err == nil {
		t.Fatal("offline bytes reused replaced representation")
	}
	q.Resource.Checksums = kernel.Checksums{SHA256: "invalid"}
	if _, err := w.read(q); err == nil {
		t.Fatal("invalid offline pin accepted")
	}
	q.Resource.Checksums = kernel.Checksums{}
	w.mustRead(q, "second")
	q.Resource.ExternalURL = w.up.URL + "/other"
	q.Resource.UpstreamPath = ""
	if w.p.CacheKey(q, "credential-1") == oldKey {
		t.Fatal("URL absent from identity")
	}
	r := remote.TransportRequest(q, model.RemoteCacheEntry{})
	if r.ExternalURL != q.Resource.ExternalURL || r.Path != "" || r.Query != "" || r.Management {
		t.Fatal(r)
	}
	q.Resource.PullStorage = true
	if !remote.TransportRequest(q, model.RemoteCacheEntry{}).Management {
		t.Fatal("a pull storage read kept the artifact HEAD preflight")
	}
}

func TestAccPolicyAdapterPreparationFailureAndFence(t *testing.T) {
	w := policyFixture(t)
	w.up.Set("/file.txt", fakeupstream.Resource{Body: []byte("body")})
	q := w.request("file.txt", source.ResourceKindArtifact)
	w.p.PrepareUpload = func(context.Context, source.Request, source.Permit, remote.Options, *item.CacheUpload) error {
		return item.ErrBadChecksum
	}
	if _, err := w.read(q); err == nil {
		t.Fatal("preparation failure ignored")
	}
	if _, err := w.db.Items().
		Get(t.Context(), q.Repo.Key, true, q.Resource.Path); !errors.Is(
		err,
		kernel.ErrNotFound,
	) {
		t.Fatal("failure published", err)
	}
	w.p.PrepareUpload = func(context.Context, source.Request, source.Permit, remote.Options, *item.CacheUpload) error {
		w.p.CheckCurrent = func(context.Context, remote.Store, source.Request, source.Permit, string) error {
			return source.ErrDenied
		}
		return nil
	}
	if _, err := w.read(q); !errors.Is(err, source.ErrDenied) {
		t.Fatal("post-preparation authority fence missing", err)
	}
}

func TestUnitPolicyDefaultCacheIdentityIsStable(t *testing.T) {
	w := policyFixture(t)
	q := w.request("file.txt", source.ResourceKindArtifact)
	q.Resource.Query, q.Resource.Accept = "ignored=true", "application/octet-stream"
	old, err := json.Marshal(
		[]any{
			q.Resource.Kind,
			q.Resource.Mutable,
			q.Resource.EscapedPath,
			q.Resource.Variant,
			q.Resource.Accept,
			"",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, w.p.Key)
	_, _ = mac.Write(old)
	if w.p.CacheKey(q, "credential").Variant != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("existing generic identity changed")
	}
}

func TestUnitPolicyMIMEAlternativesParticipateInIdentity(t *testing.T) {
	w := policyFixture(t)
	q := w.request("index", source.ResourceKindMetadata)
	before := w.p.CacheKey(q, "revision")
	q.Resource.ExpectedContentTypes = []string{"text/html", "application/json"}
	after := w.p.CacheKey(q, "revision")
	if before == after {
		t.Fatal("MIME contract omitted from identity")
	}
	q.Resource.ExpectedContentTypes = []string{"text/html"}
	if w.p.CacheKey(q, "revision") == after {
		t.Fatal("MIME alternatives not pinned")
	}
}

// TestUnitFreshIsTheReadRule (#1535): Fresh judges a cached entry as Read
// does before it revalidates it, so a walk through a virtual repository
// that judges a remote member's copy by it expires the copy when a direct
// read does.
func TestUnitFreshIsTheReadRule(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	content := blob.Blob{Checksums: kernel.Checksums{SHA256: "ab"}}
	hour := 3600
	for _, tc := range []struct {
		name  string
		c     repo.Config
		e     model.RemoteCacheEntry
		fresh bool
	}{
		{"unique never expires", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteUnique, Blob: content, ValidatedAt: now.Add(-1000 * time.Hour),
		}, true},
		{"unique the upstream says to validate", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteUnique, Blob: content, ValidatedAt: now, CacheControl: "no-cache",
		}, false},
		{"mutable within the default period", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteMetadata, Blob: content, ValidatedAt: now.Add(-119 * time.Minute),
		}, true},
		{"mutable past the default period", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteMetadata, Blob: content, ValidatedAt: now.Add(-121 * time.Minute),
		}, false},
		{
			"mutable past the remote's period",
			repo.Config{RetrievalCachePeriodSecs: &hour},
			model.RemoteCacheEntry{
				Kind: model.RemoteMutable, Blob: content, ValidatedAt: now.Add(-61 * time.Minute),
			},
			false,
		},
		{"mutable past a shorter max-age", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteMutable, Blob: content, ValidatedAt: now.Add(-2 * time.Minute),
			CacheControl: "max-age=60",
		}, false},
		{"no content", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteUnique, ValidatedAt: now,
		}, false},
		{"a recorded miss", repo.Config{}, model.RemoteCacheEntry{
			Kind: model.RemoteUnique, Blob: content, ValidatedAt: now, NegativeUntil: now.Add(time.Hour),
		}, false},
	} {
		if got := remote.Fresh(tc.c, tc.e, now); got != tc.fresh {
			t.Errorf("%s: fresh %v, want %v", tc.name, got, tc.fresh)
		}
	}
}

// TestUnitPolicyReadsEvidenceAsAnItem: a cache-only read of an evidence
// file answers the item the server wrote, though it has no retrieval
// entry and the request takes it for metadata, and a file the cache does
// not hold is not found; neither reaches the upstream (P23 LIFE-01b,
// #2783).
func TestUnitPolicyReadsEvidenceAsAnItem(t *testing.T) {
	w := policyFixture(t)
	const doc = ".evidence/aa/bb/slsa-1.json"
	if err := w.p.Items.PutEvidence(t.Context(), w.c, artapi.EvidenceFile{
		Path: doc, Content: []byte(`{"evidence":true}`), CreatedBy: "server",
	}); err != nil {
		t.Fatal(err)
	}
	permit := w.permit
	permit.Intent, permit.UpstreamNetworkAllowed = source.RetrievalIntentCacheOnly, false
	for _, kind := range []source.ResourceKind{source.ResourceKindArtifact, source.ResourceKindMetadata} {
		q := w.request(doc, kind)
		q.CacheOnly = true
		result, err := w.p.Read(t.Context(), q, permit)
		if err != nil || result.Item == nil || w.bytes(result) != `{"evidence":true}` {
			t.Errorf("a cache-only read of the evidence file as kind %d: %+v, %v", kind, result, err)
		}
		q.Resource.Path = ".evidence/aa/bb/none.json"
		if _, err := w.p.Read(t.Context(), q, permit); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a cache-only read of an evidence file the cache lacks, as kind %d: %v", kind, err)
		}
	}
	if n := w.up.Count("", ""); n != 0 {
		t.Errorf("the reads sent %d requests upstream: %v", n, w.up.Requests())
	}
}
