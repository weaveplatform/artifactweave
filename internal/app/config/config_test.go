package config

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "artifactweave.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func envOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestUnitDefaults(t *testing.T) {
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(Default(), cfg); diff != "" {
		t.Fatal(diff)
	}
	if cfg.DatabaseDSN() != "file:"+filepath.Join("data", "artifactweave.db") {
		t.Fatalf("dsn %q", cfg.DatabaseDSN())
	}
	if cfg.BlobRoot() != filepath.Join("data", "blobs") {
		t.Fatalf("blob root %q", cfg.BlobRoot())
	}
}

func TestUnitPrecedenceFlagOverEnvOverFile(t *testing.T) {
	file := writeFile(t, "listen: ':1'\ndata_dir: /file\nlog:\n  level: debug\n")
	cfg, err := Load(LoadOptions{
		File: file,
		Env: envOf(map[string]string{
			"ARTIFACTWEAVE_LISTEN":   ":2",
			"ARTIFACTWEAVE_DATA_DIR": "/env",
		}),
		Flags: map[string]string{"listen": ":3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":3" || cfg.DataDir != "/env" || cfg.Log.Level != "debug" {
		t.Fatalf("precedence wrong: %+v", cfg)
	}
}

func TestUnitRemoteAllowedPrivateOriginsConfig(t *testing.T) {
	file := writeFile(
		t,
		"remote:\n  allowed_private_origins:\n    - https://archive.example.org:8443\n",
	)
	cfg, err := Load(LoadOptions{File: file})
	if err != nil ||
		!cmp.Equal(cfg.Remote.AllowedPrivateOrigins, []string{"https://archive.example.org:8443"}) {
		t.Fatalf("YAML private origins: %v, %v", cfg.Remote.AllowedPrivateOrigins, err)
	}
	cfg, err = Load(LoadOptions{File: file, Env: envOf(map[string]string{
		"ARTIFACTWEAVE_REMOTE_ALLOWED_PRIVATE_ORIGINS": "http://127.0.0.1:8123, https://archive.example.org:8443",
	})})
	if err != nil || !cmp.Equal(cfg.Remote.AllowedPrivateOrigins, []string{
		"http://127.0.0.1:8123", "https://archive.example.org:8443",
	}) {
		t.Fatalf("environment private origins: %v, %v", cfg.Remote.AllowedPrivateOrigins, err)
	}
	for _, value := range []string{"https://user@archive.example.org", "http://127.0.0.1:8123/path", "file:///tmp/archive"} {
		if _, err := Load(
			LoadOptions{Flags: map[string]string{"remote.allowed_private_origins": value}},
		); err == nil {
			t.Errorf("unsafe private origin %q accepted", value)
		}
	}
}

func TestUnitFederationFutureEventAllowance(t *testing.T) {
	const key = "federation.future_event_allowance"
	const env = "ARTIFACTWEAVE_FEDERATION_FUTURE_EVENT_ALLOWANCE"
	check := func(t *testing.T, opts LoadOptions, want time.Duration) {
		t.Helper()
		cfg, err := Load(opts)
		if err != nil || cfg.Federation.FutureEventAllowance != want {
			t.Fatalf("allowance %s, error %v, want %s", cfg.Federation.FutureEventAllowance, err, want)
		}
	}
	t.Run("default", func(t *testing.T) {
		check(t, LoadOptions{}, 5*time.Minute)
	})
	t.Run("override", func(t *testing.T) {
		opts := LoadOptions{File: writeFile(t, "federation:\n  future_event_allowance: 1ms\n")}
		check(t, opts, time.Millisecond)
		opts.Env = envOf(map[string]string{env: "30s"})
		check(t, opts, 30*time.Second)
		opts.Flags = map[string]string{key: "10m"}
		check(t, opts, 10*time.Minute)
	})
	t.Run("invalid", func(t *testing.T) {
		for _, value := range []string{"0", "-1s", "999us", "5", "2562048h"} {
			_, err := Load(LoadOptions{Env: envOf(map[string]string{env: value})})
			if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), key) {
				t.Errorf("allowance %q: %v, want invalid %s", value, err, key)
			}
		}
	})
}

func TestUnitFileCoversEveryKey(t *testing.T) {
	file := filepath.Join("testdata", "every-key.yaml")
	cfg, err := Load(LoadOptions{File: file})
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		OutboundTLS: OutboundTLS{CRLFiles: []string{"/trust/authority.crl"}, CRLIssuerFiles: []string{"/trust/authority.pem"}},
		HTTPSSO:     HTTPSSO{TrustedProxies: []string{"10.1.2.3/8", "::ffff:192.0.2.1", "2001:db8::1/32"}},
		Listen:      ":9000",
		BaseURL:     "https://repo.example.com",
		DataDir:     "/srv/aw",
		Compat:      Compat{ArtifactoryVersion: "7.160.1"},
		Database: Database{
			Driver: "postgres", DSN: "postgres://u:p@db/aw", MaxOpenConns: 12, MaxIdleConns: 6,
			ConnMaxLifetime: time.Hour, ConnMaxIdleTime: 90 * time.Second,
		},
		API: apilimit.Options{
			AuthenticationPerMinute:      1000,
			GlobalPerMinute:              900,
			PrincipalPerMinute:           100,
			ProjectPerMinute:             500,
			RepositoryPerMinute:          400,
			ExpensivePerMinute:           50,
			ExpensivePrincipalPerMinute:  10,
			MaxConcurrent:                12,
			ExpensiveConcurrent:          4,
			ExpensivePrincipalConcurrent: 1,
			MaxKeys:                      64,
			BudgetTimeout:                250 * time.Millisecond,
			ExpensiveTimeout:             time.Minute,
		},
		Blob: Blob{Backend: "s3", FS: BlobFS{Root: "/ignored"}, S3: BlobS3{
			Bucket:    "b",
			Prefix:    "p",
			Endpoint:  "http://minio:9000",
			Region:    "eu-west-1",
			PathStyle: true,
			CDN: BlobS3CDN{CloudFront: CloudFront{
				Domain: "d111.cloudfront.net", KeyPairID: "K2JCJMDEHXQW5F",
				PrivateKeyFile: "/srv/cloudfront.pem", Hash: "sha256", PathPrefix: "p",
			}},
		}, GCS: BlobGCS{
			Bucket: "g", Prefix: "gp", Endpoint: "http://gcs:4443", CredentialsFile: "/srv/sa.json",
			GoogleAccessID: "aw@p.iam.gserviceaccount.com", PartSize: 32 << 20,
			CDN: BlobGCSCDN{CloudCDN: CloudCDN{
				Domain: "cdn.example.com", KeyName: "key-1", KeyFile: "/srv/cloud-cdn.key",
				PathPrefix: "gp",
			}},
		}, Azure: BlobAzure{
			Account: "acct", Endpoint: "https://acct.blob.core.windows.net/", Container: "c",
			Prefix: "ap", Credential: "managed_identity", AccountKey: "ak", SASToken: "st",
			ConnectionString: "cs", ManagedIdentityClientID: "mi", PartSize: 16 << 20,
			CopyRangeSize: 64 << 20, Concurrency: 4,
			CDN: BlobAzureCDN{FrontDoor: FrontDoor{
				Endpoint: "artifacts-x1.z01.azurefd.net", PathPrefix: "c",
			}},
		}},
		ColdBlob:          Blob{Backend: "gcs", GCS: BlobGCS{Bucket: "archive"}},
		MasterKey:         "k",
		MasterKeyPrevious: "kp",
		Bootstrap:         Bootstrap{AdminPassword: "pw", Descriptor: "/srv/desc.yaml"},
		Docker:            Docker{SubdomainMatch: true},
		Log:               Log{Level: "warn", Format: "text"},
		Download: Download{
			Redirect: Redirect{MinSize: 4 << 20, TTL: 90 * time.Second},
			Folder:   FolderDownload{MaxConcurrentRequests: 3},
		},
		Search: Search{
			AQL:            AQL{MaxResults: 1000, NonAdminScanFactor: 3},
			UserQueryLimit: 50,
		},
		Work:  Work{Workers: 8, Lease: 5 * time.Minute, MaxAttempts: 4},
		Build: Build{BlockDuplicateEntries: false},
		NPM: NPM{
			MaxPublishSize: 256 << 20,
			NPMLogin:       NPMLogin{LoginTokenExpiry: 48 * time.Hour},
			NPMTag:         NPMTag{TagLatestByPublish: true},
		},
		NativeLogin: NativeLogin{
			Enabled: true, Origin: "https://login.example.com", SessionIdle: 45 * time.Minute, SessionLifetime: 12 * time.Hour,
		},
		SCIM: SCIM{SignInProvider: "saml:corp"},
		Evidence: Evidence{TrustedRootFile: "/trust/sigstore-roots.jsonl", TrustedSigners: TrustedSigners{
			{Name: "release-workflow", Issuer: "https://oidc.ci.example", Subject: "https://git.example/acme/app/.github/workflows/release.yml@refs/heads/main"},
			{Name: "any-workflow", Issuer: "https://oidc.ci.example", SubjectRegexp: `https://git\.example/acme/[^/]+/\.github/workflows/.+`},
		}},
		Token:        Token{AllowBasicAuth: true},
		MFA:          MFA{Enabled: true},
		Deploy:       Deploy{EnforceIdenticalChecksumDeploy: true},
		Environments: Environments{GlobalLimit: 30},
		AQLTimeout:   AQLTimeout{Query: 10 * time.Minute, Streamed: time.Hour},
		Maven:        Maven{SnapshotCleanupInterval: 2 * time.Minute},
		NuGet:        NuGet{SnapshotCleanupInterval: 3 * time.Minute},
		Go:           Go{SumDB: GoSumDB{URL: "https://sumdb.example.com"}},
		XZ:           XZ{DictionaryBudget: 512 << 20},
		Federation:   Federation{OutboxRetention: 72 * time.Hour, PeerProbeInterval: 90 * time.Second, FutureEventAllowance: 15 * time.Second},
		Virtual: Virtual{MetadataCache: VirtualMetadataCache{
			MaxEntries: 2000, MaxSize: 64 << 20,
		}},
		Distribution: Distribution{
			EdgeRole: true, SiteName: "edge-eu", CityName: "Lisbon", CountryCode: "PT",
			ImportDir: "/srv/artifactweave/import",
		},
		Metrics: Metrics{Enabled: false, CollectInterval: 13 * time.Second},
		Workers: Workers{
			Timeout: 45 * time.Second, CallTimeout: 3 * time.Second, MemoryLimit: 128 << 20,
			CPULimit: 2 * time.Second, MaxCallDepth: 3, PayloadLimit: 256 << 10, SourceLimit: 50000,
			Hosts: 2, QueueTimeout: 10 * time.Second, HostRecycleAfter: 500,
			HTTPAllowList:  []string{"api.example.com", "hooks.example.com:8443"},
			HistoryEnabled: true, HistoryMaxAge: 48 * time.Hour, HistoryMaxEntries: 20, HistoryMaxEntrySize: 64 << 10,
		},
		Webhooks: Webhooks{
			RetryCount: 3, RetryWait: 2 * time.Second, Timeout: 15 * time.Second,
			AllowPrivateTargets: true, TroubleshootingEnabled: true,
		},
		Server: Server{
			ReadHeaderTimeout: 25 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ManagementBodyLimit: 8 << 20,
			DrainTimeout: 35 * time.Second, ShutdownDelay: 15 * time.Second, BodyTimeout: 2 * time.Minute,
		},
	}
	if diff := cmp.Diff(want, cfg); diff != "" {
		t.Fatal(diff)
	}
	if cfg.DatabaseDSN() != "postgres://u:p@db/aw" || cfg.BlobRoot() != "/ignored" {
		t.Fatalf("explicit values not honoured: %q %q", cfg.DatabaseDSN(), cfg.BlobRoot())
	}
}

