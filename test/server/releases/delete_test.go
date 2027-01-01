package releases_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// deletedList is the route of the deleted versions' list.
const deletedList = bundles + "/records/deleted"

// remover adds the user remover, who may read and delete every bundle of
// the global storing repository and may not create one, so a delete and a
// restore are told apart by who is let through.
func (w *world) remover() {
	w.t.Helper()
	w.user("remover")
	w.grant("remover-bundles", accessapi.ResourceReleaseBundle, storing, "**", "remover", accessapi.ActionRead|accessapi.ActionDelete)
}

// record is the route of the version k with query, which is given without
// "?"; a version outside the global storing repository names its own.
func record(k model.VersionKey, suffix, query string) string {
	var q []string
	if k.Repository != storing {
		q = append(q, "repository_key="+k.Repository)
	}
	if query != "" {
		q = append(q, query)
	}
	path := bundles + "/records/" + k.Name + "/" + k.Version + suffix
	if len(q) > 0 {
		path += "?" + strings.Join(q, "&")
	}
	return path
}

// del sends a delete of k as user.
func (w *world) del(user string, k model.VersionKey, query string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(http.MethodDelete, record(k, "", query), user, "")
}

// restore sends a restore of k as user.
func (w *world) restore(user string, k model.VersionKey) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(http.MethodPost, record(k, "/restore", ""), user, "")
}

// bodiless fails unless rec is status with no body, the captured answer of
// a delete.
func (w *world) bodiless(step string, rec *httptest.ResponseRecorder, status int) {
	w.t.Helper()
	if rec.Code != status || rec.Body.Len() != 0 {
		w.t.Fatalf("%s: %d %q, want %d and no body", step, rec.Code, rec.Body, status)
	}
}

// restored fails unless rec is the captured 201 of a restore of k, with
// created as the time the version was first created.
func (w *world) restored(step string, rec *httptest.ResponseRecorder, k model.VersionKey, created string) {
	w.t.Helper()
	body := w.decoded(step, rec, http.StatusCreated)
	if !reflect.DeepEqual(body, map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version, "created": created,
	}) {
		w.t.Fatalf("%s: the answer is %s, want the version created at %s", step, rec.Body, created)
	}
}

// runDeletes runs the deletes that were not waited for, to their end.
func (w *world) runDeletes() {
	w.t.Helper()
	for range 100 {
		n, err := w.queue.RunDue(w.t.Context(), bundlev2.DeleteKind)
		if err != nil {
			w.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	w.t.Fatal("the delete work did not end")
}

// gone fails unless nothing is left of the version k: its status read is
// the 404 of a version that is not recorded, its record read the 404 of a
// path that is not found, and it has no record, no file row and no file in
// its storing repository.
func (w *world) gone(step string, k model.VersionKey) {
	w.t.Helper()
	w.refused(step+": the status read", w.status("admin", k.Name, k.Version, "repository_key="+k.Repository), http.StatusNotFound,
		"Record not found, repository: "+k.Repository+", name: "+k.Name+", version: "+k.Version)
	w.refused(step+": the record read", w.get("admin", record(k, "", "")), http.StatusNotFound,
		"Path not found: "+k.Repository+"/"+k.ManifestPath())
	if _, err := w.rel.Versions().Get(w.t.Context(), k); !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatalf("%s: the record of %s reads %v", step, k, err)
	}
	if _, _, err := w.rel.VersionFiles().List(w.t.Context(), k, port.Window{Limit: 1}); !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatalf("%s: the file rows of %s read %v", step, k, err)
	}
	if kept := w.kept(k); len(kept) != 0 {
		w.t.Fatalf("%s: the folder of %s holds %q", step, k, kept)
	}
}

// deletedAs lists the deleted versions as user with query, and fails
// unless the answer is 200.
func (w *world) deletedAs(step, user, query string) map[string]any {
	w.t.Helper()
	path := deletedList
	if query != "" {
		path += "?" + query
	}
	return w.object(step, w.get(user, path))
}

// deletedEntry is one entry of the deleted list.
func deletedEntry(k model.VersionKey, by string, at time.Time) map[string]any {
	return map[string]any{
		"repository_key": k.Repository, "release_bundle_name": k.Name, "release_bundle_version": k.Version,
		"deleted_by": by, "deleted_at": at.Format(wire),
	}
}

// emptyTrash empties the trash can. A deleted folder waits there with its
// content referenced, which is not what keeps a deleted version: the tests
// empty it so that only the version's own holds do.
func (w *world) emptyTrash() {
	w.t.Helper()
	w.must(w.send(http.MethodPost, "/artifactory/api/trash/empty", "admin", ""), http.StatusAccepted)
}

// collect runs two garbage collection passes, a grace period apart, at a
// time when all that is stored is older than the grace period: content
// without a reference is then removed.
func (w *world) collect() {
	w.t.Helper()
	store, ok := w.store.(gc.Store)
	if !ok {
		w.t.Fatal("the composite store is not the collector's")
	}
	at := time.Now().Add(time.Hour)
	collector, err := gc.New(store, w.blobs, gc.Options{Grace: time.Minute, Now: func() time.Time { return at }})
	if err != nil {
		w.t.Fatal(err)
	}
	for range 2 {
		report, err := collector.Run(w.t.Context())
		if err != nil || report.Skipped {
			w.t.Fatalf("the collection pass did not run (skipped: %v): %v", report.Skipped, err)
		}
		at = at.Add(2 * time.Minute)
	}
}

// refs is how many references the content with sha256 has: files and holds
// alike. Content that was never stored has none.
func (w *world) refs(sha256 string) int64 {
	w.t.Helper()
	b, err := w.store.Blobs().Get(w.t.Context(), sha256)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return 0
	case err != nil:
		w.t.Fatal(err)
	}
	return b.Refs
}

// wantRefs fails unless each content of want, by SHA-256, has that many
// references.
func (w *world) wantRefs(step string, want map[string]int64) {
	w.t.Helper()
	for sha, n := range want {
		if got := w.refs(sha); got != n {
			w.t.Fatalf("%s: the content %s has %d references, want %d", step, sha, got, n)
		}
	}
}

