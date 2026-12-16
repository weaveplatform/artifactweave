package baseurl

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUnitResolvePrecedence(t *testing.T) {
	cases := []struct {
		name       string
		headers    map[string]string
		configured string
		tls        bool
		expected   string
	}{
		{
			"override wins over everything",
			map[string]string{
				OverrideHeader:     "https://art.example.com/artifactory/",
				"X-Forwarded-Host": "proxy",
			},
			"http://cfg",
			false,
			"https://art.example.com/artifactory",
		},
		{
			"override trims whitespace",
			map[string]string{OverrideHeader: "  https://x.example  "},
			"",
			false,
			"https://x.example",
		},
		{
			"a configured base url wins over every forwarded header",
			map[string]string{
				"X-Forwarded-Host":  "evil.example",
				"X-Forwarded-Proto": "http",
				"X-Forwarded-Port":  "9999",
			},
			"https://art.example.com/",
			true,
			"https://art.example.com",
		},
		{
			"the override wins over a configured base url",
			map[string]string{
				OverrideHeader:     "https://edge.example.com",
				"X-Forwarded-Host": "evil.example",
			},
			"https://art.example.com",
			false,
			"https://edge.example.com",
		},
		{
			"forwarded host and proto, with no configured base url",
			map[string]string{
				"X-Forwarded-Host":  "proxy.example.com",
				"X-Forwarded-Proto": "https",
			},
			"",
			false,
			"https://proxy.example.com",
		},
		{
			"a forwarded host without a proto is ignored",
			map[string]string{"X-Forwarded-Host": "proxy.example.com", "X-Forwarded-Port": "8443"},
			"",
			false,
			"http://origin.test:8081",
		},
		{
			"forwarded port appended",
			map[string]string{
				"X-Forwarded-Host":  "proxy",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Port":  "8443",
			},
			"",
			false,
			"https://proxy:8443",
		},
		{
			"forwarded default port dropped",
			map[string]string{
				"X-Forwarded-Host":  "proxy",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Port":  "443",
			},
			"",
			false,
			"https://proxy",
		},
		{
			"forwarded host already has port",
			map[string]string{
				"X-Forwarded-Host":  "proxy:9000",
				"X-Forwarded-Proto": "http",
				"X-Forwarded-Port":  "8443",
			},
			"",
			false,
			"http://proxy:9000",
		},
		{
			"a proxy chain's hosts take the first, client-facing one",
			map[string]string{
				"X-Forwarded-Host":  "a.example, b.internal",
				"X-Forwarded-Proto": "https, http",
				"X-Forwarded-Port":  "443, 8080",
			},
			"",
			false,
			"https://a.example",
		},
		{
			"whitespace around a list's entries is trimmed",
			map[string]string{
				"X-Forwarded-Host":  "  a.example ,b.internal",
				"X-Forwarded-Proto": " https ,http",
				"X-Forwarded-Port":  " 8443 , 80",
			},
			"",
			false,
			"https://a.example:8443",
		},
		{
			"an empty first host with a configured base url: the configured one",
			map[string]string{"X-Forwarded-Host": " , b.internal"},
			"https://cfg.example.com",
			false,
			"https://cfg.example.com",
		},
		{
			"an empty first host and no configuration: the request",
			map[string]string{"X-Forwarded-Host": ",b.internal", "X-Forwarded-Proto": "https"},
			"",
			false,
			"http://origin.test:8081",
		},
		{
			"an ipv6 host with its port, in a list",
			map[string]string{
				"X-Forwarded-Host":  "[::1]:8443, b.internal",
				"X-Forwarded-Proto": "http",
				"X-Forwarded-Port":  "9000",
			},
			"",
			false,
			"http://[::1]:8443",
		},
		{
			"an ipv6 host without a port takes the forwarded port",
			map[string]string{
				"X-Forwarded-Host":  "[2001:db8::1], b.internal",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Port":  "8443, 80",
			},
			"",
			false,
			"https://[2001:db8::1]:8443",
		},
		{
			"a forwarded host with an unknown proto is ignored",
			map[string]string{"X-Forwarded-Host": "proxy", "X-Forwarded-Proto": "gopher"},
			"",
			true,
			"https://origin.test:8081",
		},
		{
			"an empty first proto names none, whatever a later proxy says",
			map[string]string{"X-Forwarded-Host": "proxy", "X-Forwarded-Proto": ", https"},
			"",
			false,
			"http://origin.test:8081",
		},
		{
			"a refused override falls to the configured base url",
			map[string]string{
				OverrideHeader:      "https://evil.example#",
				"X-Forwarded-Host":  "proxy",
				"X-Forwarded-Proto": "https",
			},
			"https://cfg.example.com",
			false,
			"https://cfg.example.com",
		},
		{
			"a refused override falls to the forwarded headers",
			map[string]string{
				OverrideHeader:      "evil.example",
				"X-Forwarded-Host":  "proxy",
				"X-Forwarded-Proto": "https",
			},
			"",
			false,
			"https://proxy",
		},
		{
			"a forwarded proto in capitals",
			map[string]string{"X-Forwarded-Host": "proxy", "X-Forwarded-Proto": "HTTPS"},
			"",
			false,
			"https://proxy",
		},
		{
			"a forwarded port that is not a number is ignored",
			map[string]string{
				"X-Forwarded-Host":  "proxy",
				"X-Forwarded-Proto": "http",
				"X-Forwarded-Port":  "eighty",
			},
			"",
			false,
			"http://proxy",
		},
		{"configured base url", nil, "https://cfg.example.com/", false, "https://cfg.example.com"},
		{"request host http", nil, "", false, "http://origin.test:8081"},
		{"request host https", nil, "", true, "https://origin.test:8081"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(
				http.MethodGet,
				"http://origin.test:8081/artifactory/api/x",
				nil,
			)
			r.Host = "origin.test:8081"
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := Resolve(r, tc.configured); got != tc.expected {
				t.Fatalf("got %q, want %q", got, tc.expected)
			}
		})
	}
}

