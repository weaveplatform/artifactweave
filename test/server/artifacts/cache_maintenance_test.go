package artifacts_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestAccCacheMaintenancePermissionsAndAliases(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	c, err := w.db.Repos().Get(ctx, "up")
	if err != nil {
		t.Fatal(err)
	}
	svc := &item.Service{Store: w.db, Blobs: w.blobs, Formats: ecosystem.For}
	entries := map[string]artmodel.RemoteCacheEntry{}
	for p, kind := range map[string]artmodel.RemoteKind{"allowed/index": artmodel.RemoteMetadata, "allowed/a.jar": artmodel.RemoteUnique, "outside/index": artmodel.RemoteMetadata} {
		key := artmodel.RemoteCacheKey{RepoKey: c.Key, Path: p}
		token, err := w.db.RemoteCache().Begin(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		out, err := svc.Cache(
			ctx,
			item.CacheUpload{
				Token:  token,
				Repo:   c,
				Kind:   kind,
				Body:   strings.NewReader("bytes"),
				Length: 5,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		entries[p] = out.Entry
	}
	if err = w.db.Permissions().
		Create(ctx, accesstest.Permission{Name: "cache-maintenance", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Actions: accesstest.Grants{Users: map[string]api.Actions{"user": api.ActionManage}}, Targets: map[string]accesstest.Target{"up": {Include: []string{"allowed/**"}}}}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user, path string
		status     int
	}{
		{"", "/artifactory/api/zap/up-cache/allowed", http.StatusUnauthorized},
		{"reader", "/artifactory/api/zap/up-cache/allowed", http.StatusForbidden},
		{"user", "/artifactory/api/zap/up-cache/outside", http.StatusForbidden},
		{"admin", "/artifactory/api/zap/up/allowed", http.StatusBadRequest},
		{"user", "/artifactory/api/zap/up-cache/allowed", http.StatusOK},
	} {
		headers := map[string]string{}
		if tc.user != "" {
			headers = support.Basic(tc.user, "pw")
		}
		wantStatus(t, support.DoWithBody(t, w.h, http.MethodPost, tc.path, headers, support.UnreadBody(t)), tc.status)
	}
	meta, err := w.db.RemoteCache().Read(ctx, entries["allowed/index"].Token.Key)
	if err != nil || !meta.ValidatedAt.IsZero() {
		t.Fatal("metadata not expired", err)
	}
	for _, p := range []string{"allowed/a.jar", "outside/index"} {
		e, err := w.db.RemoteCache().Read(ctx, entries[p].Token.Key)
		if err != nil || e.Token != entries[p].Token {
			t.Fatal("zap exceeded scope", p, err)
		}
	}
	wantStatus(
		t,
		w.do(http.MethodGet, "/artifactory/up-cache/allowed/a.jar", "reader", ""),
		http.StatusOK,
	)
	// Delete-only authorization is also sufficient, and a confirmed miss can
	// be removed through either remote name without needing a stored item.
	if err = w.db.Permissions().
		Create(ctx, accesstest.Permission{Name: "cache-delete", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Actions: accesstest.Grants{Users: map[string]api.Actions{"deployer": api.ActionDelete}}, Targets: map[string]accesstest.Target{"up": {Include: []string{"allowed/**"}}}}}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(
		t,
		w.do(http.MethodPost, "/artifactory/api/zap/up-cache/allowed", "deployer", ""),
		http.StatusOK,
	)
	for _, alias := range []string{"up", "up-cache"} {
		key := artmodel.RemoteCacheKey{RepoKey: c.Key, Path: "allowed/missing"}
		token, err := w.db.RemoteCache().Begin(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.db.RemoteCache().Negative(ctx, token, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		wantStatus(
			t,
			w.do(http.MethodDelete, "/artifactory/"+alias+"/allowed/missing", "reader", ""),
			http.StatusForbidden,
		)
		wantStatus(
			t,
			w.do(http.MethodDelete, "/artifactory/"+alias+"/allowed/missing", "deployer", ""),
			http.StatusNoContent,
		)
		if _, err = w.db.RemoteCache().Read(ctx, key); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("negative remained", err)
		}
	}
}

func TestAccCacheMaintenanceHTTPNegativeRediscovery(t *testing.T) {
	up := fakeupstream.New(t, fakeupstream.Options{})
	w := newItemWorld(t, false, func(c *Config) {
		pool := new(upstream.Pool)
		t.Cleanup(pool.Close)
		policy := &remote.Policy{
			Store: c.Store,
			Blobs: c.Blobs,
			Items: &item.Service{Store: c.Store, Blobs: c.Blobs, Formats: ecosystem.For},
			Pool:  pool,
			Key:   []byte("maintenance-test-cache-key"),
			Options: func(context.Context, repo.Config) (remote.Options, error) {
				return remote.Options{Revision: "maintenance-test"}, nil
			},
		}
		c.RemoteSources = &source.Service{
			Resolve: func(ctx context.Context, r repo.Config) (artmodel.SourceIdentity, error) {
				return c.Store.RemoteCache().Source(ctx, r.Key)
			},
			HTTP: policy, Cache: policy,
		}
	})
	c, err := w.db.Repos().Get(t.Context(), "up")
	if err != nil {
		t.Fatal(err)
	}
	c.URL = up.URL
	if err = w.db.Repos().Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	// Deploy/Cache, without Delete: the reader's last read fills the cache,
	// which 7.x allows only a caller with Deploy/Cache on it (#1587).
	if err = w.db.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "fill-up",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"reader": api.ActionWrite}},
			Targets: map[string]accesstest.Target{"up": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	target := "/artifactory/up/new.bin"
	wantStatus(t, w.do(http.MethodGet, target, "reader", ""), http.StatusNotFound)
	up.Set("/new.bin", fakeupstream.Resource{Body: []byte("newly available")})
	wantStatus(t, w.do(http.MethodGet, target, "reader", ""), http.StatusNotFound)
	wantStatus(
		t,
		w.do(http.MethodDelete, "/artifactory/up-cache/new.bin", "reader", ""),
		http.StatusForbidden,
	)
	if up.Count("", "") != 1 {
		t.Fatal("negative or denied delete fetched", up.Requests())
	}
	wantStatus(
		t,
		w.do(http.MethodDelete, "/artifactory/up-cache/new.bin", "admin", ""),
		http.StatusNoContent,
	)
	res := w.do(http.MethodGet, target, "reader", "")
	wantStatus(t, res, http.StatusOK)
	if res.Body.String() != "newly available" {
		t.Fatal(res.Body.String())
	}
	if up.Count("HEAD", "/new.bin") != 2 || up.Count("GET", "/new.bin") != 1 {
		t.Fatal(up.Requests())
	}
	before := up.Count("", "")
	wantStatus(
		t,
		w.do(http.MethodPost, "/artifactory/api/zap/up-cache", "admin", ""),
		http.StatusOK,
	)
	wantStatus(
		t,
		w.do(http.MethodGet, "/artifactory/up-cache/new.bin", "reader", ""),
		http.StatusOK,
	)
	if up.Count("", "") != before {
		t.Fatal("cache alias performed upstream I/O")
	}
}
