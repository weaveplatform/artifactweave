package artifacts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestAccStorageSummaryAccess: an administrator, or a token scoped
// system:info/storage:r, reads the summary (getstoragesummaryinfo); the
// recalculation stays with administrators.
func TestAccStorageSummaryAccess(t *testing.T) {
	w := newIdentityWorld(t)
	if err := w.db.Users().Create(context.Background(), accesstest.User{
		Name: "watcher", PasswordHash: cheapHash,
	}); err != nil {
		t.Fatal(err)
	}
	const (
		info = "/artifactory/api/storageinfo"
		calc = "/artifactory/api/storageinfo/calculate"
	)
	for _, c := range []struct {
		name     string
		creds    map[string]string
		expected int
	}{
		{"admin", admin, http.StatusOK},
		{"storage scope", w.bearer(t, "watcher", "system:info/storage:r"), http.StatusOK},
		// A scope on the whole info area covers its storage part.
		{"info scope", w.bearer(t, "watcher", "system:info:r"), http.StatusOK},
		{"other system area", w.bearer(t, "watcher", "system:metrics:r"), http.StatusForbidden},
		{"user's own token", w.bearer(t, "watcher", ""), http.StatusForbidden},
		{"password", basic("watcher", "pw"), http.StatusForbidden},
		{"no credentials", nil, http.StatusUnauthorized},
	} {
		if rec := do(t, w.h, http.MethodGet, info, c.creds, ""); rec.Code != c.expected {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	scoped := w.bearer(t, "watcher", "system:info/storage:r")
	if rec := do(t, w.h, http.MethodPost, calc, scoped, ""); rec.Code != http.StatusForbidden {
		t.Errorf("calculate with the storage scope: %d %s", rec.Code, rec.Body)
	}
}

// TestAccRepositoryListOfASystemToken: a token scoped system:info:r lists no
// repository for a user who is no administrator, whatever the user's password
// lists, and every one for an administrator [I]. An artifact scope lists what
// it reads. 7.184.0 answered the first with an empty list.
func TestAccRepositoryListOfASystemToken(t *testing.T) {
	w := newIdentityWorld(t)
	ctx := t.Context()
	if err := w.db.Users().Create(ctx, accesstest.User{Name: "watcher", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"seen-local", "other-local"} {
		if err := w.db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "watch", Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"watcher": api.ActionRead}},
			Targets: map[string]accesstest.Target{"seen-local": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name        string
		creds       map[string]string
		seen, other bool
	}{
		{"password", basic("watcher", "pw"), true, false},
		{"info scope", w.bearer(t, "watcher", "system:info:r"), false, false},
		{"storage scope", w.bearer(t, "watcher", "system:info/storage:r"), false, false},
		{"every system area", w.bearer(t, "watcher", "system:*:r"), false, false},
		{"artifact scope", w.bearer(t, "watcher", "artifact:seen-local:r"), true, false},
		{"administrator", admin, true, true},
		{"administrator's info scope", w.bearer(t, "admin", "system:info:r"), true, true},
	} {
		rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", c.creds, "")
		var listed []struct{ Key string }
		if err := json.Unmarshal(rec.Body.Bytes(), &listed); rec.Code != http.StatusOK || err != nil {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
			continue
		}
		for key, want := range map[string]bool{"seen-local": c.seen, "other-local": c.other} {
			if got := slices.Contains(listed, struct{ Key string }{key}); got != want {
				t.Errorf("%s lists %s: %v, want %v", c.name, key, got, want)
			}
		}
	}
}

// A failure reading the caller's permissions is a server error, not a
// refusal.
func TestAccStorageSummaryAccessFailure(t *testing.T) {
	h := statusFixture(t, false, func(c *Config) {
		db := c.Store.(*inmem.Store) //nolint:forcetypeassert // fixture
		c.Store = faultyStore{Store: db, fail: map[string]bool{"permissions": true}}
	})
	rec := do(t, h, http.MethodGet, "/artifactory/api/storageinfo", basic("user", "pw"), "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("a permission read that fails: %d %s", rec.Code, rec.Body)
	}
}
