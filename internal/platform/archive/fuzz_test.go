package archive_test

import (
	"bytes"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/archive"
)

func FuzzArchiveClean(f *testing.F) {
	for _, name := range []string{"a/b.txt", "./a//b.txt", "dir/", "./", `a\b.txt`, "../x", "/x", "C:/x", "a/../../x", "a/\x00", "./a:b", `a\..\b`, `C:\x`, "//x", "././."} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got, err := archive.Clean(name)
		if err != nil {
			if !errors.Is(err, archive.ErrUnusable) {
				t.Fatalf("unexpected Clean error: %v", err)
			}
			return
		}
		if got != "" {
			if strings.HasPrefix(got, "/") || strings.Contains(got, `\`) || slices.Contains(strings.Split(got, "/"), "..") || got != path.Clean(got) {
				t.Fatalf("Clean returned a noncanonical path")
			}
			if _, _, _, err := kernel.SplitItemPath(got); err != nil {
				t.Fatalf("Clean returned an invalid item path: %v", err)
			}
		}
		if again, err := archive.Clean(got); err != nil || again != got {
			t.Fatalf("Clean is not idempotent")
		}
	})
}

func FuzzArchiveScan(f *testing.F) {
	archives := kinds(f, entry{name: "dir/"}, entry{name: "dir/a.txt", body: "a"}, entry{name: "l", link: true}, entry{name: "../escape"})
	formats := []archive.Kind{archive.KindZip, archive.KindTar, archive.KindTarGz}
	for _, format := range formats {
		data := archives[format]
		f.Add(data)
		f.Add(data[:len(data)/2])
	}
	f.Add(tarOf(f, true, entry{name: "pad", body: strings.Repeat("\x00", 1<<20)}))
	f.Add([]byte{})
	lim := archive.Limits{Entries: 64, Inflated: 1 << 20, File: 64 << 10}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		head := data[:min(len(data), archive.SniffLen)]
		archive.Sniff(head, "")
		archive.Sniff(head, "a.tgz")
		size := int64(len(data))
		for _, format := range formats {
			err := archive.Scan(bytes.NewReader(data), size, format, lim, checkScanEntry(t, lim, format))
			if err != nil && !errors.Is(err, archive.ErrUnusable) {
				t.Fatalf("unexpected Scan error: %v", err)
			}
			_, _, err = archive.ReadFile(bytes.NewReader(data), size, format, lim, func(string) bool { return true })
			if err != nil && !errors.Is(err, archive.ErrUnusable) && !errors.Is(err, archive.ErrNotFound) {
				t.Fatalf("unexpected ReadFile error: %v", err)
			}
		}
		err := archive.ScanTar(bytes.NewReader(data), lim, checkScanEntry(t, lim, archive.KindTar))
		if err != nil && !errors.Is(err, archive.ErrUnusable) {
			t.Fatalf("unexpected ScanTar error: %v", err)
		}
	})
}

func checkScanEntry(t *testing.T, lim archive.Limits, format archive.Kind) func(archive.Entry) error {
	t.Helper()
	var count int
	var total int64
	return func(e archive.Entry) error {
		t.Helper()
		count++
		if count > lim.Entries {
			t.Fatalf("walk exceeded its entry limit")
		}
		_, _ = archive.Clean(e.Name)
		if !e.Regular {
			return nil
		}
		b, err := archive.ReadEntry(e, lim)
		if err != nil && !errors.Is(err, archive.ErrUnusable) {
			t.Fatalf("unexpected ReadEntry error: %v", err)
		}
		n := int64(len(b))
		if n > lim.File {
			t.Fatalf("ReadEntry exceeded its file limit")
		}
		total += n
		if format != archive.KindZip && total > lim.Inflated {
			t.Fatalf("tar walk exceeded its inflated byte limit")
		}
		return err
	}
}