func TestUnitEnvCoversEveryKey(t *testing.T) {
	env := map[string]string{}
	for _, k := range keys {
		switch {
		case strings.Contains(k, "listen"):
			env[envName(k)] = ":1"
		case strings.HasPrefix(k, "api.") && strings.HasSuffix(k, "_timeout"):
			env[envName(k)] = "45s"
		case strings.HasPrefix(k, "api.") && k != "api.enabled":
			env[envName(k)] = "3"
		case strings.HasSuffix(k, "_size"), k == "xz.dictionary_budget":
			env[envName(k)] = "8MiB"
		case strings.HasSuffix(k, ".concurrency"), strings.HasSuffix(k, ".redundancy"),
			strings.HasSuffix(k, ".write_quorum"), strings.HasPrefix(k, "search.aql."),
			k == "search.user_query_limit", k == "work.workers", k == "work.max_attempts",
			k == "download.folder.max_concurrent_requests", k == "environments.global_limit",
			k == "virtual.metadata_cache.max_entries", strings.HasSuffix(k, "_conns"):
			env[envName(k)] = "3"
		case strings.HasSuffix(k, ".member_timeout"), strings.HasPrefix(k, "gc."),
			strings.HasSuffix(k, ".ttl"), k == "work.lease", strings.HasPrefix(k, "aql_timeout."),
			k == "metrics.collect_interval", k == "maven.snapshot_cleanup_interval", k == "npm.login_token_expiry",
			strings.HasPrefix(k, "native_login.session_"),
			strings.HasPrefix(k, "nuget."), strings.HasPrefix(k, "federation."), strings.HasPrefix(k, "database.conn_max_"):
			env[envName(k)] = "45s"
		case k == "evidence.trusted_signers":
			// The one key whose value is a JSON array.
			env[envName(k)] = `[{"name":"ci","issuer":"https://oidc.ci.example","subject":"builder"}]`
		case k == "metrics.enabled":
			env[envName(k)] = "false"
		case k == "webhooks.retry_count":
			env[envName(k)] = "3"
		case k == "webhooks.retry_wait", k == "webhooks.timeout":
			env[envName(k)] = "45s"
		case strings.HasPrefix(k, "workers."):
			env[envName(k)] = workerEnv[k]
		case k == "server.read_header_timeout", k == "server.idle_timeout", k == "server.drain_timeout", k == "server.shutdown_delay", k == "server.body_timeout":
			env[envName(k)] = "45s"
		case k == "server.management_body_limit":
			env[envName(k)] = "4MiB"
		case k == "server.max_header_bytes":
			env[envName(k)] = "64KiB"
		default:
			// String keys accept "true" as a plain string; the booleans parse it.
			env[envName(k)] = "true"
		}
	}
	cfg := Default()
	for _, k := range keys {
		if err := set(&cfg, k, env[envName(k)]); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}
	if !cfg.Docker.SubdomainMatch || !cfg.Blob.S3.PathStyle || cfg.Blob.S3.Bucket != "true" ||
		cfg.Blob.GCS.PartSize != 8<<20 || cfg.ColdBlob.Azure.Concurrency != 3 ||
		cfg.ColdBlob.Azure.AccountKey != "true" ||
		cfg.GC.GracePeriod != 45*time.Second || cfg.Download.Redirect.MinSize != 8<<20 ||
		cfg.Download.Redirect.TTL != 45*time.Second ||
		cfg.Download.Folder.MaxConcurrentRequests != 3 ||
		cfg.Search.AQL.MaxResults != 3 || cfg.Search.AQL.NonAdminScanFactor != 3 ||
		cfg.Search.UserQueryLimit != 3 || !cfg.Search.LimitAnonymousUsersOnly ||
		cfg.Work.Workers != 3 || cfg.Work.MaxAttempts != 3 || cfg.Work.Lease != 45*time.Second ||
		cfg.Webhooks.RetryCount != 3 || cfg.Webhooks.RetryWait != 45*time.Second || cfg.Webhooks.Timeout != 45*time.Second ||
		!cfg.Webhooks.AllowPrivateTargets || !cfg.Webhooks.TroubleshootingEnabled ||
		cfg.NPM.MaxPublishSize != 8<<20 || cfg.NPM.LoginTokenExpiry != 45*time.Second ||
		cfg.XZ.DictionaryBudget != 8<<20 ||
		cfg.SCIM.SignInProvider != "true" ||
		cfg.Evidence.TrustedRootFile != "true" ||
		!reflect.DeepEqual(cfg.Evidence.TrustedSigners, TrustedSigners{{Name: "ci", Issuer: "https://oidc.ci.example", Subject: "builder"}}) ||
		cfg.Database.MaxOpenConns != 3 || cfg.Database.MaxIdleConns != 3 ||
		cfg.Database.ConnMaxLifetime != 45*time.Second ||
		cfg.Database.ConnMaxIdleTime != 45*time.Second || cfg.Virtual.MetadataCache.MaxEntries != 3 ||
		cfg.Virtual.MetadataCache.MaxSize != 8<<20 ||
		!cfg.NPM.TagLatestByPublish || !cfg.Token.AllowBasicAuth ||
		!cfg.Deploy.EnforceIdenticalChecksumDeploy ||
		!cfg.PyPI.EnforceLayout || !cfg.PyPI.EnforceNamingNormalization ||
		!cfg.PyPI.SimpleJSON || !cfg.PyPI.CoreMetadata ||
		cfg.Go.SumDB != (GoSumDB{Enabled: true, URL: "true"}) ||
		cfg.Environments.GlobalLimit != 3 || cfg.NuGet.SnapshotCleanupInterval != 45*time.Second ||
		cfg.Federation.OutboxRetention != 45*time.Second || cfg.Federation.PeerProbeInterval != 45*time.Second ||
		cfg.Federation.FutureEventAllowance != 45*time.Second ||
		cfg.Blob.S3.CDN.CloudFront.KeyPairID != "true" ||
		cfg.ColdBlob.S3.CDN.CloudFront.PathPrefix != "true" ||
		cfg.Blob.Azure.CDN.FrontDoor.Endpoint != "true" ||
		cfg.ColdBlob.Azure.CDN.FrontDoor.PathPrefix != "true" ||
		!cfg.Distribution.EdgeRole || cfg.Distribution.SiteName != "true" ||
		cfg.Distribution.CityName != "true" || cfg.Distribution.CountryCode != "true" ||
		cfg.Blob.GCS.CDN.CloudCDN.KeyName != "true" ||
		cfg.ColdBlob.GCS.CDN.CloudCDN.KeyFile != "true" ||
		cfg.Server.ReadHeaderTimeout != 45*time.Second || cfg.Server.IdleTimeout != 45*time.Second ||
		cfg.Server.DrainTimeout != 45*time.Second || cfg.Server.ShutdownDelay != 45*time.Second ||
		cfg.Server.MaxHeaderBytes != 64<<10 || cfg.Server.ManagementBodyLimit != 4<<20 {
		t.Fatalf("env keys not applied: %+v", cfg)
	}
	if cfg.Metrics != (Metrics{Enabled: false, CollectInterval: 45 * time.Second}) {
		t.Fatalf("metrics env keys not applied: %+v", cfg.Metrics)
	}
	if got := cfg.WorkerLimits(); !reflect.DeepEqual(got, workerEnvLimits) {
		t.Fatalf("workers env keys not applied: %+v", got)
	}
}

