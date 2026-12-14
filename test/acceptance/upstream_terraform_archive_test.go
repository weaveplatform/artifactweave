package acceptance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
)

type publicModuleEntry struct {
	kind byte
	mode int64
	body []byte
	pax  map[string]string
}

func verifyPublicModuleDigest(data []byte, pin string) (string, error) {
	actual := fmt.Sprintf("%x", sha256.Sum256(data))
	if actual != pin {
		return actual, fmt.Errorf("original public archive SHA-256 differs from immutable fixture pin")
	}
	return actual, nil
}

func expectedPublicModuleArchive(original []byte, root, target string) (map[string]publicModuleEntry, error) {
	entries, err := readPublicModuleArchive(original)
	if err != nil {
		return nil, err
	}
	// These exact declaration lines occur only in the pinned fixture's named module blocks.
	// Keeping the surrounding bytes makes this expectation independent of Terraform source parsing.
	source := []byte("\n  source  = \"cloudposse/label/null\"\n")
	replacement := fmt.Appendf(nil, "\n  source  = %q\n", target)
	for _, want := range []struct {
		path  string
		count int
	}{
		{"examples/complete/compatibility.tf", 8},
		{"exports/context.tf", 1},
	} {
		name := root + "/" + want.path
		entry := entries[name]
		if entry.kind != tar.TypeReg || bytes.Count(entry.body, source) != want.count {
			return nil, fmt.Errorf("original public archive must contain %d pinned source declarations in %s", want.count, want.path)
		}
		entry.body = bytes.ReplaceAll(entry.body, source, replacement)
		entries[name] = entry
	}
	return entries, nil
}

func comparePublicModuleArchive(expected map[string]publicModuleEntry, served []byte) error {
	actual, err := readPublicModuleArchive(served)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		want := expected[name]
		got, ok := actual[name]
		if !ok {
			return fmt.Errorf("served archive missing entry %s", name)
		}
		if got.kind != want.kind || got.mode != want.mode {
			return fmt.Errorf("served archive entry type or mode differs for %s", name)
		}
		if !bytes.Equal(got.body, want.body) || !maps.Equal(got.pax, want.pax) {
			return fmt.Errorf("served archive entry contents differ for %s", name)
		}
	}
	if len(actual) != len(expected) {
		return fmt.Errorf("served archive contains extra entries")
	}
	return nil
}

func readPublicModuleArchive(data []byte) (map[string]publicModuleEntry, error) {
	compressed := bytes.NewReader(data)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, fmt.Errorf("module archive has an invalid gzip header")
	}
	defer gz.Close()
	// Reading to EOF verifies the gzip checksum and length. The pinned format is one gzip member.
	gz.Multistream(false)
	raw, err := io.ReadAll(io.LimitReader(gz, upstreamBodyLimit+1))
	if err != nil || len(raw) > upstreamBodyLimit || compressed.Len() != 0 {
		return nil, fmt.Errorf("module archive gzip stream is incomplete, corrupt, oversized or has trailing data")
	}

	stream := bytes.NewReader(raw)
	reader := tar.NewReader(stream)
	entries := make(map[string]publicModuleEntry)
	for {
		offset := len(raw) - stream.Len()
		header, err := reader.Next()
		if err == io.EOF {
			// archive/tar also reports EOF when either end marker is missing.
			const block = 512
			end := (offset + block - 1) &^ (block - 1)
			if len(raw)-end < 2*block || len(raw)%block != 0 ||
				bytes.Count(raw[end:], []byte{0}) != len(raw)-end {
				return nil, fmt.Errorf("module archive TAR end markers are incomplete or followed by nonzero data")
			}
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("module archive has an incomplete or invalid TAR entry")
		}
		if _, exists := entries[header.Name]; exists {
			return nil, fmt.Errorf("module archive contains a duplicate TAR entry path")
		}
		entry := publicModuleEntry{kind: header.Typeflag, mode: header.Mode}
		switch header.Typeflag {
		case tar.TypeReg:
			entry.body, err = io.ReadAll(reader)
			if err != nil {
				return nil, fmt.Errorf("module archive has incomplete TAR file contents")
			}
		case tar.TypeDir:
			if header.Size != 0 {
				return nil, fmt.Errorf("module archive has a TAR directory with file contents")
			}
		case tar.TypeXGlobalHeader:
			// GitHub includes the pinned Git commit in the global PAX comment.
			entry.pax = header.PAXRecords
		default:
			return nil, fmt.Errorf("module archive contains an unexpected TAR entry type")
		}
		entries[header.Name] = entry
	}
}

