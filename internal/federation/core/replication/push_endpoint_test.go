package replication

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestUnitPushEndpointPreservesRepositoryAndEscapesFileNames(t *testing.T) {
	for _, raw := range []string{"https://target.invalid/repo", "https://target.invalid/custom/artifactory/repo/"} {
		endpoint, err := NewPushEndpoint(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"nested/file.pkg", "@scope/pkg/a;b?c#d%2F space+é.pkg", "api/storage/other/file", "%2e%2e/%2fhost"} {
			for name, route := range map[string]func(string) (*url.URL, error){
				"item": endpoint.ItemURL, "storage": endpoint.StorageURL, "metadata": endpoint.MetadataURL,
			} {
				u, err := route(path)
				if err != nil {
					t.Fatal(raw, name, path, err)
				}
				prefix := endpoint.prefix + "/repo/"
				if name == "storage" {
					prefix = endpoint.prefix + "/api/storage/repo/"
				}
				if name == "metadata" {
					prefix = endpoint.prefix + "/api/metadata/repo/"
				}
				reparsed, err := url.Parse(u.String())
				if err != nil || reparsed.Scheme != "https" || reparsed.Host != "target.invalid" || reparsed.Path != prefix+path || reparsed.RawQuery != "" ||
					reparsed.Fragment != "" ||
					reparsed.User != nil {
					t.Fatal("file name escaped its configured namespace", name, path, u, err)
				}
				if strings.Contains(reparsed.EscapedPath(), ";") {
					t.Fatal("file name became a matrix parameter", path, reparsed)
				}
			}
		}
	}
}

func TestUnitPushEndpointRejectsUntrustedReferences(t *testing.T) {
	for _, raw := range []string{
		"https://target.invalid", "https://target.invalid/", "https://target.invalid/repo?",
		"https://user:secret@target.invalid/repo", "https://target.invalid/repo?token=secret",
		"https://target.invalid/repo#other", "https://target.invalid/a/../repo", "https://target.invalid//repo",
		"https://target.invalid/a%2F..%2Frepo", "https://target.invalid/repo%00", "https://target.invalid/%ff",
	} {
		if _, err := NewPushEndpoint(raw); !errors.Is(err, kernel.ErrInvalid) {
			t.Fatal("invalid target admitted", raw, err)
		} else if strings.Contains(err.Error(), "secret") {
			t.Fatal("target refusal exposed credentials", err)
		}
	}
	endpoint, err := NewPushEndpoint("https://target.invalid/artifactory/repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".", "..", "a/../b", "//other.invalid/file", "/outside", "trailing/", "a//b", "a\\b", "a\x00b", string([]byte{0xff})} {
		for _, route := range []func(string) (*url.URL, error){endpoint.ItemURL, endpoint.StorageURL, endpoint.MetadataURL} {
			if _, err := route(path); !errors.Is(err, kernel.ErrInvalid) {
				t.Fatal("noncanonical item reference admitted", path, err)
			}
		}
	}
	if _, err := (PushEndpoint{}).ItemURL("file"); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatal("unconfigured endpoint admitted", err)
	}
}

func TestUnitPushEndpointSearchAndReadOnlyRootRoutes(t *testing.T) {
	endpoint, err := NewPushEndpoint("https://target.invalid/custom/artifactory/repo")
	if err != nil {
		t.Fatal(err)
	}
	aql, err := endpoint.AQLURL()
	if err != nil || aql.String() != "https://target.invalid/custom/artifactory/api/search/aql" || endpoint.Repository() != "repo" {
		t.Fatal(aql, err)
	}
	root, err := endpoint.StorageRootURL("")
	if err != nil || root.String() != "https://target.invalid/custom/artifactory/api/storage/repo" {
		t.Fatal(root, err)
	}
	child, err := endpoint.StorageRootURL("a;b")
	if err != nil || child.String() != "https://target.invalid/custom/artifactory/api/storage/repo/a%3Bb" {
		t.Fatal(child, err)
	}
	if _, err := (PushEndpoint{}).AQLURL(); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatal("unconfigured search endpoint admitted", err)
	}
	if _, err := (PushEndpoint{}).StorageRootURL(""); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatal("unconfigured storage root admitted", err)
	}
}

// TestUnitPushEndpointInstanceURL: a worker's targetInfo.instanceUrl is the
// configured URL without its repository segment (HOOK-12), and never holds
// user information, even when a URL bypassed validation.
func TestUnitPushEndpointInstanceURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://target.invalid/repo":                     "https://target.invalid",
		"https://target.invalid:8443/artifactory/libs/":   "https://target.invalid:8443/artifactory",
		"http://target.invalid/custom/artifactory/a%20b":  "http://target.invalid/custom/artifactory",
		"https://target.invalid/sp%20ace/artifactory/rep": "https://target.invalid/sp%20ace/artifactory",
	} {
		endpoint, err := NewPushEndpoint(raw)
		if err != nil {
			t.Fatal(raw, err)
		}
		if got := endpoint.InstanceURL(); got != want {
			t.Errorf("%s: instance %q, want %q", raw, got, want)
		}
	}
	endpoint := PushEndpoint{
		base:       url.URL{Scheme: "https", Host: "target.invalid", User: url.UserPassword("u", "secret"), RawQuery: "k=v", Fragment: "f"},
		prefix:     "/artifactory",
		repository: "repo",
	}
	if got := endpoint.InstanceURL(); got != "https://target.invalid/artifactory" || strings.Contains(got, "secret") {
		t.Fatalf("instance URL kept a credential, query or fragment: %q", got)
	}
}
