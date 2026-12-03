package distribution

import (
	"context"
	"errors"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// imported is j as an import presents it: its manifest signed by j's
// signer and its artifacts as the archive's bundle.json lists them.
func (j job) imported() (model.StagedBundle, []model.StagedArtifact) {
	m := j.manifest()
	b := model.StagedBundle{
		Origin: "import", Stream: "import:" + j.name + "/" + j.version, Name: j.name, Version: j.version,
		Manifest: m, Signature: []byte(sign(j.signer, m)), ManifestJWS: "h.p.s", Description: "imported",
		SourceArtifactoryID: "jfrt@source", AutoCreate: true,
	}
	arts := make([]model.StagedArtifact, len(j.arts))
	for i, a := range j.arts {
		arts[i] = model.StagedArtifact{
			Origin: b.Origin, Stream: b.Stream, Repository: a.Repository, Path: a.Path, Props: props(a.Properties),
			Checksums: kernel.Checksums{SHA256: a.SHA256, SHA1: a.SHA1, MD5: a.MD5}, Size: a.Size, Held: true,
		}
	}
	return b, arts
}

func wantImportRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var ref *ImportRefusal
	if !errors.As(err, &ref) || !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v, want an import refusal containing %q", err, want)
	}
}

// TestUnitImportPlaces: an imported version passes the receive checks,
// is placed under the distribution marker with the manifest's
// properties, recorded as received with the archive's record, and runs
// within in the same transaction; the references held for the placing
// are dropped. The same archive again keeps the version.
func TestUnitImportPlaces(t *testing.T) {
	g := newRig(t, "prod")
	j := newJob(art("prod", "a.jar", "a"), art("prod", "b.jar", "b"), art("prod", "c.jar", "a"))
	b, arts := j.imported()
	ctx := t.Context()
	if err := g.r.CheckImport(ctx, b, arts); err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := g.r.PlaceImport(ctx, b, arts, func(context.Context) error { ran = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if files := g.items.files(t); len(files) != 3 || files["prod/a.jar"].Properties["release"][0] != "1.0" || !ran {
		t.Fatalf("placed %v, within ran %t", files, ran)
	}
	// Each content was held once and released once; the placed files
	// keep it.
	if n := g.items.ref(t, j.arts[0].SHA256); n != 2 || len(g.items.released) != 2 {
		t.Fatalf("references %d, released %v", n, g.items.released)
	}
	got, err := g.r.Store.Bundles().Get(ctx, "app", "1.0")
	if err != nil || got.Origin != model.BundleReceived || got.State != model.BundleSigned ||
		got.ManifestSHA256 != signing.Digest(b.Manifest) || got.Description != "imported" || got.ManifestJWS != "h.p.s" {
		t.Fatalf("recorded %+v, %v", got, err)
	}
	if err := g.r.CheckImport(ctx, b, arts); err != nil {
		t.Fatalf("the same archive again: %v", err)
	}
	if err := g.r.PlaceImport(ctx, b, arts, nil); err != nil {
		t.Fatalf("the same archive placed again: %v", err)
	}
}

// TestUnitImportRefusals: an untrusted or altered manifest, artifacts that
// differ from it, a missing repository (never created, whatever the
// archive asks), and another version of that name and version are
// refusals naming the reason, and write nothing.
func TestUnitImportRefusals(t *testing.T) {
	ctx := t.Context()
	j := newJob(art("prod", "a.jar", "a"))
	for name, c := range map[string]struct {
		mutate func(*model.StagedBundle, []model.StagedArtifact) []model.StagedArtifact
		repos  []string
		want   string
	}{
		"untrusted": {func(b *model.StagedBundle, a []model.StagedArtifact) []model.StagedArtifact {
			b.Signature = []byte(sign("stranger", b.Manifest))
			return a
		}, []string{"prod"}, "Signature verification failed"},
		"altered manifest": {func(b *model.StagedBundle, a []model.StagedArtifact) []model.StagedArtifact {
			b.Manifest = append(append([]byte{}, b.Manifest...), ' ')
			return a
		}, []string{"prod"}, "Signature verification failed"},
		"other checksum": {func(_ *model.StagedBundle, a []model.StagedArtifact) []model.StagedArtifact {
			a[0].Checksums.SHA256 = strings.Repeat("f", 64)
			return a
		}, []string{"prod"}, "prod/a.jar: checksum differs from the manifest"},
		"extra artifact": {func(_ *model.StagedBundle, a []model.StagedArtifact) []model.StagedArtifact {
			extra := a[0]
			extra.Path = "x.jar"
			return append(a, extra)
		}, []string{"prod"}, "prod/x.jar: not in the manifest"},
		"missing repository": {func(_ *model.StagedBundle, a []model.StagedArtifact) []model.StagedArtifact {
			return a
		}, nil, "Missing repository prod"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, c.repos...)
			b, arts := j.imported()
			arts = c.mutate(&b, arts)
			wantImportRefusal(t, g.r.CheckImport(ctx, b, arts), c.want)
			wantImportRefusal(t, g.r.PlaceImport(ctx, b, arts, nil), c.want)
			if files := g.items.files(t); len(files) != 0 || g.items.ref(t, j.arts[0].SHA256) != 0 {
				t.Fatalf("wrote %v", files)
			}
			if _, err := g.r.Store.Bundles().Get(ctx, "app", "1.0"); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("recorded: %v", err)
			}
		})
	}
	t.Run("existing version", func(t *testing.T) {
		g := newRig(t, "prod")
		if err := g.r.Store.Bundles().Create(ctx, model.ReleaseBundle{
			Name: "app", Version: "1.0", State: model.BundleSigned, Origin: model.BundleSource,
		}, nil); err != nil {
			t.Fatal(err)
		}
		b, arts := j.imported()
		wantImportRefusal(t, g.r.CheckImport(ctx, b, arts), "Release bundle app/1.0 already exists")
		wantImportRefusal(t, g.r.PlaceImport(ctx, b, arts, nil), "Release bundle app/1.0 already exists")
		if files := g.items.files(t); len(files) != 0 {
			t.Fatalf("wrote %v", files)
		}
	})
}

