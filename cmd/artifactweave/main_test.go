package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/app/config"
)

func TestUnitConfigValidateRedactsBlobEndpoints(t *testing.T) {
	const (
		directAddress = "https://direct.example.test:9443/storage"
		direct        = "https://synthetic-user:synthetic-password@direct.example.test:9443/storage?sig=synthetic-signature"
		memberAddress = "https://member.example.test/storage"
		member        = "https://synthetic-member@member.example.test/storage?x=synthetic-first&x=synthetic-second&synthetic-key"
		plain         = "https://plain.example.test:8443/storage/"
	)
	for _, family := range []string{"s3", "gcs", "azure"} {
		t.Run(family, func(t *testing.T) {
			backend := func(endpoint string) config.BlobBackend {
				return config.BlobBackend{
					Backend: family,
					S3:      config.BlobS3{Bucket: "test-bucket", Endpoint: endpoint},
					GCS:     config.BlobGCS{Bucket: "test-bucket", Endpoint: endpoint},
					Azure:   config.BlobAzure{Container: "test-container", Endpoint: endpoint, AccountKey: "synthetic-account-key"},
				}
			}
			directBlob := config.Blob{BlobBackend: backend(direct)}
			mirrorBlob := config.Blob{
				BlobBackend: config.BlobBackend{Backend: "mirror"},
				Stores: map[string]config.BlobStore{
					"member": {BlobBackend: backend(member)},
					"plain":  {BlobBackend: backend(plain)},
				},
				Mirror: config.BlobMirror{Members: []string{"member", "plain"}},
			}
			for name, blobs := range map[string]map[string]config.Blob{
				"direct hot":  {"blob": directBlob, "cold_blob": mirrorBlob},
				"direct cold": {"blob": mirrorBlob, "cold_blob": directBlob},
			} {
				t.Run(name, func(t *testing.T) {
					fixture, err := yaml.Marshal(blobs)
					if err != nil {
						t.Fatal(err)
					}
					file := filepath.Join(t.TempDir(), "config.yaml")
					if err := os.WriteFile(file, fixture, 0o600); err != nil {
						t.Fatal(err)
					}
					var loaded config.Config
					cmd := configCmd(func(_ *cobra.Command, file string) (config.Config, error) {
						cfg, err := config.Load(config.LoadOptions{File: file})
						loaded = cfg
						return cfg, err
					})
					var out bytes.Buffer
					cmd.SetOut(&out)
					cmd.SetArgs([]string{"validate", file})
					if err := cmd.Execute(); err != nil {
						t.Fatal(err)
					}
					if strings.Contains(out.String(), "synthetic-") {
						t.Fatal("config validate output contains a synthetic secret")
					}
					for _, address := range []string{directAddress, memberAddress, plain} {
						if !strings.Contains(out.String(), "endpoint: "+address+"\n") {
							t.Errorf("config validate output missing endpoint %q", address)
						}
					}
					for name, got := range map[string]config.Blob{"blob": loaded.Blob, "cold_blob": loaded.ColdBlob} {
						want := blobs[name]
						if got.BlobBackend != want.BlobBackend || got.Stores["member"].BlobBackend != want.Stores["member"].BlobBackend ||
							got.Stores["plain"].BlobBackend != want.Stores["plain"].BlobBackend {
							t.Errorf("loaded %s backends changed", name)
						}
					}
				})
			}
		})
	}
}

func TestUnitOutboundTLSFlags(t *testing.T) {
	t.Setenv("ARTIFACTWEAVE_OUTBOUND_TLS_CRL_FILES", "env.crl")
	t.Setenv("ARTIFACTWEAVE_OUTBOUND_TLS_CRL_ISSUER_FILES", "env.pem")
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"config", "validate", "--outbound_tls.crl_files", "first.crl, second.crl", "--outbound_tls.crl_issuer_files", "issuer.pem"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var result config.Config
	if err := yaml.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.OutboundTLS.CRLFiles, []string{"first.crl", "second.crl"}) || !slices.Equal(result.OutboundTLS.CRLIssuerFiles, []string{"issuer.pem"}) {
		t.Fatalf("effective TLS file settings: %+v", result.OutboundTLS)
	}
}

