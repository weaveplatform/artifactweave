package capabilityguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnitUnmappedListsMayOnlyShrink(t *testing.T) {
	base := map[string][]string{ListGaps: {"operation GET /a", "operation GET /b"}}
	for _, tc := range []struct {
		name string
		base map[string][]string
		head map[string][]string
		// derived holds the keys the base commit itself derives unmapped.
		derived map[string][]string
		want    []string
	}{
		{"same keys", base, map[string][]string{ListGaps: {"operation GET /a", "operation GET /b"}}, nil, nil},
		{"fewer keys", base, map[string][]string{ListGaps: {"operation GET /b"}}, nil, nil},
		{"list emptied", base, map[string][]string{ListGaps: {}}, nil, nil},
		{"list deleted", base, map[string][]string{}, nil, nil},
		{
			"keys added",
			base,
			map[string][]string{ListGaps: {"operation GET /a", "operation GET /c", "refusal x.go#F"}},
			nil,
			[]string{
				"unmapped-gaps.json: unmapped list gaps grew: operation GET /c",
				"unmapped-gaps.json: unmapped list gaps grew: refusal x.go#F",
			},
		},
		{
			// The pull request that registers a list introduces it: at the
			// base it is absent, not empty.
			"registered list absent at the base",
			map[string][]string{},
			map[string][]string{ListGaps: {"operation GET /a"}},
			nil,
			nil,
		},
		{
			"list empty at the base",
			map[string][]string{ListGaps: {}},
			map[string][]string{ListGaps: {"operation GET /a"}},
			nil,
			[]string{"unmapped-gaps.json: unmapped list gaps grew: operation GET /a"},
		},
		{
			// Two pull requests that each passed alone: one added the item,
			// the other wrote the list from an older main. The head only
			// catches the list up with its base.
			"key the base already derives",
			base,
			map[string][]string{ListGaps: {"operation GET /a", "operation GET /b", "operation GET /c"}},
			map[string][]string{ListGaps: {"operation GET /a", "operation GET /b", "operation GET /c"}},
			nil,
		},
		{
			"key the base does not derive",
			base,
			map[string][]string{ListGaps: {"operation GET /a", "operation GET /b", "operation GET /c", "operation GET /d"}},
			map[string][]string{ListGaps: {"operation GET /c"}, ListClients: {"operation GET /d"}},
			[]string{"unmapped-gaps.json: unmapped list gaps grew: operation GET /d"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, p := range Growth(tc.base, tc.head, tc.derived) {
				got = append(got, p.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Growth = %q, want %q", got, tc.want)
			}
		})
	}

	// A list new at the head is accepted only under a registered name.
	dir := t.TempDir()
	if err := WriteList(dir, ListGaps, []string{"operation GET /a"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "unmapped-other.json", `{"schema": 1, "keys": []}`)
	_, err := ReadLists(dir)
	if err == nil || !strings.Contains(err.Error(), "unmapped-other.json: not a registered unmapped list") {
		t.Errorf("ReadLists error = %v, want unmapped-other.json: not a registered unmapped list", err)
	}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnitUnmappedListForm(t *testing.T) {
	dir := t.TempDir()
	// A directory with no list, other files and a directory of a list's name
	// reads as no list.
	write(t, dir, "gaps.json", "{}")
	if err := os.Mkdir(filepath.Join(dir, "unmapped-gaps.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	if lists, err := ReadLists(dir); err != nil || len(lists) != 0 {
		t.Fatalf("ReadLists with no list = %v, %v", lists, err)
	}
	if err := os.Remove(filepath.Join(dir, "unmapped-gaps.json")); err != nil {
		t.Fatal(err)
	}

	// WriteList sorts, drops repeats and escapes nothing; ReadLists reads
	// back what it wrote.
	keys := []string{"refusal a/b.go#(*T).M", "operation GET /a/{x}?<y>&z", "operation GET /a/{x}?<y>&z"}
	if err := WriteList(dir, ListGaps, keys); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "unmapped-gaps.json"))
	if err != nil {
		t.Fatal(err)
	}
	const canonical = "{\n  \"schema\": 1,\n  \"keys\": [\n    \"operation GET /a/{x}?<y>&z\",\n    \"refusal a/b.go#(*T).M\"\n  ]\n}\n"
	if string(data) != canonical {
		t.Errorf("WriteList wrote %q, want %q", data, canonical)
	}
	lists, err := ReadLists(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"operation GET /a/{x}?<y>&z", "refusal a/b.go#(*T).M"}; !slices.Equal(lists[ListGaps], want) {
		t.Errorf("ReadLists = %q, want %q", lists[ListGaps], want)
	}
	if err := WriteList(dir, ListGaps, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "unmapped-gaps.json")); string(data) != "{\n  \"schema\": 1,\n  \"keys\": []\n}\n" {
		t.Errorf("WriteList of no key wrote %q", data)
	}

	if err := WriteList(dir, "other", nil); err == nil || !strings.Contains(err.Error(), "unmapped-other.json: not a registered unmapped list") {
		t.Errorf("WriteList of an unregistered list = %v", err)
	}
	if err := WriteList(filepath.Join(dir, "absent"), ListGaps, nil); err == nil || !strings.Contains(err.Error(), "write unmapped-gaps.json") {
		t.Errorf("WriteList into a missing directory = %v", err)
	}
	if _, err := ReadLists(filepath.Join(dir, "absent")); err == nil || !strings.Contains(err.Error(), "read the inventory directory") {
		t.Errorf("ReadLists of a missing directory = %v", err)
	}

	for _, tc := range []struct{ name, content, want string }{
		{"not JSON", `{`, "unmapped-gaps.json: "},
		{"unknown key", `{"schema": 1, "keys": [], "why": "x"}`, `unknown field "why"`},
		{"trailing data", `{"schema": 1, "keys": []} {}`, "data after the JSON value"},
		{"wrong schema", `{"schema": 2, "keys": []}`, "schema must be 1"},
		{"unsorted", `{"schema": 1, "keys": ["operation GET /b", "operation GET /a"]}`, `keys are not sorted and unique: "operation GET /a" follows "operation GET /b"`},
		{"repeated", `{"schema": 1, "keys": ["operation GET /a", "operation GET /a"]}`, "keys are not sorted and unique"},
		{"unknown kind", `{"schema": 1, "keys": ["route GET /a"]}`, `key "route GET /a" is not "<kind> <subject>" of a registered kind`},
		{"no subject", `{"schema": 1, "keys": ["operation"]}`, `key "operation" is not`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "unmapped-gaps.json", tc.content)
			if _, err := ReadLists(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadLists error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
