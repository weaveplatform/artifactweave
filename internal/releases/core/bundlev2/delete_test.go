package bundlev2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// fakeRemover records the versions whose promotions it was asked to remove.
type fakeRemover struct {
	keys []model.VersionKey
	err  error
}

func (f *fakeRemover) RemoveAll(_ context.Context, k model.VersionKey) error {
	f.keys = append(f.keys, k)
	return f.err
}

// forbidden reports whether err is the 403 of a caller without the
// permission.
func forbidden(err error) bool {
	var typed *apierror.Error
	return errors.As(err, &typed) && typed.Status == http.StatusForbidden
}

// complete creates the version from two files of one content and a build
// with one file more, and waits for its copy.
func (w *createWorld) complete(t *testing.T, version string) model.VersionKey {
	t.Helper()
	in := artifacts(version, "libs-local/app/a.txt", "libs-local/app/copy.txt")
	in.Items = append(in.Items, SourceItem{Type: TypeBuilds, Builds: []SourceBuildRef{{Name: "app", Number: "1"}}})
	in.Wait = true
	v, err := w.svc.Create(caller(t), in)
	must(t, err)
	if v.Status != model.VersionCompleted {
		t.Fatalf("the version was created %s", v.Status)
	}
	return in.Key
}

// newDeleteWorld is a createWorld whose version app/1.0.0 is COMPLETED over
// three files, two of them of one content, and a build's document, with
// two properties on its statement.
func newDeleteWorld(t *testing.T) (*createWorld, model.VersionKey) {
	t.Helper()
	w := newCreateWorld(t)
	w.sources.files["libs-local/app/copy.txt"] = source("libs-local", "app/copy.txt", "sha-a", 6)
	w.sources.builds = map[string]artifactsapi.BundleBuild{
		"||app/1": {
			Repository: "artifactory-build-info", Path: "app/1-x.json", SHA256: "doc-sha",
			Started: time.Date(2026, 12, 30, 10, 0, 0, 5_000_000, time.UTC),
			Files:   []artifactsapi.BundleSource{w.sources.files["libs-local/app/b.txt"]},
		},
	}
	k := w.complete(t, "1.0.0")
	manifest := k.Repository + "/" + k.ManifestPath()
	p := w.items.put[manifest]
	p.Properties = map[string][]string{"team": {"core"}, "env": {"prod", "dr"}}
	w.items.put[manifest] = p
	return w, k
}

// tree is what the storing repository holds: each path with the SHA-256 of
// its content and its properties.
func (f *fakeItems) tree() map[string]string {
	out := make(map[string]string, len(f.put))
	for key, p := range f.put {
		id := p.SHA256
		if p.Content != nil {
			sum := sha256.Sum256(p.Content)
			id = hex.EncodeToString(sum[:])
		}
		for _, name := range slices.Sorted(maps.Keys(p.Properties)) {
			id += " " + name + "=" + strings.Join(p.Properties[name], ",")
		}
		out[key] = id
	}
	return out
}

// kept is the holds a delete of the version takes: one for each file row,
// in order, then the statement's and the document's.
func kept(v model.Version, files []model.VersionFile) ([]string, map[string]int) {
	list := make([]string, 0, len(files)+2)
	for _, f := range files {
		list = append(list, f.SHA256)
	}
	list = append(list, v.ManifestSHA256, "doc-sha")
	counts := map[string]int{}
	for _, sha := range list {
		counts[sha]++
	}
	return list, counts
}

func (w *createWorld) deleted(t *testing.T, k model.VersionKey) model.DeletedVersion {
	t.Helper()
	d, err := w.store.Store.DeletedVersions().Get(t.Context(), k)
	if err != nil {
		t.Fatalf("the deleted version %s: %v", k, err)
	}
	return d
}

func (w *createWorld) notDeleted(t *testing.T, step string, k model.VersionKey) {
	t.Helper()
	if _, err := w.store.Store.DeletedVersions().Get(t.Context(), k); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("%s: %s has a deleted entry (%v)", step, k, err)
	}
}