// TestUnitImportFaults: a store, repository or within failure is not a
// refusal and rolls the placing back; content collected before it was
// held is retried; a placement the artifacts module refuses is a refusal.
func TestUnitImportFaults(t *testing.T) {
	ctx := t.Context()
	j := newJob(art("prod", "a.jar", "a"))
	b, arts := j.imported()
	down := errors.New("store down")

	g := newRig(t, "prod")
	g.repos.getErr = down
	if err := g.r.CheckImport(ctx, b, arts); !errors.Is(err, down) || errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("repository lookup: %v", err)
	}

	g = newRig(t, "prod")
	if err := g.r.PlaceImport(ctx, b, arts, func(context.Context) error { return down }); !errors.Is(err, down) {
		t.Fatalf("within: %v", err)
	}
	if files := g.items.files(t); len(files) != 0 {
		t.Fatalf("a failed within kept %v", files)
	}

	g = newRig(t, "prod")
	g.items.holdErr = down
	if err := g.r.PlaceImport(ctx, b, arts, nil); !errors.Is(err, down) {
		t.Fatalf("hold: %v", err)
	}

	g = newRig(t, "prod")
	g.items.fail["prod/a.jar"] = errors.Join(kernel.ErrInvalid, artifactsapi.ErrNoContent)
	err := g.r.PlaceImport(ctx, b, arts, nil)
	var ref *ImportRefusal
	if !errors.Is(err, artifactsapi.ErrNoContent) || errors.As(err, &ref) {
		t.Fatalf("collected content: %v", err)
	}

	g = newRig(t, "prod")
	g.items.fail["prod/a.jar"] = kernel.ErrConflict
	wantImportRefusal(t, g.r.PlaceImport(ctx, b, arts, nil), "Failed to place")
	if !errors.Is(g.r.PlaceImport(ctx, b, arts, nil), kernel.ErrConflict) {
		t.Fatal("the refusal lost its cause")
	}
}