// workerEnv is a value for each workers.* key, and workerEnvLimits the
// limits they set.
var (
	workerEnv = map[string]string{
		"workers.timeout": "45s", "workers.call_timeout": "4s", "workers.memory_limit": "8MiB",
		"workers.cpu_limit": "2s", "workers.max_call_depth": "3", "workers.payload_limit": "1KiB",
		"workers.source_limit": "900", "workers.hosts": "2", "workers.queue_timeout": "9s",
		"workers.host_recycle_after": "7", "workers.http_allow_list": " a.example , b.example:8443,",
		"workers.history_enabled": "true", "workers.history_max_age": "48h", "workers.history_max_entries": "20",
		"workers.history_max_entry_size": "8MiB",
	}
	workerEnvLimits = workersapi.Limits{
		Timeout: 45 * time.Second, CallTimeout: 4 * time.Second, MemoryLimit: 8 << 20, CPULimit: 2 * time.Second,
		MaxCallDepth: 3, PayloadLimit: 1 << 10, SourceLimit: 900, Hosts: 2, QueueTimeout: 9 * time.Second,
		HostRecycleAfter: 7, HTTPAllowList: []string{"a.example", "b.example:8443"},
		HistoryEnabled: true, HistoryMaxAge: 48 * time.Hour, HistoryMaxEntries: 20, HistoryMaxEntrySize: 8 << 20,
	}
)

func TestUnitUnknownFileKeyIsAnError(t *testing.T) {
	file := writeFile(t, "listen: ':1'\nlisten_addr: ':2'\n")
	_, err := Load(LoadOptions{File: file})
	if !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("want ErrUnknownKey, got %v", err)
	}
}

func TestUnitMissingFile(t *testing.T) {
	_, err := Load(LoadOptions{File: filepath.Join(t.TempDir(), "nope.yaml")})
	if err == nil || !strings.Contains(err.Error(), "open config") {
		t.Fatalf("want open error, got %v", err)
	}
}

func TestUnitBadValues(t *testing.T) {
	cases := []struct {
		name     string
		opts     LoadOptions
		expected error
	}{
		{"unknown flag key", LoadOptions{Flags: map[string]string{"nope": "x"}}, ErrUnknownKey},
		{
			"bad bool env",
			LoadOptions{
				Env: envOf(map[string]string{"ARTIFACTWEAVE_DOCKER_SUBDOMAIN_MATCH": "yes"}),
			},
			ErrInvalidValue,
		},
		{
			"bad bool flag",
			LoadOptions{Flags: map[string]string{"blob.s3.path_style": "maybe"}},
			ErrInvalidValue,
		},
		{"bad listen", LoadOptions{Flags: map[string]string{"listen": "8081"}}, ErrBadListen},
		{
			"bad base url",
			LoadOptions{Flags: map[string]string{"base_url": "repo.example.com"}},
			ErrBadBaseURL,
		},
		{
			"ftp base url",
			LoadOptions{Flags: map[string]string{"base_url": "ftp://x"}},
			ErrBadBaseURL,
		},
		{
			"docker subdomains without base url",
			LoadOptions{Flags: map[string]string{"docker.subdomain_match": "true"}},
			ErrMissingValue,
		},
		{
			"unknown driver",
			LoadOptions{Flags: map[string]string{"database.driver": "mysql"}},
			ErrUnknownDriver,
		},
		{
			"postgres without dsn",
			LoadOptions{Flags: map[string]string{"database.driver": "postgres"}},
			ErrMissingDSN,
		},
		{
			"unknown blob",
			LoadOptions{Flags: map[string]string{"blob.backend": "ftp"}},
			ErrUnknownBlob,
		},
		{"empty blob", LoadOptions{Flags: map[string]string{"blob.backend": ""}}, ErrUnknownBlob},
		{
			"unknown cold blob",
			LoadOptions{Flags: map[string]string{"cold_blob.backend": "tape"}},
			ErrUnknownBlob,
		},
		{
			"gcs without bucket",
			LoadOptions{Flags: map[string]string{"blob.backend": "gcs"}},
			ErrMissingBucket,
		},
		{
			"gcs part size not aligned",
			LoadOptions{Flags: map[string]string{
				"blob.backend": "gcs", "blob.gcs.bucket": "b", "blob.gcs.part_size": "1000000",
			}},
			ErrInvalidValue,
		},
		{"azure without container", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.account": "a",
		}}, ErrMissingValue},
		{"azure without account", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c",
		}}, ErrMissingValue},
		{"azure shared key without key", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.credential": "shared_key",
		}}, ErrMissingValue},
		{"azure sas without token", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.credential": "sas",
		}}, ErrMissingValue},
		{"azure connection string missing", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c",
			"blob.azure.credential": "connection_string",
		}}, ErrMissingValue},
		{"azure unknown credential", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.credential": "password",
		}}, ErrInvalidValue},
		{"azure part too large", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.part_size": "5GiB",
		}}, ErrInvalidValue},
		{"azure copy range too large", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.copy_range_size": "5GiB",
		}}, ErrInvalidValue},
		{"azure negative concurrency", LoadOptions{Flags: map[string]string{
			"blob.backend": "azure", "blob.azure.container": "c", "blob.azure.account": "a",
			"blob.azure.concurrency": "-1",
		}}, ErrInvalidValue},
		{
			"bad size",
			LoadOptions{Flags: map[string]string{"blob.gcs.part_size": "lots"}},
			ErrInvalidValue,
		},
		{
			"bad concurrency",
			LoadOptions{Flags: map[string]string{"blob.azure.concurrency": "many"}},
			ErrInvalidValue,
		},
		{
			"unknown blob key",
			LoadOptions{Flags: map[string]string{"blob.gcs.region": "x"}},
			ErrUnknownKey,
		},
		{
			"s3 without bucket",
			LoadOptions{Flags: map[string]string{"blob.backend": "s3"}},
			ErrMissingBucket,
		},
		{
			"bad log level",
			LoadOptions{Flags: map[string]string{"log.level": "trace"}},
			ErrInvalidValue,
		},
		{
			"bad log format",
			LoadOptions{Flags: map[string]string{"log.format": "xml"}},
			ErrInvalidValue,
		},
		{
			"peer probe interval under a second",
			LoadOptions{Flags: map[string]string{"federation.peer_probe_interval": "500ms"}},
			ErrInvalidValue,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(tc.opts)
			if !errors.Is(err, tc.expected) {
				t.Fatalf("want %v, got %v", tc.expected, err)
			}
		})
	}
}

