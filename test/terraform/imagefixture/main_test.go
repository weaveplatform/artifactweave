package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func TestUnitImageFixtureCleanupEvidenceDirectory(t *testing.T) {
	driver := repopath.Read(t, "test/terraform/run.sh")
	const handoff = `GOCOVERDIR="${GOCOVERDIR:-$work/cover}" python3 -I "$here/check-cleanup.py" --deleted`
	if !bytes.Contains(driver, []byte(handoff)) {
		t.Fatal("cleanup destroy checker requires the run's evidence directory in its command environment")
	}
}

func TestUnitImageFixtureLaunch(t *testing.T) {
	work := t.TempDir()
	t.Setenv("PATH", work)
	t.Setenv("TERRAFORM_IMAGE", "fixture:local")
	t.Setenv("TERRAFORM_FIXTURE_ORIGINS", `["http://127.0.0.1:18082"]`)
	t.Setenv("ARTIFACTWEAVE_TEST_MARKER", "ignored")
	t.Setenv("GOCOVERDIR", "ignored")
	docker := filepath.Join(work, "docker")
	if os.PathSeparator == '\\' {
		docker += ".exe"
	}
	if err := os.WriteFile(docker, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	called := false
	replace := func(path string, args, env []string) error {
		called = true
		if path != docker || !slices.Contains(args, "fixture:local") {
			t.Fatalf("exec %s %q", path, args)
		}
		for _, item := range env {
			if strings.HasPrefix(item, "GOCOVERDIR=") || strings.HasPrefix(item, "ARTIFACTWEAVE_") {
				t.Fatalf("inherited %s", strings.SplitN(item, "=", 2)[0])
			}
		}
		return nil
	}
	if err := run([]string{"launch", work, "18081"}, nil, replace); err != nil || !called {
		t.Fatalf("launch: %v, called %v", err, called)
	}
	body, err := os.ReadFile(filepath.Join(work, "artifactweave.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		DataDir string `json:"data_dir"`
		Remote  struct {
			Origins []string `json:"allowed_private_origins"`
		} `json:"remote"`
	}
	if err := json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.DataDir != filepath.Join(work, "data") || !slices.Equal(config.Remote.Origins, []string{"http://127.0.0.1:18082"}) {
		t.Fatalf("invalid fixture paths or origins: %+v", config)
	}
	if err := run([]string{"launch", work, "18081"}, nil, replace); !errors.Is(err, os.ErrExist) {
		t.Fatalf("reused data: %v", err)
	}
	for _, file := range []string{"artifactweave.json", "container"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, file), []byte("retained"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"launch", dir, "18081"}, nil, replace); !errors.Is(err, os.ErrExist) {
			t.Fatalf("overwrote %s: %v", file, err)
		}
	}
	t.Setenv("TERRAFORM_FIXTURE_ORIGINS", "[")
	if err := run([]string{"launch", t.TempDir(), "18081"}, nil, replace); err == nil {
		t.Fatal("accepted malformed origins")
	}
	t.Setenv("PATH", t.TempDir())
	if err := run([]string{"launch", work, "18081"}, nil, replace); err == nil {
		t.Fatal("missing docker accepted")
	}
	t.Setenv("TERRAFORM_IMAGE", "")
	if err := run([]string{"launch", work, "18081"}, nil, replace); err == nil {
		t.Fatal("missing image accepted")
	}
}

func TestUnitImageFixturePID(t *testing.T) {
	work := t.TempDir()
	var out bytes.Buffer
	if err := run([]string{"pid", work, "123"}, &out, nil); err != nil || out.String() != "123\n" {
		t.Fatalf("source PID: %q, %v", &out, err)
	}
	for _, args := range [][]string{nil, {"other", work, "123"}, {"pid", work, "0"}, {"pid", work, "bad"}} {
		if err := run(args, &out, nil); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	marker := filepath.Join(work, "container")
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"pid", work, "123"}, &out, nil); err == nil {
		t.Fatal("accepted unreadable container name")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", work)
	if err := run([]string{"pid", work, "123"}, &out, nil); err == nil {
		t.Fatal("accepted failed Docker inspection")
	}
}
