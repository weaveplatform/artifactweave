package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// runBundles covers release bundles and Distribution (decision 0023).
func runBundles(t *testing.T, newStore Factory) {
	t.Run("Bundles", func(t *testing.T) { testBundles(t, newStore(t)) })
	t.Run("BundleRetention", func(t *testing.T) { testBundleRetention(t, newStore(t)) })
	t.Run("RetentionConfig", func(t *testing.T) { testRetentionConfig(t, newStore(t)) })
	t.Run("AuditPage", func(t *testing.T) { testAuditPage(t, newStore(t)) })
	t.Run("RetentionCandidates", func(t *testing.T) { testRetentionCandidates(t, newStore(t)) })
	t.Run("BundleExports", func(t *testing.T) { testBundleExports(t, newStore(t)) })
	t.Run("Distribution", func(t *testing.T) { testDistribution(t, newStore(t)) })
	t.Run("SharedPaths", func(t *testing.T) { testSharedPaths(t, newStore(t)) })
}

// testSharedPaths: a version's target paths that another version of the
// origin asked also lists, in order; the version's own list does not
// count, and an unknown version shares nothing.
func testSharedPaths(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	put := func(name, version string, o model.BundleOrigin, targets ...string) {
		t.Helper()
		b := fxBundle(name, version)
		b.Origin = o
		arts := make([]model.BundleArtifact, len(targets))
		for i, target := range targets {
			arts[i] = fxArtifact(target, i+1)
		}
		storekit.Must(t, bs.Create(ctx, b, arts))
	}
	put("app", "1", model.BundleReceived, "prod/z.bin", "prod/a.bin", "prod/b.bin", "prod/c.bin")
	put("app", "2", model.BundleReceived, "prod/b.bin", "prod/z.bin")
	put("lib", "1", model.BundleReceived, "prod/z.bin")
	put("own", "1", model.BundleSource, "prod/a.bin")
	storekit.Same(t, "SharedPaths", []string{"prod/b.bin", "prod/z.bin"},
		storekit.Get[[]string](t)(bs.SharedPaths(ctx, "app", "1", model.BundleReceived)))
	storekit.Same(t, "SharedPaths of the source origin", []string{"prod/a.bin"},
		storekit.Get[[]string](t)(bs.SharedPaths(ctx, "app", "1", model.BundleSource)))
	storekit.Same(t, "SharedPaths of an unknown version", 0,
		len(storekit.Get[[]string](t)(bs.SharedPaths(ctx, "app", "9", model.BundleReceived))))
}

// fxBundle builds an open release bundle version.
func fxBundle(name, version string) model.ReleaseBundle {
	return model.ReleaseBundle{
		Name:              name,
		Version:           version,
		Description:       "release " + version,
		Notes:             model.ReleaseNotes{Syntax: "markdown", Content: "# " + version},
		StoringRepository: "release-bundles",
		State:             model.BundleOpen,
		Spec: model.BundleSpec{Queries: []model.BundleQuery{{
			Name:     "q1",
			AQL:      `items.find({"repo":"libs-release"})`,
			Mappings: []model.PathMapping{{Input: "libs-release/(.*)", Output: "prod/$1"}},
			AddedProps: []model.PropertyValues{
				{Key: "release", Values: []string{version}},
			},
			ExcludePropsPatterns: []string{"internal.*"},
		}}, ExcludePropsPatterns: []string{"secret*"}},
		ProjectKey: "",
		Origin:     model.BundleSource,
		Created:    storekit.At(1),
		CreatedBy:  "admin",
	}
}

// checksums returns well-formed checksums, distinct for each i, for a
// bundle artifact or an export archive.
func checksums(i int) kernel.Checksums {
	return kernel.Checksums{
		SHA256: fmt.Sprintf("%064x", i),
		SHA512: fmt.Sprintf("%0128x", i),
		SHA1:   fmt.Sprintf("%040x", i),
		MD5:    fmt.Sprintf("%032x", i),
	}
}

// fxArtifact builds a bundle artifact at target; the bundle fields are left
// empty because the store sets them.
func fxArtifact(target string, i int) model.BundleArtifact {
	return model.BundleArtifact{
		SourcePath: "libs-release/" + target,
		TargetPath: target,
		Checksums:  checksums(i),
		Size:       int64(10 * i),
		Props:      []model.PropertyValues{{Key: "build", Values: []string{fmt.Sprint(i)}}},
	}
}