// under is the paths the fake holds below the folder of k.
func (w *createWorld) under(k model.VersionKey) []string {
	var out []string
	for key := range w.items.put {
		if strings.HasPrefix(key, k.String()+"/") {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// TestUnitBundleV2DeleterDelete: a delete of a COMPLETED version holds the
// content of every file row, of the statement and of the build's document,
// each with its true size, keeps the version with its files, the
// statement's properties and who deleted it when, and removes the folder
// and the rows. A FAILED version and a draft go without a deleted entry, a
// STARTED or DELETING one is refused, and an unknown one, a deleted one
// included, is not found. The promotions' remover is called when set. A
// fault at any step leaves the version as it was.
func TestUnitBundleV2DeleterDelete(t *testing.T) {
	ctx := t.Context()
	w, k := newDeleteWorld(t)
	d := w.svc.Deleter
	before, files := w.version(t, k), w.files(t, k)
	envelope := int64(len(w.items.put[k.Repository+"/"+k.ManifestPath()].Content))
	if len(files) != 3 || len(w.under(k)) != 5 {
		t.Fatalf("the version has %d file rows and holds %q", len(files), w.under(k))
	}

	must(t, d.Delete(ctx, k, "bob"))
	w.absent(t, "a deleted version", k)
	if _, _, err := w.store.Store.VersionFiles().List(ctx, k, port.Window{Limit: 10}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the file rows of a deleted version: %v", err)
	}
	if !slices.Equal(w.items.removed, []string{"release-bundles-v2/app/1.0.0"}) || len(w.under(k)) != 0 {
		t.Fatalf("removed %q, left %q", w.items.removed, w.under(k))
	}
	held, counts := kept(before, files)
	entry := w.deleted(t, k)
	if entry.DeletedBy != "bob" || !entry.DeletedAt.Equal(deletedAt) || entry.Version.Key != k ||
		entry.Version.Status != model.VersionCompleted || entry.Version.ManifestSHA256 != before.ManifestSHA256 ||
		!entry.Version.Created.Equal(before.Created) || !slices.Equal(entry.Held, held) {
		t.Fatalf("the deleted entry is %+v, want the holds %q", entry, held)
	}
	if len(entry.Files) != 3 || entry.Files[0].Path != files[0].Path || entry.Files[2].SHA256 != files[2].SHA256 {
		t.Fatalf("the deleted entry's files are %+v, want %+v", entry.Files, files)
	}
	props := entry.ManifestProperties
	if len(props) != 2 || props[0].Key != "env" || !slices.Equal(props[0].Values, []string{"prod", "dr"}) ||
		props[1].Key != "team" || !slices.Equal(props[1].Values, []string{"core"}) {
		t.Fatalf("the statement's properties were kept as %+v", props)
	}
	if !maps.Equal(w.items.held, counts) || counts["sha-a"] != 2 {
		t.Fatalf("held %v, want %v", w.items.held, counts)
	}
	if w.items.sizes["sha-a"] != 5 || w.items.sizes[before.ManifestSHA256] != envelope || w.items.sizes["doc-sha"] != 7 {
		t.Fatalf("held with the sizes %v, the statement has %d bytes", w.items.sizes, envelope)
	}

	const notFound = "Record not found, repository: release-bundles-v2, name: app, version: "
	for _, version := range []string{"1.0.0", "9.9.9"} {
		err := d.Delete(ctx, bundleKey(version), "bob")
		wantRefusal(t, "a delete of "+version, err, http.StatusNotFound, notFound+version)
		if !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("a delete of %s = %v, want kernel.ErrNotFound", version, err)
		}
	}

	// A FAILED version has no folder, and a draft has one: neither is kept.
	failed := bundleKey("2.0.0")
	w.seedVersion(t, failed, model.VersionFailed)
	must(t, d.Delete(ctx, failed, "bob"))
	w.absent(t, "a deleted FAILED version", failed)
	w.notDeleted(t, "a FAILED version", failed)
	draft := w.draft(t, "3.0.0", "libs-local/app/a.txt")
	if len(w.under(draft)) == 0 {
		t.Fatal("the draft holds no document")
	}
	must(t, d.Delete(ctx, draft, "bob"))
	w.absent(t, "a deleted draft", draft)
	w.notDeleted(t, "a draft", draft)
	if len(w.under(draft)) != 0 || !maps.Equal(w.items.held, counts) {
		t.Fatalf("a deleted draft left %q and the holds %v", w.under(draft), w.items.held)
	}
	if want := []string{"release-bundles-v2/app/1.0.0", "release-bundles-v2/app/2.0.0", "release-bundles-v2/app/3.0.0"}; !slices.Equal(w.items.removed, want) {
		t.Fatalf("removed %q, want %q", w.items.removed, want)
	}

	for version, status := range map[string]model.VersionStatus{"4.0.0": model.VersionStarted, "5.0.0": model.VersionDeleting} {
		busy := bundleKey(version)
		w.seedVersion(t, busy, status)
		err := d.Delete(ctx, busy, "bob")
		wantRefusal(t, "a delete of a "+string(status)+" version", err, http.StatusBadRequest,
			"Invalid status: "+string(status)+" for Release Bundle deletion")
		if !errors.Is(err, kernel.ErrConflict) || w.version(t, busy).Status != status {
			t.Fatalf("a delete of a %s version = %v, and it is now %s", status, err, w.version(t, busy).Status)
		}
	}

	// The promotions go before the rows; a remover that fails stops the delete.
	remover := &fakeRemover{}
	d.Promotions = remover
	promoted := bundleKey("6.0.0")
	w.seedVersion(t, promoted, model.VersionFailed)
	remover.err = errFault
	if err := d.Delete(ctx, promoted, "bob"); !errors.Is(err, errFault) {
		t.Fatalf("a delete whose promotions cannot be removed = %v", err)
	}
	if w.version(t, promoted).Status != model.VersionFailed {
		t.Fatal("the version did not survive the failed delete")
	}
	remover.err = nil
	must(t, d.Delete(ctx, promoted, "bob"))
	if !slices.Equal(remover.keys, []model.VersionKey{promoted, promoted}) {
		t.Fatalf("the remover was asked for %v", remover.keys)
	}
	w.absent(t, "a version with a remover", promoted)

	// A COMPLETED version whose statement is gone cannot be kept, and goes.
	w, k = newDeleteWorld(t)
	delete(w.items.put, k.Repository+"/"+k.ManifestPath())
	must(t, w.svc.Deleter.Delete(ctx, k, "bob"))
	w.absent(t, "a version without its statement", k)
	w.notDeleted(t, "a version without its statement", k)
	if len(w.items.held) != 0 {
		t.Fatalf("a version that is not kept was held: %v", w.items.held)
	}

	for name, arm := range deleteFaults {
		w, k := newDeleteWorld(t)
		arm(w)
		if err := w.svc.Deleter.Delete(ctx, k, "bob"); !errors.Is(err, errFault) {
			t.Fatalf("%s: %v, want the fault", name, err)
		}
		if got := w.version(t, k).Status; got != model.VersionCompleted {
			t.Fatalf("%s: the version is %s", name, got)
		}
		w.notDeleted(t, name, k)
	}
}

// deleteFaults arms one fault at each step of the delete of the version of
// newDeleteWorld, counted from the calls the world has made so far.
var deleteFaults = map[string]func(w *createWorld){
	"the version's lock":           func(w *createWorld) { w.store.fail["GetForUpdate"] = w.store.calls["GetForUpdate"] + 1 },
	"the statement's read":         func(w *createWorld) { w.items.openErr = errFault },
	"the files' read":              func(w *createWorld) { w.store.fail["List"] = w.store.calls["List"] + 1 },
	"the first file's hold":        func(w *createWorld) { w.items.holdAt = w.items.holds + 1 },
	"the statement's hold":         func(w *createWorld) { w.items.holdAt = w.items.holds + 4 },
	"the document's hold":          func(w *createWorld) { w.items.holdAt = w.items.holds + 5 },
	"the document's read":          func(w *createWorld) { w.items.openAt = w.items.opens + 2 },
	"the statement's properties":   func(w *createWorld) { w.items.propsErr = errFault },
	"the older entry's read":       func(w *createWorld) { w.store.fail["DeletedGet"] = w.store.calls["DeletedGet"] + 1 },
	"the entry's write":            func(w *createWorld) { w.store.fail["DeletedPut"] = w.store.calls["DeletedPut"] + 1 },
	"the folder's removal":         func(w *createWorld) { w.items.folderErr = errFault },
	"the removal of the rows":      func(w *createWorld) { w.store.fail["Delete"] = w.store.calls["Delete"] + 1 },
	"the removal of the promotion": func(w *createWorld) { w.svc.Deleter.Promotions = &fakeRemover{err: errFault} },
}

// disarm removes every fault a test armed.
func (w *createWorld) disarm() {
	w.store.fail = map[string]int{}
	w.items.holdAt, w.items.openAt, w.items.failAt = 0, 0, 0
	w.items.openErr, w.items.propsErr, w.items.folderErr, w.items.releaseErr = nil, nil, nil, nil
	w.work.err = nil
}

// TestUnitBundleV2DeleteResumes: a delete that is not waited for marks the
// version DELETING and queues the item with the version, the user and the
// status it had; a second delete is then refused. The item's run removes
// the version as a waited delete does, and a run interrupted at any step
// changes nothing, so the next one finishes with one deleted entry, each
// hold taken once and no file left. A run for a version that is gone or no
// longer DELETING does nothing, and an item that names no version fails for
// good.
func TestUnitBundleV2DeleteResumes(t *testing.T) {
	ctx := caller(t)
	const payload = `{"repository":"release-bundles-v2","name":"app","version":"1.0.0","by":"alice","status":"COMPLETED"}`
	faults := maps.Clone(deleteFaults)
	faults["nothing"] = func(*createWorld) {}
	for name, arm := range faults {
		w, k := newDeleteWorld(t)
		before, files := w.version(t, k), w.files(t, k)
		held, counts := kept(before, files)
		queued := len(w.work.keys)
		must(t, w.svc.DeleteVersion(ctx, k, false))
		if got := w.version(t, k).Status; got != model.VersionDeleting {
			t.Fatalf("%s: after the request the version is %s", name, got)
		}
		if len(w.work.keys) != queued+1 || w.work.kinds[queued] != DeleteKind || w.work.keys[queued] != k.String() ||
			w.work.payloads[queued] != payload {
			t.Fatalf("%s: queued %q %q %q", name, w.work.kinds, w.work.keys, w.work.payloads)
		}
		if len(w.under(k)) != 5 || len(w.items.held) != 0 {
			t.Fatalf("%s: the request removed files or held content: %q, %v", name, w.under(k), w.items.held)
		}
		err := w.svc.DeleteVersion(ctx, k, false)
		wantRefusal(t, name+": a second delete", err, http.StatusBadRequest, "Invalid status: DELETING for Release Bundle deletion")
		err = w.svc.DeleteVersion(ctx, k, true)
		wantRefusal(t, name+": a waited second delete", err, http.StatusBadRequest, "Invalid status: DELETING for Release Bundle deletion")

		item := work.WorkItem{Kind: DeleteKind, Key: k.String(), Payload: []byte(w.work.payloads[queued])}
		if name != "nothing" {
			arm(w)
			// The port's writes join the run's transaction; the fake's do not.
			undo := w.items.snapshot()
			if err := w.svc.Deleter.Run(ctx, item); !errors.Is(err, errFault) {
				t.Fatalf("%s: the interrupted run = %v", name, err)
			}
			undo()
			if got := w.version(t, k).Status; got != model.VersionDeleting {
				t.Fatalf("%s: after the interrupted run the version is %s", name, got)
			}
			w.notDeleted(t, name, k)
			w.disarm()
			w.svc.Deleter.Promotions = nil
		}
		must(t, w.svc.Deleter.Run(ctx, item))
		w.absent(t, name, k)
		entry := w.deleted(t, k)
		if entry.DeletedBy != "alice" || entry.Version.Status != model.VersionCompleted || !slices.Equal(entry.Held, held) ||
			len(entry.Files) != 3 {
			t.Fatalf("%s: the deleted entry is %+v", name, entry)
		}
		if !maps.Equal(w.items.held, counts) || len(w.under(k)) != 0 {
			t.Fatalf("%s: held %v, want %v; left %q", name, w.items.held, counts, w.under(k))
		}
		// The item again, as after a crash that lost its completion.
		must(t, w.svc.Deleter.Run(ctx, item))
		if !maps.Equal(w.items.held, counts) {
			t.Fatalf("%s: a repeated run changed the holds to %v", name, w.items.held)
		}
	}

	// A FAILED version goes by the status the item carries, and is not kept.
	w, k := newDeleteWorld(t)
	failed := bundleKey("2.0.0")
	w.seedVersion(t, failed, model.VersionFailed)
	must(t, w.svc.DeleteVersion(ctx, failed, false))
	last := len(w.work.payloads) - 1
	if want := `{"repository":"release-bundles-v2","name":"app","version":"2.0.0","by":"alice","status":"FAILED"}`; w.work.payloads[last] != want {
		t.Fatalf("queued %q, want %q", w.work.payloads[last], want)
	}
	must(t, w.svc.Deleter.Run(ctx, work.WorkItem{Payload: []byte(w.work.payloads[last])}))
	w.absent(t, "a FAILED version", failed)
	w.notDeleted(t, "a FAILED version", failed)

	// An item whose version is no longer DELETING, and ones that name none.
	must(t, w.svc.Deleter.Run(ctx, work.WorkItem{Payload: []byte(payload)}))
	if got := w.version(t, k).Status; got != model.VersionCompleted {
		t.Fatalf("a run for a version that is not DELETING left it %s", got)
	}
	for _, bad := range []string{`{`, `{}`, `{"repository":"release-bundles-v2","name":"app"}`} {
		if err := w.svc.Deleter.Run(ctx, work.WorkItem{Key: "x", Payload: []byte(bad)}); !errors.Is(err, work.ErrPermanent) {
			t.Fatalf("a run of the payload %s = %v, want a permanent failure", bad, err)
		}
	}

	// The request: the queue, the status write and the permission.
	for name, arm := range map[string]func(w *createWorld){
		"the queue":        func(w *createWorld) { w.work.err = errFault },
		"the status write": func(w *createWorld) { w.store.fail["Update"] = w.store.calls["Update"] + 1 },
	} {
		w, k := newDeleteWorld(t)
		arm(w)
		if err := w.svc.DeleteVersion(ctx, k, false); !errors.Is(err, errFault) {
			t.Fatalf("%s: %v, want the fault", name, err)
		}
		if got := w.version(t, k).Status; got != model.VersionCompleted {
			t.Fatalf("%s: the version is %s", name, got)
		}
	}
	w, k = newDeleteWorld(t)
	w.decider.Admin = false
	for _, wait := range []bool{true, false} {
		if err := w.svc.DeleteVersion(ctx, k, wait); !forbidden(err) {
			t.Fatalf("a delete whose permission went = %v", err)
		}
	}
	if got := w.version(t, k).Status; got != model.VersionCompleted || len(w.items.held) != 0 {
		t.Fatalf("a refused delete left the version %s and the holds %v", got, w.items.held)
	}
	w.decider.Admin = true
	must(t, w.svc.DeleteVersion(ctx, k, true))
	if entry := w.deleted(t, k); entry.DeletedBy != "alice" || !entry.DeletedAt.Equal(deletedAt) {
		t.Fatalf("a waited delete kept %+v", entry)
	}
	wantRefusal(t, "a delete of a deleted version", w.svc.DeleteVersion(ctx, k, false), http.StatusNotFound,
		"Record not found, repository: release-bundles-v2, name: app, version: 1.0.0")
}

// TestUnitBundleV2DeleteGivenUp: the queue parks a delete after its last
// attempt, and at once for a permanent failure, and never runs it again.
// The version then has the status it had before the delete, whichever of
// the three it was, with its files and no deleted entry, the failure is
// logged, and the run's error is returned. A new delete is accepted,
// queues the key again and goes through. A failure that will be retried
// leaves the version DELETING, and so does one whose status cannot be put
// back: then both errors are returned.
func TestUnitBundleV2DeleteGivenUp(t *testing.T) {
	ctx := caller(t)
	permanent := fmt.Errorf("the promotions cannot go: %w", work.ErrPermanent)
	// marked is a world whose version of status is DELETING, with a remover
	// of promotions that fails the run, and the item of its delete.
	marked := func(status model.VersionStatus, fault error) (*createWorld, model.VersionKey, *fakeRemover, work.WorkItem) {
		w, k := newDeleteWorld(t)
		if status != model.VersionCompleted {
			k = bundleKey("2.0.0")
			w.seedVersion(t, k, status)
		}
		remover := &fakeRemover{err: fault}
		w.svc.Deleter.Promotions = remover
		must(t, w.svc.DeleteVersion(ctx, k, false))
		return w, k, remover, work.WorkItem{Kind: DeleteKind, Key: k.String(), Payload: []byte(w.work.payloads[len(w.work.payloads)-1])}
	}
	// run is a run of the item; the fake's writes do not join the
	// transaction that is rolled back, so they are undone here.
	run := func(w *createWorld, item work.WorkItem) error {
		undo := w.items.snapshot()
		defer undo()
		return w.svc.Deleter.Run(ctx, item)
	}

	for name, c := range map[string]struct {
		status model.VersionStatus
		fault  error
		final  bool
	}{
		"the last attempt":                    {model.VersionCompleted, errFault, true},
		"a permanent failure":                 {model.VersionCompleted, permanent, false},
		"the last attempt, permanent too":     {model.VersionCompleted, permanent, true},
		"the last attempt of a FAILED one":    {model.VersionFailed, errFault, true},
		"the last attempt of a draft":         {model.VersionDraft, errFault, true},
		"a permanent failure of a FAILED one": {model.VersionFailed, permanent, false},
	} {
		w, k, remover, item := marked(c.status, c.fault)
		var logged bytes.Buffer
		w.svc.Deleter.Log = slog.New(slog.NewTextHandler(&logged, nil))
		item.FinalAttempt = c.final
		files, queued := w.under(k), len(w.work.payloads)
		if err := run(w, item); !errors.Is(err, c.fault) {
			t.Fatalf("%s: the run = %v, want %v", name, err, c.fault)
		}
		if got := w.version(t, k).Status; got != c.status {
			t.Fatalf("%s: the version is %s, want %s", name, got, c.status)
		}
		w.notDeleted(t, name, k)
		if !slices.Equal(w.under(k), files) || len(w.items.held) != 0 {
			t.Fatalf("%s: the files are %q, the holds %v", name, w.under(k), w.items.held)
		}
		if !strings.Contains(logged.String(), k.String()) || !strings.Contains(logged.String(), string(c.status)) {
			t.Fatalf("%s: logged %q", name, logged.String())
		}
		// The delete can be asked for again: the key is queued with the
		// new request, and the run removes the version.
		must(t, w.svc.DeleteVersion(ctx, k, false))
		if len(w.work.payloads) != queued+1 || w.work.keys[queued] != k.String() || w.work.kinds[queued] != DeleteKind ||
			w.version(t, k).Status != model.VersionDeleting {
			t.Fatalf("%s: a new delete queued %q and left the version %s", name, w.work.keys[queued:], w.version(t, k).Status)
		}
		remover.err = nil
		must(t, w.svc.Deleter.Run(ctx, work.WorkItem{Payload: []byte(w.work.payloads[queued])}))
		w.absent(t, name, k)
	}

	// A failure that will be tried again leaves the version DELETING.
	w, k, _, item := marked(model.VersionCompleted, errFault)
	var logged bytes.Buffer
	w.svc.Deleter.Log = slog.New(slog.NewTextHandler(&logged, nil))
	if err := run(w, item); !errors.Is(err, errFault) {
		t.Fatalf("a run that will be tried again = %v", err)
	}
	if got := w.version(t, k).Status; got != model.VersionDeleting || logged.Len() != 0 {
		t.Fatalf("after a run that will be tried again the version is %s, logged %q", got, logged.String())
	}

	// The status cannot be put back: the version stays DELETING, and the
	// item is parked with the run's error and the other.
	item.FinalAttempt = true
	for name, arm := range map[string]func(){
		"the read":  func() { w.store.fail["GetForUpdate"] = everyCall },
		"the write": func() { w.store.fail["Update"] = w.store.calls["Update"] + 1 },
	} {
		arm()
		err := run(w, item)
		w.disarm()
		if !errors.Is(err, errFault) || w.version(t, k).Status != model.VersionDeleting || logged.Len() != 0 {
			t.Fatalf("%s fails: %v, and the version is %s, logged %q", name, err, w.version(t, k).Status, logged.String())
		}
	}
	for _, status := range []string{"", "STARTED", "DELETING", "gone"} {
		bad := item
		bad.Payload = []byte(`{"repository":"release-bundles-v2","name":"app","version":"1.0.0","by":"alice","status":"` + status + `"}`)
		err := run(w, bad)
		if !errors.Is(err, errFault) || !strings.Contains(err.Error(), "cannot go back to the status") ||
			w.version(t, k).Status != model.VersionDeleting {
			t.Fatalf("a payload of the status %q: %v, and the version is %s", status, err, w.version(t, k).Status)
		}
	}

	// A version that is gone, or no longer DELETING, is left alone.
	for name, c := range map[string]struct {
		key  model.VersionKey
		want model.VersionStatus
	}{
		"a version that is gone":       {bundleKey("9.0.0"), ""},
		"a version that is not marked": {bundleKey("3.0.0"), model.VersionFailed},
	} {
		if c.want != "" {
			w.seedVersion(t, c.key, c.want)
		}
		var restored bool
		must(t, w.store.Tx(ctx, func(ctx context.Context) error {
			var err error
			restored, err = w.svc.Deleter.unmark(ctx, c.key, model.VersionCompleted)
			return err
		}))
		if restored {
			t.Fatalf("%s was given a status back", name)
		}
		if c.want != "" && w.version(t, c.key).Status != c.want {
			t.Fatalf("%s is now %s", name, w.version(t, c.key).Status)
		}
	}
	if (Deleter{}).log() == nil {
		t.Fatal("a deleter without a logger has none to write to")
	}
}

// TestUnitBundleV2Restore: a restore records the deleted version again with
// its creation time, statement, files and the statement's properties,
// unassigned and without its tag, puts every file back where it was, and
// once the copy is done releases every hold and forgets the deleted entry.
// A live version is 409 and nothing to restore 404. A version created
// beside a deleted one leaves the entry; deleted in turn it replaces the
// entry, whose holds are released, and the newer one is what comes back. A
// fault leaves the entry, and a copy that fails is finished by the queue.
func TestUnitBundleV2Restore(t *testing.T) {
	ctx := caller(t)
	w, k := newDeleteWorld(t)
	promoted := w.version(t, k)
	promoted.Tag, promoted.CurrentStage, promoted.CurrentPromotion = "rc", "PROD", createdAt.Add(time.Hour)
	promoted.ReleaseStatus = model.Released
	must(t, w.store.Store.Versions().Update(ctx, promoted))
	before, files, tree := w.version(t, k), w.files(t, k), w.items.tree()

	const exists = "Release Bundle version already exists: release-bundles-v2/app/1.0.0"
	_, err := w.svc.Restore(ctx, k)
	wantRefusal(t, "a restore of a live version", err, http.StatusConflict, exists)
	_, err = w.svc.Restore(ctx, bundleKey("9.9.9"))
	wantRefusal(t, "a restore of an unknown version", err, http.StatusNotFound,
		"No deleted Release Bundle to restore: release-bundles-v2/app/9.9.9")

	must(t, w.svc.DeleteVersion(ctx, k, true))
	queued := len(w.work.keys)
	v, err := w.svc.Restore(ctx, k)
	must(t, err)
	if v.Status != model.VersionCompleted || !v.Created.Equal(before.Created) || v.ManifestSHA256 != before.ManifestSHA256 ||
		v.KeyName != before.KeyName || v.CreatedBy != before.CreatedBy || v.ArtifactCount != before.ArtifactCount {
		t.Fatalf("the restored version is %+v, was %+v", v, before)
	}
	if v.Tag != "" || v.CurrentStage != "" || !v.CurrentPromotion.IsZero() || v.ReleaseStatus != model.PreRelease {
		t.Fatalf("the restored version has the tag %q, the stage %q at %v and is %s", v.Tag, v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus)
	}
	if got := w.items.tree(); !maps.Equal(got, tree) {
		t.Fatalf("the restored folder holds %v, held %v", got, tree)
	}
	restored := w.files(t, k)
	if len(restored) != len(files) || restored[0].Path != files[0].Path || restored[2].SHA256 != files[2].SHA256 {
		t.Fatalf("the restored file rows are %+v, were %+v", restored, files)
	}
	if len(w.items.held) != 0 {
		t.Fatalf("holds left after the restore: %v", w.items.held)
	}
	w.notDeleted(t, "a restored version", k)
	if len(w.work.keys) != queued+1 || w.work.kinds[queued] != SnapshotKind || w.work.keys[queued] != k.String() {
		t.Fatalf("the restore queued %q %q", w.work.kinds, w.work.keys)
	}
	_, err = w.svc.Restore(ctx, k)
	wantRefusal(t, "a second restore", err, http.StatusConflict, exists)

	// A version created beside a deleted one, at a later time.
	must(t, w.svc.DeleteVersion(ctx, k, true))
	first := w.deleted(t, k)
	_, counts := kept(before, files)
	w.svc.Now = func() time.Time { return createdAt.Add(24 * time.Hour) }
	if again := w.complete(t, "1.0.0"); again != k {
		t.Fatalf("created %s", again)
	}
	second := w.version(t, k)
	if second.Created.Equal(before.Created) || second.ManifestSHA256 == before.ManifestSHA256 {
		t.Fatalf("the second version has the first one's time %v or statement %s", second.Created, second.ManifestSHA256)
	}
	if entry := w.deleted(t, k); entry.Version.ManifestSHA256 != first.Version.ManifestSHA256 || !maps.Equal(w.items.held, counts) {
		t.Fatalf("a create beside a deleted version changed the entry to %+v or the holds to %v", entry.Version, w.items.held)
	}
	_, err = w.svc.Restore(ctx, k)
	wantRefusal(t, "a restore beside a live version", err, http.StatusConflict, exists)

	// The older entry's release fails: the delete fails whole.
	w.items.releaseErr = errFault
	undo := w.items.snapshot()
	if err := w.svc.DeleteVersion(ctx, k, true); !errors.Is(err, errFault) {
		t.Fatalf("a delete that cannot release the older entry = %v", err)
	}
	undo()
	w.items.releaseErr = nil
	if entry := w.deleted(t, k); entry.Version.ManifestSHA256 != first.Version.ManifestSHA256 {
		t.Fatalf("the failed delete replaced the entry by %+v", entry.Version)
	}

	must(t, w.svc.DeleteVersion(ctx, k, true))
	_, counts = kept(second, w.deleted(t, k).Files)
	if entry := w.deleted(t, k); entry.Version.ManifestSHA256 != second.ManifestSHA256 || !maps.Equal(w.items.held, counts) {
		t.Fatalf("after the second delete the entry is %+v and the holds %v, want %v", entry.Version, w.items.held, counts)
	}
	v, err = w.svc.Restore(ctx, k)
	must(t, err)
	if !v.Created.Equal(second.Created) || v.ManifestSHA256 != second.ManifestSHA256 || len(w.items.held) != 0 {
		t.Fatalf("the restore brought back %+v, holds %v", v, w.items.held)
	}

	for name, arm := range map[string]func(w *createWorld, k model.VersionKey){
		"the permission": func(w *createWorld, _ model.VersionKey) { w.decider.Admin = false },
		"the version's read": func(w *createWorld, _ model.VersionKey) {
			w.store.fail["Get"] = w.store.calls["Get"] + 1
		},
		"the entry's read": func(w *createWorld, _ model.VersionKey) {
			w.store.fail["DeletedGet"] = w.store.calls["DeletedGet"] + 1
		},
		"the version's write": func(w *createWorld, _ model.VersionKey) {
			w.store.fail["Create"] = w.store.calls["Create"] + 1
		},
		"the files' write": func(w *createWorld, _ model.VersionKey) { w.store.fail["Add"] = w.store.calls["Add"] + 1 },
		"the statement's put": func(w *createWorld, _ model.VersionKey) {
			w.items.failAt = w.items.calls + 1
		},
		"the statement's read": func(w *createWorld, _ model.VersionKey) { w.items.openErr = errFault },
		"the document's put": func(w *createWorld, _ model.VersionKey) {
			w.items.failAt = w.items.calls + 2
		},
		"the queue": func(w *createWorld, _ model.VersionKey) { w.work.err = errFault },
		"a create in between": func(w *createWorld, k model.VersionKey) {
			w.store.onCreate = func(ctx context.Context) {
				w.store.onCreate = nil
				must(t, w.store.Store.Versions().Create(ctx, model.Version{Key: k, Status: model.VersionStarted, Created: createdAt}))
			}
		},
	} {
		w, k := newDeleteWorld(t)
		must(t, w.svc.DeleteVersion(ctx, k, true))
		held := maps.Clone(w.items.held)
		arm(w, k)
		undo := w.items.snapshot()
		_, err := w.svc.Restore(ctx, k)
		undo()
		switch name {
		case "the permission":
			if !forbidden(err) {
				t.Fatalf("%s: %v", name, err)
			}
		case "a create in between":
			wantRefusal(t, name, err, http.StatusConflict, exists)
		default:
			if !errors.Is(err, errFault) {
				t.Fatalf("%s: %v, want the fault", name, err)
			}
		}
		w.absent(t, name, k)
		if entry := w.deleted(t, k); len(entry.Held) != 5 || !maps.Equal(w.items.held, held) {
			t.Fatalf("%s: the entry holds %q and the fake %v", name, entry.Held, w.items.held)
		}
	}

	// The copy fails after the restore is recorded: the version waits
	// STARTED with its entry and holds, and the queue's run finishes it.
	w, k = newDeleteWorld(t)
	must(t, w.svc.DeleteVersion(ctx, k, true))
	w.store.fail["GetForUpdate"] = w.store.calls["GetForUpdate"] + 1
	if _, err := w.svc.Restore(ctx, k); !errors.Is(err, errFault) {
		t.Fatalf("a restore whose copy fails = %v", err)
	}
	if got := w.version(t, k).Status; got != model.VersionStarted || len(w.deleted(t, k).Held) != 5 || len(w.items.held) != 4 {
		t.Fatalf("after the failed copy the version is %s and the holds %v", got, w.items.held)
	}
	w.disarm()
	for name, arm := range map[string]func(){
		"the entry's read":    func() { w.store.fail["DeletedGet"] = w.store.calls["DeletedGet"] + 1 },
		"a hold's release":    func() { w.items.releaseErr = errFault },
		"the entry's removal": func() { w.store.fail["DeletedRemove"] = w.store.calls["DeletedRemove"] + 1 },
	} {
		arm()
		undo := w.items.snapshot()
		if err := w.svc.Snapshot.Run(ctx, k); !errors.Is(err, errFault) {
			t.Fatalf("%s: the copy = %v", name, err)
		}
		undo()
		w.disarm()
		if got := w.version(t, k).Status; got != model.VersionStarted || len(w.deleted(t, k).Held) != 5 {
			t.Fatalf("%s: the version is %s", name, got)
		}
	}
	must(t, w.svc.Snapshot.Run(ctx, k))
	if got := w.version(t, k).Status; got != model.VersionCompleted || len(w.items.held) != 0 {
		t.Fatalf("after the queue's run the version is %s and the holds %v", got, w.items.held)
	}
	w.notDeleted(t, "a version the queue finished", k)
}

// TestUnitBundleV2Deleted: the deleted list holds the entries of one
// repository that the caller may read, in the order asked for, and its
// total and its window count those alone.
func TestUnitBundleV2Deleted(t *testing.T) {
	w := newCreateWorld(t)
	ctx := t.Context()
	put := func(repository, name, version string, minute int) {
		t.Helper()
		k := model.VersionKey{Repository: repository, Name: name, Version: version}
		must(t, w.store.Store.DeletedVersions().Put(ctx, model.DeletedVersion{
			Version: model.Version{Key: k, Status: model.VersionCompleted, Created: createdAt}, DeletedBy: "bob",
			DeletedAt: deletedAt.Add(time.Duration(minute) * time.Minute),
		}))
	}
	put(model.DefaultRepository, "app", "1.0", 1)
	put(model.DefaultRepository, "web", "1.0", 2)
	put(model.DefaultRepository, "app", "2.0", 3)
	put(model.DefaultRepository, "app", "3.0", 4)
	put("alpha-release-bundles-v2", "app", "9.0", 5)
	listed := func(ctx context.Context, step, orderBy string, asc bool, window port.Window, want []string, wantTotal int) {
		t.Helper()
		got, total, err := w.svc.Deleted(ctx, model.DefaultRepository, orderBy, asc, window)
		must(t, err)
		names := make([]string, 0, len(got))
		for _, d := range got {
			names = append(names, d.Version.Key.Name+"/"+d.Version.Key.Version)
		}
		if !slices.Equal(names, want) || total != wantTotal {
			t.Fatalf("%s: %q of %d, want %q of %d", step, names, total, want, wantTotal)
		}
	}
	all, wide := caller(t), port.Window{Limit: 10}
	listed(all, "the newest deletion first", port.OrderDeleted, false, wide, []string{"app/3.0", "app/2.0", "web/1.0", "app/1.0"}, 4)
	listed(all, "ascending", port.OrderDeleted, true, wide, []string{"app/1.0", "web/1.0", "app/2.0", "app/3.0"}, 4)
	listed(all, "by name", port.OrderName, true, wide, []string{"app/1.0", "app/2.0", "app/3.0", "web/1.0"}, 4)
	listed(all, "a window", port.OrderDeleted, false, port.Window{Offset: 1, Limit: 2}, []string{"app/2.0", "web/1.0"}, 4)
	listed(all, "a window past the end", port.OrderDeleted, false, port.Window{Offset: 4, Limit: 2}, []string{}, 4)
	apps := only(t, func(path string) bool { return strings.HasPrefix(path, "app/") })
	listed(apps, "the readable entries", port.OrderDeleted, false, wide, []string{"app/3.0", "app/2.0", "app/1.0"}, 3)
	listed(apps, "a window of the readable entries", port.OrderDeleted, false, port.Window{Offset: 2, Limit: 5}, []string{"app/1.0"}, 3)
	listed(only(t, func(string) bool { return false }), "nothing readable", port.OrderDeleted, false, wide, []string{}, 0)

	if _, _, err := w.svc.Deleted(all, model.DefaultRepository, port.OrderDeleted, false, port.Window{}); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a window without a limit = %v", err)
	}
	if _, _, err := w.svc.Deleted(all, model.DefaultRepository, "size", false, wide); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("an unknown order = %v", err)
	}
	w.store.fail["DeletedList"] = w.store.calls["DeletedList"] + 1
	if _, _, err := w.svc.Deleted(all, model.DefaultRepository, port.OrderDeleted, false, wide); !errors.Is(err, errFault) {
		t.Fatalf("a list that fails = %v", err)
	}
}

