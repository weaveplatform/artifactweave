package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
)

func TestUnitEvidenceConfig(t *testing.T) {
	if got := Default().Evidence.TrustedRootFile; got != "" {
		t.Fatalf("default evidence.trusted_root_file = %q, want empty", got)
	}
	t.Run("precedence", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("evidence:\n  trusted_root_file: /file/roots.jsonl\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE": "/env/roots.jsonl"}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		flags := map[string]string{"evidence.trusted_root_file": "/flag/roots.jsonl"}
		for _, tc := range []struct {
			opts LoadOptions
			want string
		}{
			{LoadOptions{}, ""},
			{LoadOptions{File: path}, "/file/roots.jsonl"},
			{LoadOptions{Env: lookup}, "/env/roots.jsonl"},
			{LoadOptions{Flags: flags}, "/flag/roots.jsonl"},
			{LoadOptions{File: path, Env: lookup}, "/env/roots.jsonl"},
			{LoadOptions{File: path, Flags: flags}, "/flag/roots.jsonl"},
			{LoadOptions{File: path, Env: lookup, Flags: flags}, "/flag/roots.jsonl"},
			// An empty flag still wins: it turns the roots of the file off.
			{LoadOptions{File: path, Env: lookup, Flags: map[string]string{"evidence.trusted_root_file": ""}}, ""},
		} {
			cfg, err := Load(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Evidence.TrustedRootFile != tc.want {
				t.Fatalf("evidence.trusted_root_file = %q, want %q", cfg.Evidence.TrustedRootFile, tc.want)
			}
		}
	})
	// The path is not opened here: config validate must pass on a host
	// that does not hold the file.
	t.Run("a path that does not exist loads", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent.jsonl")
		cfg, err := Load(LoadOptions{Flags: map[string]string{"evidence.trusted_root_file": missing}})
		if err != nil || cfg.Evidence.TrustedRootFile != missing {
			t.Fatalf("Load = %q, %v", cfg.Evidence.TrustedRootFile, err)
		}
	})
	t.Run("unknown keys", func(t *testing.T) {
		if _, err := Load(LoadOptions{Flags: map[string]string{"evidence.trusted_roots": "x"}}); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("flag: err = %v, want ErrUnknownKey", err)
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("evidence:\n  trusted_root_files: [a]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(LoadOptions{File: path}); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("file: err = %v, want ErrUnknownKey", err)
		}
	})
}