func TestAccUpstreamConformanceTerraformArchiveDigest(t *testing.T) {
	const pin = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if _, err := verifyPublicModuleDigest([]byte("abc"), pin); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyPublicModuleDigest([]byte("abd"), pin); err == nil {
		t.Fatal("upstream digest mismatch accepted")
	}
}

type moduleArchiveFixtureEntry struct {
	name, body string
	mode       int64
	kind       byte
}

func TestAccUpstreamConformanceTerraformArchiveContents(t *testing.T) {
	const (
		root     = "fixture-root"
		original = "cloudposse/label/null"
		routed   = "127.0.0.1:43210/e2e-terraform-module__cloudposse/label/null"
	)
	module := func(source string) string {
		return fmt.Sprintf("module \"child\" {\n  source  = %q\n}\n", source)
	}
	files := []moduleArchiveFixtureEntry{
		{root + "/", "", 0o775, tar.TypeDir},
		{root + "/examples/complete/compatibility.tf", strings.Repeat(module(original), 8), 0o664, tar.TypeReg},
		{root + "/exports/context.tf", module(original), 0o664, tar.TypeReg},
		{root + "/README.md", "original documentation", 0o644, tar.TypeReg},
	}
	expected, err := expectedPublicModuleArchive(gzipModuleFixture(t, tarModuleFixture(t, files)), root, routed)
	if err != nil {
		t.Fatal(err)
	}
	valid := slices.Clone(files)
	valid[1].body = strings.Repeat(module(routed), 8)
	valid[2].body = module(routed)
	validArchive := gzipModuleFixture(t, tarModuleFixture(t, valid))
	if err := comparePublicModuleArchive(expected, validArchive); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name   string
		change func([]moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry
		want   string
	}{
		{"missing_rewrite", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[1].body = strings.Replace(files[1].body, routed, original, 1)
			return files
		}, "entry contents differ"},
		{"wrong_rewrite_host", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[2].body = strings.Replace(files[2].body, "127.0.0.1:43210", "example.com", 1)
			return files
		}, "entry contents differ"},
		{"wrong_rewrite_namespace", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[2].body = strings.Replace(files[2].body, "e2e-terraform-module__", "other__", 1)
			return files
		}, "entry contents differ"},
		{"other_content_in_rewritten_file", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[2].body += "# unrelated edit\n"
			return files
		}, "entry contents differ"},
		{"unrelated_file_content", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[3].body += " changed"
			return files
		}, "entry contents differ"},
		{"missing_entry", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			return files[:3]
		}, "missing entry"},
		{"extra_entry", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			return append(files, moduleArchiveFixtureEntry{root + "/extra", "", 0o644, tar.TypeReg})
		}, "extra entries"},
		{"duplicate_entry", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			return append(files, files[3])
		}, "duplicate TAR entry"},
		{"changed_entry_type", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[3].kind = tar.TypeDir
			files[3].body = ""
			return files
		}, "entry type or mode differs"},
		{"changed_entry_mode", func(files []moduleArchiveFixtureEntry) []moduleArchiveFixtureEntry {
			files[3].mode = 0o755
			return files
		}, "entry type or mode differs"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mutated := test.change(slices.Clone(valid))
			assertPublicModuleRefused(t, expected, gzipModuleFixture(t, tarModuleFixture(t, mutated)), test.want)
		})
	}

	t.Run("truncated_gzip", func(t *testing.T) {
		assertPublicModuleRefused(t, expected, validArchive[:len(validArchive)-1], "gzip stream is incomplete")
	})
	t.Run("truncated_tar", func(t *testing.T) {
		raw := tarModuleFixture(t, valid)
		assertPublicModuleRefused(t, expected, gzipModuleFixture(t, raw[:len(raw)-512]), "TAR end markers are incomplete")
	})
}

func assertPublicModuleRefused(t *testing.T, expected map[string]publicModuleEntry, data []byte, want string) {
	t.Helper()
	if err := comparePublicModuleArchive(expected, data); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("archive comparison error = %v, want %q", err, want)
	}
}

func tarModuleFixture(t *testing.T, files []moduleArchiveFixtureEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	for _, file := range files {
		header := &tar.Header{Name: file.name, Typeflag: file.kind, Mode: file.mode, Size: int64(len(file.body))}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, file.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func gzipModuleFixture(t *testing.T, raw []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}