// fakePolicies answers the storage policy a test sets.
type fakePolicies struct {
	days int
	err  error
}

func (f *fakePolicies) Current(context.Context) (artifactsapi.StoragePolicy, error) {
	return artifactsapi.StoragePolicy{TrashRetentionDays: f.days}, f.err
}

func (f *fakePolicies) Plan(context.Context, artifactsapi.StoragePolicyChange, time.Time) (artifactsapi.StoragePolicyResult, error) {
	return artifactsapi.StoragePolicyResult{}, errFault
}

func (f *fakePolicies) Apply(context.Context, artifactsapi.StoragePolicyChange, time.Time) (artifactsapi.StoragePolicyResult, error) {
	return artifactsapi.StoragePolicyResult{}, errFault
}

// newPurgeWorld is a Purger over a createWorld's store and items with three
// deleted versions: one deleted 20 days before the world's clock, one 14
// days before it and one 13, each holding its own content. The clock is
// months before any day the tests run on, so a pass that reads the real
// time finds all three past the retention.
func newPurgeWorld(t *testing.T) (*createWorld, *fakePolicies, Purger) {
	t.Helper()
	w := newCreateWorld(t)
	now := createdAt.Add(-100 * 24 * time.Hour)
	for version, days := range map[string]int{"1.0": 20, "2.0": 14, "3.0": 13} {
		held := []string{"sha-" + version, "sha-" + version, "manifest-" + version}
		for _, sha := range held {
			must(t, w.items.Hold(t.Context(), artifactsapi.BundleContent{SHA256: sha, Size: 1}))
		}
		must(t, w.store.Store.DeletedVersions().Put(t.Context(), model.DeletedVersion{
			Version:   model.Version{Key: bundleKey(version), Status: model.VersionCompleted, Created: createdAt},
			DeletedBy: "bob", DeletedAt: now.Add(-time.Duration(days) * 24 * time.Hour), Held: held,
		}))
	}
	policies := &fakePolicies{days: 14}
	return w, policies, Purger{Store: w.store, Items: w.items, Policies: policies, Now: func() time.Time { return now }}
}