// TestUnitEvidenceTrustedSigners: the file, the environment and the flag
// give the same rules, a later source replaces the whole list, and every
// rule that could not be applied stops the load with an error that names
// the rule, or its position when it has no name.
func TestUnitEvidenceTrustedSigners(t *testing.T) {
	const (
		issuer  = "https://oidc.ci.example"
		subject = "https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"
		pattern = `https://git\.example/acme/[^/]+/\.github/workflows/.+`
	)
	want := TrustedSigners{
		{Name: "release-workflow", Issuer: issuer, Subject: subject},
		{Name: "any-workflow", Issuer: issuer, SubjectRegexp: pattern},
	}
	const fileRules = "  trusted_signers:\n" +
		"    - name: release-workflow\n      issuer: " + issuer + "\n      subject: " + subject + "\n" +
		"    - name: any-workflow\n      issuer: " + issuer + "\n      subject_regexp: " + pattern + "\n"
	jsonRules := `[{"name":"release-workflow","issuer":"` + issuer + `","subject":"` + subject + `"},` +
		` {"name":"any-workflow","issuer":"` + issuer + `","subject_regexp":"https://git\\.example/acme/[^/]+/\\.github/workflows/.+"}]`
	write := func(t *testing.T, evidence string) string {
		t.Helper()
		return writeFile(t, "evidence:\n"+evidence)
	}
	const roots = "  trusted_root_file: /trust/roots.jsonl\n"
	rootsEnv := "ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE"
	signersEnv := "ARTIFACTWEAVE_EVIDENCE_TRUSTED_SIGNERS"

	if got := Default().Evidence.TrustedSigners; got != nil {
		t.Fatalf("default evidence.trusted_signers = %+v, want none", got)
	}
	t.Run("each source gives the same rules", func(t *testing.T) {
		for name, opts := range map[string]LoadOptions{
			"file":        {File: write(t, roots+fileRules)},
			"environment": {Env: envOf(map[string]string{rootsEnv: "/trust/roots.jsonl", signersEnv: jsonRules})},
			"flag": {Flags: map[string]string{
				"evidence.trusted_root_file": "/trust/roots.jsonl", "evidence.trusted_signers": jsonRules,
			}},
		} {
			cfg, err := Load(opts)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !reflect.DeepEqual(cfg.Evidence.TrustedSigners, want) {
				t.Errorf("%s: rules %+v, want %+v", name, cfg.Evidence.TrustedSigners, want)
			}
			signers, err := cfg.Evidence.SignerRules()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, tc := range []struct{ subject, rule string }{
				{subject, "release-workflow"},
				{"https://git.example/acme/lib/.github/workflows/ci.yml@refs/heads/main", "any-workflow"},
				{"https://elsewhere.example/?" + subject, ""},
			} {
				if rule, _ := signers.Match(issuer, tc.subject); rule != tc.rule {
					t.Errorf("%s: %s matched %q, want %q", name, tc.subject, rule, tc.rule)
				}
			}
		}
	})
	t.Run("a later source replaces the whole list", func(t *testing.T) {
		file := write(t, roots+fileRules)
		one := func(name string) string { return `[{"name":"` + name + `","issuer":"` + issuer + `","subject":"s"}]` }
		only := func(name string) TrustedSigners {
			return TrustedSigners{{Name: name, Issuer: issuer, Subject: "s"}}
		}
		for name, tc := range map[string]struct {
			opts LoadOptions
			want TrustedSigners
		}{
			"environment over file": {LoadOptions{File: file, Env: envOf(map[string]string{signersEnv: one("env")})}, only("env")},
			"flag over file":        {LoadOptions{File: file, Flags: map[string]string{"evidence.trusted_signers": one("flag")}}, only("flag")},
			"flag over environment": {
				LoadOptions{
					File: file, Env: envOf(map[string]string{signersEnv: one("env")}),
					Flags: map[string]string{"evidence.trusted_signers": one("flag")},
				},
				only("flag"),
			},
			// An empty array is a list, and turns the file's rules off.
			"an empty flag list over file": {LoadOptions{File: file, Flags: map[string]string{"evidence.trusted_signers": " [ ] "}}, nil},
			"an empty file list":           {LoadOptions{File: write(t, "  trusted_signers: []\n")}, nil},
			"no file list":                 {LoadOptions{File: write(t, "  trusted_signers:\n")}, nil},
		} {
			cfg, err := Load(tc.opts)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !reflect.DeepEqual(cfg.Evidence.TrustedSigners, tc.want) {
				t.Errorf("%s: rules %+v, want %+v", name, cfg.Evidence.TrustedSigners, tc.want)
			}
		}
	})

	// Each fault, as the file and as the JSON of the environment and the
	// flag give it. The rule in fault is the second of two.
	good := `{"name":"good","issuer":"` + issuer + `","subject":"s"}`
	const goodYAML = "    - name: good\n      issuer: " + issuer + "\n      subject: s\n"
	for _, tc := range []struct {
		name, yaml, json string
		is               error
		want             string
	}{
		{
			"an unknown member",
			"    - name: ci\n      issuer: i\n      subject: s\n      subjects: s\n", `{"name":"ci","issuer":"i","subject":"s","subjects":"s"}`,
			ErrUnknownKey, `evidence.trusted_signers: rule "ci" has the unknown member "subjects"`,
		},
		{
			"an unknown member of a rule without a name",
			"    - issuer: i\n      workflow: w\n", `{"issuer":"i","workflow":"w"}`,
			ErrUnknownKey, `evidence.trusted_signers: rule 2 has the unknown member "workflow"`,
		},
		{
			"a repeated member",
			"    - name: ci\n      issuer: i\n      subject: s\n      subject: t\n", `{"name":"ci","issuer":"i","subject":"s","subject":"t"}`,
			ErrInvalidValue, `evidence.trusted_signers: rule "ci" repeats the member "subject"`,
		},
		{
			"a member that is not text",
			"    - name: ci\n      issuer: i\n      subject: 7\n", `{"name":"ci","issuer":"i","subject":7}`,
			ErrInvalidValue, `evidence.trusted_signers: rule "ci" has a subject that is not text`,
		},
		{
			"a name that is not text",
			"    - name: [ci]\n      issuer: i\n      subject: s\n", `{"name":["ci"],"issuer":"i","subject":"s"}`,
			ErrInvalidValue, `evidence.trusted_signers: rule 2 has a name that is not text`,
		},
		{
			"a rule that is no mapping", "    - ci\n", `"ci"`,
			ErrInvalidValue, "evidence.trusted_signers: rule 2 is not ",
		},
		{
			"no name", "    - issuer: i\n      subject: s\n", `{"issuer":"i","subject":"s"}`,
			ErrInvalidValue, "evidence.trusted_signers: invalid trusted signer rule: rule 2 has no name",
		},
		{
			"an empty name", "    - name: \"\"\n      issuer: i\n      subject: s\n", `{"name":"","issuer":"i","subject":"s"}`,
			ErrInvalidValue, "rule 2 has no name",
		},
		{
			"a repeated name", "    - name: good\n      issuer: i\n      subject: s\n", `{"name":"good","issuer":"i","subject":"s"}`,
			ErrInvalidValue, `rule "good" repeats the name of an earlier rule`,
		},
		{
			"no issuer", "    - name: ci\n      subject: s\n", `{"name":"ci","subject":"s"}`,
			ErrInvalidValue, `rule "ci" has no issuer`,
		},
		{
			"both subject forms",
			"    - name: ci\n      issuer: i\n      subject: s\n      subject_regexp: s\n", `{"name":"ci","issuer":"i","subject":"s","subject_regexp":"s"}`,
			ErrInvalidValue, `rule "ci" sets both subject and subject_regexp`,
		},
		{
			"neither subject form", "    - name: ci\n      issuer: i\n", `{"name":"ci","issuer":"i"}`,
			ErrInvalidValue, `rule "ci" sets neither subject nor subject_regexp`,
		},
		{
			"a bad expression", "    - name: ci\n      issuer: i\n      subject_regexp: a(b\n", `{"name":"ci","issuer":"i","subject_regexp":"a(b"}`,
			ErrInvalidValue, `rule "ci" has a subject_regexp that is no RE2 expression`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jsonList := "[" + good + "," + tc.json + "]"
			for source, opts := range map[string]LoadOptions{
				"file":        {File: write(t, roots+"  trusted_signers:\n"+goodYAML+tc.yaml)},
				"environment": {Env: envOf(map[string]string{rootsEnv: "/trust/roots.jsonl", signersEnv: jsonList})},
				"flag": {Flags: map[string]string{
					"evidence.trusted_root_file": "/trust/roots.jsonl", "evidence.trusted_signers": jsonList,
				}},
			} {
				_, err := Load(opts)
				if !errors.Is(err, tc.is) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: error %v, want %v holding %q", source, err, tc.is, tc.want)
				}
			}
		})
	}

	t.Run("rules without a trust root file", func(t *testing.T) {
		for source, opts := range map[string]LoadOptions{
			"file":        {File: write(t, fileRules)},
			"environment": {Env: envOf(map[string]string{signersEnv: jsonRules})},
			"flag":        {Flags: map[string]string{"evidence.trusted_signers": jsonRules}},
			// The flag turned off the roots the file's rules stand on.
			"an emptied root file": {File: write(t, roots+fileRules), Flags: map[string]string{"evidence.trusted_root_file": ""}},
		} {
			_, err := Load(opts)
			if !errors.Is(err, ErrMissingValue) || !strings.Contains(err.Error(), "evidence.trusted_signers needs evidence.trusted_root_file") {
				t.Errorf("%s: error %v, want ErrMissingValue naming both keys", source, err)
			}
		}
	})
	t.Run("a value that is no list", func(t *testing.T) {
		for name, value := range map[string]string{
			"nothing": "", "text": "release-workflow", "an object": good, "null": "null", "true": "true",
			"an unclosed array": "[" + good, "two arrays": "[] []", "text after the array": "[] x",
		} {
			_, err := Load(LoadOptions{Flags: map[string]string{"evidence.trusted_signers": value}})
			if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "evidence.trusted_signers is not a JSON array of rules") {
				t.Errorf("%s: error %v, want ErrInvalidValue naming the key", name, err)
			}
		}
		for name, value := range map[string]string{"a mapping": " {name: ci}", "text": " ci"} {
			_, err := Load(LoadOptions{File: write(t, "  trusted_signers:"+value+"\n")})
			if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "evidence.trusted_signers is not a list of rules") {
				t.Errorf("file, %s: error %v, want ErrInvalidValue naming the key", name, err)
			}
		}
	})
	// A Config built without Load keeps the check.
	if _, err := (Evidence{TrustedSigners: TrustedSigners{{Name: "ci"}}}).SignerRules(); !errors.Is(err, ErrInvalidValue) ||
		!errors.Is(err, verify.ErrSignerRule) || !strings.Contains(err.Error(), `evidence.trusted_signers: `) {
		t.Errorf("SignerRules of a rule without an issuer: %v", err)
	}
}
