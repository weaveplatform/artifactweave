package releases_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/storetest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/releases"
)

// pausedItems stops the first write to dev-local once it is made, in the
// transaction of the promotion that made it, until resume is closed.
type pausedItems struct {
	artifactsapi.BundleItems
	placed, resume chan struct{}
}

func (p *pausedItems) Put(ctx context.Context, b artifactsapi.BundlePut) error {
	if err := p.BundleItems.Put(ctx, b); err != nil || b.Repository != "dev-local" {
		return err //nolint:wrapcheck // test pass-through
	}
	select {
	case <-p.placed:
		return nil
	default:
		close(p.placed)
	}
	select {
	case <-p.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // as above
	}
}

// waiting blocks until n sessions of st's database wait for the row every
// root transaction locks first, or fails when one of the writers that
// should has answered.
func waiting(t *testing.T, ctx context.Context, st *storetest.SQLStore, n int, answered <-chan struct{}) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked int
		if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND query LIKE 'SELECT id FROM project_authority_guard%'
			AND cardinality(pg_blocking_pids(pid)) > 0`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked >= n {
			return
		}
		select {
		case <-answered:
			t.Fatal("a writer ended beside the open transaction")
		case <-ctx.Done():
			t.Fatalf("%d writers wait, want %d: %v", blocked, n, ctx.Err())
		case <-tick.C:
		}
	}
}

// TestAccPromotionBesideWritersOnPostgres: the question whether a file is
// protected and the write that depends on it are never on two sides of a
// promotion's commit, nor a promotion's look at its target and its write on
// two sides of a client's. Every transaction takes one row's lock before it
// reads anything, so the second of two waits and then sees what the first
// left. That one lock also orders every other, so transfers in opposite
// directions, a removal and a promotion cannot wait for each other. The
// other stores have one writer.
func TestAccPromotionBesideWritersOnPostgres(t *testing.T) {
	open := func(t *testing.T) (*storetest.SQLStore, context.Context) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
		if err != nil {
			t.Fatal(err)
		}
		st, err := storetest.OpenPostgres(ctx, sqltest.ScratchDSN(t, sqltest.PostgresDSN(t)),
			storetest.PostgresOptions{Options: storetest.Options{Keyring: keys}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st, ctx
	}

	t.Run("clients beside an open promotion", func(t *testing.T) {
		st, ctx := open(t)
		paused := &pausedItems{placed: make(chan struct{}), resume: make(chan struct{})}
		w := newWorld(t, st, func(d *releases.Deps) {
			paused.BundleItems = d.BundleItems
			d.BundleItems = paused
		}).stages()
		w.put("libs-local/app/new.txt", "promoted")
		w.put("libs-local/app/same.txt", "same")
		// The client's own file, with the content the promotion brings.
		w.put("dev-local/app/same.txt", "same")
		w.put("dev-local/x/out.txt", "out")
		w.put("other-local/x/in.txt", "in")
		w.put("other-local/x/copied.txt", "copied")
		k := w.version("app", "1.0.0", "libs-local/app/new.txt", "libs-local/app/same.txt")

		promotion, answered := make(chan *httptest.ResponseRecorder, 1), make(chan struct{}, 8)
		go func() {
			promotion <- w.promote("admin", k, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`)
		}()
		select {
		case <-paused.placed:
		case rec := <-promotion:
			t.Fatalf("the promotion ended before it placed a file: %d %s", rec.Code, rec.Body)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		type writer struct {
			name   string
			send   func() *httptest.ResponseRecorder
			status int
			done   chan *httptest.ResponseRecorder
		}
		writers := []writer{
			{name: "a deploy where nothing was", status: http.StatusConflict, send: func() *httptest.ResponseRecorder {
				return w.send(http.MethodPut, "/artifactory/dev-local/app/new.txt", "admin", "a client's")
			}},
			{name: "a delete of the file it lists", status: http.StatusConflict, send: func() *httptest.ResponseRecorder {
				return w.send(http.MethodDelete, "/artifactory/dev-local/app/same.txt", "admin", "")
			}},
			{name: "a copy onto it", status: http.StatusConflict, send: func() *httptest.ResponseRecorder {
				return w.transfer("copy", "other-local/x/copied.txt", "dev-local/app/new.txt")
			}},
			{name: "a move out", status: http.StatusOK, send: func() *httptest.ResponseRecorder {
				return w.transfer("move", "dev-local/x/out.txt", "other-local/y/out.txt")
			}},
			{name: "a move in", status: http.StatusOK, send: func() *httptest.ResponseRecorder {
				return w.transfer("move", "other-local/x/in.txt", "dev-local/y/in.txt")
			}},
		}
		for i := range writers {
			writers[i].done = make(chan *httptest.ResponseRecorder, 1)
			go func() {
				writers[i].done <- writers[i].send()
				answered <- struct{}{}
			}()
			waiting(t, ctx, st, i+1, answered)
		}
		close(paused.resume)
		for _, c := range writers {
			select {
			case rec := <-c.done:
				if rec.Code != c.status {
					t.Errorf("%s: %d %s, want %d", c.name, rec.Code, rec.Body, c.status)
				}
			case <-ctx.Done():
				t.Fatalf("%s did not end: %v", c.name, ctx.Err())
			}
		}
		w.promoted("the promotion", <-promotion, http.StatusCreated, k, "DEV", "", "dev-local")
		w.wantTree("after them all", "dev-local", "app/new.txt", "promoted", "app/same.txt", "same", "y/in.txt", "in")
		w.wantTree("after them all", "other-local", "x/copied.txt", "copied", "y/out.txt", "out")
	})

	t.Run("a promotion beside an open client", func(t *testing.T) {
		st, ctx := open(t)
		w := newWorld(t, st).stages()
		w.put("libs-local/app/a.txt", "a")
		w.put("libs-local/app/b.txt", "b")
		w.put("dev-local/app/a.txt", "a")
		k := w.version("app", "1.0.0", "libs-local/app/a.txt", "libs-local/app/b.txt")

		promotion, answered := make(chan *httptest.ResponseRecorder, 1), make(chan struct{}, 1)
		// What a delete and a deploy do, with the promotion asked for
		// between the question and the writes.
		if err := st.Tx(ctx, func(ctx context.Context) error {
			if p, found, err := w.module.Protector().Protected(ctx, "dev-local", "app/a.txt"); err != nil || found {
				t.Errorf("before the promotion the file is protected by %+v, %v", p, err)
			}
			go func() {
				promotion <- w.promote("admin", k, "async=false", `{"stage":"DEV","included_repository_keys":["dev-local"]}`)
				answered <- struct{}{}
			}()
			waiting(t, ctx, st, 1, answered)
			if err := w.artifacts.BundleItems.Delete(ctx, "dev-local", "app/a.txt"); err != nil {
				return err //nolint:wrapcheck // the test reports it
			}
			return w.artifacts.BundleItems.Put(ctx, artifactsapi.BundlePut{ //nolint:wrapcheck // as above
				Repository: "dev-local", Path: "app/b.txt", Content: []byte("a client's"),
			})
		}); err != nil {
			t.Fatal(err)
		}
		// The strategy of a request that names none replaces nothing.
		rec := <-promotion
		if rec.Code != http.StatusConflict {
			t.Fatalf("a promotion onto the client's file: %d %s, want 409", rec.Code, rec.Body)
		}
		w.wantTree("after the refused promotion", "dev-local", "app/b.txt", "a client's")
		w.promoted("a promotion that replaces", w.promote("admin", k, "async=false",
			`{"stage":"DEV","included_repository_keys":["dev-local"],"overwrite_strategy":"all"}`), http.StatusCreated, k, "DEV", "", "dev-local")
		w.wantTree("after the promotion", "dev-local", "app/a.txt", "a", "app/b.txt", "b")
	})
}
