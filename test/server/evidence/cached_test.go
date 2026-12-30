package evidence_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// cachedWorld is lifeWorld whose remote repository up reads a scripted
// upstream that counts its requests, with the cache's own maintenance to
// run by hand.
//
// up evicts what was unused for an hour. Nothing runs on a timer: clean
// moves the clock two hours on and runs the unused clean-up to its end,
// so every file the cache holds is evicted by it. The retrieval policy
// reads the same clock, which only moves forward, so nothing the cache
// records is ever in the clean-up's future.
//
// Users, besides fileWorld's: erin holds Read and Annotate on up's
// org/**, and ruth Read and Delete there. Neither is an administrator,
// and neither holds anything on libs-local.
type cachedWorld struct {
	*lifeWorld
	up          *fakeupstream.Server
	items       *item.Service
	maintenance *work.Queue
	ahead       time.Duration
}

func (w *cachedWorld) now() time.Time { return time.Now().Add(w.ahead) }

func newCachedWorld(t *testing.T, st harness.Store) *cachedWorld {
	t.Helper()
	ctx := t.Context()
	w := &cachedWorld{up: fakeupstream.New(t, fakeupstream.Options{})}
	w.lifeWorld = newLifeWorld(t, st, func(c *harness.Config) {
		pool := new(upstream.Pool)
		t.Cleanup(pool.Close)
		policy := &remote.Policy{
			Store: st, Blobs: c.Blobs,
			Items: &item.Service{Store: st, Blobs: c.Blobs, Formats: ecosystem.For},
			Pool:  pool, Now: w.now, Key: []byte("evidence-test-cache-key"),
			Options: func(context.Context, repo.Config) (remote.Options, error) {
				return remote.Options{Revision: "evidence-test"}, nil
			},
		}
		c.RemoteSources = &source.Service{
			Resolve: func(ctx context.Context, r repo.Config) (artmodel.SourceIdentity, error) {
				return st.RemoteCache().Source(ctx, r.Key)
			},
			HTTP: policy, Cache: policy,
		}
	})
	c, err := st.Repos().Get(ctx, "up")
	if err != nil {
		t.Fatal(err)
	}
	c.URL, c.UnusedArtifactsCleanupPeriodHours = w.up.URL, new(1)
	if err := st.Repos().Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	w.items = &item.Service{Store: st, Blobs: w.blobs, Formats: ecosystem.For, Now: w.now}
	queued, ok := st.(events.Store)
	if !ok {
		t.Fatal("the composite store is not the work queue's store")
	}
	if w.maintenance, err = work.New(queued, work.Options{Now: w.now}); err != nil {
		t.Fatal(err)
	}
	if err := w.items.RegisterCacheMaintenance(ctx, w.maintenance); err != nil {
		t.Fatal(err)
	}
	w.user("erin", accessapi.ResourceArtifact, "up", "org/**", accessapi.ActionRead|accessapi.ActionAnnotate)
	w.user("ruth", accessapi.ResourceArtifact, "up", "org/**", accessapi.ActionRead|accessapi.ActionDelete)
	return w
}

// serve makes the upstream answer content at p, with the headers given as
// name, value pairs.
func (w *cachedWorld) serve(p, content string, headers ...string) {
	w.t.Helper()
	h := http.Header{}
	for i := 0; i < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	w.up.Set("/"+p, fakeupstream.Resource{Body: []byte(content), Header: h})
}

// fetch downloads p of up as the administrator, which caches it, and
// fails unless the answer is want.
func (w *cachedWorld) fetch(p, want string) {
	w.t.Helper()
	rec := w.must(w.send(http.MethodGet, "/artifactory/up/"+p, "admin", ""), http.StatusOK)
	if got := rec.Body.String(); got != want {
		w.t.Fatalf("the download of up/%s answered %q, want %q", p, got, want)
	}
}

// cache stores body at p of repoKey's cache through the cache's own
// write, which is the one a fetch ends in, without an upstream.
func (w *cachedWorld) cache(repoKey, p string, kind artmodel.RemoteKind, body []byte) {
	w.t.Helper()
	ctx := w.t.Context()
	c, err := w.store.Repos().Get(ctx, repoKey)
	if err != nil {
		w.t.Fatal(err)
	}
	token, err := w.store.RemoteCache().Begin(ctx, artmodel.RemoteCacheKey{RepoKey: repoKey, Path: p})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.items.Cache(ctx, item.CacheUpload{
		Token: token, Repo: c, Kind: kind, Body: bytes.NewReader(body), Length: int64(len(body)),
	}); err != nil {
		w.t.Fatal(err)
	}
}