func (w *createWorld) deletedVersions(t *testing.T) []string {
	t.Helper()
	list, _, err := w.store.Store.DeletedVersions().List(t.Context(), model.DefaultRepository, port.OrderVersion, true, port.Window{Limit: 100})
	must(t, err)
	out := make([]string, 0, len(list))
	for _, d := range list {
		out = append(out, d.Version.Key.Version)
	}
	return out
}

// TestUnitBundleV2Purge: a pass forgets the deleted versions that were
// deleted the retention or longer ago and releases their holds, and leaves
// the newer ones. A retention of zero purges all. An entry whose version is
// being restored is left until the restore is done. A fault stops the pass
// with what it purged so far purged.
func TestUnitBundleV2Purge(t *testing.T) {
	ctx := t.Context()
	w, policies, p := newPurgeWorld(t)
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); !slices.Equal(got, []string{"3.0"}) {
		t.Fatalf("after the pass the deleted versions are %q", got)
	}
	if want := map[string]int{"sha-3.0": 2, "manifest-3.0": 1}; !maps.Equal(w.items.held, want) {
		t.Fatalf("after the pass the holds are %v, want %v", w.items.held, want)
	}
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); !slices.Equal(got, []string{"3.0"}) {
		t.Fatalf("a second pass left %q", got)
	}
	policies.days = 0
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); len(got) != 0 || len(w.items.held) != 0 {
		t.Fatalf("with no retention the pass left %q and the holds %v", got, w.items.held)
	}

	// A version that a restore recorded and whose copy is not done.
	w, _, p = newPurgeWorld(t)
	w.seedVersion(t, bundleKey("1.0"), model.VersionStarted)
	w.seedVersion(t, bundleKey("2.0"), model.VersionCompleted)
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); !slices.Equal(got, []string{"1.0", "3.0"}) {
		t.Fatalf("with a restore under way the pass left %q", got)
	}
	if w.items.held["sha-1.0"] != 2 || w.items.held["sha-2.0"] != 0 {
		t.Fatalf("with a restore under way the holds are %v", w.items.held)
	}

	// Without a clock the pass reads the time, long after the world's.
	w, _, p = newPurgeWorld(t)
	p.Now = nil
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); len(got) != 0 {
		t.Fatalf("a pass at the present time left %q", got)
	}

	for name, arm := range map[string]func(w *createWorld, policies *fakePolicies){
		"the retention's read": func(_ *createWorld, policies *fakePolicies) { policies.err = errFault },
		"the list":             func(w *createWorld, _ *fakePolicies) { w.store.fail["DeletedBefore"] = 1 },
		"the version's read":   func(w *createWorld, _ *fakePolicies) { w.store.fail["GetForUpdate"] = 1 },
		"the entry's read":     func(w *createWorld, _ *fakePolicies) { w.store.fail["DeletedGet"] = 1 },
		"a hold's release":     func(w *createWorld, _ *fakePolicies) { w.items.releaseErr = errFault },
		"the entry's removal":  func(w *createWorld, _ *fakePolicies) { w.store.fail["DeletedRemove"] = 1 },
	} {
		w, policies, p := newPurgeWorld(t)
		arm(w, policies)
		if err := p.Run(ctx); !errors.Is(err, errFault) {
			t.Fatalf("%s: %v, want the fault", name, err)
		}
		if got := w.deletedVersions(t); !slices.Equal(got, []string{"1.0", "2.0", "3.0"}) {
			t.Fatalf("%s: the pass left %q", name, got)
		}
	}

	// An entry that is gone, or was replaced by a newer deletion, between
	// the list and its turn is left alone.
	w, _, p = newPurgeWorld(t)
	replaced := w.deleted(t, bundleKey("2.0"))
	replaced.DeletedAt = p.Now().Add(-24 * time.Hour)
	w.store.onLockIn = func(ctx context.Context) {
		w.store.onLockIn = nil
		must(t, w.store.Store.DeletedVersions().Remove(ctx, bundleKey("1.0")))
		must(t, w.store.Store.DeletedVersions().Put(ctx, replaced))
	}
	must(t, p.Run(ctx))
	if got := w.deletedVersions(t); !slices.Equal(got, []string{"2.0", "3.0"}) {
		t.Fatalf("after a pass that met changed entries the deleted versions are %q", got)
	}
}

