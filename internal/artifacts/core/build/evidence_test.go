package build

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
)

// TestUnitBuildSkipsEvidence: an evidence file that holds the bytes of a
// build's artifact or dependency, and even carries the run's build
// properties, is neither. Listing the run's artifacts leaves it out, a
// dependency is never found as it, a promotion that moves the run's files
// leaves it where it is and copies nothing into the target's evidence
// folder, and deleting the build with its artifacts does not delete it.
func TestUnitBuildSkipsEvidence(t *testing.T) {
	w := promotionWorld(t)
	ctx := context.Background()
	libs, err := w.db.Repos().Get(ctx, "libs-local")
	if err != nil {
		t.Fatal(err)
	}
	items := &item.Service{Store: w.db, Blobs: w.blobs, Formats: ecosystem.For}
	// The evidence files are stored first, so a lookup by checksum meets
	// them before the files the run means.
	evidence := []string{".evidence/aa/a.bin", ".evidence/aa/d.jar", ".evidence/aa/lone.jar"}
	for _, p := range evidence {
		_, content, _ := strings.Cut(p, "aa/")
		if err := items.PutEvidence(ctx, libs, artapi.EvidenceFile{
			Repository: "libs-local", Path: p, Content: []byte(content), Properties: buildProps("app", "1"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	w.put("libs-local", false, "app/a.bin", "a.bin", buildProps("app", "1"))
	w.put("libs-local", false, "deps/d.jar", "d.jar", nil)
	// lone.jar's bytes are held by its evidence file alone.
	w.publish(doc("app", "1", started0, fileModule([]string{"a.bin"}, []string{"d.jar", "lone.jar"})))
	kept := func(when string) {
		t.Helper()
		for _, p := range evidence {
			if !w.has("libs-local", p) {
				t.Errorf("%s: the evidence file %s is gone", when, p)
			}
		}
		if w.has("release-local", artapi.EvidenceFolder) {
			t.Errorf("%s: release-local gained an evidence folder", when)
		}
	}

	found, err := w.svc.Artifacts(ctx, "", "app", "1", everyone)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, it := range found {
		paths = append(paths, it.FullPath())
	}
	if want := []string{"app/a.bin"}; !slices.Equal(paths, want) {
		t.Errorf("artifacts %v, want %v", paths, want)
	}
	run, err := w.svc.Run(ctx, "", "app", "1", time.Time{}, everyone)
	if err != nil {
		t.Fatal(err)
	}
	deps := run.Modules[0].Dependencies
	if f, ok, err := w.svc.dependencyFile(ctx, deps[0], everyone); err != nil || !ok || f.it.FullPath() != "deps/d.jar" {
		t.Errorf("dependency d.jar is %q (found %v), %v; want deps/d.jar", f.it.FullPath(), ok, err)
	}
	if f, ok, err := w.svc.dependencyFile(ctx, deps[1], everyone); err != nil || ok {
		t.Errorf("dependency lone.jar is %q, %v; want none", f.it.FullPath(), err)
	}

	res, err := w.svc.Promote(ctx, Promotion{
		Name: "app", Number: "1", Status: "released", TargetRepo: "release-local",
		Artifacts: true, Dependencies: true, By: "admin",
	}, everyone)
	if err != nil {
		t.Fatal(err)
	}
	if res.Aborted || !strings.Contains(texts(res.Messages), "ERROR Unable to find dependency 'lone.jar'") {
		t.Errorf("report:\n%s", texts(res.Messages))
	}
	for _, p := range []string{"app/a.bin", "deps/d.jar"} {
		if w.has("libs-local", p) || !w.has("release-local", p) {
			t.Errorf("%s did not move to release-local", p)
		}
	}
	kept("after the promotion")

	gone, err := w.svc.Delete(ctx, Delete{Name: "app", All: true, Artifacts: true, By: "admin"}, everyone)
	if err != nil || len(gone) != 1 {
		t.Fatalf("deleted %v, %v", gone, err)
	}
	if w.has("release-local", "app/a.bin") {
		t.Error("the run's artifact outlived the build")
	}
	kept("after the delete")

	// A manifest that names an evidence file as the artifact, in the
	// repository it says it deployed to, does not make it one: the copy
	// lands nothing and the properties are set on nothing.
	w.publish(doc("forged", "1", started0,
		`{"id":"m","artifacts":[`+deployed("a.bin", "libs-local", ".evidence/aa/a.bin", "a.bin")+`]}`))
	res, err = w.svc.Promote(ctx, Promotion{
		Name: "forged", Number: "1", TargetRepo: "release-local", Copy: true, Artifacts: true,
		Properties: model.Properties{"promoted": {"yes"}}, By: "admin",
	}, everyone)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(texts(res.Messages), "ERROR Unable to find artifact 'a.bin'") {
		t.Errorf("report:\n%s", texts(res.Messages))
	}
	if w.has("release-local", "a.bin") || w.has("release-local", ".evidence/aa/a.bin") ||
		w.props("libs-local", ".evidence/aa/a.bin").Has("promoted", "yes") {
		t.Error("a forged manifest promoted an evidence file")
	}
	kept("after the forged promotion")
}