func TestUnitValidateJoinsErrors(t *testing.T) {
	cfg := Default()
	cfg.Listen = "bad"
	cfg.Log.Level = "bad"
	err := cfg.Validate()
	if !errors.Is(err, ErrBadListen) || !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("want both errors, got %v", err)
	}
}

func TestUnitRequireMasterKey(t *testing.T) {
	cfg := Default()
	if !errors.Is(cfg.RequireMasterKey(), ErrMissingKey) {
		t.Fatal("empty key should fail")
	}
	cfg.MasterKey = "k"
	if err := cfg.RequireMasterKey(); err != nil {
		t.Fatal(err)
	}
}

func TestUnitStringRedactsSecrets(t *testing.T) {
	cfg := Default()
	cfg.MasterKey = "topsecret"
	cfg.Bootstrap.AdminPassword = "hunter2"
	cfg.Database.DSN = "postgres://user:hunter3@db:5432/aw?sslmode=disable"
	cfg.Blob.Azure.AccountKey = "azkey4"
	cfg.ColdBlob.Azure.SASToken = "sastoken5"
	cfg.ColdBlob.Azure.ConnectionString = "connstr6"
	s := cfg.String()
	for _, secret := range []string{"topsecret", "hunter2", "hunter3", "azkey4", "sastoken5", "connstr6"} {
		if strings.Contains(s, secret) {
			t.Fatalf("summary leaks %q:\n%s", secret, s)
		}
	}
	if !strings.Contains(s, "user:redacted@db:5432") || !strings.Contains(s, "<redacted>") {
		t.Fatalf("summary missing redaction markers:\n%s", s)
	}
	empty := Default().String()
	if strings.Contains(empty, "redacted") {
		t.Fatalf("empty secrets should stay empty:\n%s", empty)
	}
}

func TestUnitRedactDSNPassthrough(t *testing.T) {
	for _, dsn := range []string{"", "file:x.db", "postgres://db/aw", "host=db user=u password=p", "postgres://u@db/aw"} {
		if got := redactDSN(dsn); got != dsn {
			t.Errorf("redactDSN(%q) = %q", dsn, got)
		}
	}
}

func TestUnitRedactBlobEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, want string
	}{
		{name: "empty"},
		{name: "plain", endpoint: "https://example.test:9443/a%2Fb", want: "https://example.test:9443/a%2Fb"},
		{name: "bare", endpoint: "test:9443/bucket", want: "test:9443/bucket"},
		{name: "bare credentials", endpoint: "synthetic-user:synthetic-password@test:9443/bucket?key=synthetic", want: "test:9443/bucket"},
		{name: "escaped credentials", endpoint: "//synthetic%40user@[::1]:9443/bucket", want: "//[::1]:9443/bucket"},
		{name: "malformed query", endpoint: "https://example.test/bucket?sig=synthetic%zz", want: "https://example.test/bucket"},
		{name: "malformed authority", endpoint: "https://synthetic%zz@example.test/bucket", want: "<redacted>"},
		{name: "fragment", endpoint: "https://example.test/bucket#synthetic", want: "https://example.test/bucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactBlobEndpoint(tc.endpoint); got != tc.want {
				t.Errorf("display endpoint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnitOSEnv(t *testing.T) {
	t.Setenv("ARTIFACTWEAVE_TEST_KEY", "v")
	if v, ok := OSEnv("ARTIFACTWEAVE_TEST_KEY"); !ok || v != "v" {
		t.Fatalf("OSEnv = %q, %v", v, ok)
	}
}

func TestUnitSQLitePath(t *testing.T) {
	cfg := Default()
	cfg.DataDir = "/srv/aw"
	if got := cfg.SQLitePath(); got != filepath.Join("/srv/aw", "artifactweave.db") {
		t.Fatalf("default = %q", got)
	}
	cfg.Database.DSN = "file:/tmp/x.db"
	if got := cfg.SQLitePath(); got != "/tmp/x.db" {
		t.Fatalf("file DSN = %q", got)
	}
}

func TestUnitAzureCredentialDefaults(t *testing.T) {
	for want, a := range map[string]BlobAzure{
		AzureConnectionString: {ConnectionString: "x"},
		AzureSharedKey:        {AccountKey: "x"},
		AzureSAS:              {SASToken: "x"},
		AzureDefault:          {},
		AzureWorkloadIdentity: {Credential: AzureWorkloadIdentity, AccountKey: "ignored"},
	} {
		if got := a.EffectiveCredential(); got != want {
			t.Errorf("%+v: credential %q, want %q", a, got, want)
		}
	}
	ok := Blob{Backend: "azure", Azure: BlobAzure{
		Container: "c", ConnectionString: "UseThis",
	}}
	if errs := ok.validate("blob", true); len(errs) != 0 {
		t.Fatalf("connection string alone is enough: %v", errs)
	}
	ok.Azure = BlobAzure{Container: "c", Account: "a", Credential: AzureManagedIdentity}
	if errs := ok.validate("blob", true); len(errs) != 0 {
		t.Fatalf("managed identity with an account: %v", errs)
	}
	if errs := (Blob{}).validate("cold_blob", false); len(errs) != 0 {
		t.Fatalf("an unconfigured archive tier is valid: %v", errs)
	}
}

func TestUnitByteSize(t *testing.T) {
	for in, want := range map[string]ByteSize{
		"0": 0, "1024": 1024, "512KiB": 512 << 10, "16MiB": 16 << 20, "2GiB": 2 << 30,
		" 8 MiB ": 8 << 20, "100B": 100,
	} {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-1", "1.5MiB", "MiB", "16TB", "9999999999GiB"} {
		if _, err := ParseByteSize(bad); err == nil {
			t.Errorf("ParseByteSize(%q) accepted", bad)
		}
	}
	for size, want := range map[ByteSize]string{
		0: "0", 100: "100", 1 << 10: "1KiB", 3 << 20: "3MiB", 1 << 30: "1GiB", (1 << 20) + 1: "1048577",
	} {
		if got := size.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", size, got, want)
		}
	}
	var out struct {
		Size ByteSize `yaml:"size"`
	}
	if err := yaml.Unmarshal([]byte("size: 4MiB\n"), &out); err != nil || out.Size != 4<<20 {
		t.Fatalf("yaml = %d, %v", out.Size, err)
	}
	if err := yaml.Unmarshal([]byte("size: huge\n"), &out); err == nil {
		t.Fatal("yaml accepted a bad size")
	}
	b, err := yaml.Marshal(out)
	if err != nil || strings.TrimSpace(string(b)) != "size: 4MiB" {
		t.Fatalf("marshal = %q, %v", b, err)
	}
}

// mirrorFile is a three-cloud mirror: two S3 regions and an Azure account.
const mirrorFile = `
blob:
  backend: mirror
  stores:
    aws_use1:
      backend: s3
      zone: us-east-1
      s3:
        bucket: aw-use1
        region: us-east-1
        profile: prod
    aws_euw1:
      backend: s3
      zone: eu-west-1
      s3:
        bucket: aw-euw1
        region: eu-west-1
    azure_weu:
      backend: azure
      zone: westeurope
      write_enabled: false
      azure:
        account: awstore
        container: blobs
        account_key: secretkey7
  mirror:
    members: [aws_use1, aws_euw1, azure_weu]
    zone: eu-west-1
    member_timeout: 45s
`

func TestUnitMirrorFromFileAndEnv(t *testing.T) {
	file := writeFile(t, mirrorFile)
	cfg, err := Load(LoadOptions{File: file, Env: envOf(map[string]string{
		"ARTIFACTWEAVE_BLOB_STORES_AWS_EUW1_S3_BUCKET":  "aw-euw1-renamed",
		"ARTIFACTWEAVE_BLOB_STORES_AZURE_WEU_ACCOUNT":   "ignored", // not a key
		"ARTIFACTWEAVE_BLOB_MIRROR_WRITE_QUORUM":        "2",
		"ARTIFACTWEAVE_BLOB_STORES_AWS_USE1_S3_PROFILE": "other",
	})})
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.Blob
	if b.Backend != "mirror" || len(b.Stores) != 3 || b.Mirror.Zone != "eu-west-1" ||
		b.Mirror.MemberTimeout != 45*time.Second {
		t.Fatalf("mirror = %+v", b)
	}
	if b.Stores["aws_euw1"].S3.Bucket != "aw-euw1-renamed" ||
		b.Stores["aws_use1"].S3.Profile != "other" {
		t.Fatalf("environment did not reach the declared stores: %+v", b.Stores)
	}
	if !b.Stores["aws_use1"].IsWritable() || b.Stores["azure_weu"].IsWritable() {
		t.Fatal("write_enabled defaults to true and false drains")
	}
	if r, w := b.Mirror.Effective(); r != 3 || w != 2 {
		t.Fatalf("Effective = %d, %d", r, w)
	}
	if s := cfg.String(); strings.Contains(s, "secretkey7") {
		t.Fatalf("store secret leaked:\n%s", s)
	}
	// Flags can declare a store and list members as comma-separated names.
	cfg, err = Load(LoadOptions{File: file, Flags: map[string]string{
		"blob.stores.local.backend": "fs",
		"blob.mirror.members":       "aws_use1, local,aws_euw1",
		"blob.mirror.redundancy":    "2",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Blob.Mirror.Members; len(got) != 3 || got[1] != "local" {
		t.Fatalf("members = %v", got)
	}
	if r, w := cfg.Blob.Mirror.Effective(); r != 2 || w != 1 {
		t.Fatalf("Effective = %d, %d", r, w)
	}
}

func TestUnitMirrorValidation(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{
			"blob.backend":          "mirror",
			"blob.stores.a.backend": "fs",
			"blob.stores.b.backend": "fs",
			"blob.stores.c.backend": "fs",
			"blob.mirror.members":   "a,b,c",
		}
	}
	cases := map[string]struct {
		set      map[string]string
		expected error
	}{
		"no members": {map[string]string{"blob.mirror.members": ""}, ErrMissingValue},
		"unknown member": {
			map[string]string{"blob.mirror.members": "a,b,z"},
			ErrInvalidValue,
		},
		"duplicate member": {
			map[string]string{"blob.mirror.members": "a,a,b"},
			ErrInvalidValue,
		},
		"bad store name": {
			map[string]string{"blob.stores.Bad.backend": "fs"},
			ErrInvalidValue,
		},
		"store without backend": {map[string]string{"blob.stores.d.zone": "x"}, ErrUnknownBlob},
		"nested mirror": {
			map[string]string{"blob.stores.d.backend": "mirror"},
			ErrUnknownBlob,
		},
		"store misconfigured": {
			map[string]string{"blob.stores.d.backend": "s3"},
			ErrMissingBucket,
		},
		"redundancy too high": {
			map[string]string{"blob.mirror.redundancy": "4"},
			ErrInvalidValue,
		},
		"quorum too high": {
			map[string]string{"blob.mirror.redundancy": "2", "blob.mirror.write_quorum": "3"},
			ErrInvalidValue,
		},
		"too few writable": {map[string]string{
			"blob.stores.b.write_enabled": "false", "blob.stores.c.write_enabled": "false",
			"blob.mirror.write_quorum": "2",
		}, ErrInvalidValue},
		"negative timeout": {
			map[string]string{"blob.mirror.member_timeout": "-1s"},
			ErrInvalidValue,
		},
		"bad timeout": {
			map[string]string{"blob.mirror.member_timeout": "soon"},
			ErrInvalidValue,
		},
		"bad redundancy": {map[string]string{"blob.mirror.redundancy": "two"}, ErrInvalidValue},
		"bad write flag": {
			map[string]string{"blob.stores.a.write_enabled": "maybe"},
			ErrInvalidValue,
		},
		"store key shape":   {map[string]string{"blob.stores.a": "fs"}, ErrUnknownKey},
		"unknown store key": {map[string]string{"blob.stores.a.region": "x"}, ErrUnknownKey},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			flags := base()
			for k, v := range tc.set {
				flags[k] = v
			}
			if _, err := Load(LoadOptions{Flags: flags}); !errors.Is(err, tc.expected) {
				t.Fatalf("want %v, got %v", tc.expected, err)
			}
		})
	}
	if _, err := Load(LoadOptions{Flags: base()}); err != nil {
		t.Fatalf("a valid mirror: %v", err)
	}
	cold := base()
	for k, v := range base() {
		delete(cold, k)
		cold["cold_"+k] = v
	}
	if _, err := Load(LoadOptions{Flags: cold}); err != nil {
		t.Fatalf("a mirrored archive tier: %v", err)
	}
}

func TestUnitGCConfig(t *testing.T) {
	cfg := Default()
	if err := set(&cfg, "gc.grace_period", "an hour"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad duration: %v", err)
	}
	cfg.GC.GracePeriod = -time.Second
	if err := cfg.Validate(); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("negative grace period: %v", err)
	}
	file := writeFile(t, "gc:\n  grace_period: 5m\n")
	got, err := Load(LoadOptions{File: file})
	if err != nil || got.GC.GracePeriod != 5*time.Minute {
		t.Fatalf("gc from file: %+v, %v", got.GC, err)
	}
	// The schedule is the descriptor's gcConfig.cronExp; the strict file
	// refuses the retired key rather than ignoring a second schedule.
	if _, err := Load(LoadOptions{File: writeFile(t, "gc:\n  interval: 30m\n")}); err == nil {
		t.Fatal("gc.interval must be refused")
	}
}