// TestUnitBundleV2ForgetRepository: everything kept of one storing
// repository goes, live and deleted, and the holds of its deleted versions
// are released; another repository keeps all of its own.
func TestUnitBundleV2ForgetRepository(t *testing.T) {
	ctx := t.Context()
	const other = "alpha-release-bundles-v2"
	world := func(t *testing.T) *createWorld {
		w := newCreateWorld(t)
		for _, repository := range []string{model.DefaultRepository, other} {
			live := model.VersionKey{Repository: repository, Name: "app", Version: "2.0"}
			must(t, w.store.Store.Versions().Create(ctx, model.Version{Key: live, Status: model.VersionCompleted, Created: createdAt}))
			must(t, w.store.Store.VersionFiles().Add(ctx, live, []model.VersionFile{{PackageType: "generic", Path: "a.txt", SHA256: "sha-a"}}))
			held := []string{"sha-" + repository, "sha-" + repository}
			for _, sha := range held {
				must(t, w.items.Hold(ctx, artifactsapi.BundleContent{SHA256: sha, Size: 1}))
			}
			must(t, w.store.Store.DeletedVersions().Put(ctx, model.DeletedVersion{
				Version:   model.Version{Key: model.VersionKey{Repository: repository, Name: "app", Version: "1.0"}, Created: createdAt},
				DeletedAt: deletedAt, Held: held,
			}))
		}
		return w
	}
	count := func(w *createWorld, repository string) (live, deleted int) {
		_, live, err := w.store.Store.Versions().List(ctx, port.VersionQuery{Repository: repository, Window: port.Window{Limit: 10}})
		must(t, err)
		_, deleted, err = w.store.Store.DeletedVersions().List(ctx, repository, "", false, port.Window{Limit: 10})
		must(t, err)
		return live, deleted
	}

	w := world(t)
	must(t, ForgetRepository(ctx, w.store, w.items, model.DefaultRepository))
	if live, deleted := count(w, model.DefaultRepository); live != 0 || deleted != 0 {
		t.Fatalf("the forgotten repository has %d versions and %d deleted ones", live, deleted)
	}
	if live, deleted := count(w, other); live != 1 || deleted != 1 {
		t.Fatalf("the other repository has %d versions and %d deleted ones", live, deleted)
	}
	if want := map[string]int{"sha-" + other: 2}; !maps.Equal(w.items.held, want) {
		t.Fatalf("the holds are %v, want %v", w.items.held, want)
	}
	must(t, ForgetRepository(ctx, w.store, w.items, model.DefaultRepository))
	must(t, ForgetRepository(ctx, w.store, w.items, "none"))

	// Without the item port nothing was ever held, and the records go.
	w = world(t)
	must(t, ForgetRepository(ctx, w.store, nil, other))
	if live, deleted := count(w, other); live != 0 || deleted != 0 {
		t.Fatalf("without items the repository has %d versions and %d deleted ones", live, deleted)
	}

	for name, arm := range map[string]func(w *createWorld){
		"the list":                func(w *createWorld) { w.store.fail["DeletedList"] = 1 },
		"a hold's release":        func(w *createWorld) { w.items.releaseErr = errFault },
		"the deleted entries":     func(w *createWorld) { w.store.fail["DeletedForget"] = 1 },
		"the versions of the key": func(w *createWorld) { w.store.fail["Forget"] = 1 },
	} {
		w := world(t)
		arm(w)
		if err := ForgetRepository(ctx, w.store, w.items, model.DefaultRepository); !errors.Is(err, errFault) {
			t.Fatalf("%s: %v, want the fault", name, err)
		}
	}
}