// clean moves the clock two hours on and runs up's unused clean-up to its
// end.
func (w *cachedWorld) clean() {
	w.t.Helper()
	ctx := w.t.Context()
	w.ahead += 2 * time.Hour
	if _, err := w.maintenance.RunDue(ctx, item.KindCacheCleanupSchedule); err != nil {
		w.t.Fatal(err)
	}
	for range 100 {
		n, err := w.maintenance.RunDue(ctx, item.KindCacheCleanup)
		if err != nil {
			w.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	w.t.Fatal("the unused clean-up does not end")
}

// held lists what repoKey's cache holds, as tree lists a repository's own
// items; nothing when the repository is gone.
func (w *cachedWorld) held(repoKey string) []string {
	w.t.Helper()
	out := []string{}
	page := kernel.Page{Limit: kernel.MaxLimit}
	for {
		batch, next, err := w.store.Items().Descendants(w.t.Context(), repoKey, true, "", page)
		if errors.Is(err, kernel.ErrNotFound) {
			return out
		}
		if err != nil {
			w.t.Fatal(err)
		}
		for _, it := range batch {
			if it.Folder {
				out = append(out, it.FullPath()+"/")
				continue
			}
			out = append(out, it.FullPath()+" "+it.Actual.SHA256)
		}
		if next == "" {
			slices.Sort(out)
			return out
		}
		page.After = next
	}
}

// has reports whether repoKey's cache holds a file at p.
func (w *cachedWorld) has(repoKey, p string) bool {
	w.t.Helper()
	it, err := w.store.Items().Get(w.t.Context(), repoKey, true, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return false
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return !it.Folder
}

// evidenceOf is the evidence repoKey's cache holds for the file at
// subject: each file's path below the subject's evidence folder, with its
// SHA-256.
func (w *cachedWorld) evidenceOf(repoKey, subject string) map[string]string {
	w.t.Helper()
	folder := artifactsapi.EvidenceSubjectFolder(subject) + "/"
	out := map[string]string{}
	for _, line := range w.held(repoKey) {
		if p, sum, file := strings.Cut(line, " "); file && strings.HasPrefix(p, folder) {
			out[strings.TrimPrefix(p, folder)] = sum
		}
	}
	return out
}

// evidenceIn is every evidence file repoKey's cache holds, each as its
// path and SHA-256.
func (w *cachedWorld) evidenceIn(repoKey string) []string {
	w.t.Helper()
	out := []string{}
	for _, line := range w.held(repoKey) {
		if _, _, file := strings.Cut(line, " "); file && strings.HasPrefix(line, artifactsapi.EvidenceFolder+"/") {
			out = append(out, line)
		}
	}
	return out
}

// cachedSubject is a cached file with one piece of evidence: the record,
// the create's answer and the evidence files, as they were when the
// evidence was attached.
type cachedSubject struct {
	repository, path string
	record           evidenceapi.Evidence
	answer           map[string]any
	files            map[string]string
}

// attach posts body as user about the file at p of repository's cache and
// returns it with its evidence, once the index has heard of the files.
func (w *cachedWorld) attach(user, repository, p, body string) cachedSubject {
	w.t.Helper()
	answer := w.created(user, repository+"/"+p, body)
	id, _ := answer["id"].(string)
	if id == "" || answer["repository"] != repository || answer["path"] != p {
		w.t.Fatalf("the create about %s/%s answered %v", repository, p, answer)
	}
	w.sync()
	s := cachedSubject{repository: repository, path: p, record: w.record(id), answer: answer, files: w.evidenceOf(repository, p)}
	if len(s.files) == 0 {
		w.t.Fatalf("the cache of %s holds no evidence file for %s: %q", repository, p, w.held(repository))
	}
	return s
}

// stored fails unless the cache still holds every evidence file s had,
// with the same bytes, and the index its record, equal in every field.
func (w *cachedWorld) stored(step string, s cachedSubject) {
	w.t.Helper()
	got := w.evidenceOf(s.repository, s.path)
	for p, sum := range s.files {
		if got[p] != sum {
			w.t.Errorf("%s: the evidence file %s of %s/%s holds %q, want %s", step, p, s.repository, s.path, got[p], sum)
		}
	}
	w.wantRecord(step, s.record)
}

// hidden fails unless s's evidence is stored and on no read: by subject,
// by search or by id.
func (w *cachedWorld) hidden(step string, s cachedSubject) {
	w.t.Helper()
	w.stored(step, s)
	if got := w.reads(s.repository + "/" + s.path); slices.Contains(got, s.record.ID) {
		w.t.Errorf("%s: a read by subject returns the evidence: %q", step, got)
	}
	list, _ := w.searched("admin", "repository_key="+s.repository)
	if got := idsIn(w.t, list); slices.Contains(got, s.record.ID) {
		w.t.Errorf("%s: a search returns the evidence: %q", step, got)
	}
	if rec := w.byID("admin", s.record.ID, ""); rec.Code != http.StatusNotFound {
		w.t.Errorf("%s: a read by id answers %d %s, want 404", step, rec.Code, rec.Body)
	}
}

// shown fails unless s's evidence is stored and a read by subject
// returns it, and it alone, as the create answered it: the same id and
// verdict.
func (w *cachedWorld) shown(step string, s cachedSubject) {
	w.t.Helper()
	w.stored(step, s)
	list := w.listed("admin", s.repository+"/"+s.path)
	if len(list) != 1 || !reflect.DeepEqual(list[0], any(s.answer)) {
		w.t.Errorf("%s: a read by subject returns\n%v\nwant the evidence as it was created\n%v", step, list, s.answer)
	}
	found, _ := w.searched("admin", "repository_key="+s.repository)
	if got := idsIn(w.t, found); !slices.Contains(got, s.record.ID) {
		w.t.Errorf("%s: a search returns %q, want the evidence among them", step, got)
	}
	if rec := w.byID("admin", s.record.ID, ""); rec.Code != http.StatusOK {
		w.t.Errorf("%s: a read by id answers %d %s, want 200", step, rec.Code, rec.Body)
	}
}

// TestAccEvidenceCachedCreateAndRead: erin, who holds Read and Annotate
// on the remote repository and is no administrator, attaches evidence to
// a file its cache holds: by the repository's key, by its cache's key and
// through a virtual repository. Each is the remote repository's evidence,
// stored in its cache below .evidence/ with no retrieval entry, and she
// reads it and finds it by search under either key. ruth, who holds
// Delete, revokes it; erin may not. A file the upstream has and the cache
// does not is not found, and none of this sends the upstream a request
// (#2783, LIFE-01b; P23 decision 71).
func TestAccEvidenceCachedCreateAndRead(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		const (
			p        = "org/lib/1.0/lib-1.0.jar"
			content  = "a third-party library"
			uncached = "org/lib/1.0/uncached.jar"
		)
		w.serve(p, content)
		w.fetch(p, content)
		w.serve(uncached, "never downloaded")
		asked := w.up.Count("", "")

		folder := register.Folder(p, sha256Hex(content))
		var all []cachedSubject
		for key, stage := range map[string]string{"up": "review", "up-cache": "licence", "virt": "scan"} {
			answer := w.created("erin", key+"/"+p, w.signed(content, `,"stage":"`+stage+`"`))
			uri, _ := answer["uri"].(string)
			if answer["repository"] != "up" || answer["path"] != p || answer["verified"] != true || answer["created_by"] != "erin" ||
				!strings.HasPrefix(uri, "up/"+folder+"/") {
				t.Fatalf("created under the key %s: %v, want the remote repository's evidence", key, answer)
			}
			id, _ := answer["id"].(string)
			if id != register.ID("up", strings.TrimPrefix(uri, "up/")) {
				t.Errorf("created under the key %s: the id %s is not that of %s", key, id, uri)
			}
			w.sync()
			all = append(all, cachedSubject{repository: "up", path: p, record: w.record(id), answer: answer})
			// The file is an item of the cache.
			if !w.has("up", strings.TrimPrefix(uri, "up/")) {
				t.Errorf("created under the key %s: the cache holds no file at %s: %q", key, uri, w.held("up"))
			}
		}
		want := make([]string, 0, len(all))
		for _, s := range all {
			want = append(want, s.record.ID)
			if s.record.Subject.Repository != "up" || s.record.Subject.Path != p || s.record.CreatedBy != "erin" {
				t.Errorf("the record %+v, want the remote repository's", s.record)
			}
		}
		slices.Sort(want)
		for _, line := range w.tree("up") {
			if strings.HasPrefix(line, artifactsapi.EvidenceFolder) {
				t.Errorf("the remote repository holds %q outside its cache", line)
			}
		}
		entries, _, err := st.RemoteCache().List(t.Context(), "up", artifactsapi.EvidenceFolder, kernel.Page{Limit: 100})
		if err != nil || len(entries) != 0 {
			t.Errorf("the evidence files have %d retrieval entries, %v; want none", len(entries), err)
		}

		sorted := func(list []any) []string {
			got := idsIn(t, list)
			slices.Sort(got)
			return got
		}
		for _, key := range []string{"up", "up-cache", "virt"} {
			if got := sorted(w.listed("erin", key+"/"+p)); !slices.Equal(got, want) {
				t.Errorf("erin reads %s/%s: %q, want %q", key, p, got, want)
			}
		}
		for _, key := range []string{"up", "up-cache"} {
			list, link := w.searched("erin", "repository_key="+key)
			if got := sorted(list); !slices.Equal(got, want) || link != "" {
				t.Errorf("erin searches %s: %q, Link %q; want %q", key, got, link, want)
			}
		}
		// bob holds nothing on the remote repository.
		refused(t, "bob reads a cached file's evidence", w.send(http.MethodGet, subjectBase+"up/"+p, "bob", ""), 403, "Forbidden")
		refused(t, "bob creates on a cached file", w.send(http.MethodPost, subjectBase+"up-cache/"+p, "bob", w.signed(content, "")), 403, "Forbidden")
		if list := w.listed("bob", "virt/"+p); len(list) != 0 {
			t.Errorf("bob reads through the virtual repository: %v", list)
		}
		if list, _ := w.searched("bob", "repository_key=up"); len(list) != 0 {
			t.Errorf("bob searches the remote repository: %v", list)
		}

		// A file the cache does not hold.
		body := w.signed("never downloaded", "")
		for _, key := range []string{"up", "up-cache", "virt"} {
			refused(t, "a create on a file "+key+" has not cached", w.send(http.MethodPost, subjectBase+key+"/"+uncached, "erin", body), 404,
				"File not found: "+key+"/"+uncached)
			rec := w.must(w.send(http.MethodGet, subjectBase+key+"/"+uncached, "erin", ""), http.StatusOK)
			if strings.TrimSpace(rec.Body.String()) != `{"evidence":[]}` {
				t.Errorf("a read of a file %s has not cached: %s, want an empty list", key, rec.Body)
			}
		}
		if w.has("up", uncached) {
			t.Error("a create fetched the file")
		}

		// Revocation, one under each key.
		for i, key := range []string{"up", "up-cache", "virt"} {
			target := revokeBase + key + "/" + p + "/" + all[i].record.Name
			refused(t, "erin revokes under the key "+key, w.send(http.MethodDelete, target, "erin", ""), 403, "Forbidden")
			w.must(w.send(http.MethodDelete, target, "ruth", ""), http.StatusNoContent)
			w.sync()
			if got := w.record(all[i].record.ID); got.RevokedBy != "ruth" || got.RevokedAt.IsZero() {
				t.Errorf("revoked under the key %s: %+v", key, got)
			}
			if got := sorted(w.listed("erin", "up/"+p)); slices.Contains(got, all[i].record.ID) || len(got) != len(all)-i-1 {
				t.Errorf("after the revocation under the key %s a read returns %q", key, got)
			}
		}

		if n := w.up.Count("", ""); n != asked {
			t.Errorf("the upstream received %d requests for evidence, want none: %v", n-asked, w.up.Requests())
		}
	})
}

// TestAccEvidenceCachedOutlivesContent: evidence about a cached file
// stays stored when the content it is about leaves the cache, and is on
// no read meanwhile; it shows again, under the same id and with the same
// verdict, when the same content is cached again. The content leaves
// through the unused clean-up, through a fetch of other content after it,
// and through a refetch that overwrites the copy in place (#2783,
// LIFE-01b; P23 ruling R16).
func TestAccEvidenceCachedOutlivesContent(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		const (
			p   = "org/lib/1.0/lib-1.0.jar"
			one = "the library as reviewed"
			two = "the library as republished"
		)
		t.Run("clean-up", func(t *testing.T) {
			w.t = t
			w.serve(p, one)
			w.fetch(p, one)
			reviewed := w.attach("erin", "up", p, w.signed(one, ""))
			w.shown("while cached", reviewed)

			w.clean()
			if w.has("up", p) {
				t.Fatal("the unused clean-up left the file in the cache")
			}
			w.hidden("after the clean-up", reviewed)

			asked := w.up.Count("", "")
			w.fetch(p, one)
			if w.up.Count("", "") == asked {
				t.Fatal("the evicted file was served without asking the upstream")
			}
			w.sync()
			w.shown("with the content cached again", reviewed)

			// The upstream publishes other content, which the cache takes
			// once the first copy is evicted.
			w.serve(p, two)
			w.clean()
			w.fetch(p, two)
			w.sync()
			w.hidden("after a fetch of other content", reviewed)
			republished := w.attach("erin", "up", p, w.signed(two, ""))
			w.shown("the evidence of the other content", republished)

			w.serve(p, one)
			w.clean()
			w.hidden("after the second clean-up", republished)
			w.fetch(p, one)
			w.sync()
			w.shown("with the first content cached again", reviewed)
			w.hidden("with the first content cached again", republished)
		})
		t.Run("refetch", func(t *testing.T) {
			w.t = t
			// A copy the cache may fetch again, overwritten where it lies.
			const q = "org/lib/1.0/lib-1.0-latest.jar"
			w.cache("up", q, artmodel.RemoteMutable, []byte(one))
			reviewed := w.attach("erin", "up", q, w.signed(one, ""))
			w.shown("while cached", reviewed)

			w.cache("up", q, artmodel.RemoteMutable, []byte(two))
			w.sync()
			w.hidden("after a refetch of other content", reviewed)

			w.cache("up", q, artmodel.RemoteMutable, []byte(one))
			w.sync()
			w.shown("after a refetch of the first content", reviewed)
		})
	})
}

