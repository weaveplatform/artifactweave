package artifacts_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

// While another transaction holds SQLite's writer, a read of an item's
// properties answers, and a download, which has an admission to write, answers
// 503 with Retry-After once the busy timeout has passed. The server under test
// waits one millisecond, and the writer is held until both have answered, so no
// answer depends on how fast the test runs.
func TestAccReadsWhileTheWriterIsHeld(t *testing.T) {
	ctx, path := t.Context(), filepath.Join(t.TempDir(), "busy.db")
	open := func(o sqlite.Options) *appsql.Store {
		t.Helper()
		s, err := sqlite.Open(ctx, path, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	first := open(sqlite.Options{})
	cheapSeed(t, first)
	if err := first.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "busy-local", Class: repo.Local})); err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(s *appsql.Store) http.Handler {
		t.Helper()
		a, err := authn.NewAuthenticator(s.Users(), s.Settings(), authn.Options{Hash: testHash})
		if err != nil {
			t.Fatal(err)
		}
		return New(Config{Store: s, Blobs: blobs, Auth: a})
	}
	patient, hasty := serve(first), serve(open(sqlite.Options{BusyTimeout: time.Millisecond}))
	const file = "/artifactory/busy-local/a.txt"
	wantStatus(t, do(t, patient, http.MethodPut, file+";state=ready", admin, "payload"), http.StatusCreated)

	if err := first.Tx(ctx, func(context.Context) error {
		rec := do(t, hasty, http.MethodGet, "/artifactory/api/storage/busy-local/a.txt?properties", admin, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ready") {
			t.Errorf("properties beside the writer: %d %s", rec.Code, rec.Body)
		}
		rec = do(t, hasty, http.MethodGet, file, admin, "")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("download past the busy timeout: %d, Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := do(t, patient, http.MethodGet, file, admin, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "payload" {
		t.Fatalf("download after the writer: %d %s", rec.Code, rec.Body)
	}
}
