package build

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// deployed is an artifact entry naming the repository it was deployed to,
// as the JFrog CLI writes originalDeploymentRepo.
func deployed(name, repoKey, path, content string) string {
	return fmt.Sprintf(`{"name":%q,"path":%q,"originalDeploymentRepo":%q,"sha1":%q}`,
		name, path, repoKey, sha1Hex(content))
}

// timestamped is buildProps with the build.timestamp of a run started at
// started, as the JFrog CLI sets it.
func timestamped(name, number, started string) model.Properties {
	t, err := ParseStarted(started)
	if err != nil {
		panic(err)
	}
	p := buildProps(name, number)
	p["build.timestamp"] = []string{strconv.FormatInt(t.UnixMilli(), 10)}
	return p
}

// promoted copies run app/1's artifacts and dependencies, as asked, into
// release-local and returns the paths that landed there, of those listed.
func (w *world) promoted(p Promotion, a Access, paths ...string) []string {
	w.t.Helper()
	p.Name, p.Number, p.TargetRepo, p.Copy, p.By = "app", "1", "release-local", true, "admin"
	res, err := w.svc.Promote(context.Background(), p, a)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, path := range paths {
		if w.has("release-local", path) {
			out = append(out, path)
		}
	}
	w.t.Log(texts(res.Messages))
	return out
}

// found is what the build artifacts search finds of run app/1.
func (w *world) found(in func(model.Item) bool) []string {
	w.t.Helper()
	ctx := context.Background()
	run := must(w.svc.Run(ctx, "", "app", "1", time.Time{}, everyone))
	var out []string
	for _, it := range must(w.svc.SearchArtifacts(ctx, run, in, everyone)) {
		out = append(out, it.ReportedRepoKey()+"/"+it.FullPath())
	}
	return out
}

// TestUnitArtifactsByManifest: with no source repository, and every
// artifact naming the repository it was deployed to and its path, the files
// are those at the paths named, whatever their properties, as 7.161.26's
// BuildArtifactService.collectBuildArtifactFileInfosByManifest finds them.
// A virtual repository stands for its default deployment repository.
func TestUnitArtifactsByManifest(t *testing.T) {
	w := promotionWorld(t)
	// The property route would take these: they carry the run's build
	// properties and come first.
	w.put("libs-local", false, "stray/a.bin", "a", buildProps("app", "1"))
	w.put("libs-local", false, "stray/b.bin", "b", buildProps("app", "1"))
	w.put("fed", false, "app/a.bin", "a", nil)
	w.put("libs-local", false, "app/b.bin", "b", nil)
	w.publish(doc("app", "1", started0, moduleOf("m", []string{
		deployed("a.bin", "fed", "app/a.bin", "a"),
		deployed("b.bin", "libs-local", "app/b.bin", "b"),
	}, nil)))
	if got := w.found(nil); !slices.Equal(got, []string{"fed/app/a.bin", "libs-local/app/b.bin"}) {
		t.Errorf("search found %v", got)
	}
	if got := w.promoted(Promotion{Artifacts: true, FailFast: true}, everyone,
		"app/a.bin", "app/b.bin", "stray/a.bin", "stray/b.bin"); !slices.Equal(got,
		[]string{"app/a.bin", "app/b.bin"}) {
		t.Errorf("promoted %v", got)
	}
}