// wantStored fails unless the blob store holds the content with sha256, or
// does not when stored is false.
func (w *world) wantStored(step, sha256 string, stored bool) {
	w.t.Helper()
	ok, err := w.blobs.Exists(w.t.Context(), sha256)
	if err != nil {
		w.t.Fatal(err)
	}
	if ok != stored {
		w.t.Fatalf("%s: the content %s is stored: %v, want %v", step, sha256, ok, stored)
	}
}

// folder is what the folder of the version k holds: each file as
// "path sha256", in order.
func (w *world) folder(k model.VersionKey) []string {
	w.t.Helper()
	return slices.DeleteFunc(w.tree(k.Repository), func(e string) bool { return !strings.HasPrefix(e, k.Folder()+"/") })
}

// download fails unless the administrator downloads content from path of
// the repository.
func (w *world) download(step, repository, path, content string) {
	w.t.Helper()
	rec := w.must(w.get("admin", "/artifactory/"+repository+"/"+path), http.StatusOK)
	if got := rec.Body.String(); got != content {
		w.t.Fatalf("%s: %s/%s downloads as %q, want %q", step, repository, path, got, content)
	}
}

// TestAccBundleV2Delete: a delete that waits answers 204 with the version
// gone, and one that does not answers 200 with no body and leaves the
// version DELETING, with its files, until the queue removes it. A version
// that is STARTED or DELETING cannot be deleted; a COMPLETED and a FAILED
// one can, either way, and a version that is gone is the 404 of one that
// was never recorded. Only the COMPLETED ones are then listed as deleted.
func TestAccBundleV2Delete(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		w.put("libs-local/app/a.txt", "alpha")
		waited := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		queued := w.bundle("app", "2.0.0", 1, "libs-local/app/a.txt")
		bad, worse := w.failed("app", "bad", 2), w.failed("app", "worse", 3)
		notRecorded := func(k model.VersionKey) string {
			return "Record not found, repository: " + k.Repository + ", name: " + k.Name + ", version: " + k.Version
		}
		notNow := func(status string) string { return "Invalid status: " + status + " for Release Bundle deletion" }
		both := []string{"", "async=false"}

		// A version whose files are still being copied.
		started := global("app", "3.0.0")
		w.created("a create that is not waited for", w.create("releaser", "", fromArtifacts("app", "3.0.0", named("libs-local/app/a.txt")...)),
			http.StatusOK, started)
		w.wantState("before the copy", started, "STARTED")
		for _, query := range both {
			w.refused("a delete of a STARTED version with "+query, w.del("remover", started, query), http.StatusBadRequest, notNow("STARTED"))
		}
		w.wantState("after the refused deletes", started, "STARTED")

		for _, query := range both {
			w.refused("a delete of an unknown version with "+query, w.del("remover", global("app", "9"), query), http.StatusNotFound,
				notRecorded(global("app", "9")))
		}

		// Waited for.
		w.bodiless("a delete that waits", w.del("remover", waited, "async=false"), http.StatusNoContent)
		w.gone("after a delete that waits", waited)
		for _, query := range both {
			w.refused("a second delete with "+query, w.del("remover", waited, query), http.StatusNotFound, notRecorded(waited))
		}

		// Not waited for: the status is read, and the delete repeated,
		// before the queue runs.
		w.clock = w.clock.Add(time.Minute)
		w.bodiless("a delete that does not wait", w.del("remover", queued, ""), http.StatusOK)
		w.wantState("before the queue runs", queued, "DELETING")
		w.holds("before the queue runs", queued, map[string]string{"app/a.txt": "alpha"})
		for _, query := range both {
			w.refused("a delete of a DELETING version with "+query, w.del("remover", queued, query), http.StatusBadRequest, notNow("DELETING"))
		}
		// The captured status read of a DELETING version has the member
		// messages, as null.
		reading := w.object("the status read of a DELETING version", w.status("admin", queued.Name, queued.Version, ""))
		if messages, ok := reading["messages"]; !ok || messages != nil || reading["status"] != "DELETING" || len(reading) != 2 {
			t.Fatalf("the status read of a DELETING version is %v", reading)
		}
		// A delete does not parse its body: one that is no JSON gets the
		// answer the delete has without it, here and below.
		w.refused("a delete of a DELETING version with a body that is no JSON",
			w.send(http.MethodDelete, record(queued, "", ""), "remover", "{"), http.StatusBadRequest, notNow("DELETING"))
		w.refused("a delete of an unknown version with a body that is no JSON",
			w.send(http.MethodDelete, record(global("app", "9"), "", "async=false"), "remover", "{"), http.StatusNotFound,
			notRecorded(global("app", "9")))
		if doc := w.deletedAs("before the queue runs", "remover", ""); doc["total"] != float64(1) {
			t.Fatalf("a version that is DELETING is listed as deleted: %v", doc)
		}
		w.runDeletes()
		w.gone("after the queue ran", queued)
		w.refused("a delete after the queue ran", w.del("remover", queued, ""), http.StatusNotFound, notRecorded(queued))

		// A FAILED version, both ways. The body jf sends to delete from
		// every edge is taken and not acted on: the version goes here.
		w.bodiless("a delete of a FAILED version that waits",
			w.send(http.MethodDelete, record(bad, "", "async=false"), "remover", `{"distribution_rules":[{"site_name":"*"}]}`), http.StatusNoContent)
		w.gone("after the delete of a FAILED version", bad)
		w.bodiless("a delete of a FAILED version that does not wait, with a body that is no JSON",
			w.send(http.MethodDelete, record(worse, "", ""), "remover", "{"), http.StatusOK)
		if status, _ := w.state(worse); status != "DELETING" {
			t.Fatalf("the FAILED version reads %s before the queue runs", status)
		}
		w.runDeletes()
		w.gone("after the queued delete of a FAILED version", worse)

		doc := w.deletedAs("the deleted list", "remover", "")
		want := []map[string]any{
			deletedEntry(queued, "remover", w.clock), deletedEntry(waited, "remover", w.clock.Add(-time.Minute)),
		}
		if got := entries(t, "the deleted list", doc, "release_bundles"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the deleted list is %v, want %v", got, want)
		}

		// The copy ends the STARTED version, which can then be deleted.
		w.drain()
		w.wantState("after the copy", started, "COMPLETED")
		w.bodiless("a delete of the copied version", w.del("remover", started, "async=false"), http.StatusNoContent)
		w.gone("after the delete of the copied version", started)
		if got, want := w.versions(), []string{}; !slices.Equal(got, want) {
			t.Fatalf("the versions left are %q", got)
		}
	})
}