func TestUnitDownloadRedirectConfig(t *testing.T) {
	if d := Default().Download.Redirect; d.MinSize != 1<<20 || d.TTL != 5*time.Minute {
		t.Fatalf("defaults: %+v", d)
	}
	cfg := Default()
	if err := set(&cfg, "download.redirect.ttl", "soon"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad duration: %v", err)
	}
	if err := set(&cfg, "download.redirect.min_size", "big"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad size: %v", err)
	}
	for _, ttl := range []string{"0s", "-1m", "169h"} {
		_, err := Load(LoadOptions{Flags: map[string]string{"download.redirect.ttl": ttl}})
		if !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("ttl %s: %v", ttl, err)
		}
	}
	// Zero redirects every file; the flag beats the environment.
	got, err := Load(LoadOptions{
		Env: envOf(map[string]string{"ARTIFACTWEAVE_DOWNLOAD_REDIRECT_MIN_SIZE": "2MiB"}),
		Flags: map[string]string{
			"download.redirect.min_size": "0",
			"download.redirect.ttl":      "168h",
		},
	})
	if err != nil || got.Download.Redirect.MinSize != 0 ||
		got.Download.Redirect.TTL != 7*24*time.Hour {
		t.Fatalf("flags: %+v, %v", got.Download.Redirect, err)
	}
}

func TestUnitFolderDownloadConfig(t *testing.T) {
	if d := Default().Download.Folder; d.MaxConcurrentRequests != 10 {
		t.Fatalf("default: %+v", d)
	}
	cfg := Default()
	if err := set(&cfg, "download.folder.max_concurrent_requests", "few"); !errors.Is(
		err, ErrInvalidValue) {
		t.Fatalf("bad integer: %v", err)
	}
	if err := set(&cfg, "download.folder.nope", "1"); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("unknown download key: %v", err)
	}
	// Artifactory has no way to switch the limit off; zero would refuse
	// every folder download.
	for _, n := range []string{"0", "-1"} {
		_, err := Load(
			LoadOptions{Flags: map[string]string{"download.folder.max_concurrent_requests": n}},
		)
		if !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// The flag beats the environment.
	got, err := Load(LoadOptions{
		Env: envOf(map[string]string{
			"ARTIFACTWEAVE_DOWNLOAD_FOLDER_MAX_CONCURRENT_REQUESTS": "4",
		}),
		Flags: map[string]string{"download.folder.max_concurrent_requests": "2"},
	})
	if err != nil || got.Download.Folder.MaxConcurrentRequests != 2 {
		t.Fatalf("load: %+v, %v", got.Download.Folder, err)
	}
	got, err = Load(LoadOptions{Env: envOf(map[string]string{
		"ARTIFACTWEAVE_DOWNLOAD_FOLDER_MAX_CONCURRENT_REQUESTS": "4",
	})})
	if err != nil || got.Download.Folder.MaxConcurrentRequests != 4 {
		t.Fatalf("env: %+v, %v", got.Download.Folder, err)
	}
}