// The manifest route is all or nothing: one artifact it cannot place sends
// every artifact to the property route, as does a source repository.
func TestUnitArtifactsByManifestFallsBack(t *testing.T) {
	for name, tc := range map[string]struct {
		entry string
		in    func(model.Item) bool
		setup func(w *world)
	}{
		"replaced":       {entry: deployed("b.bin", "libs-local", "app/b.bin", "b"), setup: replacedB},
		"missing":        {entry: deployed("b.bin", "libs-local", "app/none.bin", "b")},
		"no repository":  {entry: entry("", "b.bin", "app/b.bin", "b")},
		"gone":           {entry: deployed("b.bin", "gone-local", "app/b.bin", "b")},
		"remote":         {entry: deployed("b.bin", "up", "app/b.bin", "b")},
		"no deployment":  {entry: deployed("b.bin", "no-deploy", "app/b.bin", "b")},
		"no path":        {entry: deployed("b.bin", "libs-local", "", "b")},
		"a folder":       {entry: deployed("b.bin", "libs-local", "app", "b")},
		"a bad path":     {entry: deployed("b.bin", "libs-local", "../app/b.bin", "b")},
		"source limited": {entry: deployed("b.bin", "libs-local", "app/b.bin", "b"), in: anyItem},
	} {
		t.Run(name, func(t *testing.T) {
			w := promotionWorld(t)
			w.put("libs-local", false, "stray/a.bin", "a", buildProps("app", "1"))
			w.put("libs-local", false, "stray/b.bin", "b", buildProps("app", "1"))
			w.put("fed", false, "app/a.bin", "a", nil)
			w.put("libs-local", false, "app/b.bin", "b", nil)
			if tc.setup != nil {
				tc.setup(w)
			}
			w.publish(doc("app", "1", started0, moduleOf("m", []string{
				deployed("a.bin", "fed", "app/a.bin", "a"), tc.entry,
			}, nil)))
			if got := w.found(tc.in); !slices.Equal(got,
				[]string{"libs-local/stray/a.bin", "libs-local/stray/b.bin"}) {
				t.Errorf("search found %v", got)
			}
		})
	}
	// A promotion naming a source repository never takes the manifest route.
	w := promotionWorld(t)
	w.put("libs-local", false, "stray/a.bin", "a", buildProps("app", "1"))
	w.put("libs-local", false, "app/a.bin", "a", nil)
	w.publish(doc("app", "1", started0, moduleOf("m", []string{
		deployed("a.bin", "libs-local", "app/a.bin", "a"),
	}, nil)))
	if got := w.promoted(Promotion{Artifacts: true, SourceRepo: "libs-local", FailFast: true},
		everyone, "app/a.bin", "stray/a.bin"); !slices.Equal(got, []string{"stray/a.bin"}) {
		t.Errorf("promoted %v", got)
	}
}

func anyItem(model.Item) bool { return true }

// replacedB puts other content at app/b.bin after the manifest named it.
func replacedB(w *world) { w.put("libs-local", false, "app/b.bin", "other", nil) }

// TestUnitArtifactsByTimestamp: the property route takes the files that
// carry the run's build.timestamp too when any does, so a file of an
// earlier run of the same number is left alone, and the build name and
// number alone otherwise (BuildAqlService.getDistinctBuildArtifactsByAQL).
func TestUnitArtifactsByTimestamp(t *testing.T) {
	w := promotionWorld(t)
	earlier := at(0)
	w.put("libs-local", false, "old/a.bin", "a", timestamped("app", "1", earlier))
	w.put("libs-local", false, "new/a.bin", "a", timestamped("app", "1", at(1)))
	w.publish(doc("app", "1", at(1), moduleOf("m", []string{entry("", "a.bin", "", "a")}, nil)))
	if got := w.found(nil); !slices.Equal(got, []string{"libs-local/new/a.bin"}) {
		t.Errorf("with the timestamp: %v", got)
	}
	w2 := promotionWorld(t)
	w2.put("libs-local", false, "old/a.bin", "a", timestamped("app", "1", earlier))
	w2.put("libs-local", false, "new/a.bin", "a", buildProps("app", "1"))
	w2.publish(doc("app", "1", at(1), moduleOf("m", []string{entry("", "a.bin", "", "a")}, nil)))
	if got := w2.found(nil); !slices.Equal(got, []string{"libs-local/old/a.bin"}) {
		t.Errorf("without the timestamp: %v", got)
	}
}