// TestAccBundleV2DeleteGivenUp: a delete that was not waited for and that
// the queue gives up on does not leave the version DELETING, which no
// request could end. Here the version's signed statement is no envelope,
// so its removal fails, on a queue that gives an item one attempt. The
// version is COMPLETED again with its files and is not listed as deleted,
// and the item is not run again. Once the statement is back a new delete,
// by another user, is accepted: the queue runs the item again, with the
// new request, and the version is deleted by that user.
func TestAccBundleV2DeleteGivenUp(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		ctx := t.Context()
		w.put("libs-local/app/a.txt", "alpha")
		k := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		statement := w.stored(k.Repository, k.ManifestPath())
		write := func(content string) {
			t.Helper()
			if err := w.artifacts.BundleItems.Put(ctx, artifactsapi.BundlePut{
				Repository: k.Repository, Path: k.ManifestPath(), Content: []byte(content),
			}); err != nil {
				t.Fatal(err)
			}
		}
		write("no envelope")
		held := w.kept(k)

		// A queue over the same items whose first attempt is the last.
		queued, ok := st.(work.Store)
		if !ok {
			t.Fatal("the composite store is not the work queue's")
		}
		once, err := work.New(queued, work.Options{MaxAttempts: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.module.RegisterWork(once); err != nil {
			t.Fatal(err)
		}
		runs := func(step string, q *work.Queue, want int) {
			t.Helper()
			if n, err := q.RunDue(ctx, bundlev2.DeleteKind); err != nil || n != want {
				t.Fatalf("%s: %d runs (%v), want %d", step, n, err, want)
			}
		}

		w.bodiless("a delete that does not wait", w.del("remover", k, ""), http.StatusOK)
		w.wantState("before the queue runs", k, "DELETING")
		runs("the only attempt", once, 1)
		w.wantState("after the queue gave up", k, "COMPLETED")
		if got := w.kept(k); !slices.Equal(got, held) {
			t.Fatalf("after the queue gave up the version holds %q, want %q", got, held)
		}
		if doc := w.deletedAs("after the queue gave up", "remover", ""); doc["total"] != float64(0) {
			t.Fatalf("a version whose delete was given up is listed as deleted: %v", doc)
		}
		runs("the parked item on the queue that gave up", once, 0)
		runs("the parked item on the other queue", w.queue, 0)

		// The delete is asked for again, by another user.
		write(statement)
		w.clock = w.clock.Add(time.Minute)
		w.bodiless("a new delete", w.del("admin", k, ""), http.StatusOK)
		w.wantState("after the new delete", k, "DELETING")
		w.refused("a delete of the version while it is DELETING again", w.del("remover", k, ""), http.StatusBadRequest,
			"Invalid status: DELETING for Release Bundle deletion")
		w.runDeletes()
		w.gone("after the new delete ran", k)
		doc := w.deletedAs("the deleted list", "remover", "")
		if got, want := entries(t, "the deleted list", doc, "release_bundles"), []map[string]any{deletedEntry(k, "admin", w.clock)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the deleted list is %v, want %v", got, want)
		}
	})
}

