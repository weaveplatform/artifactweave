package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// TestUnitEvidenceTrustRootStart checks that evidence.trusted_root_file is
// read at start and that a file the operator named but that cannot serve
// stops the start, with an error naming the key and the line. Starting
// without the roots would store every certificate-signed bundle as
// unverified, which looks like a fault of the uploads.
func TestUnitEvidenceTrustRootStart(t *testing.T) {
	// Sigstore's public root, on one line as a file of several roots has it.
	var oneLine bytes.Buffer
	if err := json.Compact(&oneLine, repopath.Read(t, "internal/evidence/core/attest/testdata/public-good.json")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	withFile := func(path string) config.Config {
		cfg := testConfig(t)
		cfg.Evidence.TrustedRootFile = path
		return cfg
	}

	t.Run("unset", func(t *testing.T) {
		roots, err := loadEvidenceRoots(testConfig(t))
		if roots != nil || err != nil {
			t.Fatalf("loadEvidenceRoots = %v, %v; want no roots and no error", roots, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		for name, content := range map[string][]byte{
			"one root":  oneLine.Bytes(),
			"two roots": append(append(bytes.Clone(oneLine.Bytes()), '\n'), oneLine.Bytes()...),
		} {
			roots, err := loadEvidenceRoots(withFile(write("valid.jsonl", content)))
			if roots == nil || err != nil {
				t.Fatalf("%s: loadEvidenceRoots = %v, %v; want roots", name, roots, err)
			}
		}
	})

	missing := filepath.Join(dir, "absent.jsonl")
	bad := map[string]struct {
		path string
		want []string
	}{
		"a missing file":    {missing, []string{evidenceTrustRootKey, missing}},
		"an empty file":     {write("empty.jsonl", nil), []string{evidenceTrustRootKey, "empty.jsonl", "line 1: "}},
		"a file of nothing": {write("blank.jsonl", []byte("\n\n")), []string{evidenceTrustRootKey, "line 1: "}},
		"an invalid root":   {write("invalid.jsonl", []byte("\n\n{}\n")), []string{evidenceTrustRootKey, "invalid.jsonl", "line 3: "}},
		"an invalid second root": {
			write("second.jsonl", append(append(bytes.Clone(oneLine.Bytes()), '\n'), `{"mediaType":7}`...)),
			[]string{evidenceTrustRootKey, "second.jsonl", "line 2: "},
		},
	}
	for name, tc := range bad {
		t.Run(name, func(t *testing.T) {
			roots, err := loadEvidenceRoots(withFile(tc.path))
			if roots != nil || err == nil {
				t.Fatalf("loadEvidenceRoots = %v, %v; want an error and no roots", roots, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to hold %q", err, want)
				}
			}
		})
	}
	if _, err := loadEvidenceRoots(withFile(missing)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: err = %v, want fs.ErrNotExist", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Run("a bad file stops the start", func(t *testing.T) {
		cfg := withFile(bad["an invalid second root"].path)
		rt, err := OpenRuntime(t.Context(), cfg, log, RuntimeOptions{})
		if err == nil {
			_ = rt.Close(context.Background())
			t.Fatal("OpenRuntime started with an invalid trust root file")
		}
		for _, want := range bad["an invalid second root"].want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to hold %q", err, want)
			}
		}
		// The failed start closed what it had opened: the same data
		// directory starts once the file is sound.
		cfg.Evidence.TrustedRootFile = write("repaired.jsonl", oneLine.Bytes())
		rt, err = OpenRuntime(t.Context(), cfg, log, RuntimeOptions{})
		if err != nil {
			t.Fatalf("OpenRuntime on the same data directory with a sound file: %v", err)
		}
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a valid file starts", func(t *testing.T) {
		rt, err := OpenRuntime(t.Context(), withFile(write("start.jsonl", oneLine.Bytes())), log, RuntimeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

// TestUnitEvidenceSignerRulesStart checks that the rules of
// evidence.trusted_signers are prepared at start with the trust roots, and
// that a rule the judge could not apply stops the start with an error
// naming the key and the rule, also in a Config that config.Load never
// checked. Starting without the rule would trust no signer and say nothing.
func TestUnitEvidenceSignerRulesStart(t *testing.T) {
	var oneLine bytes.Buffer
	if err := json.Compact(&oneLine, repopath.Read(t, "internal/evidence/core/attest/testdata/public-good.json")); err != nil {
		t.Fatal(err)
	}
	roots := filepath.Join(t.TempDir(), "roots.jsonl")
	if err := os.WriteFile(roots, oneLine.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	const issuer, subject = "https://oidc.ci.example", "https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"
	with := func(rules ...config.TrustedSigner) config.Config {
		cfg := testConfig(t)
		cfg.Evidence.TrustedRootFile, cfg.Evidence.TrustedSigners = roots, rules
		return cfg
	}

	trust, err := loadEvidenceTrust(testConfig(t))
	if err != nil || trust.roots != nil {
		t.Fatalf("no trust configured: roots %v, %v", trust.roots, err)
	}
	if rule, ok := trust.signers.Match(issuer, subject); ok {
		t.Fatalf("no rules configured, and the signer matches %q", rule)
	}
	trust, err = loadEvidenceTrust(with(
		config.TrustedSigner{Name: "release-workflow", Issuer: issuer, Subject: subject},
		config.TrustedSigner{Name: "any-workflow", Issuer: issuer, SubjectRegexp: `https://git\.example/acme/[^/]+/\.github/workflows/.+`},
	))
	if err != nil || trust.roots == nil {
		t.Fatalf("roots and rules: roots %v, %v", trust.roots, err)
	}
	for _, tc := range []struct{ subject, rule string }{
		{subject, "release-workflow"},
		{"https://git.example/acme/lib/.github/workflows/ci.yml@refs/tags/v1", "any-workflow"},
		{"https://elsewhere.example/?" + subject, ""},
	} {
		if rule, _ := trust.signers.Match(issuer, tc.subject); rule != tc.rule {
			t.Errorf("%s matched %q, want %q", tc.subject, rule, tc.rule)
		}
	}

	bad := with(config.TrustedSigner{Name: "ci", Issuer: issuer, SubjectRegexp: "a(b"})
	wants := []string{"evidence.trusted_signers", `rule "ci" has a subject_regexp that is no RE2 expression`}
	trust, err = loadEvidenceTrust(bad)
	if err == nil || trust.roots != nil {
		t.Fatalf("a rule that does not compile: roots %v, %v; want an error and no trust", trust.roots, err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, startErr := OpenRuntime(t.Context(), bad, log, RuntimeOptions{})
	if startErr == nil {
		_ = rt.Close(context.Background())
		t.Fatal("OpenRuntime started with a signer rule it cannot apply")
	}
	for _, e := range []error{err, startErr} {
		if !errors.Is(e, config.ErrInvalidValue) {
			t.Errorf("error = %v, want config.ErrInvalidValue", e)
		}
		for _, want := range wants {
			if !strings.Contains(e.Error(), want) {
				t.Errorf("error = %q, want it to hold %q", e, want)
			}
		}
	}
	// The failed start closed what it had opened: the same data directory
	// starts once the rule is sound.
	bad.Evidence.TrustedSigners[0].SubjectRegexp = "a(b)"
	rt, err = OpenRuntime(t.Context(), bad, log, RuntimeOptions{})
	if err != nil {
		t.Fatalf("OpenRuntime on the same data directory with a sound rule: %v", err)
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