// TestUnitBundleV2FollowProject: the versions of a storing repository take
// the project it has, and lose theirs with it; another repository's keep
// their own, and a repository that is gone changes nothing.
func TestUnitBundleV2FollowProject(t *testing.T) {
	ctx := t.Context()
	const moved, other = "alpha-release-bundles-v2", "gamma-release-bundles-v2"
	w := newCreateWorld(t)
	key := func(repository string) model.VersionKey {
		return model.VersionKey{Repository: repository, Name: "app", Version: "1.0"}
	}
	for repository, project := range map[string]string{moved: "alpha", other: "gamma"} {
		must(t, w.store.Store.Versions().Create(ctx, model.Version{
			Key: key(repository), ProjectKey: project, Status: model.VersionCompleted, Created: createdAt,
		}))
	}
	for _, project := range []string{"beta", ""} {
		repositories := fakeRepositories{configs: map[string]repo.Config{moved: {Key: moved, ProjectKey: project}}}
		must(t, FollowProject(ctx, w.store, repositories, moved))
		must(t, FollowProject(ctx, w.store, repositories, other))
		if got := w.version(t, key(moved)).ProjectKey; got != project {
			t.Fatalf("the version belongs to %q, want %q", got, project)
		}
		if got := w.version(t, key(other)).ProjectKey; got != "gamma" {
			t.Fatalf("the other repository's version belongs to %q", got)
		}
	}
	if err := FollowProject(ctx, w.store, fakeRepositories{err: errFault}, moved); !errors.Is(err, errFault) {
		t.Fatalf("a read that fails = %v", err)
	}
	w.store.fail["SetProject"] = everyCall
	repositories := fakeRepositories{configs: map[string]repo.Config{moved: {Key: moved}}}
	if err := FollowProject(ctx, w.store, repositories, moved); !errors.Is(err, errFault) {
		t.Fatalf("a write that fails = %v", err)
	}
}

