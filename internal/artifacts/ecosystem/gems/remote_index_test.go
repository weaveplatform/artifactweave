package gems_test

import (
	"bytes"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/gems"
)

func TestUnitCheckIndex(t *testing.T) {
	packed, err := gems.GzipMarshal([]any{})
	if err != nil {
		t.Fatal(err)
	}
	info := []byte("---\n1.0.0 |checksum:" + string(bytes.Repeat([]byte("a"), 64)) + "\n")
	for _, tc := range []struct {
		path string
		body []byte
		ok   bool
	}{
		{"specs.4.8.gz", packed, true},
		{"specs.4.8.gz", []byte("<html>"), false},
		{"specs.4.8.gz", nil, false},
		{"quick/Marshal.4.8/a-1.0.0.gemspec.rz", packed, false},
		{"info/a", info, true},
		{"info/a", []byte("<html>"), false},
		{"versions", []byte("<html>"), false},
	} {
		if err := gems.CheckIndex(tc.path, bytes.NewReader(tc.body), int64(len(tc.body))); (err == nil) != tc.ok {
			t.Errorf("CheckIndex(%s, %q) = %v", tc.path, tc.body, err)
		}
	}
	for p, want := range map[string]bool{"specs.4.8.gz": true, "info/a": true, "names": false, "gems/a-1.0.0.gem": false} {
		if gems.RemoteIndexPath(p) != want {
			t.Errorf("RemoteIndexPath(%s) is not %t", p, want)
		}
	}
}