func TestUnitSearchAQLConfig(t *testing.T) {
	if d := Default().Search.AQL; d.MaxResults != 500000 || d.NonAdminScanFactor != 1 {
		t.Fatalf("defaults: %+v", d)
	}
	cfg := Default()
	if err := set(&cfg, "search.aql.max_results", "many"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad integer: %v", err)
	}
	for key, value := range map[string]string{
		"search.aql.max_results": "-1", "search.aql.non_admin_scan_factor": "0",
	} {
		_, err := Load(LoadOptions{Flags: map[string]string{key: value}})
		if !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("%s=%s: %v", key, value, err)
		}
	}
	// Zero lifts the cap; the flag beats the environment.
	got, err := Load(LoadOptions{
		Env: envOf(map[string]string{
			"ARTIFACTWEAVE_SEARCH_AQL_MAX_RESULTS":           "10",
			"ARTIFACTWEAVE_SEARCH_AQL_NON_ADMIN_SCAN_FACTOR": "4",
		}),
		Flags: map[string]string{"search.aql.max_results": "0"},
	})
	if err != nil || got.Search.AQL != (AQL{MaxResults: 0, NonAdminScanFactor: 4}) {
		t.Fatalf("load: %+v, %v", got.Search.AQL, err)
	}
}

func TestUnitSearchLimitConfig(t *testing.T) {
	if d := Default().Search; d.UserQueryLimit != 1000 || !d.LimitAnonymousUsersOnly {
		t.Fatalf("defaults: %+v", d)
	}
	_, err := Load(LoadOptions{Flags: map[string]string{"search.user_query_limit": "-1"}})
	if !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("negative limit: %v", err)
	}
	cfg := Default()
	if err := set(&cfg, "search.limit_anonymous_users_only", "maybe"); !errors.Is(err,
		ErrInvalidValue) {
		t.Fatalf("bad boolean: %v", err)
	}
	// The flag beats the environment, which beats the file.
	got, err := Load(LoadOptions{
		File: writeFile(t, "search:\n  user_query_limit: 7\n  limit_anonymous_users_only: false\n"),
		Env: envOf(map[string]string{
			"ARTIFACTWEAVE_SEARCH_USER_QUERY_LIMIT":           "8",
			"ARTIFACTWEAVE_SEARCH_LIMIT_ANONYMOUS_USERS_ONLY": "true",
		}),
		Flags: map[string]string{"search.user_query_limit": "0"},
	})
	if err != nil || got.Search.UserQueryLimit != 0 || !got.Search.LimitAnonymousUsersOnly {
		t.Fatalf("load: %+v, %v", got.Search, err)
	}
}

func TestUnitBuildConfig(t *testing.T) {
	if !Default().Build.BlockDuplicateEntries {
		t.Fatal("duplicate build-info entries are allowed by default")
	}
	cfg := Default()
	if err := set(&cfg, "build.block_duplicate_entries", "off"); !errors.Is(err,
		ErrInvalidValue) {
		t.Fatalf("bad boolean: %v", err)
	}
	// The flag beats the environment, which beats the file.
	for _, tc := range []struct {
		flags    map[string]string
		expected bool
	}{{nil, false}, {map[string]string{"build.block_duplicate_entries": "true"}, true}} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "build:\n  block_duplicate_entries: true\n"),
			Env:   envOf(map[string]string{"ARTIFACTWEAVE_BUILD_BLOCK_DUPLICATE_ENTRIES": "false"}),
			Flags: tc.flags,
		})
		if err != nil || got.Build.BlockDuplicateEntries != tc.expected {
			t.Fatalf("flags %v: %+v, %v", tc.flags, got.Build, err)
		}
	}
}

func TestUnitTokenConfig(t *testing.T) {
	if Default().Token.AllowBasicAuth {
		t.Fatal("a password may create tokens by default")
	}
	cfg := Default()
	if err := set(&cfg, "token.allow_basic_auth", "yes"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad boolean: %v", err)
	}
	// The flag beats the environment, which beats the file.
	off := map[string]string{"ARTIFACTWEAVE_TOKEN_ALLOW_BASIC_AUTH": "false"}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{off, nil, false},
		{off, map[string]string{"token.allow_basic_auth": "true"}, true},
	} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "token:\n  allow_basic_auth: true\n"),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.Token.AllowBasicAuth != tc.expected {
			t.Fatalf("env %v, flags %v: %+v, %v", tc.env, tc.flags, got.Token, err)
		}
	}
}

func TestUnitDeployConfig(t *testing.T) {
	const key = "deploy.enforce_permission_check_on_identical_checksum_deploy"
	if Default().Deploy.EnforceIdenticalChecksumDeploy {
		t.Fatal("an identical checksum deploy needs delete by default")
	}
	cfg := Default()
	if err := set(&cfg, key, "yes"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("bad boolean: %v", err)
	}
	// The flag beats the environment, which beats the file.
	off := map[string]string{
		"ARTIFACTWEAVE_DEPLOY_ENFORCE_PERMISSION_CHECK_ON_IDENTICAL_CHECKSUM_DEPLOY": "false",
	}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{off, nil, false},
		{off, map[string]string{key: "true"}, true},
	} {
		got, err := Load(LoadOptions{
			File: writeFile(
				t,
				"deploy:\n  enforce_permission_check_on_identical_checksum_deploy: true\n",
			),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.Deploy.EnforceIdenticalChecksumDeploy != tc.expected {
			t.Fatalf("env %v, flags %v: %+v, %v", tc.env, tc.flags, got.Deploy, err)
		}
	}
}

func TestUnitEnvironmentsConfig(t *testing.T) {
	if Default().Environments.GlobalLimit != 10 {
		t.Fatalf("default global limit %d, want Access's 10", Default().Environments.GlobalLimit)
	}
	for _, v := range []string{"0", "-1"} {
		_, err := Load(LoadOptions{Flags: map[string]string{"environments.global_limit": v}})
		if !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("global limit %s: %v", v, err)
		}
	}
	cfg := Default()
	if err := set(&cfg, "environments.global_limit", "ten"); !errors.Is(err, ErrInvalidValue) {
		t.Fatalf("not an integer: %v", err)
	}
	// The flag beats the environment, which beats the file.
	got, err := Load(LoadOptions{
		File:  writeFile(t, "environments:\n  global_limit: 20\n"),
		Env:   envOf(map[string]string{"ARTIFACTWEAVE_ENVIRONMENTS_GLOBAL_LIMIT": "25"}),
		Flags: map[string]string{"environments.global_limit": "30"},
	})
	if err != nil || got.Environments.GlobalLimit != 30 {
		t.Fatalf("load: %+v, %v", got.Environments, err)
	}
}

func TestUnitWorkConfig(t *testing.T) {
	d := Default().Work
	if d.Workers != 4 || d.Lease != 2*time.Minute || d.MaxAttempts != 10 {
		t.Fatalf("defaults: %+v", d)
	}
	for _, flags := range []map[string]string{
		{"work.workers": "0"}, {"work.max_attempts": "0"}, {"work.lease": "500ms"},
	} {
		if _, err := Load(LoadOptions{Flags: flags}); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%v: %v", flags, err)
		}
	}
	// The flag beats the environment, which beats the file.
	got, err := Load(LoadOptions{
		File:  writeFile(t, "work:\n  workers: 2\n  lease: 1m\n"),
		Env:   envOf(map[string]string{"ARTIFACTWEAVE_WORK_WORKERS": "6"}),
		Flags: map[string]string{"work.workers": "9"},
	})
	if err != nil || got.Work.Workers != 9 || got.Work.Lease != time.Minute ||
		got.Work.MaxAttempts != 10 {
		t.Fatalf("load: %+v, %v", got.Work, err)
	}
}

func TestUnitNPMConfig(t *testing.T) {
	if d := Default().NPM.MaxPublishSize; d != 1<<30 {
		t.Fatalf("default %s", d)
	}
	for _, v := range []string{"0", "-1MiB", "lots"} {
		if _, err := Load(
			LoadOptions{Flags: map[string]string{"npm.max_publish_size": v}},
		); err == nil {
			t.Errorf("%s accepted", v)
		}
	}
	got, err := Load(LoadOptions{
		File:  writeFile(t, "npm:\n  max_publish_size: 2GiB\n"),
		Env:   envOf(map[string]string{"ARTIFACTWEAVE_NPM_MAX_PUBLISH_SIZE": "512MiB"}),
		Flags: map[string]string{},
	})
	if err != nil || got.NPM.MaxPublishSize != 512<<20 {
		t.Fatalf("load: %+v, %v", got.NPM, err)
	}
}