func TestUnitFlagHTTPSSOTrustedProxies(t *testing.T) {
	t.Setenv("ARTIFACTWEAVE_HTTP_SSO_TRUSTED_PROXIES", "192.0.2.0/24")
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"config", "validate", "--http_sso.trusted_proxies", "10.0.0.1, ::ffff:10.0.0.2"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var result config.Config
	if err := yaml.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.HTTPSSO.TrustedProxies, []string{"10.0.0.1", "::ffff:10.0.0.2"}) {
		t.Fatalf("the flag must override the environment: %+v", result.HTTPSSO)
	}
}

// TestUnitInstanceCloneFlags: `instance clone` reaches the clone with its
// flags, refusing a missing --from and an empty database before anything
// is written.
func TestUnitInstanceCloneFlags(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir, cfg.MasterKey = t.TempDir(), "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"clone"}, "--from is required"},
		{[]string{"clone", "--from", "jfrt@00000000-0000-4000-8000-000000000001", "--dry-run"}, "holds no instance identity"},
		{[]string{"clone", "--from", "jfrt@00000000-0000-4000-8000-000000000001", "--base-url", "https://clone.example"}, "holds no instance identity"},
		{[]string{"clone", "--from", "x", "--bogus"}, "unknown flag: --bogus"},
	} {
		root := &cobra.Command{Use: "artifactweave", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("base-url", "", "")
		cmd := instanceCmd(func(*cobra.Command, string) (config.Config, error) { return cfg, nil })
		root.AddCommand(cmd)
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(append([]string{"instance"}, tc.args...))
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.args, err, tc.want)
		}
	}
}

// TestUnitFlagEvidenceTrustedRootFile checks that the flag overrides the
// environment. config validate does not open the file, so no path here
// needs to exist.
func TestUnitFlagEvidenceTrustedRootFile(t *testing.T) {
	t.Setenv("ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE", "env-roots.jsonl")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "validate"}, "env-roots.jsonl"},
		{[]string{"config", "validate", "--evidence.trusted_root_file", "flag-roots.jsonl"}, "flag-roots.jsonl"},
	} {
		cmd := newRoot()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(tc.args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var result config.Config
		if err := yaml.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Evidence.TrustedRootFile != tc.want {
			t.Fatalf("%v: evidence.trusted_root_file = %q, want %q", tc.args, result.Evidence.TrustedRootFile, tc.want)
		}
	}
}

// TestUnitFlagEvidenceTrustedSigners checks that the flag takes the rules as
// a JSON array, replaces the whole list of the environment, and that a rule
// the server could not apply fails the command with the rule's name.
func TestUnitFlagEvidenceTrustedSigners(t *testing.T) {
	t.Setenv("ARTIFACTWEAVE_EVIDENCE_TRUSTED_ROOT_FILE", "roots.jsonl")
	t.Setenv("ARTIFACTWEAVE_EVIDENCE_TRUSTED_SIGNERS",
		`[{"name":"env-a","issuer":"https://oidc.ci.example","subject":"a"},{"name":"env-b","issuer":"https://oidc.ci.example","subject":"b"}]`)
	const flagRules = `[{"name":"flag","issuer":"https://oidc.ci.example","subject_regexp":"builder@.+"}]`
	for _, tc := range []struct {
		args []string
		want config.TrustedSigners
	}{
		{[]string{"config", "validate"}, config.TrustedSigners{
			{Name: "env-a", Issuer: "https://oidc.ci.example", Subject: "a"},
			{Name: "env-b", Issuer: "https://oidc.ci.example", Subject: "b"},
		}},
		{[]string{"config", "validate", "--evidence.trusted_signers", flagRules}, config.TrustedSigners{
			{Name: "flag", Issuer: "https://oidc.ci.example", SubjectRegexp: "builder@.+"},
		}},
		{[]string{"config", "validate", "--evidence.trusted_signers", "[]"}, nil},
	} {
		cmd := newRoot()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(tc.args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var result config.Config
		if err := yaml.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(result.Evidence.TrustedSigners, tc.want) {
			t.Fatalf("%v: evidence.trusted_signers = %+v, want %+v", tc.args, result.Evidence.TrustedSigners, tc.want)
		}
	}
	cmd := newRoot()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"config", "validate", "--evidence.trusted_signers", `[{"name":"ci","issuer":"https://oidc.ci.example"}]`})
	if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), `rule "ci" sets neither subject nor subject_regexp`) {
		t.Fatalf("a rule without a subject: %v, want the command to fail naming the rule", err)
	}
}