// jarOf is a JAR whose manifest holds content.
func jarOf(t *testing.T, content string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestAccEvidenceCachedMaintenance: nothing the cache does on its own
// removes or changes an evidence file or a record. A zap and the expiry
// of a copy leave the evidence on every read; Maven's unique snapshot
// clean-up and the unused clean-up evict files and leave the evidence
// about them stored, though by age each evidence file is as unused as
// the file it is about (#2783, LIFE-01b; P23 ruling R16).
func TestAccEvidenceCachedMaintenance(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		ctx := t.Context()
		const (
			p     = "org/lib/1.0/lib-1.0.jar"
			aging = "org/lib/1.0/lib-1.0-notes.txt"
		)
		w.serve(p, "the library")
		w.fetch(p, "the library")
		// A copy the upstream lets the cache keep for a minute.
		w.serve(aging, "the notes", "Cache-Control", "max-age=60")
		w.fetch(aging, "the notes")
		w.put("libs-local/"+reportPath, reportContent)
		subjects := []cachedSubject{
			w.attach("admin", "up", p, withAttachment("the library", "signer", w.sign)),
			w.attach("erin", "up", aging, w.signed("the notes", "")),
		}

		// A Maven remote that keeps two unique snapshots of a version.
		mvn := *repo.Defaults(&repo.Config{
			Key: "mvn-up", Class: repo.Remote, PackageType: repo.Maven, URL: w.up.URL, MaxUniqueSnapshots: new(2),
		})
		if err := st.Repos().Create(ctx, mvn); err != nil {
			t.Fatal(err)
		}
		snapshots := make([]string, 3)
		for i := range snapshots {
			n := string(rune('1' + i))
			snapshots[i] = "org/acme/snap/1.0-SNAPSHOT/snap-1.0-20261021.12000" + n + "-" + n + ".jar"
			jar := jarOf(t, "build "+n)
			w.cache("mvn-up", snapshots[i], artmodel.RemoteUnique, jar)
			subjects = append(subjects, w.attach("admin", "mvn-up", snapshots[i], w.signed(string(jar), "")))
		}

		files := map[string][]string{"up": w.evidenceIn("up"), "mvn-up": w.evidenceIn("mvn-up")}
		if len(files["up"]) != 3 || len(files["mvn-up"]) != 3 {
			t.Fatalf("the evidence files: %q, want a document and an attachment, a document, and three documents", files)
		}
		unchanged := func(step string) {
			t.Helper()
			w.sync()
			for key, want := range files {
				if got := w.evidenceIn(key); !slices.Equal(got, want) {
					t.Errorf("%s: the evidence files of %s are\n%q\nwant\n%q", step, key, got, want)
				}
			}
			for _, s := range subjects {
				w.stored(step, s)
			}
		}

		w.must(w.send(http.MethodPost, "/artifactory/api/zap/up-cache", "admin", ""), http.StatusOK)
		unchanged("zap")
		for _, s := range subjects {
			w.shown("after the zap", s)
		}

		// Three hours on the copy the upstream gave a minute has expired.
		// Its evidence is read from the copy the cache holds, expired or
		// not, and the next download asks the upstream again.
		w.ahead += 3 * time.Hour
		asked := w.up.Count("", "")
		w.shown("with the copy expired", subjects[1])
		if n := w.up.Count("", ""); n != asked {
			t.Errorf("a read of an expired copy's evidence sent the upstream %d requests", n-asked)
		}
		w.fetch(aging, "the notes")
		if w.up.Count("", "") == asked {
			t.Error("the expired copy was served without asking the upstream, so this case shows nothing about expiry")
		}
		unchanged("expiry")
		w.shown("after the expired copy was checked", subjects[1])

		// Maven's clean-up of unique snapshots, as its periodic work runs it.
		if err := (maven.Handler{}).Work(ctx, w.items.Env(), work.WorkItem{Kind: maven.KindSnapshots, Key: "mvn-up/org.acme:snap"}); err != nil {
			t.Fatal(err)
		}
		if w.has("mvn-up", snapshots[0]) || !w.has("mvn-up", snapshots[1]) || !w.has("mvn-up", snapshots[2]) {
			t.Fatalf("the unique snapshot clean-up left %q, want the two newest builds", w.held("mvn-up"))
		}
		unchanged("the unique snapshot clean-up")
		w.hidden("after the unique snapshot clean-up", subjects[2])
		w.shown("after the unique snapshot clean-up", subjects[3])
		w.shown("after the unique snapshot clean-up", subjects[4])

		w.clean()
		if w.has("up", p) || w.has("up", aging) {
			t.Fatalf("the unused clean-up left files in the cache: %q", w.held("up"))
		}
		unchanged("the unused clean-up")
		w.hidden("after the unused clean-up", subjects[0])
		w.hidden("after the unused clean-up", subjects[1])
		// A second pass finds the evidence files older still.
		w.clean()
		unchanged("a second unused clean-up")
	})
}

