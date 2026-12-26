package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitSCIMSignInProviderValidation(t *testing.T) {
	if got := Default().SCIM.SignInProvider; got != "" {
		t.Fatalf("default scim.sign_in_provider = %q, want empty", got)
	}
	t.Run("accepted", func(t *testing.T) {
		// crowd:default and httpsso:default are the single-setting providers'
		// references; their own packages pin the spelling (TestUnitCrowdRefSpelling,
		// TestUnitHTTPSSORefSpelling), which this package may not import.
		for _, v := range []string{
			"", "ldap", "saml:corp", "oauth:github", "oauth:with:colon", "crowd:default", "httpsso:default",
		} {
			cfg, err := Load(LoadOptions{Flags: map[string]string{"scim.sign_in_provider": v}})
			if err != nil {
				t.Fatalf("%q: %v", v, err)
			}
			if got := cfg.Access().SCIMSignInProvider; got != v {
				t.Fatalf("Access().SCIMSignInProvider = %q, want %q", got, v)
			}
		}
	})
	t.Run("refused", func(t *testing.T) {
		for _, v := range []string{
			"saml", "saml:", ":corp", "LDAP", "ldap:corp", "internal", "okta:corp", "SAML:corp", " saml:corp", "true",
		} {
			_, err := Load(LoadOptions{Flags: map[string]string{"scim.sign_in_provider": v}})
			if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "scim.sign_in_provider") {
				t.Fatalf("%q: err = %v, want ErrInvalidValue naming the key", v, err)
			}
		}
	})
	t.Run("unknown_key", func(t *testing.T) {
		if _, err := Load(LoadOptions{Flags: map[string]string{"scim.enabled": "true"}}); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("err = %v, want ErrUnknownKey", err)
		}
	})
	t.Run("precedence", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("scim:\n  sign_in_provider: saml:file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"ARTIFACTWEAVE_SCIM_SIGN_IN_PROVIDER": "oauth:env"}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		for _, tc := range []struct {
			opts LoadOptions
			want string
		}{
			{LoadOptions{File: path}, "saml:file"},
			{LoadOptions{File: path, Env: lookup}, "oauth:env"},
			{LoadOptions{File: path, Env: lookup, Flags: map[string]string{"scim.sign_in_provider": "ldap"}}, "ldap"},
		} {
			cfg, err := Load(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.SCIM.SignInProvider != tc.want {
				t.Fatalf("scim.sign_in_provider = %q, want %q", cfg.SCIM.SignInProvider, tc.want)
			}
		}
		// An invalid value in the environment is refused although the file's is valid.
		env["ARTIFACTWEAVE_SCIM_SIGN_IN_PROVIDER"] = "github"
		if _, err := Load(LoadOptions{File: path, Env: lookup}); !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("err = %v, want ErrInvalidValue", err)
		}
	})
}