// TestAccBundleV2DeletedList: the deleted list answers each deleted
// version with who deleted it and when, the newest deletion first and ten
// at a time unless asked otherwise, in each order it documents and in the
// window asked for, and refuses an order, a limit and an offset it does
// not take in the captured words. A deleted FAILED version and a deleted
// draft are not in it, and the draft's unsigned document goes with its
// folder. It lists what the caller may read, and needs a user.
func TestAccBundleV2DeletedList(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		// narrow may read the bundle web alone.
		w.user("narrow")
		w.grant("narrow-bundles", accessapi.ResourceReleaseBundle, storing, "web/**", "narrow", accessapi.ActionRead)
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/web/b.txt", "beta")
		one := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		two := w.bundle("app", "2.0.0", 1, "libs-local/app/a.txt")
		web := w.bundle("web", "1.5.0", 2, "libs-local/web/b.txt")
		bad := w.failed("app", "bad", 3)
		sketch := global("app", "sketch")
		w.draftCreated("the draft", w.create("releaser", "async=false", drafted(fromArtifacts("app", "sketch", named("libs-local/app/a.txt")...))),
			http.StatusCreated, sketch)
		w.draftHolds("the draft", sketch, map[string]string{"app/a.txt": "alpha"})
		window := func(total, limit, offset int) map[string]int {
			return map[string]int{"total": total, "limit": limit, "offset": offset}
		}
		w.page("nothing deleted", w.deletedAs("nothing deleted", "remover", ""), "release_bundle_version", []string{}, window(0, 10, 0))

		// A minute apart, so the order by time is the test's.
		start := w.clock
		for _, k := range []model.VersionKey{web, one, two, bad, sketch} {
			w.bodiless("the delete of "+k.String(), w.del("remover", k, "async=false"), http.StatusNoContent)
			w.gone("the delete of "+k.String(), k)
			w.clock = w.clock.Add(time.Minute)
		}
		w.lacks("the deleted draft", storing, sketch.DraftPath())

		doc := w.deletedAs("the deleted list", "remover", "")
		want := []map[string]any{
			deletedEntry(two, "remover", start.Add(2*time.Minute)), deletedEntry(one, "remover", start.Add(time.Minute)),
			deletedEntry(web, "remover", start),
		}
		if got := entries(t, "the deleted list", doc, "release_bundles"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the deleted list is %v, want %v", got, want)
		}
		for _, c := range []struct {
			step, query string
			want        []string
			rest        map[string]int
		}{
			{"the default order", "", []string{"2.0.0", "1.0.0", "1.5.0"}, window(3, 10, 0)},
			{"by the deletion", "order_by=deleted_at", []string{"2.0.0", "1.0.0", "1.5.0"}, window(3, 10, 0)},
			{"by the deletion, oldest first", "order_by=deleted_at&order_asc=true", []string{"1.5.0", "1.0.0", "2.0.0"}, window(3, 10, 0)},
			{"by name", "order_by=name", []string{"1.5.0", "1.0.0", "2.0.0"}, window(3, 10, 0)},
			{"by name, ascending", "order_by=name&order_asc=true", []string{"1.0.0", "2.0.0", "1.5.0"}, window(3, 10, 0)},
			{"by version", "order_by=version", []string{"2.0.0", "1.5.0", "1.0.0"}, window(3, 10, 0)},
			{"by version, ascending", "order_by=version&order_asc=true", []string{"1.0.0", "1.5.0", "2.0.0"}, window(3, 10, 0)},
			{"a first window", "limit=2", []string{"2.0.0", "1.0.0"}, window(3, 2, 0)},
			{"the next window", "limit=2&offset=2", []string{"1.5.0"}, window(3, 2, 2)},
			{"a window past the list", "offset=5", []string{}, window(3, 10, 5)},
			{"the largest window", "limit=1000", []string{"2.0.0", "1.0.0", "1.5.0"}, window(3, 1000, 0)},
			{"the global repository by its key", "repository_key=" + storing, []string{"2.0.0", "1.0.0", "1.5.0"}, window(3, 10, 0)},
			{"another repository", "repository_key=alpha-" + storing, []string{}, window(0, 10, 0)},
		} {
			w.page(c.step, w.deletedAs(c.step, "admin", c.query), "release_bundle_version", c.want, c.rest)
		}
		for _, c := range []struct{ step, query, text string }{
			{"an unknown order", "order_by=created", "Bad request: [`Supported values for the 'order_by' parameter include {deleted_at, name, version}`]"},
			{"a limit of 0", "limit=0", noLimit},
			{"a limit below 0", "limit=-1", noLimit},
			{"a limit above 1000", "limit=1001", overLimit},
			{"an offset below 0", "offset=-1", noOffset},
		} {
			w.refused(c.step, w.get("remover", deletedList+"?"+c.query), http.StatusBadRequest, c.text)
		}

		// What the caller may read, and no more.
		w.page("a reader of one bundle", w.deletedAs("a reader of one bundle", "narrow", ""), "release_bundle_name", []string{"web"}, window(1, 10, 0))
		w.page("a user who reads no bundle", w.deletedAs("a user who reads no bundle", "reader", ""), "release_bundle_name", []string{},
			window(0, 10, 0))
		w.must(w.get("", deletedList), http.StatusUnauthorized)
	})
}