// TestUnitArtifactsConsumedOnce: on the property route each file, in the
// order the store holds them, takes the entry at its own path with its
// name, else the first entry left with its checksum, and an entry once
// taken is taken by no other file (BuildAqlService.matchExactArtifact,
// matchAnyArtifactToFileInfo). A file whose name matches but whose path
// does not wins nothing.
func TestUnitArtifactsConsumedOnce(t *testing.T) {
	w := promotionWorld(t)
	w.put("libs-local", false, "two/a.bin", "a", buildProps("app", "1"))
	w.put("libs-local", false, "x/a.bin", "a", buildProps("app", "1"))
	w.put("libs-local", false, "y/a.bin", "a", buildProps("app", "1"))
	w.put("libs-local", false, "one/a.bin", "a", buildProps("app", "1"))
	w.publish(doc("app", "1", started0, moduleOf("m", []string{
		entry("", "a.bin", "one/a.bin", "a"), entry("", "a.bin", "two/a.bin", "a"),
	}, nil)))
	// two/a.bin takes its own entry; x/a.bin the first, as it matches no
	// path; y/a.bin and one/a.bin find none left. The answer lists the
	// entries' files in the entries' order.
	if got := w.found(nil); !slices.Equal(got, []string{"libs-local/x/a.bin", "libs-local/two/a.bin"}) {
		t.Errorf("search found %v", got)
	}
	if got := w.promoted(Promotion{Artifacts: true, FailFast: true}, everyone,
		"x/a.bin", "two/a.bin", "y/a.bin", "one/a.bin"); !slices.Equal(got,
		[]string{"x/a.bin", "two/a.bin"}) {
		t.Errorf("promoted %v", got)
	}
}

// TestUnitDependencyChoice: a dependency is the file with its checksum
// that 7.161.26's BuildDependencyService selector settles on, of those the
// caller may read: one in a local or federated repository over a cached
// one, then one at the dependency's path, then one named as its id, else
// the first; several dependencies with one checksum may share it.
func TestUnitDependencyChoice(t *testing.T) {
	dep := func(id, path string) string {
		return fmt.Sprintf(`{"id":%q,"path":%q,"sha1":%q}`, id, path, sha1Hex("d"))
	}
	for name, tc := range map[string]struct {
		dep      string
		a        Access
		expected string
	}{
		"local over cache": {dep("org:d:1", ""), everyone, "deps/x.jar"},
		"its path":         {dep("org:d:1", "libs-local/deps/y.jar"), everyone, "deps/y.jar"},
		"its id":           {dep("z.jar", ""), everyone, "other/z.jar"},
		"path over id":     {dep("z.jar", "libs-local/deps/y.jar"), everyone, "deps/y.jar"},
		"readable": {dep("org:d:1", ""), perms{item: func(_ repo.Config, path string, want api.Actions) bool {
			return want != api.ActionRead || path != "deps/x.jar"
		}}, "deps/y.jar"},
	} {
		t.Run(name, func(t *testing.T) {
			w := promotionWorld(t)
			w.put("up", true, "lib/d.jar", "d", nil)
			w.put("libs-local", false, "deps/x.jar", "d", nil)
			w.put("libs-local", false, "deps/y.jar", "d", nil)
			w.put("libs-local", false, "other/z.jar", "d", nil)
			w.publish(doc("app", "1", started0, moduleOf("m", nil, []string{tc.dep})))
			all := []string{"lib/d.jar", "deps/x.jar", "deps/y.jar", "other/z.jar"}
			if got := w.promoted(Promotion{Dependencies: true}, tc.a, all...); !slices.Equal(got,
				[]string{tc.expected}) {
				t.Errorf("promoted %v, want %s", got, tc.expected)
			}
		})
	}
	// With only the cached copy, it is the dependency.
	w := promotionWorld(t)
	w.put("up", true, "lib/d.jar", "d", nil)
	w.publish(doc("app", "1", started0, moduleOf("m", nil, []string{dep("org:d:1", "")})))
	if got := w.promoted(Promotion{Dependencies: true}, everyone, "lib/d.jar"); !slices.Equal(got,
		[]string{"lib/d.jar"}) {
		t.Errorf("promoted %v", got)
	}
	// Two dependencies with one checksum are the same file, not one file
	// each.
	w = promotionWorld(t)
	w.put("libs-local", false, "deps/x.jar", "d", nil)
	w.put("libs-local", false, "deps/y.jar", "d", nil)
	w.publish(doc("app", "1", started0, moduleOf("m", nil,
		[]string{dep("org:d:1", ""), dep("org:e:1", "")})))
	if got := w.promoted(Promotion{Dependencies: true, FailFast: true}, everyone,
		"deps/x.jar", "deps/y.jar"); !slices.Equal(got, []string{"deps/x.jar"}) {
		t.Errorf("promoted %v", got)
	}
}