// owned is a with its bundle fields set to name and version.
func owned(name, version string, a ...model.BundleArtifact) []model.BundleArtifact {
	out := make([]model.BundleArtifact, len(a))
	for i, v := range a {
		v.BundleName, v.BundleVersion = name, version
		out[i] = v
	}
	return out
}

func testBundles(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	b := fxBundle("app", "1.0")
	jar, pom := fxArtifact("com/acme/app.jar", 1), fxArtifact("com/acme/app.pom", 2)
	storekit.Must(t, bs.Create(ctx, b, []model.BundleArtifact{pom, jar}))
	storekit.Same(t, "Get", b, storekit.Get[model.ReleaseBundle](t)(bs.Get(ctx, "app", "1.0")))
	storekit.Same(t, "Artifacts", owned("app", "1.0", jar, pom),
		storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0")))

	storekit.WantErr(t, bs.Create(ctx, b, nil), kernel.ErrConflict)
	// Two artifacts on one target path fail the whole create.
	storekit.WantErr(
		t,
		bs.Create(ctx, fxBundle("app", "dup"), []model.BundleArtifact{jar, jar}),
		kernel.ErrConflict,
	)
	_, err := bs.Get(ctx, "app", "dup")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = bs.Get(ctx, "app", "9.9")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	// GetForUpdate reads as Get does, inside a transaction or outside one.
	storekit.Same(t, "GetForUpdate", b, storekit.Get[model.ReleaseBundle](t)(bs.GetForUpdate(ctx, "app", "1.0")))
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		locked := storekit.Get[model.ReleaseBundle](t)(s.Bundles().GetForUpdate(ctx, "app", "1.0"))
		storekit.Same(t, "GetForUpdate in a transaction", b, locked)
		return nil
	}))
	_, err = bs.GetForUpdate(ctx, "app", "9.9")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = bs.Artifacts(ctx, "app", "9.9")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// Returned values are copies.
	got := storekit.Get[model.ReleaseBundle](t)(bs.Get(ctx, "app", "1.0"))
	got.Spec.Queries[0].AQL = "changed"
	arts := storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0"))
	arts[0].Props[0].Values[0] = "changed"
	storekit.Same(
		t,
		"Get after mutating a copy",
		b,
		storekit.Get[model.ReleaseBundle](t)(bs.Get(ctx, "app", "1.0")),
	)
	storekit.Same(t, "Artifacts after mutating a copy", owned("app", "1.0", jar, pom),
		storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0")))

	// While open the artifact list can be replaced; signing freezes it.
	exe := fxArtifact("bin/app.exe", 3)
	storekit.Must(t, bs.ReplaceArtifacts(ctx, "app", "1.0", []model.BundleArtifact{exe, jar}))
	storekit.Same(t, "Artifacts after replace", owned("app", "1.0", exe, jar),
		storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0")))
	storekit.WantErr(
		t,
		bs.ReplaceArtifacts(ctx, "app", "1.0", []model.BundleArtifact{exe, exe}),
		kernel.ErrConflict,
	)
	storekit.Same(t, "Artifacts after a failed replace", owned("app", "1.0", exe, jar),
		storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0")))
	storekit.WantErr(t, bs.ReplaceArtifacts(ctx, "app", "9.9", nil), kernel.ErrNotFound)

	signed := b
	signed.State = model.BundleSigned
	signed.SignedAt = storekit.At(5)
	signed.SigningKeyAlias = "release-key"
	signed.Signature = []byte{0x00, 0x01, 0xfe, 0xff, '\n'}
	signed.Description = "signed"
	signed.ManifestSHA256 = fmt.Sprintf("%064x", 9)
	signed.ManifestJWS = "eyJhbGciOiJSUzI1NiJ9.eyJuYW1lIjoiYXBwIn0.c2ln"
	signed.DistributedBy = "deployer"
	signed.Archived = true
	signed.SourceArtifactoryID = "jfrt@01234567"
	storekit.Must(t, bs.Update(ctx, signed))
	storekit.Same(
		t,
		"Get after Update",
		signed,
		storekit.Get[model.ReleaseBundle](t)(bs.Get(ctx, "app", "1.0")),
	)
	storekit.WantErr(t, bs.ReplaceArtifacts(ctx, "app", "1.0", nil), kernel.ErrConflict)
	storekit.WantErr(t, bs.Update(ctx, fxBundle("app", "9.9")), kernel.ErrNotFound)

	// Listing is newest first by creation time, then by (name, version),
	// paged by offset, with filters. app/1.0 was created at minute 1.
	at := func(b model.ReleaseBundle, minute int) model.ReleaseBundle {
		b.Created = storekit.At(minute)
		return b
	}
	received := at(fxBundle("lib", "0.1"), 2)
	received.Origin = model.BundleReceived
	received.ProjectKey = "p1"
	for _, v := range []model.ReleaseBundle{
		at(fxBundle("app", "2.0"), 3), at(fxBundle("app", "1.1"), 3), received, at(fxBundle("Zed", "1"), 4),
	} {
		storekit.Must(t, bs.Create(ctx, v, nil))
	}
	keys := func(f port.BundleFilter) []string {
		var out []string
		for offset := 0; ; offset += 2 {
			page, more, err := bs.List(ctx, f, port.BundlePage{Offset: offset, Limit: 2})
			storekit.Must(t, err)
			for _, v := range page {
				out = append(out, v.Name+"/"+v.Version)
			}
			if !more {
				return out
			}
			if len(page) != 2 {
				t.Fatalf("List(%+v) at %d: a short page of %d says more follow", f, offset, len(page))
			}
		}
	}
	storekit.Same(
		t,
		"List",
		[]string{"Zed/1", "app/1.1", "app/2.0", "lib/0.1", "app/1.0"},
		keys(port.BundleFilter{}),
	)
	storekit.Same(
		t,
		"List by name",
		[]string{"app/1.1", "app/2.0", "app/1.0"},
		keys(port.BundleFilter{Name: "app"}),
	)
	storekit.Same(
		t,
		"List by origin",
		[]string{"lib/0.1"},
		keys(port.BundleFilter{Origin: model.BundleReceived}),
	)
	storekit.Same(
		t,
		"List by project",
		[]string{"lib/0.1"},
		keys(port.BundleFilter{ProjectKey: "p1"}),
	)
	// The default window holds them all; one past the end is empty.
	all, more, err := bs.List(ctx, port.BundleFilter{}, port.BundlePage{})
	if err != nil || more || len(all) != 5 {
		t.Fatalf("List with the default limit = %d versions, more %t, %v", len(all), more, err)
	}
	storekit.Same(t, "List returns whole records", signed, all[4])
	past, more, err := bs.List(ctx, port.BundleFilter{}, port.BundlePage{Offset: 5})
	if err != nil || more || len(past) != 0 {
		t.Fatalf("List past the end = %v, more %t, %v", past, more, err)
	}
	_, _, err = bs.List(ctx, port.BundleFilter{}, port.BundlePage{Offset: -1})
	storekit.WantErr(t, err, kernel.ErrInvalid)

	// Latest is the first of the name's newest-first list.
	storekit.Same(t, "Latest", at(fxBundle("app", "1.1"), 3),
		storekit.Get[model.ReleaseBundle](t)(bs.Latest(ctx, "app")))
	_, err = bs.Latest(ctx, "none")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, bs.Delete(ctx, "app", "1.0"))
	_, err = bs.Get(ctx, "app", "1.0")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = bs.Artifacts(ctx, "app", "1.0")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, bs.Delete(ctx, "app", "1.0"), kernel.ErrNotFound)
	// The artifacts went with the version: recreating it starts empty.
	storekit.Must(t, bs.Create(ctx, b, nil))
	storekit.Same(t, "Artifacts of a recreated bundle", []model.BundleArtifact(nil),
		storekit.Get[[]model.BundleArtifact](t)(bs.Artifacts(ctx, "app", "1.0")))
}