// TestAccEvidenceCachedDeletion: a client's deletion removes the evidence
// for good, as the cache has no trash can: of a cached file, with the
// evidence of content it held before; of a path whose file the cache
// evicted; and of a folder in which one file is evicted and one is
// cached. A path that only starts as the folder does keeps its evidence,
// and a caller without Delete removes none. Deleting the repository
// removes the rest. Each leaves no evidence file, no record and no
// reference to the files' content (#2783, LIFE-01b; P23 ruling R16).
func TestAccEvidenceCachedDeletion(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		const (
			file    = "org/del/file.jar"
			evicted = "org/del/evicted.jar"
			inside  = "org/dir/sub/evicted.jar"
			beside  = "org/dir/cached.jar"
			alike   = "org/dirx/alike.jar"
		)
		w.put("libs-local/"+reportPath, reportContent)
		attach := func(p, content string) cachedSubject {
			t.Helper()
			w.serve(p, content)
			w.fetch(p, content)
			return w.attach("admin", "up", p, withAttachment(content, "signer", w.sign))
		}
		earlier := attach(file, "the file, first")
		gone := attach(evicted, "evicted")
		within := attach(inside, "inside")
		similar := attach(alike, "alike")
		w.serve(file, "the file, second")
		w.clean()
		for _, p := range []string{file, evicted, inside, alike} {
			if w.has("up", p) {
				t.Fatalf("the unused clean-up left %s in the cache", p)
			}
		}
		current := attach(file, "the file, second")
		current.files = w.evidenceOf("up", file)
		next := attach(beside, "beside")
		w.hidden("before the deletions", earlier)
		for _, s := range []cachedSubject{gone, within, similar} {
			w.hidden("before the deletions", s)
		}

		// removed runs act and fails unless it left nothing of subjects'
		// evidence: no file or folder, no record, and for each file's
		// content one reference fewer for each file that held it.
		removed := func(step string, act func(), subjects ...cachedSubject) {
			t.Helper()
			before, lost := map[string]int64{}, map[string]int64{}
			counted := map[string]bool{}
			for _, s := range subjects {
				// Two subjects may be one path with other content.
				if counted[s.path] {
					continue
				}
				counted[s.path] = true
				for _, sum := range w.evidenceOf("up", s.path) {
					before[sum] = w.refs(sum)
					lost[sum]++
				}
			}
			if len(before) == 0 {
				t.Fatalf("%s: the subjects have no evidence files to lose", step)
			}
			act()
			w.sync()
			for _, s := range subjects {
				folder := artifactsapi.EvidenceSubjectFolder(s.path)
				for _, line := range w.held("up") {
					if strings.HasPrefix(line, folder) {
						t.Errorf("%s: the cache still holds %q for %s", step, line, s.path)
					}
				}
				w.noRecord(step, s.record.ID)
				if got := w.refs(s.record.SHA256); got != 0 {
					t.Errorf("%s: the document of %s keeps %d references", step, s.path, got)
				}
			}
			for sum, n := range before {
				if got := w.refs(sum); got != n-lost[sum] {
					t.Errorf("%s: the content %s has %d references, want %d fewer than %d", step, sum, got, lost[sum], n)
				}
			}
			if in := w.trashed("up"); len(in) != 0 {
				t.Errorf("%s: the trash can holds %q; a cache has none", step, in)
			}
		}
		kept := func(step string, subjects ...cachedSubject) {
			t.Helper()
			for _, s := range subjects {
				w.stored(step, s)
			}
		}

		// ruth holds Delete on the remote repository; erin does not.
		rec := w.send(http.MethodDelete, "/artifactory/up-cache/"+evicted, "erin", "")
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("erin deletes an evicted path: %d %s, want a refusal", rec.Code, rec.Body)
		}
		kept("a refused deletion", earlier, current, gone, within, next, similar)

		removed("a cached file's deletion", func() { w.remove("up-cache/"+file, "ruth") }, earlier, current)
		if w.has("up", file) {
			t.Error("the deleted file is still cached")
		}
		kept("a cached file's deletion", gone, within, next, similar)

		removed("an evicted path's deletion", func() { w.remove("up/"+evicted, "ruth") }, gone)
		kept("an evicted path's deletion", within, next, similar)

		removed("a folder's deletion", func() { w.remove("up-cache/org/dir", "ruth") }, within, next)
		if w.has("up", beside) {
			t.Error("the folder's cached file is still cached")
		}
		kept("a folder's deletion", similar)

		// A path nothing was ever cached at, and no evidence names.
		w.must(w.send(http.MethodDelete, "/artifactory/up-cache/org/del/never.jar", "ruth", ""), http.StatusNotFound)

		removed("the repository's deletion", func() {
			w.must(w.send(http.MethodDelete, "/artifactory/api/repositories/up", "admin", ""), http.StatusOK)
		}, similar)
		if left := w.held("up"); len(left) != 0 {
			t.Errorf("the deleted repository's cache holds %q", left)
		}
		for _, e := range w.records() {
			if e.Subject.Repository == "up" {
				t.Errorf("the index still holds the record %s of the deleted repository", e.Path)
			}
		}
	})
}

