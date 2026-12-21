package config

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func prefixes(t *testing.T, in ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(in))
	for _, s := range in {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestUnitConfigHTTPSSOTrustedProxies(t *testing.T) {
	file := writeFile(t, "http_sso:\n  trusted_proxies: [192.0.2.0/24]\n")

	t.Run("precedence", func(t *testing.T) {
		cfg, err := Load(LoadOptions{File: file, Env: OSEnv})
		if err != nil || !slices.Equal(cfg.HTTPSSO.TrustedProxies, []string{"192.0.2.0/24"}) {
			t.Fatal(cfg.HTTPSSO, err)
		}
		t.Setenv("ARTIFACTWEAVE_HTTP_SSO_TRUSTED_PROXIES", "198.51.100.0/24, 203.0.113.7")
		cfg, err = Load(LoadOptions{File: file, Env: OSEnv})
		if err != nil || !slices.Equal(cfg.HTTPSSO.TrustedProxies, []string{"198.51.100.0/24", "203.0.113.7"}) {
			t.Fatal("environment must beat the file:", cfg.HTTPSSO, err)
		}
		cfg, err = Load(LoadOptions{File: file, Env: OSEnv, Flags: map[string]string{"http_sso.trusted_proxies": " 10.0.0.1 , ,"}})
		if err != nil || !slices.Equal(cfg.HTTPSSO.TrustedProxies, []string{"10.0.0.1"}) {
			t.Fatal("flag must beat the environment:", cfg.HTTPSSO, err)
		}
		if got := cfg.HTTPSSO.ParsedTrustedProxies(); !slices.Equal(got, prefixes(t, "10.0.0.1/32")) {
			t.Fatal(got)
		}
	})

	t.Run("empty trusts nothing", func(t *testing.T) {
		cfg, err := Load(LoadOptions{})
		if err != nil || len(cfg.HTTPSSO.TrustedProxies) != 0 || len(cfg.HTTPSSO.ParsedTrustedProxies()) != 0 {
			t.Fatal(cfg.HTTPSSO, err)
		}
	})

	for _, tc := range []struct{ in, want string }{
		{"10.0.0.1", "10.0.0.1/32"},
		{"::ffff:10.0.0.0/104", "10.0.0.0/8"},
		{"::ffff:10.0.0.1", "10.0.0.1/32"},
		{"::ffff:10.0.0.1/128", "10.0.0.1/32"},
		{"10.1.2.3/8", "10.0.0.0/8"},
		{"2001:db8::1/32", "2001:db8::/32"},
		{"2001:db8::1", "2001:db8::1/128"},
		{"::1", "::1/128"},
	} {
		t.Run("normalises "+tc.in, func(t *testing.T) {
			cfg, err := Load(LoadOptions{Flags: map[string]string{"http_sso.trusted_proxies": tc.in}})
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.HTTPSSO.ParsedTrustedProxies(); !slices.Equal(got, prefixes(t, tc.want)) {
				t.Fatalf("%s normalised to %v, want %s", tc.in, got, tc.want)
			}
			if !slices.Equal(cfg.HTTPSSO.TrustedProxies, []string{tc.in}) {
				t.Fatalf("the stored text was rewritten: %v", cfg.HTTPSSO.TrustedProxies)
			}
		})
	}

	for _, in := range []string{
		"0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "::ffff:0:0/80", "fe80::1%eth0/128", "fe80::1%eth0",
		"10.0.0.0/8,10.1.2.3/8", "10.0.0.1,::ffff:10.0.0.1", "not-a-cidr", "10.0.0.0/33", "10.0.0.0/8/9",
	} {
		t.Run("refuses "+in, func(t *testing.T) {
			_, err := Load(LoadOptions{Flags: map[string]string{"http_sso.trusted_proxies": in}})
			if !errors.Is(err, ErrInvalidValue) {
				t.Fatalf("%q: %v, want ErrInvalidValue", in, err)
			}
		})
	}

	t.Run("refuses a file entry the flag form cannot spell", func(t *testing.T) {
		// A YAML entry keeps its spaces; only the flag and environment forms trim.
		_, err := Load(LoadOptions{File: writeFile(t, "http_sso:\n  trusted_proxies: [\" 10.0.0.1\"]\n")})
		if !errors.Is(err, ErrInvalidValue) {
			t.Fatal(err)
		}
	})

	t.Run("refuses unknown keys", func(t *testing.T) {
		if _, err := Load(LoadOptions{File: writeFile(t, "http_sso:\n  trusted_proxy: [10.0.0.1]\n")}); err == nil {
			t.Fatal("an unknown sibling key in the file was accepted")
		}
		if _, err := Load(LoadOptions{Flags: map[string]string{"http_sso.trusted_proxy": "10.0.0.1"}}); !errors.Is(err, ErrUnknownKey) {
			t.Fatal(err)
		}
	})
}