// TestAccBundleV2Restore: a restore answers 201 with the time the version
// was first created and brings the version back COMPLETED, unassigned and
// without its tag, with the signed statement it had, byte for byte and
// with its properties, and every file and build-info document, although
// the sources were removed and a garbage collection pass ran in between:
// the holds taken by the delete kept the content. Afterwards the deleted
// entry is gone and every content has the references it had before the
// delete, so no hold is left.
func TestAccBundleV2Restore(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		ctx := t.Context()
		w.put("libs-local/app/a.txt", "alpha")
		// The same content twice: each file row takes a hold of its own.
		w.put("libs-local/app/copy.txt", "alpha")
		w.put("libs-local/app/b.bin;build.name=app;build.number=1", "from the build")
		_, documentPath, documentSHA := w.publish("", "app", "1", runAt(0), []entry{{"b.bin", "from the build"}}, nil)
		k := global("app", "1.0.0")
		body, err := json.Marshal(map[string]any{
			"release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"sources": []map[string]any{
				artifactsOf("libs-local/app/a.txt", "libs-local/app/copy.txt"),
				{"source_type": "builds", "builds": []map[string]any{build("app", "1")}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		created := w.created("the create", w.create("admin", "async=false", string(body)), http.StatusCreated, k)
		files := map[string]string{"app/a.txt": "alpha", "app/copy.txt": "alpha", "app/b.bin": "from the build"}
		document := k.Folder() + "/builds/" + buildInfo + "/" + documentPath

		// What a restore must not bring back, and what it must.
		w.must(w.send(http.MethodPut, record(k, "/tag", ""), "admin", `{"tag":"rc-1"}`), http.StatusOK)
		w.edit(k, func(v *model.Version) {
			v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "PROD", tick(9), model.Released
		})
		manifest := "/artifactory/api/storage/" + storing + "/" + k.ManifestPath()
		w.must(w.send(http.MethodPut, manifest+"?properties=team=core", "admin", ""), http.StatusNoContent)
		w.must(w.send(http.MethodPut, manifest+"?properties=stage=qa", "admin", ""), http.StatusNoContent)
		properties := map[string]any{"team": []any{"core"}, "stage": []any{"qa"}}
		envelope := w.stored(storing, k.ManifestPath())
		statement := w.statement(k)
		read := w.object("the record before the delete", w.get("admin", record(k, "", "")))
		folder := w.folder(k)
		if len(folder) != 5 || sum(w.stored(storing, document)) != documentSHA {
			t.Fatalf("the version holds %q, with the document %s", folder, documentSHA)
		}

		// The sources go, and a file nothing refers to, so that only the
		// version keeps its content and the collection has work to do.
		w.put("libs-local/tmp/stray.txt", "stray")
		for _, p := range []string{"libs-local/app/a.txt", "libs-local/app/copy.txt", "libs-local/app/b.bin", "libs-local/tmp/stray.txt"} {
			w.remove(p)
		}
		w.emptyTrash()
		// One reference for each file of the version. The document has
		// those of its build-info repository besides, which stay.
		w.wantRefs("before the delete", map[string]int64{sum("alpha"): 2, sum("from the build"): 1, sum(envelope): 1})
		before := map[string]int64{}
		for _, sha := range []string{sum("alpha"), sum("from the build"), sum(envelope), documentSHA} {
			before[sha] = w.refs(sha)
		}
		if before[documentSHA] < 2 {
			t.Fatalf("the document has %d references, want its build's and the version's", before[documentSHA])
		}

		w.bodiless("the delete", w.del("remover", k, "async=false"), http.StatusNoContent)
		w.gone("the delete", k)
		w.emptyTrash()
		// One hold for each reference the version's files had.
		w.wantRefs("after the delete", before)
		entry, err := w.rel.DeletedVersions().Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		held := slices.Sorted(slices.Values(entry.Held))
		if want := slices.Sorted(slices.Values([]string{sum("alpha"), sum("alpha"), sum("from the build"), sum(envelope), documentSHA})); !slices.Equal(held, want) {
			t.Fatalf("the deleted version holds %q, want %q", held, want)
		}
		w.collect()
		w.wantStored("a file nothing refers to", sum("stray"), false)
		for content, sha := range map[string]string{
			"a file": sum("alpha"), "the build's file": sum("from the build"), "the statement": sum(envelope), "the document": documentSHA,
		} {
			w.wantStored(content+" of the deleted version", sha, true)
		}
		w.wantRefs("after the collection", before)

		// remover may delete and not create: the restore needs Create.
		w.must(w.restore("remover", k), http.StatusForbidden)
		w.restored("the restore", w.restore("releaser", k), k, created)
		w.wantState("after the restore", k, "COMPLETED")
		rows := entries(t, "the versions", w.versionsOf("the versions", "admin", "app", ""), "release_bundles")
		if want := []map[string]any{{
			"status": "COMPLETED", "repository_key": storing, "release_bundle_name": "app", "release_bundle_version": "1.0.0",
			"service_id": instanceID, "created_by": "admin", "created": created, "draft": false, "release_status": "PRE_RELEASE",
		}}; !reflect.DeepEqual(rows, want) {
			t.Fatalf("the restored version is listed as %v, want %v", rows, want)
		}
		v, err := w.rel.Versions().Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		if v.Tag != "" || v.CurrentStage != "" || !v.CurrentPromotion.IsZero() || v.ReleaseStatus != model.PreRelease {
			t.Fatalf("the restored version has the tag %q, the stage %q at %s and is %s", v.Tag, v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus)
		}

		// The statement is the one that was signed, and still verifies.
		if got := w.stored(storing, k.ManifestPath()); got != envelope {
			t.Fatalf("the restored statement is\n%s\nwant\n%s", got, envelope)
		}
		if got := w.statement(k); !reflect.DeepEqual(got, statement) {
			t.Fatalf("the restored statement reads %+v, want %+v", got, statement)
		}
		if got := w.object("the properties", w.get("admin", manifest+"?properties"))["properties"]; !reflect.DeepEqual(got, properties) {
			t.Fatalf("the restored statement has the properties %v, want %v", got, properties)
		}
		if got := w.folder(k); !slices.Equal(got, folder) {
			t.Fatalf("the restored version holds %q, want %q", got, folder)
		}
		for p, content := range files {
			w.download("after the restore", storing, k.Folder()+"/artifacts/generic/"+p, content)
		}
		if got := sum(w.must(w.get("admin", "/artifactory/"+storing+"/"+document), http.StatusOK).Body.String()); got != documentSHA {
			t.Fatalf("the restored document has the SHA-256 %s, want %s", got, documentSHA)
		}
		if got := w.object("the record after the restore", w.get("admin", record(k, "", ""))); !reflect.DeepEqual(got, read) {
			t.Fatalf("the restored version reads %v, want %v", got, read)
		}

		// Nothing is left of the deletion.
		w.page("after the restore", w.deletedAs("after the restore", "admin", ""), "release_bundle_version", []string{},
			map[string]int{"total": 0, "limit": 10, "offset": 0})
		if _, err := w.rel.DeletedVersions().Get(ctx, k); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the deleted version after the restore: %v", err)
		}
		w.wantRefs("after the restore", before)
		w.refused("a second restore", w.restore("releaser", k), http.StatusConflict, "Release Bundle version already exists: "+k.String())

		// The restored version is deleted and restored as any other, by
		// the queue this time.
		w.bodiless("a second delete", w.del("remover", k, ""), http.StatusOK)
		w.runDeletes()
		w.gone("a second delete", k)
		w.restored("a second restore of the deleted version", w.restore("admin", k), k, created)
		if got := w.folder(k); !slices.Equal(got, folder) {
			t.Fatalf("the version restored twice holds %q, want %q", got, folder)
		}
	})
}