// TestUnitBundleV2RecordsCurrentProject: a version is recorded in the
// project its storing repository has when the record is written, whatever
// it had when the request began or when the version was deleted: a create,
// a create that fails on its sources, and a restore. A repository that
// cannot be read fails each, and nothing is recorded.
func TestUnitBundleV2RecordsCurrentProject(t *testing.T) {
	ctx := caller(t)
	in := func(project string) fakeRepositories {
		return fakeRepositories{configs: map[string]repo.Config{
			model.DefaultRepository: {Key: model.DefaultRepository, Class: repo.Local, PackageType: repo.ReleaseBundles, ProjectKey: project},
		}}
	}
	for name, request := range map[string]CreateRequest{
		"a create":              artifacts("1.0.0", "libs-local/app/a.txt"),
		"a create without file": artifacts("1.0.0", "libs-local/none.txt"),
	} {
		w := newCreateWorld(t)
		w.svc.Repositories = fakeRepositories{err: errFault}
		_, err := w.svc.Create(ctx, request)
		wantFault(t, name+" whose repository cannot be read", err)
		w.absent(t, name, request.Key)
		w.svc.Repositories = in("beta")
		_, _ = w.svc.Create(ctx, request)
		if got := w.version(t, request.Key).ProjectKey; got != "beta" {
			t.Fatalf("%s is recorded in %q, want beta", name, got)
		}
	}

	w, k := newDeleteWorld(t)
	must(t, w.svc.DeleteVersion(ctx, k, true))
	w.svc.Repositories = fakeRepositories{err: errFault}
	_, err := w.svc.Restore(ctx, k)
	wantFault(t, "a restore whose repository cannot be read", err)
	w.absent(t, "the failed restore", k)
	w.svc.Repositories = in("beta")
	v, err := w.svc.Restore(ctx, k)
	must(t, err)
	if v.ProjectKey != "beta" {
		t.Fatalf("the restored version belongs to %q, want beta", v.ProjectKey)
	}
}