func TestUnitNPMLoginTokenExpiry(t *testing.T) {
	if d := Default().NPM.LoginTokenExpiry; d != 30*24*time.Hour {
		t.Fatalf("default %s", d)
	}
	for _, v := range []string{"0", "-1h", "a month"} {
		if _, err := Load(
			LoadOptions{Flags: map[string]string{"npm.login_token_expiry": v}},
		); err == nil {
			t.Errorf("%s accepted", v)
		}
	}
	got, err := Load(LoadOptions{
		File: writeFile(t, "npm:\n  login_token_expiry: 24h\n"),
		Env:  envOf(map[string]string{"ARTIFACTWEAVE_NPM_LOGIN_TOKEN_EXPIRY": "12h"}),
	})
	if err != nil || got.NPM.LoginTokenExpiry != 12*time.Hour ||
		got.NPM.MaxPublishSize != DefaultNPMMaxPublishSize {
		t.Fatalf("load: %+v, %v", got.NPM, err)
	}
}

// npm.tag_latest_by_publish is off by default, as 7.x's
// artifactory.npm.tag.tagLatestByPublish is, takes flag over environment
// over file, and parses strictly.
func TestUnitNPMTagLatestByPublish(t *testing.T) {
	if Default().NPM.TagLatestByPublish {
		t.Fatal("on by default")
	}
	if _, err := Load(LoadOptions{
		Flags: map[string]string{"npm.tag_latest_by_publish": "yes"},
	}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("yes: %v", err)
	}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{map[string]string{"ARTIFACTWEAVE_NPM_TAG_LATEST_BY_PUBLISH": "false"}, nil, false},
		{
			map[string]string{"ARTIFACTWEAVE_NPM_TAG_LATEST_BY_PUBLISH": "false"},
			map[string]string{"npm.tag_latest_by_publish": "true"},
			true,
		},
	} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "npm:\n  tag_latest_by_publish: true\n"),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.NPM.TagLatestByPublish != tc.expected {
			t.Errorf("%v %v: %+v, %v", tc.env, tc.flags, got.NPM, err)
		}
	}
}

func TestUnitNPMMergeDistTagsByVersion(t *testing.T) {
	if Default().NPM.MergeDistTagsByVersion {
		t.Fatal("on by default")
	}
	if _, err := Load(LoadOptions{
		Flags: map[string]string{"npm.merge_dist_tags_by_version": "yes"},
	}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("yes: %v", err)
	}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{map[string]string{"ARTIFACTWEAVE_NPM_MERGE_DIST_TAGS_BY_VERSION": "false"}, nil, false},
		{
			map[string]string{"ARTIFACTWEAVE_NPM_MERGE_DIST_TAGS_BY_VERSION": "false"},
			map[string]string{"npm.merge_dist_tags_by_version": "true"},
			true,
		},
	} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "npm:\n  merge_dist_tags_by_version: true\n"),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.NPM.MergeDistTagsByVersion != tc.expected {
			t.Errorf("%v %v: %+v, %v", tc.env, tc.flags, got.NPM, err)
		}
	}
}

// npm.enforce_path is off by default, as 7.x's
// artifactory.npm.enforce.path is, and takes flag over environment over
// file, strictly parsed.
func TestUnitNPMEnforcePath(t *testing.T) {
	if Default().NPM.EnforcePath {
		t.Fatal("on by default")
	}
	if _, err := Load(LoadOptions{
		Flags: map[string]string{"npm.enforce_path": "yes"},
	}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("yes: %v", err)
	}
	if _, err := Load(LoadOptions{
		File: writeFile(t, "npm:\n  enforce_paths: true\n"),
	}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("a misspelt key: %v", err)
	}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{map[string]string{"ARTIFACTWEAVE_NPM_ENFORCE_PATH": "false"}, nil, false},
		{
			map[string]string{"ARTIFACTWEAVE_NPM_ENFORCE_PATH": "false"},
			map[string]string{"npm.enforce_path": "true"},
			true,
		},
	} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "npm:\n  enforce_path: true\n"),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.NPM.EnforcePath != tc.expected {
			t.Errorf("%v %v: %+v, %v", tc.env, tc.flags, got.NPM, err)
		}
	}
}

func TestUnitCloudFrontValidation(t *testing.T) {
	s3 := func(extra map[string]string) map[string]string {
		flags := map[string]string{
			"blob.backend":                            "s3",
			"blob.s3.bucket":                          "b",
			"blob.s3.cdn.cloudfront.domain":           "d111.cloudfront.net",
			"blob.s3.cdn.cloudfront.key_pair_id":      "K1",
			"blob.s3.cdn.cloudfront.private_key_file": "/k.pem",
		}
		maps.Copy(flags, extra)
		return flags
	}
	good := []map[string]string{
		s3(nil),
		s3(
			map[string]string{
				"base_url":                    "https://repo.example.com",
				"blob.s3.cdn.cloudfront.hash": "SHA256",
			},
		),
		// A sibling host: Go drops the credentials on the redirect.
		s3(map[string]string{
			"base_url":                      "https://registry.example.com",
			"blob.s3.cdn.cloudfront.domain": "cdn.example.com",
		}),
		s3(
			map[string]string{
				"base_url":                      "http://127.0.0.1:8081",
				"blob.s3.cdn.cloudfront.domain": "http://localhost:9000",
			},
		),
	}
	for _, flags := range good {
		if _, err := Load(LoadOptions{Flags: flags}); err != nil {
			t.Errorf("%v: %v", flags, err)
		}
	}
	bad := map[string]struct {
		flags    map[string]string
		expected error
	}{
		"no key pair id": {
			s3(map[string]string{"blob.s3.cdn.cloudfront.key_pair_id": ""}),
			ErrMissingValue,
		},
		"only a hash": {map[string]string{
			"blob.backend": "s3", "blob.s3.bucket": "b", "blob.s3.cdn.cloudfront.hash": "sha1",
		}, ErrMissingValue},
		"bad domain": {
			s3(map[string]string{"blob.s3.cdn.cloudfront.domain": "ftp://x"}),
			ErrInvalidValue,
		},
		"bad hash": {
			s3(map[string]string{"blob.s3.cdn.cloudfront.hash": "md5"}),
			ErrInvalidValue,
		},
		"the registry's host": {s3(map[string]string{
			"base_url":                      "https://repo.example.com",
			"blob.s3.cdn.cloudfront.domain": "https://REPO.example.com:8443",
		}), ErrInvalidValue},
		"a subdomain of the registry": {s3(map[string]string{
			"base_url":                      "https://repo.example.com",
			"blob.s3.cdn.cloudfront.domain": "cdn.repo.example.com",
		}), ErrInvalidValue},
		"a mirror member on the registry's host": {map[string]string{
			"base_url":                                         "https://repo.example.com",
			"blob.backend":                                     "mirror",
			"blob.mirror.members":                              "a",
			"blob.stores.a.backend":                            "s3",
			"blob.stores.a.s3.bucket":                          "b",
			"blob.stores.a.s3.cdn.cloudfront.domain":           "repo.example.com",
			"blob.stores.a.s3.cdn.cloudfront.key_pair_id":      "K1",
			"blob.stores.a.s3.cdn.cloudfront.private_key_file": "/k.pem",
		}, ErrInvalidValue},
		"the archive tier": {map[string]string{
			"cold_blob.backend":                            "s3",
			"cold_blob.s3.bucket":                          "archive",
			"cold_blob.s3.cdn.cloudfront.domain":           "d1.cloudfront.net",
			"cold_blob.s3.cdn.cloudfront.key_pair_id":      "K1",
			"cold_blob.s3.cdn.cloudfront.private_key_file": "/k.pem",
		}, ErrInvalidValue},
	}
	for name, c := range bad {
		if _, err := Load(LoadOptions{Flags: c.flags}); !errors.Is(err, c.expected) {
			t.Errorf("%s: %v, want %v", name, err, c.expected)
		}
	}
}