// TestAccBundleV2RestoreRefusals: a restore beside a live version is 409,
// whether that version was ever deleted or a deleted one of its name
// exists, and one with neither is the captured 404. A create succeeds
// while the version is only in the deleted list and leaves the deleted one
// listed; deleting the new version replaces that entry, so the key has
// one, a restore brings the newer version back, content the two shared is
// held throughout and the older one's own content is collected. After a
// restore a create is 409.
func TestAccBundleV2RestoreRefusals(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		w.put("libs-local/app/shared.txt", "shared")
		w.put("libs-local/app/old.txt", "old only")
		w.put("libs-local/app/new.txt", "new only")
		w.put("libs-local/web/w.txt", "web")
		k := global("app", "1.0.0")
		exists := "Release Bundle version already exists: " + k.String()
		one := map[string]int{"total": 1, "limit": 10, "offset": 0}

		never := w.bundle("web", "1.0.0", 0, "libs-local/web/w.txt")
		w.refused("a live version that was never deleted", w.restore("releaser", never), http.StatusConflict,
			"Release Bundle version already exists: "+never.String())
		w.refused("a version that is neither live nor deleted", w.restore("releaser", k), http.StatusNotFound,
			"No deleted Release Bundle to restore: "+k.String())
		w.refused("a version of another repository", w.restore("admin", model.VersionKey{Repository: "alpha-" + storing, Name: "web", Version: "1.0.0"}),
			http.StatusNotFound, "No deleted Release Bundle to restore: alpha-"+storing+"/web/1.0.0")

		w.created("the first create", w.create("releaser", "async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/shared.txt", "libs-local/app/old.txt")...)), http.StatusCreated, k)
		older := sum(w.stored(storing, k.ManifestPath()))
		first := w.clock
		w.bodiless("the first delete", w.del("remover", k, "async=false"), http.StatusNoContent)

		// A create beside the deleted version.
		created := w.created("a create beside a deleted version", w.create("releaser", "async=false",
			fromArtifacts("app", "1.0.0", named("libs-local/app/shared.txt", "libs-local/app/new.txt")...)), http.StatusCreated, k)
		newer := w.stored(storing, k.ManifestPath())
		if sum(newer) == older {
			t.Fatal("the two versions have one statement")
		}
		doc := w.deletedAs("beside the new version", "remover", "")
		w.page("beside the new version", doc, "release_bundle_version", []string{"1.0.0"}, one)
		if got := entries(t, "beside the new version", doc, "release_bundles")[0]; !reflect.DeepEqual(got, deletedEntry(k, "remover", first)) {
			t.Fatalf("beside the new version the deleted one is %v", got)
		}
		w.refused("a restore beside the new version", w.restore("releaser", k), http.StatusConflict, exists)

		// Only the versions keep the content from here.
		for _, p := range []string{"libs-local/app/shared.txt", "libs-local/app/old.txt", "libs-local/app/new.txt"} {
			w.remove(p)
		}
		w.emptyTrash()
		w.wantRefs("before the second delete", map[string]int64{sum("shared"): 2, sum("old only"): 1, sum("new only"): 1, older: 1, sum(newer): 1})

		w.clock = w.clock.Add(time.Minute)
		w.bodiless("the second delete", w.del("remover", k, "async=false"), http.StatusNoContent)
		w.emptyTrash()
		doc = w.deletedAs("after the second delete", "remover", "")
		w.page("after the second delete", doc, "release_bundle_version", []string{"1.0.0"}, one)
		if got := entries(t, "after the second delete", doc, "release_bundles")[0]; !reflect.DeepEqual(got, deletedEntry(k, "remover", w.clock)) {
			t.Fatalf("after the second delete the deleted version is %v", got)
		}
		// The shared content went from the older version's hold to the
		// newer one's without being let go in between.
		w.wantRefs("after the second delete", map[string]int64{sum("shared"): 1, sum("old only"): 0, sum("new only"): 1, older: 0, sum(newer): 1})
		w.collect()
		for content, stored := range map[string]bool{"shared": true, "new only": true, "old only": false} {
			w.wantStored("after the collection, "+content, sum(content), stored)
		}
		w.wantStored("after the collection, the older statement", older, false)
		w.wantStored("after the collection, the newer statement", sum(newer), true)

		w.restored("the restore", w.restore("releaser", k), k, created)
		w.wantState("after the restore", k, "COMPLETED")
		w.holds("after the restore", k, map[string]string{"app/shared.txt": "shared", "app/new.txt": "new only"})
		if got := w.stored(storing, k.ManifestPath()); got != newer {
			t.Fatalf("the restore brought back the statement\n%s\nwant the newer version's\n%s", got, newer)
		}
		w.wantRefs("after the restore", map[string]int64{sum("shared"): 1, sum("new only"): 1, sum(newer): 1})
		w.page("after the restore", w.deletedAs("after the restore", "remover", ""), "release_bundle_version", []string{},
			map[string]int{"total": 0, "limit": 10, "offset": 0})
		w.refused("a create after a restore", w.create("releaser", "async=false", fromArtifacts("app", "1.0.0", named("libs-local/web/w.txt")...)),
			http.StatusConflict, exists)
		w.refused("a second restore", w.restore("releaser", k), http.StatusConflict, exists)
	})
}

// TestAccBundleV2DeleteKeepsDerivedBundle: a bundle made from a version
// has files of its own, so it reads, verifies and downloads unchanged
// after that version is deleted, its sources are removed and a collection
// pass has run, and again after the version is restored.
func TestAccBundleV2DeleteKeepsDerivedBundle(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		w.put("libs-local/app/a.txt", "alpha")
		w.put("other-local/web/b.txt", "beta")
		files := map[string]string{"app/a.txt": "alpha", "web/b.txt": "beta"}
		base := w.bundle("base", "1.0.0", 0, "libs-local/app/a.txt", "other-local/web/b.txt")
		derived := global("derived", "1.0.0")
		w.created("the derived bundle", w.create("admin", "async=false", fromBundles("derived", "1.0.0", bundle("base", "1.0.0"))),
			http.StatusCreated, derived)
		read := w.object("the derived bundle", w.get("admin", record(derived, "", "")))
		envelope := w.stored(storing, derived.ManifestPath())
		unchanged := func(step string) {
			t.Helper()
			w.wantState(step, derived, "COMPLETED")
			w.holds(step, derived, files)
			if got := w.stored(storing, derived.ManifestPath()); got != envelope {
				t.Fatalf("%s: the derived bundle's statement changed", step)
			}
			w.statement(derived)
			if got := w.object(step, w.get("admin", record(derived, "", ""))); !reflect.DeepEqual(got, read) {
				t.Fatalf("%s: the derived bundle reads %v, want %v", step, got, read)
			}
			for p, content := range files {
				w.download(step, storing, derived.Folder()+"/artifacts/generic/"+p, content)
			}
		}
		unchanged("before the delete")

		w.bodiless("the delete of the source version", w.del("remover", base, "async=false"), http.StatusNoContent)
		w.gone("the delete of the source version", base)
		w.remove("libs-local/app/a.txt")
		w.remove("other-local/web/b.txt")
		w.emptyTrash()
		w.collect()
		unchanged("after the delete")

		w.restored("the restore of the source version", w.restore("admin", base), base, tick(0).Format(wire))
		w.holds("the restored source version", base, files)
		unchanged("after the restore")
	})
}