func testBundleRetention(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	storekit.Must(t, bs.Create(ctx, fxBundle("app", "1.0"), nil))
	kept := func() bool { return storekit.Get[bool](t)(bs.Kept(ctx, "app", "1.0")) }
	if kept() {
		t.Fatal("a new bundle is not kept")
	}
	storekit.Must(t, bs.SetKeep(ctx, "app", "1.0", true))
	storekit.Must(t, bs.SetKeep(ctx, "app", "1.0", true))
	if !kept() {
		t.Fatal("SetKeep(true) did not mark the bundle")
	}
	storekit.Must(t, bs.SetKeep(ctx, "app", "1.0", false))
	storekit.Must(t, bs.SetKeep(ctx, "app", "1.0", false))
	if kept() {
		t.Fatal("SetKeep(false) did not clear the mark")
	}
	storekit.WantErr(t, bs.SetKeep(ctx, "app", "9.9", true), kernel.ErrNotFound)
	_, err := bs.Kept(ctx, "app", "9.9")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// The keep mark goes with the version.
	storekit.Must(t, bs.SetKeep(ctx, "app", "1.0", true))
	storekit.Must(t, bs.Delete(ctx, "app", "1.0"))
	storekit.Must(t, bs.Create(ctx, fxBundle("app", "1.0"), nil))
	if kept() {
		t.Fatal("a recreated bundle inherited the keep mark")
	}

	audits := []model.BundleRetentionAudit{
		{
			BundleName:    "app",
			BundleVersion: "1.0",
			Operation:     model.BundleKeep,
			Created:       storekit.At(1),
			CreatedBy:     "a",
		},
		{
			BundleName:    "app",
			BundleVersion: "0.9",
			Operation:     model.BundleDelete,
			Created:       storekit.At(3),
			CreatedBy:     "retention",
		},
		{
			BundleName:    "lib",
			BundleVersion: "2",
			Operation:     model.BundleUnkeep,
			Created:       storekit.At(2),
			CreatedBy:     "b",
		},
		// Same instant as the first: the later record lists first.
		{
			BundleName:    "app",
			BundleVersion: "1.0",
			Operation:     model.BundleUnkeep,
			Created:       storekit.At(1),
			CreatedBy:     "c",
		},
	}
	for _, a := range audits {
		storekit.Must(t, bs.AddAudit(ctx, a))
	}
	page, _, err := bs.AuditPage(ctx, port.AuditQuery{})
	storekit.Must(t, err)
	storekit.Same(t, "AuditPage newest first", []model.BundleRetentionAudit{audits[1], audits[2], audits[3], audits[0]}, page)
	// The trail outlives the versions it names.
	storekit.Must(t, bs.Delete(ctx, "app", "1.0"))
	if _, total, err := bs.AuditPage(ctx, port.AuditQuery{}); err != nil || total != 4 {
		t.Fatalf("%d audits after deleting the bundle, %v; want 4", total, err)
	}
}

