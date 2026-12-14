package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitUpdateGoDirective(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")

	for _, test := range []struct {
		name, committed, installed, want string
	}{
		{"keeps_installed_patch", "1.27.5", "go1.27.5", "1.27.5"},
		{"restores_missing_patch", "1.27", "go1.27.5", "1.27.5"},
		{"records_newer_patch", "1.27.5", "go1.27.10", "1.27.10"},
		{"rejects_downgrade", "1.27.5", "go1.27.4", "1.27.5"},
		{"rejects_prerelease", "1.27.5", "go1.28rc1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.mod")
			content := "module example.test/refresh\n\ngo " + test.committed + "\n\nrequire example.test/dependency v1.2.3\n"
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			before, after, err := updateGoDirective(path, test.installed)
			want := content
			if test.want == "" {
				if err == nil {
					t.Fatal("nonstable toolchain was accepted")
				}
			} else {
				if err != nil || before != test.committed || after != test.want {
					t.Fatalf("directive %q -> %q, err %v, want %q -> %q", before, after, err, test.committed, test.want)
				}
				t.Logf("installed %s, go %s -> go %s", test.installed, before, after)
				want = strings.Replace(content, "\ngo "+test.committed+"\n", "\ngo "+test.want+"\n", 1)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != want {
				t.Fatalf("go.mod = %q, err %v, want %q", got, err, want)
			}
		})
	}
}