// TestAccBundleV2PurgeDeleted: a deleted version is kept for the trash
// can's retention, 14 days unless set otherwise, and purged by the pass
// after it: it leaves the deleted list, a restore is the 404 of nothing to
// restore, and its content is collected unless something else refers to
// it. A retention of zero purges at the next pass, which the queue's
// periodic work runs as the module's own call does.
func TestAccBundleV2PurgeDeleted(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		ctx := t.Context()
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/kept.txt", "kept")
		app := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt", "libs-local/app/kept.txt")
		live := w.bundle("live", "1.0.0", 1, "libs-local/app/kept.txt")
		envelope := sum(w.stored(storing, app.ManifestPath()))
		nothing := "No deleted Release Bundle to restore: "
		listed := func(step string, versions ...string) {
			t.Helper()
			w.page(step, w.deletedAs(step, "admin", ""), "release_bundle_version", versions,
				map[string]int{"total": len(versions), "limit": 10, "offset": 0})
		}
		purge := func() {
			t.Helper()
			if err := w.module.PurgeDeletedBundles(ctx); err != nil {
				t.Fatal(err)
			}
		}

		w.bodiless("the delete", w.del("remover", app, "async=false"), http.StatusNoContent)
		w.remove("libs-local/app/a.txt")
		w.remove("libs-local/app/kept.txt")
		w.emptyTrash()
		held := map[string]int64{sum("alpha"): 1, sum("kept"): 2, envelope: 1}
		purge()
		listed("a pass at once", "1.0.0")
		w.clock = w.clock.Add(14*24*time.Hour - time.Second)
		purge()
		listed("a pass before the retention has run out", "1.0.0")
		w.wantRefs("before the retention has run out", held)
		w.collect()
		w.wantStored("before the retention has run out", sum("alpha"), true)

		// 15 days after the delete.
		w.clock = w.clock.Add(24*time.Hour + time.Second)
		purge()
		listed("a pass after the retention")
		w.refused("a restore of a purged version", w.restore("releaser", app), http.StatusNotFound, nothing+app.String())
		w.wantRefs("after the purge", map[string]int64{sum("alpha"): 0, sum("kept"): 1, envelope: 0})
		w.collect()
		w.wantStored("the purged version's own file", sum("alpha"), false)
		w.wantStored("the purged version's statement", envelope, false)
		w.wantStored("a file another version has", sum("kept"), true)
		w.holds("the other version", live, map[string]string{"app/kept.txt": "kept"})
		purge()

		// A retention of zero: the next pass purges, and it is the queue's.
		zero := 0
		if _, err := w.artifacts.StoragePolicies.Apply(ctx, artifactsapi.StoragePolicyChange{TrashRetentionDays: &zero}, time.Now()); err != nil {
			t.Fatal(err)
		}
		w.put("libs-local/app/b.txt", "beta")
		next := w.bundle("app", "2.0.0", 2, "libs-local/app/b.txt")
		w.bodiless("a delete with no retention", w.del("remover", next, "async=false"), http.StatusNoContent)
		listed("before the queue's pass", "2.0.0")
		if n, err := w.queue.RunDue(ctx, bundlev2.PurgeKind); err != nil || n != 1 {
			t.Fatalf("the queue's pass ran %d times: %v", n, err)
		}
		listed("after the queue's pass")
		w.refused("a restore after the queue's pass", w.restore("releaser", next), http.StatusNotFound, nothing+next.String())
	})
}