// sameContent compares the strongest digest an entry sets.
func TestUnitSameContent(t *testing.T) {
	it := model.Item{}
	it.Actual.SHA256, it.Actual.SHA1, it.Actual.MD5 = "AA", "bb", "cc"
	for sums, want := range map[kernel.Checksums]bool{
		{SHA256: "aa", SHA1: "xx"}: true,
		{SHA256: "ab", SHA1: "bb"}: false,
		{SHA1: "BB", MD5: "xx"}:    true,
		{MD5: "CC"}:                true,
		{MD5: "cd"}:                false,
		{}:                         false,
	} {
		if got := sameContent(sums, it); got != want {
			t.Errorf("%+v: %v, want %v", sums, got, want)
		}
	}
}

// A deployment repository is a local or federated one, or the local or
// federated default deployment repository of a virtual one.
func TestUnitDeploymentRepository(t *testing.T) {
	w := promotionWorld(t)
	ctx := context.Background()
	repos := &repoCache{s: w.svc, configs: map[string]repoLookup{}}
	for _, c := range []repo.Config{
		{Key: "to-gone", Class: repo.Virtual, Repositories: []string{"release-local"}},
		{Key: "to-remote", Class: repo.Virtual, Repositories: []string{"up"}},
	} {
		if err := w.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	// The store refuses a dangling default deployment repository, which a
	// later delete can still leave; the cache is set as the store would
	// answer.
	repos.configs["to-gone"] = repoLookup{ok: true, c: repo.Config{
		Key: "to-gone", Class: repo.Virtual, DefaultDeploymentRepo: "gone",
	}}
	repos.configs["to-remote"] = repoLookup{ok: true, c: repo.Config{
		Key: "to-remote", Class: repo.Virtual, DefaultDeploymentRepo: "up",
	}}
	for key, want := range map[string]string{
		"libs-local": "libs-local", "fed": "fed", "release": "release-local",
		"no-deploy": "", "to-gone": "", "to-remote": "", "up": "", "absent": "",
	} {
		c, ok, err := repos.deployment(ctx, key)
		if err != nil || ok != (want != "") || c.Key != want {
			t.Errorf("%s: %q %v %v, want %q", key, c.Key, ok, err, want)
		}
	}
	// A document that is not JSON, or lists other artifacts than the run,
	// takes the property route.
	run := model.Build{Document: []byte("{"), Modules: []model.BuildModule{{
		Artifacts: []model.BuildFile{{Name: "a"}},
	}}}
	if ok, err := w.svc.byManifest(ctx, run, []artifactMatch{{}}, repos); ok || err != nil {
		t.Errorf("bad document: %v %v", ok, err)
	}
	run.Document = []byte(`{"modules":[]}`)
	if ok, err := w.svc.byManifest(ctx, run, []artifactMatch{{}}, repos); ok || err != nil {
		t.Errorf("other artifacts: %v %v", ok, err)
	}
}