func testBundleExports(t *testing.T, s port.Store) {
	ctx := context.Background()
	bs := s.Bundles()
	e := model.BundleExport{
		BundleName:    "app",
		BundleVersion: "1.0",
		Status:        model.ExportInProgress,
		Created:       storekit.At(2),
	}
	storekit.WantErr(t, bs.PutExport(ctx, e), kernel.ErrNotFound)
	storekit.Must(t, bs.Create(ctx, fxBundle("app", "1.0"), nil))
	// A record holds the export words alone: NOT_EXPORTED is the absence
	// of one, and a distribution status is not an export's.
	for _, st := range []model.ExportStatus{model.ExportNotExported, "Completed", ""} {
		bad := e
		bad.Status = st
		storekit.WantErr(t, bs.PutExport(ctx, bad), kernel.ErrInvalid)
	}
	storekit.Must(t, bs.PutExport(ctx, e))
	storekit.Same(t, "Export", e, storekit.Get[model.BundleExport](t)(bs.Export(ctx, "app", "1.0")))
	e.Status, e.ArchiveSHA256 = model.ExportCompleted, checksums(4).SHA256
	storekit.Must(t, bs.PutExport(ctx, e))
	storekit.Same(
		t,
		"Export after replace",
		e,
		storekit.Get[model.BundleExport](t)(bs.Export(ctx, "app", "1.0")),
	)
	storekit.Must(t, bs.DeleteExport(ctx, "app", "1.0"))
	_, err := bs.Export(ctx, "app", "1.0")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, bs.DeleteExport(ctx, "app", "1.0"), kernel.ErrNotFound)

	// The export goes with the version.
	storekit.Must(t, bs.PutExport(ctx, e))
	storekit.Must(t, bs.Delete(ctx, "app", "1.0"))
	storekit.Must(t, bs.Create(ctx, fxBundle("app", "1.0"), nil))
	_, err = bs.Export(ctx, "app", "1.0")
	storekit.WantErr(t, err, kernel.ErrNotFound)
}