// TestAccBundleV2StoringRepositoryDeleted: deleting a storing repository
// succeeds and leaves no version, file row, promotion, promoted-file row
// or deleted version of it, and no hold of its deleted versions. A file
// one of its promotions placed in another repository stays where it is,
// the global storing repository is not touched, and a version created
// under the project afterwards starts in an empty repository.
func TestAccBundleV2StoringRepositoryDeleted(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		ctx := t.Context()
		w.project("alpha")
		w.put("libs-local/app/a.txt", "alpha")
		w.put("libs-local/app/b.txt", "beta")
		w.put("other-local/placed/p.txt", "placed")
		repository := "alpha-" + storing
		in := func(version string) model.VersionKey {
			return model.VersionKey{Repository: repository, Name: "app", Version: version}
		}
		live, dead := in("1.0.0"), in("0.9.0")
		w.created("the live version", w.create("admin", "project=alpha&async=false", fromArtifacts("app", "1.0.0", named("libs-local/app/a.txt")...)),
			http.StatusCreated, live)
		w.created("the version to delete", w.create("admin", "project=alpha&async=false", fromArtifacts("app", "0.9.0", named("libs-local/app/b.txt")...)),
			http.StatusCreated, dead)
		elsewhere := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt")
		envelope := sum(w.stored(repository, dead.ManifestPath()))
		w.bodiless("the delete", w.del("admin", dead, "async=false"), http.StatusNoContent)
		w.remove("libs-local/app/b.txt")
		w.emptyTrash()
		w.wantRefs("the deleted version's holds", map[string]int64{sum("beta"): 1, envelope: 1})

		// A promotion of the live version, with the file it placed.
		promoted := tick(5)
		if err := w.rel.Promotions().Create(ctx, model.Promotion{
			Key: live, Created: promoted, Stage: "PROD", Status: model.PromotionCompleted, Operation: model.PromotionCopy, CreatedBy: "admin",
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.rel.Promotions().AddFiles(ctx, live, promoted, []model.PromotedFile{{
			Repository: "other-local", Path: "placed/p.txt", SHA256: sum("placed"), PackageType: "generic", Placed: true,
		}}); err != nil {
			t.Fatal(err)
		}
		kept := func() (versions, files, promotions, protecting, deleted int) {
			t.Helper()
			_, versions, err := w.rel.Versions().List(ctx, port.VersionQuery{Repository: repository, Window: port.Window{Limit: 10}})
			if err != nil {
				t.Fatal(err)
			}
			_, promotions, err = w.rel.Promotions().List(ctx, port.PromotionQuery{Repository: repository, Name: "app", Window: port.Window{Limit: 10}})
			if err != nil {
				t.Fatal(err)
			}
			guards, err := w.rel.Promotions().Protecting(ctx, "other-local", "placed/p.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, deleted, err = w.rel.DeletedVersions().List(ctx, repository, "", false, port.Window{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			// The versions of the repository with a file row for a.txt,
			// which a row left behind would still answer.
			holders, err := w.rel.VersionFiles().Containing(ctx, repository, sum("alpha"), "", "")
			if err != nil {
				t.Fatal(err)
			}
			return versions, len(holders), promotions, len(guards), deleted
		}
		if v, f, p, g, d := kept(); v != 1 || f != 1 || p != 1 || g != 1 || d != 1 {
			t.Fatalf("before the delete the repository has %d versions, %d file rows, %d promotions, %d protections and %d deleted versions", v, f, p, g, d)
		}

		w.must(w.send(http.MethodDelete, "/artifactory/api/repositories/"+repository, "admin", ""), http.StatusOK)
		if v, f, p, g, d := kept(); v+f+p+g+d != 0 {
			t.Fatalf("the deleted repository left %d versions, %d file rows, %d promotions, %d protections and %d deleted versions", v, f, p, g, d)
		}
		if _, _, err := w.rel.VersionFiles().List(ctx, live, port.Window{Limit: 10}); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the file rows of a version of the deleted repository read %v", err)
		}
		w.wantRefs("the deleted version's holds after the repository is deleted", map[string]int64{sum("beta"): 0, envelope: 0})
		w.download("the file a promotion placed", "other-local", "placed/p.txt", "placed")
		if got := w.storingRepositories(); !slices.Equal(got, []string{storing}) {
			t.Fatalf("the storing repositories are %q", got)
		}
		w.wantState("the global repository's version", elsewhere, "COMPLETED")
		w.holds("the global repository's version", elsewhere, map[string]string{"app/a.txt": "alpha"})
		w.refused("a restore in the deleted repository", w.restore("admin", dead), http.StatusNotFound,
			"No deleted Release Bundle to restore: "+dead.String())

		// The repository made again under the key starts empty.
		again := in("2.0.0")
		w.created("a version in the new repository", w.create("admin", "project=alpha&async=false",
			fromArtifacts("app", "2.0.0", named("libs-local/app/a.txt")...)), http.StatusCreated, again)
		if got, want := w.versions(), []string{again.String() + " COMPLETED", elsewhere.String() + " COMPLETED"}; !slices.Equal(got, want) {
			t.Fatalf("the versions are %q, want %q", got, want)
		}
		w.holds("the version in the new repository", again, map[string]string{"app/a.txt": "alpha"})
		if got, want := w.tree(repository), w.folder(again); !slices.Equal(got, want) {
			t.Fatalf("the new repository holds %q, want only %q", got, want)
		}
		if v, f, p, g, d := kept(); v != 1 || f != 1 || p+g+d != 0 {
			t.Fatalf("the new repository has %d versions, %d with the file, %d promotions, %d protections and %d deleted versions", v, f, p, g, d)
		}
	})
}

// TestAccBundleV2DeleteRights: a delete needs Read and Delete on the
// bundle and a restore Read and Write, as a create does. A caller without
// them is refused with 403 for a version that is there and for one that is
// not alike, and a request without credentials with 401; a refused
// request changes nothing.
func TestAccBundleV2DeleteRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newWorld(t, st)
		w.remover()
		// blind may delete every bundle and read none; narrow may delete
		// and create the bundle web alone.
		w.user("blind")
		w.grant("blind-bundles", accessapi.ResourceReleaseBundle, storing, "**", "blind", accessapi.ActionDelete)
		w.user("narrow")
		w.grant("narrow-bundles", accessapi.ResourceReleaseBundle, storing, "web/**", "narrow",
			accessapi.ActionRead|accessapi.ActionWrite|accessapi.ActionDelete)
		w.put("libs-local/app/a.txt", "alpha")
		present, absent := w.bundle("app", "1.0.0", 0, "libs-local/app/a.txt"), global("app", "9")
		files := map[string]string{"app/a.txt": "alpha"}

		for _, k := range []model.VersionKey{present, absent} {
			for _, query := range []string{"", "async=false"} {
				for _, user := range []string{"releaser", "partial", "reader", "blind", "narrow"} {
					if rec := w.del(user, k, query); rec.Code != http.StatusForbidden {
						t.Fatalf("a delete of %s by %s with %q: %d %s", k, user, query, rec.Code, rec.Body)
					}
				}
				w.must(w.del("", k, query), http.StatusUnauthorized)
			}
		}
		w.wantState("after the refused deletes", present, "COMPLETED")
		w.holds("after the refused deletes", present, files)
		w.refused("a delete of nothing by a caller with Delete", w.del("remover", absent, ""), http.StatusNotFound,
			"Record not found, repository: "+storing+", name: app, version: 9")
		w.bodiless("a delete by a caller with Delete", w.del("remover", present, "async=false"), http.StatusNoContent)

		one := map[string]int{"total": 1, "limit": 10, "offset": 0}
		for _, k := range []model.VersionKey{present, absent} {
			for _, user := range []string{"remover", "reader", "blind", "narrow"} {
				if rec := w.restore(user, k); rec.Code != http.StatusForbidden {
					t.Fatalf("a restore of %s by %s: %d %s", k, user, rec.Code, rec.Body)
				}
			}
			w.must(w.restore("", k), http.StatusUnauthorized)
		}
		w.page("after the refused restores", w.deletedAs("after the refused restores", "remover", ""), "release_bundle_version", []string{"1.0.0"}, one)
		w.gone("after the refused restores", present)
		w.refused("a restore of nothing by a caller with Create", w.restore("releaser", absent), http.StatusNotFound,
			"No deleted Release Bundle to restore: "+absent.String())
		w.restored("a restore by a caller with Create", w.restore("partial", present), present, tick(0).Format(wire))
		w.wantState("after the restore", present, "COMPLETED")
		w.holds("after the restore", present, files)
	})
}