// TestAccEvidenceCachedNeverFetched: a download below .evidence/ of a
// remote repository is answered from its cache or not found, under either
// of its keys and through a virtual repository, and never reaches the
// upstream: not for a path the upstream has a file at, and not for an
// evidence file the cache holds, whose bytes are the server's and not the
// upstream's (#2783, LIFE-01b).
func TestAccEvidenceCachedNeverFetched(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		const (
			p       = "org/lib/1.0/lib-1.0.jar"
			content = "a third-party library"
			planted = ".evidence/planted/statement.json"
		)
		w.serve(p, content)
		w.fetch(p, content)
		body := w.signed(content, "")
		s := w.attach("erin", "up", p, body)
		// The upstream is a server with evidence of its own: a file where
		// this server's is, and one where this server has none.
		w.serve(s.record.Path, "the upstream's document")
		w.serve(planted, "the upstream's statement")
		asked := w.up.Count("", "")

		for _, key := range []string{"up", "up-cache", "virt"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				rec := w.send(method, "/artifactory/"+key+"/"+planted, "admin", "")
				if rec.Code != http.StatusNotFound {
					t.Errorf("%s %s/%s: %d %s, want 404", method, key, planted, rec.Code, rec.Body)
				}
			}
		}
		for _, key := range []string{"up", "up-cache"} {
			rec := w.must(w.send(http.MethodGet, "/artifactory/"+key+"/"+s.record.Path, "admin", ""), http.StatusOK)
			if got := rec.Body.String(); got != body {
				t.Errorf("GET %s/%s: %q, want the document this server stored", key, s.record.Path, got)
			}
		}
		// The file's own path decides who reads it (ruling R15): erin's
		// permission names org/** and bob's names another repository.
		for _, user := range []string{"erin", "bob"} {
			if rec := w.send(http.MethodGet, "/artifactory/up/"+s.record.Path, user, ""); rec.Code == http.StatusOK {
				t.Errorf("%s downloads the evidence file: %d", user, rec.Code)
			}
		}
		if w.has("up", planted) {
			t.Error("the upstream's file below .evidence was cached")
		}
		w.stored("after the downloads", s)
		if n := w.up.Count("", ""); n != asked {
			t.Errorf("the downloads below .evidence sent the upstream %d requests: %v", n-asked, w.up.Requests())
		}
	})
}