// TestUnitResolveRefusesUntrustedURLs sends each URL as the override and, when
// it has the form scheme://rest, as a forwarded proto and host. A refused one
// must leave the request's own base, never reach a link.
func TestUnitResolveRefusesUntrustedURLs(t *testing.T) {
	const own = "http://origin.test:8081"
	for value, want := range map[string]string{
		"https://art.example.com":            "https://art.example.com",
		"HTTPS://art.example.com":            "HTTPS://art.example.com",
		"http://art.example.com:8443/root/":  "http://art.example.com:8443/root",
		"https://art_1.example.com":          "https://art_1.example.com",
		"https://[2001:db8::1]:8443":         "https://[2001:db8::1]:8443",
		"ftp://art.example.com":              own,
		"javascript:alert(1)":                own,
		"art.example.com":                    own,
		"//art.example.com":                  own,
		"https://":                           own,
		"https://:8443":                      own,
		"https:///path":                      own,
		"https:art.example.com":              own,
		"https://user@evil.example":          own,
		"https://user:secret@evil.example":   own,
		"https://art.example.com@evil.test":  own,
		"https://evil.example?x=1":           own,
		"https://evil.example/?":             own,
		"https://evil.example#":              own,
		"https://evil.example/#frag":         own,
		"https://evil.example/a b":           own,
		"https://evil.example/\"onload=":     own,
		"https://evil.example/<x>":           own,
		"https://evil.example\\@art.example": own,
		"https://evil.example/%zz":           own,
		"https://evil.example:port":          own,
	} {
		t.Run(value, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, own+"/artifactory/api/x", nil)
			r.Header.Set(OverrideHeader, value)
			if got := Resolve(r, ""); got != want {
				t.Errorf("override: got %q, want %q", got, want)
			}
			scheme, host, ok := strings.Cut(value, "://")
			if !ok || want != own {
				return
			}
			r = httptest.NewRequest(http.MethodGet, own+"/artifactory/api/x", nil)
			r.Header.Set("X-Forwarded-Proto", scheme)
			r.Header.Set("X-Forwarded-Host", host)
			if got := Resolve(r, ""); got != own {
				t.Errorf("forwarded: got %q, want %q", got, own)
			}
		})
	}
}

func TestAccMiddlewareAndFrom(t *testing.T) {
	var seen string
	h := Middleware(
		"https://cfg.example.com",
	)(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = From(r.Context())
		}),
	)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if seen != "https://cfg.example.com" {
		t.Fatalf("From returned %q", seen)
	}
	if From(context.Background()) != "" {
		t.Fatal("From on a bare context should be empty")
	}
}

// TestAccDynamicAndConfigured: Dynamic reads the configured base URL per
// request and keeps it beside the resolved one, which the override header
// may have replaced.
func TestAccDynamicAndConfigured(t *testing.T) {
	configured := "https://first.example.com"
	var seen, kept string
	var ok bool
	h := Dynamic(func(context.Context) string { return configured })(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = From(r.Context())
			kept, ok = Configured(r.Context())
		}),
	)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if seen != configured || kept != configured || !ok {
		t.Fatalf("first: %q %q %v", seen, kept, ok)
	}
	configured = "https://second.example.com"
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(OverrideHeader, "https://override.example.com")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "https://override.example.com" || kept != configured {
		t.Fatalf("second: %q %q", seen, kept)
	}
	if _, ok := Configured(context.Background()); ok {
		t.Fatal("Configured on a bare context")
	}
}

func TestAccForwardedHost(t *testing.T) {
	for header, want := range map[string]string{
		"":                       "",
		"a.example":              "a.example",
		"a.example, b.internal":  "a.example",
		" a.example ,b.internal": "a.example",
		", b.internal":           "",
		"[::1]:8443, b.internal": "[::1]:8443",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if header != "" {
			r.Header.Set("X-Forwarded-Host", header)
		}
		if got := ForwardedHost(r); got != want {
			t.Errorf("ForwardedHost(%q) = %q, want %q", header, got, want)
		}
	}
}
