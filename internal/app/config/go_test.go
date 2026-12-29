package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
)

func TestAccGoSumDBConfig(t *testing.T) {
	def, err := Load(LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (GoSumDB{Enabled: true, URL: "https://sum.golang.org"}); def.Go.SumDB != want {
		t.Errorf("default = %+v, want %+v", def.Go.SumDB, want)
	}
	if got, want := def.Artifacts().Formats.Go.SumDB, (golang.SumDB{URL: "https://sum.golang.org"}); got != want {
		t.Errorf("default settings = %+v, want %+v", got, want)
	}

	file := writeFile(t, "go:\n  sumdb:\n    enabled: false\n    url: https://file.example.com\n")
	cfg, err := Load(LoadOptions{File: file})
	if err != nil {
		t.Fatal(err)
	}
	if want := (GoSumDB{URL: "https://file.example.com"}); cfg.Go.SumDB != want {
		t.Errorf("file = %+v, want %+v", cfg.Go.SumDB, want)
	}
	if !cfg.Artifacts().Formats.Go.SumDB.Disabled {
		t.Error("enabled: false did not disable the proxy")
	}
	cfg, err = Load(LoadOptions{File: file, Env: envOf(map[string]string{
		"ARTIFACTWEAVE_GO_SUMDB_ENABLED": "true",
		"ARTIFACTWEAVE_GO_SUMDB_URL":     "http://env.example.com/sumdb",
	})})
	if err != nil {
		t.Fatal(err)
	}
	if want := (GoSumDB{Enabled: true, URL: "http://env.example.com/sumdb"}); cfg.Go.SumDB != want {
		t.Errorf("environment over file = %+v, want %+v", cfg.Go.SumDB, want)
	}

	for name, raw := range map[string]string{
		"empty":       "",
		"no host":     "https://",
		"scheme":      "ftp://sum.example.com",
		"relative":    "sum.example.com",
		"credentials": "https://user:hunter2@sum.example.com",
		"query":       "https://sum.example.com?x=1",
		"empty query": "https://sum.example.com?",
		"fragment":    "https://sum.example.com#x",
		"malformed":   "https://sum.example.com/%zz",
	} {
		_, err := Load(LoadOptions{Env: envOf(map[string]string{"ARTIFACTWEAVE_GO_SUMDB_URL": raw})})
		if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "go.sumdb.url") {
			t.Errorf("%s: err = %v, want ErrInvalidValue naming go.sumdb.url", name, err)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
	if _, err := Load(LoadOptions{Env: envOf(map[string]string{"ARTIFACTWEAVE_GO_SUMDB_ENABLED": "maybe"})}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("bad boolean: err = %v, want ErrInvalidValue", err)
	}
	if _, err := Load(LoadOptions{File: writeFile(t, "go:\n  sumdb:\n    name: x\n")}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown file key: err = %v, want ErrUnknownKey", err)
	}
	if _, err := Load(LoadOptions{Flags: map[string]string{"go.sumdb.name": "x"}}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: err = %v, want ErrUnknownKey", err)
	}
}
