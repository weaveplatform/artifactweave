package layout_test

import (
	"errors"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
)

func FuzzLayoutCompile(f *testing.F) {
	paths := make(map[string]string)
	for _, sample := range rejectedRealPaths {
		paths[sample.layout] = sample.path
	}
	for _, sample := range realPaths {
		paths[sample.layout] = sample.path
	}
	for _, d := range layout.Bundled() {
		path, ok := paths[d.Name]
		if !ok {
			f.Fatalf("no repository path for %s", d.Name)
		}
		f.Add(d.ArtifactPathPattern, d.DescriptorPathPattern, d.FolderIntegrationRevisionRegExp, d.FileIntegrationRevisionRegExp, path, d.DistinctiveDescriptorPathPattern)
	}
	for _, pattern := range badPatterns {
		f.Add(pattern, "", "", "", "", false)
	}
	f.Add("[module]", "[nope]", "", "", "module", false)
	f.Fuzz(func(t *testing.T, artifact, descriptor, folderRev, fileRev, path string, distinctive bool) {
		// Bound regular-expression compilation time during fuzzing. The product has no such cap.
		if len(artifact)+len(descriptor)+len(folderRev)+len(fileRev) > 512 || len(path) > 512 {
			return
		}
		def := layout.Definition{
			Name:                             "custom",
			ArtifactPathPattern:              artifact,
			DescriptorPathPattern:            descriptor,
			FolderIntegrationRevisionRegExp:  folderRev,
			FileIntegrationRevisionRegExp:    fileRev,
			DistinctiveDescriptorPathPattern: distinctive,
		}
		l, err := layout.Compile(def)
		checkErr := (layout.Checker{}).Check(artifactsapi.LayoutDefinition(def))
		if (err == nil) != (checkErr == nil) {
			t.Fatalf("Compile and Checker disagree on validity")
		}
		if err != nil {
			if !errors.Is(err, layout.ErrPattern) {
				t.Fatalf("unexpected Compile error: %v", err)
			}
			return
		}
		checkCompiledLayout(t, l, path)
	})
}

func checkCompiledLayout(t *testing.T, l *layout.Layout, path string) {
	t.Helper()
	values, err := l.Match(path)
	if err != nil && !errors.Is(err, layout.ErrNoMatch) {
		t.Fatalf("unexpected Match error: %v", err)
	}
	coords, ok := l.Read(path)
	if ok && (err != nil || coords.Org == "" || coords.Module == "" || coords.BaseRev == "") {
		t.Fatalf("Read accepted a path without complete matching coordinates")
	}
	l.IsDescriptor(path)
	if _, buildErr := l.Build(values); buildErr != nil && !errors.Is(buildErr, layout.ErrMissingValue) && !errors.Is(buildErr, layout.ErrUnbuildable) {
		t.Fatalf("unexpected Build error: %v", buildErr)
	}
	if _, versionErr := l.VersionTokens(); versionErr != nil && !errors.Is(versionErr, layout.ErrPattern) {
		t.Fatalf("unexpected VersionTokens error: %v", versionErr)
	}
	l.Prefixes(values)
	l.FolderPrefixes(values)
}

func FuzzLayoutTranslate(f *testing.F) {
	defs := layout.Bundled()
	compiled := make([]*layout.Layout, len(defs))
	indexes := make(map[string]uint8)
	for i, d := range defs {
		l, err := layout.Lookup(d.Name)
		if err != nil {
			f.Fatal(err)
		}
		if i > 255 {
			f.Fatal("layout index exceeds fuzz input range")
		}
		compiled[i], indexes[d.Name] = l, uint8(i)
	}
	simple := indexes["simple-default"]
	for _, d := range defs {
		for i, path := range translations[d.Name] {
			paths := translations[d.Name]
			f.Add(indexes[d.Name], simple, path, paths[(i+1)%len(paths)])
		}
	}
	for _, sample := range realPaths {
		f.Add(indexes[sample.layout], simple, sample.path, sample.path)
	}
	f.Add(indexes["go-default"], simple, "example.com/acme/lib/@v/v1.2.3-rc.1.zip", "example.com/acme/lib/@v/v1.2.3.zip")
	f.Fuzz(func(t *testing.T, from, to uint8, a, b string) {
		if len(a) > 512 || len(b) > 512 {
			return
		}
		src, dst := compiled[int(from)%len(compiled)], compiled[int(to)%len(compiled)]
		first, okA := checkTranslation(t, src, dst, a)
		second, okB := checkTranslation(t, src, dst, b)
		if okA && okB && first == second && a != b {
			t.Fatalf("different source paths translated to the same target")
		}
		layout.TranslateRead(src, dst, a)
		if layout.TranslateRead(src, src, a) != a {
			t.Fatalf("same-layout read changed the path")
		}
		_, _ = layout.RemotePath(src, dst, a)
	})
}

func checkTranslation(t *testing.T, from, to *layout.Layout, path string) (string, bool) {
	t.Helper()
	out, err := layout.Translate(from, to, path)
	if err != nil {
		if !errors.Is(err, layout.ErrNoMatch) && !errors.Is(err, layout.ErrMissingValue) && !errors.Is(err, layout.ErrPattern) && !errors.Is(err, layout.ErrUnbuildable) &&
			!errors.Is(err, layout.ErrLossy) {
			t.Fatalf("unexpected Translate error: %v", err)
		}
		return "", false
	}
	if _, err := to.Match(out); err != nil && !to.IsDescriptor(out) {
		t.Fatalf("target layout cannot read translated path")
	}
	return out, true
}
