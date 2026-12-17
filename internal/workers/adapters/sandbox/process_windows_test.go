package sandbox

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestUnitWindowsWorkerEnvironment(t *testing.T) {
	t.Parallel()
	var want []uint16
	for _, entry := range []string{"a=1", "SYSTEMROOT=C:\\Windows", "z=élan"} {
		b, err := windows.UTF16FromString(entry)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, b...)
	}
	env, err := windowsEnvironment([]string{"z=élan", "a=1", "SYSTEMROOT=C:\\Windows"})
	if err != nil || !slices.Equal(env, append(want, 0)) {
		t.Fatalf("Windows environment block %v: %v", env, err)
	}
	env, err = windowsEnvironment(nil)
	if err != nil || !slices.Equal(env, []uint16{0, 0}) {
		t.Fatalf("empty Windows environment block %v: %v", env, err)
	}
	if _, err := windowsEnvironment([]string{"A=x\x00y"}); err == nil {
		t.Fatal("environment value with interior NUL was accepted")
	}
}

func TestUnitAppContainerCreationEnvironment(t *testing.T) {
	t.Parallel()
	entries, err := appContainerEnvironment([]string{
		"SYSTEMROOT=C:\\Windows", "WORKER_FIXTURE=1", "LocalAppData=unused", "LOCALAPPDATA=duplicate",
		"AppData=unused", "UserProfile=unused", "TEMP=unused", "tmp=unused",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if _, exists := got[upper]; exists {
			t.Fatalf("duplicate creation variable %s", key)
		}
		got[upper] = value
	}
	if len(got) != 3 || got["SYSTEMROOT"] != `C:\Windows` || got["WORKER_FIXTURE"] != "1" || !filepath.IsAbs(got["LOCALAPPDATA"]) {
		t.Fatal("creation environment must contain the allowed entries and the resolved LOCALAPPDATA only")
	}
}

func TestUnitWindowsWorkerCoverage(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	source := filepath.Join(dest, "pool")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := "covmeta.0123456789abcdef0123456789abcdef"
	counter := "covcounters.0123456789abcdef0123456789abcdef.123.456"
	for _, name := range []string{meta, counter, "other.txt"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dest, meta), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := collectWindowsCoverage(source); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{meta: "existing", counter: counter} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Fatalf("coverage collector %s: got %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "other.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected collector output: %v", err)
	}
}

func TestUnitWindowsWorkerProfileCleanup(t *testing.T) {
	t.Parallel()
	var p poolConfinement
	t.Cleanup(func() {
		if err := p.close(); err != nil {
			t.Error(err)
		}
	})
	name := "ArtifactWeave.Worker.Test." + rand.Text()
	if err := p.createProfile(name); err != nil {
		t.Fatal(err)
	}
	if err := p.close(); err != nil {
		t.Fatal(err)
	}
	// CreateAppContainerProfile returns ERROR_ALREADY_EXISTS for a registered
	// name. Reusing this private test name proves Windows removed the profile.
	if err := p.createProfile(name); err != nil {
		t.Fatalf("recreate disposed profile: %v", err)
	}
}
