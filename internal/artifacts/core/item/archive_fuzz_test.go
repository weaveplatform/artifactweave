package item

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func FuzzExplode(f *testing.F) {
	const maxBytes = 1 << 20
	const maxEntries = 32
	many := make([]entry, maxEntries+1)
	for i := range many {
		many[i] = entry{name: fmt.Sprintf("file-%d.txt", i), body: "x"}
	}
	seeds := []struct {
		kind uint8
		data []byte
	}{
		{0, zipOf(f, explodeSample...)},
		{1, tarOf(f, false, explodeSample...)},
		{2, tarOf(f, true, explodeSample...)},
		{0, zipOf(f, many...)},
		{2, tarOf(f, true, entry{name: "a", body: strings.Repeat("\x00", maxBytes/2)}, entry{name: "b", body: strings.Repeat("\x00", maxBytes/2+1)})},
		{0, zipOf(f, entry{name: "../escape"})},
		{0, zipOf(f, entry{name: "a"}, entry{name: "a/"})},
	}
	for _, seed := range seeds {
		f.Add(seed.data, seed.kind, false)
		f.Add(seed.data, seed.kind, true)
	}
	f.Fuzz(func(t *testing.T, data []byte, kind uint8, atomic bool) {
		if len(data) > 256<<10 {
			return
		}
		oldBytes, oldEntries := maxExplodeBytes, maxExplodeEntries
		maxExplodeBytes, maxExplodeEntries = maxBytes, maxEntries
		t.Cleanup(func() { maxExplodeBytes, maxExplodeEntries = oldBytes, oldEntries })
		w := newWorld(t)
		targets := [...]string{"up/a.zip", "up/a.tar", "up/a.tgz"}
		_, err := w.explode(targets[int(kind)%len(targets)], data, atomic)
		if err != nil && !atomic {
			return
		}
		checkExplodedItems(t, w, err != nil)
	})
}

func checkExplodedItems(t *testing.T, w *world, rolledBack bool) {
	t.Helper()
	var files int
	var size int64
	page := noLimit
	for {
		items, next, err := w.db.Items().Descendants(t.Context(), w.loc.Key, false, "", page)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			path := it.FullPath()
			if rolledBack {
				if strings.HasPrefix(path, "up/") {
					t.Fatalf("failed atomic explode retained an entry")
				}
				continue
			}
			if !(path == "up" && it.Folder) && !strings.HasPrefix(path, "up/") {
				t.Fatalf("explode stored an item outside its target folder")
			}
			if slices.Contains(strings.Split(path, "/"), "..") {
				t.Fatalf("stored item has a parent segment")
			}
			if !it.Folder {
				files++
				size += it.Size
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	if files > maxExplodeEntries || size > maxExplodeBytes {
		t.Fatalf("stored %d files and %d bytes, exceeding explode limits", files, size)
	}
}