func TestUnitFrontDoorValidation(t *testing.T) {
	azure := func(extra map[string]string) map[string]string {
		flags := map[string]string{
			"blob.backend":                       "azure",
			"blob.azure.account":                 "acct",
			"blob.azure.container":               "c",
			"blob.azure.account_key":             "k",
			"blob.azure.cdn.front_door.endpoint": "artifacts-x1.z01.azurefd.net",
		}
		maps.Copy(flags, extra)
		for k, v := range flags {
			if v == "" {
				delete(flags, k)
			}
		}
		return flags
	}
	good := []map[string]string{
		azure(nil),
		azure(map[string]string{"blob.azure.cdn.front_door.path_prefix": "c"}),
		// Entra ID signs user delegation SAS.
		azure(map[string]string{"blob.azure.account_key": "", "blob.azure.credential": "default"}),
		azure(map[string]string{
			"base_url":                           "http://127.0.0.1:8081",
			"blob.azure.cdn.front_door.endpoint": "http://localhost:9000",
		}),
	}
	for _, flags := range good {
		if _, err := Load(LoadOptions{Flags: flags}); err != nil {
			t.Errorf("%v: %v", flags, err)
		}
	}
	bad := map[string]struct {
		flags    map[string]string
		expected error
	}{
		"only a path prefix": {azure(map[string]string{
			"blob.azure.cdn.front_door.endpoint":    "",
			"blob.azure.cdn.front_door.path_prefix": "c",
		}), ErrMissingValue},
		"bad endpoint": {
			azure(map[string]string{"blob.azure.cdn.front_door.endpoint": "ftp://x"}),
			ErrInvalidValue,
		},
		// A pre-issued SAS signs nothing, and Front Door checks nothing.
		"a SAS token credential": {azure(map[string]string{
			"blob.azure.account_key": "", "blob.azure.sas_token": "sv=x&sig=y",
		}), ErrInvalidValue},
		"a subdomain of the registry": {azure(map[string]string{
			"base_url":                           "https://repo.example.com",
			"blob.azure.cdn.front_door.endpoint": "cdn.repo.example.com",
		}), ErrInvalidValue},
		"the archive tier": {map[string]string{
			"cold_blob.backend":                       "azure",
			"cold_blob.azure.account":                 "acct",
			"cold_blob.azure.container":               "archive",
			"cold_blob.azure.account_key":             "k",
			"cold_blob.azure.cdn.front_door.endpoint": "fd.azurefd.net",
		}, ErrInvalidValue},
	}
	for name, c := range bad {
		if _, err := Load(LoadOptions{Flags: c.flags}); !errors.Is(err, c.expected) {
			t.Errorf("%s: %v, want %v", name, err, c.expected)
		}
	}
}

func TestUnitCloudCDNValidation(t *testing.T) {
	gcs := func(extra map[string]string) map[string]string {
		flags := map[string]string{
			"blob.backend":                    "gcs",
			"blob.gcs.bucket":                 "b",
			"blob.gcs.cdn.cloud_cdn.domain":   "cdn.example.com",
			"blob.gcs.cdn.cloud_cdn.key_name": "key-1",
			"blob.gcs.cdn.cloud_cdn.key_file": "/k.key",
		}
		maps.Copy(flags, extra)
		return flags
	}
	good := []map[string]string{
		gcs(nil),
		// A sibling host: Go drops the credentials on the redirect.
		gcs(map[string]string{"base_url": "https://registry.example.com"}),
		gcs(map[string]string{
			"base_url":                      "http://127.0.0.1:8081",
			"blob.gcs.cdn.cloud_cdn.domain": "http://localhost:9000",
		}),
	}
	for _, flags := range good {
		if _, err := Load(LoadOptions{Flags: flags}); err != nil {
			t.Errorf("%v: %v", flags, err)
		}
	}
	bad := map[string]struct {
		flags    map[string]string
		expected error
	}{
		"no key name": {
			gcs(map[string]string{"blob.gcs.cdn.cloud_cdn.key_name": ""}),
			ErrMissingValue,
		},
		"only a path prefix": {
			map[string]string{
				"blob.backend":                       "gcs",
				"blob.gcs.bucket":                    "b",
				"blob.gcs.cdn.cloud_cdn.path_prefix": "p",
			},
			ErrMissingValue,
		},
		"bad domain": {
			gcs(map[string]string{"blob.gcs.cdn.cloud_cdn.domain": "ftp://x"}),
			ErrInvalidValue,
		},
		"a subdomain of the registry": {gcs(map[string]string{
			"base_url":                      "https://repo.example.com",
			"blob.gcs.cdn.cloud_cdn.domain": "cdn.repo.example.com",
		}), ErrInvalidValue},
		"a mirror member on the registry's host": {map[string]string{
			"base_url":                                 "https://repo.example.com",
			"blob.backend":                             "mirror",
			"blob.mirror.members":                      "a",
			"blob.stores.a.backend":                    "gcs",
			"blob.stores.a.gcs.bucket":                 "b",
			"blob.stores.a.gcs.cdn.cloud_cdn.domain":   "repo.example.com",
			"blob.stores.a.gcs.cdn.cloud_cdn.key_name": "key-1",
			"blob.stores.a.gcs.cdn.cloud_cdn.key_file": "/k.key",
		}, ErrInvalidValue},
		"the archive tier": {map[string]string{
			"cold_blob.backend":                    "gcs",
			"cold_blob.gcs.bucket":                 "archive",
			"cold_blob.gcs.cdn.cloud_cdn.domain":   "cdn.example.com",
			"cold_blob.gcs.cdn.cloud_cdn.key_name": "key-1",
			"cold_blob.gcs.cdn.cloud_cdn.key_file": "/k.key",
		}, ErrInvalidValue},
	}
	for name, c := range bad {
		if _, err := Load(LoadOptions{Flags: c.flags}); !errors.Is(err, c.expected) {
			t.Errorf("%s: %v, want %v", name, err, c.expected)
		}
	}
}

func TestUnitNPMExternalDependenciesVersioning(t *testing.T) {
	if Default().NPM.ExternalDependenciesVersioning {
		t.Fatal("on by default")
	}
	if _, err := Load(LoadOptions{
		Flags: map[string]string{"npm.external_dependencies_versioning": "yes"},
	}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("yes: %v", err)
	}
	for _, tc := range []struct {
		env, flags map[string]string
		expected   bool
	}{
		{nil, nil, true},
		{map[string]string{"ARTIFACTWEAVE_NPM_EXTERNAL_DEPENDENCIES_VERSIONING": "false"}, nil, false},
		{
			map[string]string{"ARTIFACTWEAVE_NPM_EXTERNAL_DEPENDENCIES_VERSIONING": "false"},
			map[string]string{"npm.external_dependencies_versioning": "true"},
			true,
		},
	} {
		got, err := Load(LoadOptions{
			File:  writeFile(t, "npm:\n  external_dependencies_versioning: true\n"),
			Env:   envOf(tc.env),
			Flags: tc.flags,
		})
		if err != nil || got.NPM.ExternalDependenciesVersioning != tc.expected {
			t.Errorf("%v %v: %+v, %v", tc.env, tc.flags, got.NPM, err)
		}
	}
}

// npm.enforce_path is off by default, as 7.x's
// artifactory.npm.enforce.path is, and takes flag over environment over
// file, strictly parsed.

func TestUnitMetricsConfig(t *testing.T) {
	if got := Default().Metrics; got != (Metrics{Enabled: true, CollectInterval: time.Minute}) {
		t.Fatal("defaults", got)
	}
	file := writeFile(t, "metrics:\n  enabled: false\n  collect_interval: 9s\n")
	cfg, err := Load(LoadOptions{File: file, Env: envOf(map[string]string{"ARTIFACTWEAVE_METRICS_ENABLED": "true", "ARTIFACTWEAVE_METRICS_COLLECT_INTERVAL": "1s"})})
	if err != nil || cfg.Metrics != (Metrics{Enabled: true, CollectInterval: time.Second}) {
		t.Fatal("environment over file", cfg.Metrics, err)
	}
	for _, row := range []struct {
		name, yaml string
		want       error
	}{
		{"below minimum", "metrics:\n  enabled: false\n  collect_interval: 500ms\n", ErrInvalidValue},
		{"unknown key", "metrics:\n  collect_intervals: 60s\n", ErrUnknownKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Load(LoadOptions{File: writeFile(t, row.yaml)})
			if !errors.Is(err, row.want) {
				t.Fatalf("want %v, got %v", row.want, err)
			}
		})
	}
}