// TestAccEvidenceCachedCopy: a copy of a cached file to a local
// repository takes the evidence of the content copied, attachment
// included, as a copy between local repositories does: the copy has the
// same verdict and creator under an id of its own, and the cache keeps
// what it had. A move out of a cache is refused and takes nothing (#2783,
// LIFE-01b; #2780, LIFE-01).
func TestAccEvidenceCachedCopy(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := newCachedWorld(t, st)
		const (
			p       = "org/lib/1.0/lib-1.0.jar"
			content = "a third-party library"
		)
		w.put("libs-local/"+reportPath, reportContent)
		w.serve(p, content)
		w.fetch(p, content)
		s := w.attach("admin", "up", p, withAttachment(content, "signer", w.sign))
		if len(s.files) != 2 || len(s.record.Attachments) != 1 {
			t.Fatalf("the evidence to carry: %v, %+v", s.files, s.record)
		}
		asked := w.up.Count("", "")

		w.transfer("copy", "up-cache/"+p, "libs-local/vendored/lib-1.0.jar", "admin")
		w.sync()
		to := w.landed("libs-local", "vendored/", "")
		there := elsewhere(s.record, "libs-local", to)
		if there.ID == s.record.ID {
			t.Fatal("the id did not change with the place")
		}
		w.wantRecord("the copy", there)
		if got := w.evidenceFiles("libs-local", to); !maps.Equal(got, s.files) {
			t.Errorf("the copy's evidence files are %v, want the cache's bytes %v", got, s.files)
		}
		if got := w.reads("libs-local/" + to); !slices.Equal(got, []string{there.ID}) {
			t.Errorf("a read of the copy returns %q, want %q", got, there.ID)
		}
		w.shown("after the copy", s)

		rec := w.send(http.MethodPost, "/artifactory/api/move/up-cache/"+p+"?to=/libs-local/moved/lib-1.0.jar", "admin", "")
		if rec.Code == http.StatusOK {
			t.Errorf("a move out of the cache answered %d %s, want a refusal", rec.Code, rec.Body)
		}
		w.sync()
		w.shown("after the refused move", s)
		for _, line := range w.tree("libs-local") {
			if strings.HasPrefix(line, "moved/") || strings.HasPrefix(line, artifactsapi.EvidenceSubjectFolder("moved/lib-1.0.jar")) {
				t.Errorf("the refused move left %q", line)
			}
		}
		if n := w.up.Count("", ""); n != asked {
			t.Errorf("the copy sent the upstream %d requests", n-asked)
		}
	})
}
