package config

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/cdn"
)

// EnvPrefix is prepended to every environment key. Nested keys join their
// segments with an underscore, so `database.dsn` is ARTIFACTWEAVE_DATABASE_DSN.
const EnvPrefix = "ARTIFACTWEAVE_"

// Defaults that the reference documents.
const (
	DefaultListen        = ":8081"
	DefaultDataDir       = "./data"
	DefaultCompatVersion = "7.155.0"
	DefaultDriver        = "sqlite"
	DefaultBlobBackend   = "fs"
	DefaultLogLevel      = "info"
	DefaultLogFormat     = "json"
	// DefaultRedirectMinSize matches Artifactory's self-hosted 1 MB: below
	// it a redirect costs the client more than the bytes it saves.
	DefaultRedirectMinSize ByteSize = 1 << 20
	// DefaultRedirectTTL covers a client's retries and the later parts of a
	// split download, which Artifactory's 30 seconds do not (decision 0029).
	DefaultRedirectTTL = 5 * time.Minute
	// maxRedirectTTL is the V4 signing limit on S3 and GCS.
	maxRedirectTTL = 7 * 24 * time.Hour
	// DefaultFolderMaxConcurrent is Artifactory's "Max Parallel Folder
	// Downloads" default (folderDownloadConfig.maxConcurrentRequests).
	DefaultFolderMaxConcurrent = 10
	// DefaultAQLMaxResults is the cap JFrog SaaS sets with
	// aql.search.query.max.limit; self-managed Artifactory has none (DV-030).
	DefaultAQLMaxResults = 500000
	// DefaultAQLScanFactor reads no extra rows for non-admin filtering, the
	// default of artifactory.aql.query.non.admin.scan.factor.
	DefaultAQLScanFactor = 1
	// DefaultAQLQueryTimeout and DefaultAQLStreamedTimeout are the defaults
	// of artifactory.aql.query.timeout.seconds (900) and
	// artifactory.aql.streamed.query.timeout (7200).
	DefaultAQLQueryTimeout    = 15 * time.Minute
	DefaultAQLStreamedTimeout = 2 * time.Hour
	// DefaultUserQueryLimit is artifactory.search.userQueryLimit's default.
	DefaultUserQueryLimit = 1000
	// The persistent work queue's defaults (decision 0033).
	DefaultWorkWorkers     = 4
	DefaultWorkLease       = 2 * time.Minute
	DefaultWorkMaxAttempts = 10
	// DefaultOutboxRetention is decision 0021's outbox retention window.
	DefaultOutboxRetention = 7 * 24 * time.Hour
	// DefaultFutureEventAllowance matches the stream engine's default.
	DefaultFutureEventAllowance = 5 * time.Minute
	// DefaultPeerProbeInterval is pairing.DefaultProbeInterval: two of
	// them are the ten minutes a peer may go unseen before it is OFFLINE.
	DefaultPeerProbeInterval = 5 * time.Minute
	// DefaultNPMMaxPublishSize is decision 0034's cap on an npm publish
	// body. The body carries the tarball in base64, a third larger than the
	// tarball itself.
	DefaultNPMMaxPublishSize ByteSize = 1 << 30
	// DefaultGlobalEnvironmentLimit is the default of Access's
	// environments.global-limit on JFrog 7.184.0; it must match
	// roles.DefaultGlobalEnvironmentLimit.
	DefaultGlobalEnvironmentLimit = 30
	// DefaultNPMLoginTokenExpiry is the 30 days a token from npm login lasts
	// on 7.x (KB 000006713: 2592000 s). An hourly login would be unusable.
	DefaultNPMLoginTokenExpiry = 30 * 24 * time.Hour
	// DefaultNativeLoginSessionIdle and DefaultNativeLoginSessionLifetime
	// bound a browser SSO session [I] (research 44, XR-11): 7.x documents
	// none. access.New falls back to the same numbers.
	DefaultNativeLoginSessionIdle     = 30 * time.Minute
	DefaultNativeLoginSessionLifetime = 8 * time.Hour
)

// Config is the application configuration. YAML tags are the file keys; the
// same dotted key names are used by the flag overlay and, upper-cased with
// the prefix, by the environment.
type Config struct {
	Listen   string   `yaml:"listen"`
	BaseURL  string   `yaml:"base_url"`
	DataDir  string   `yaml:"data_dir"`
	Compat   Compat   `yaml:"compat"`
	Database Database `yaml:"database"`
	Blob     Blob     `yaml:"blob"`
	// ColdBlob is the archive tier (decision 0024); an empty backend means
	// none is configured.
	ColdBlob  Blob   `yaml:"cold_blob"`
	MasterKey string `yaml:"master_key"`
	// MasterKeyPrevious is the key being rotated away from; it is kept
	// until `artifactweave keys rotate` has re-sealed every value.
	MasterKeyPrevious string           `yaml:"master_key_previous"`
	Bootstrap         Bootstrap        `yaml:"bootstrap"`
	Docker            Docker           `yaml:"docker"`
	Log               Log              `yaml:"log"`
	GC                GC               `yaml:"gc"`
	Download          Download         `yaml:"download"`
	Search            Search           `yaml:"search"`
	Work              Work             `yaml:"work"`
	Build             Build            `yaml:"build"`
	NPM               NPM              `yaml:"npm"`
	NativeLogin       NativeLogin      `yaml:"native_login"`
	SCIM              SCIM             `yaml:"scim"`
	Evidence          Evidence         `yaml:"evidence"`
	Token             Token            `yaml:"token"`
	MFA               MFA              `yaml:"mfa"`
	Deploy            Deploy           `yaml:"deploy"`
	Environments      Environments     `yaml:"environments"`
	AQLTimeout        AQLTimeout       `yaml:"aql_timeout"`
	Maven             Maven            `yaml:"maven"`
	Helm              Helm             `yaml:"helm"`
	NuGet             NuGet            `yaml:"nuget"`
	HuggingFace       HuggingFace      `yaml:"huggingface"`
	Conda             Conda            `yaml:"conda"`
	Debian            Debian           `yaml:"debian"`
	PyPI              PyPI             `yaml:"pypi"`
	Go                Go               `yaml:"go"`
	Cran              Cran             `yaml:"cran"`
	Remote            Remote           `yaml:"remote"`
	Federation        Federation       `yaml:"federation"`
	API               apilimit.Options `yaml:"api"`
	XZ                XZ               `yaml:"xz"`
	Virtual           Virtual          `yaml:"virtual"`
	Distribution      Distribution     `yaml:"distribution"`
	Metrics           Metrics          `yaml:"metrics"`
	OutboundTLS       OutboundTLS      `yaml:"outbound_tls"`
	HTTPSSO           HTTPSSO          `yaml:"http_sso"`
	Workers           Workers          `yaml:"workers"`
	Webhooks          Webhooks         `yaml:"webhooks"`
	Server            Server           `yaml:"server"`
}

// Federation sizes stream delivery between peers (decision 0021).
type Federation struct {
	// OutboxRetention is how long this instance keeps an entry for a peer
	// that has not acknowledged it; a peer still behind it then needs a full
	// sync.
	OutboxRetention time.Duration `yaml:"outbox_retention"`
	// FutureEventAllowance bounds the wall component of incoming HLCs.
	FutureEventAllowance time.Duration `yaml:"future_event_allowance"`
	// PeerProbeInterval is how often this instance reads every paired
	// peer's signed status; a peer unseen for two intervals is OFFLINE.
	PeerProbeInterval time.Duration `yaml:"peer_probe_interval"`
}

func (f *Federation) set(key, value string) error {
	switch key {
	case "federation.future_event_allowance":
		return setDuration(&f.FutureEventAllowance, key, value)
	case "federation.peer_probe_interval":
		return setDuration(&f.PeerProbeInterval, key, value)
	}
	return setDuration(&f.OutboxRetention, key, value)
}

func (f Federation) validate() []error {
	var errs []error
	// A remote HLC has millisecond precision.
	if f.FutureEventAllowance < time.Millisecond {
		errs = append(errs, fmt.Errorf("%w: federation.future_event_allowance %s must be at least 1ms",
			ErrInvalidValue, f.FutureEventAllowance))
	}
	// A retention under a minute would prune entries a dispatcher's next
	// run is about to send, flagging every peer for a full sync.
	if f.OutboxRetention < time.Minute {
		errs = append(errs, fmt.Errorf("%w: federation.outbox_retention %s must be at least 1m",
			ErrInvalidValue, f.OutboxRetention))
	}
	// A read every second already costs each peer a signed request a
	// second; below that the reads would only queue behind each other.
	if f.PeerProbeInterval < time.Second {
		errs = append(errs, fmt.Errorf("%w: federation.peer_probe_interval %s must be at least 1s",
			ErrInvalidValue, f.PeerProbeInterval))
	}
	return errs
}

// Remote supplies exact operator-approved private outbound origins for remote
// sources and single replication. Repository URL patterns still independently
// authorize each archive URL; replication uses its exact configured target.
type Remote struct {
	AllowedPrivateOrigins []string `yaml:"allowed_private_origins"`
}

func (r Remote) validate() []error {
	var errs []error
	for _, raw := range r.AllowedPrivateOrigins {
		u, err := url.Parse(raw)
		if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Host == "" || u.User != nil || u.Opaque != "" ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			errs = append(errs, fmt.Errorf(
				"%w: remote.allowed_private_origins contains an invalid origin", ErrInvalidValue,
			))
		}
	}
	return errs
}

// AQLTimeout bounds how long POST /api/search/aql reads the
// database (decision 0012). A query that runs longer is cancelled in the
// database and answers 408. Zero means no timeout.
type AQLTimeout struct {
	// Query is Artifactory's artifactory.aql.query.timeout.seconds.
	Query time.Duration `yaml:"query"`
	// Streamed applies to a request with a stream: true header, as
	// Artifactory's artifactory.aql.streamed.query.timeout does.
	Streamed time.Duration `yaml:"streamed"`
}

// Deploy holds the deploy settings.
type Deploy struct {
	// EnforceIdenticalChecksumDeploy makes a deploy that declares checksums
	// (a checksum deploy, or an upload with X-Checksum-Sha1 or
	// X-Checksum-Sha256) over a file with the same content need the delete
	// permission, as Artifactory 7.x's
	// enforce.permission.check.on.identical.checksum.deploy does. Off by
	// default, as there, so that a CI re-run of jf rt u by a user who may
	// deploy but not delete succeeds.
	EnforceIdenticalChecksumDeploy bool `yaml:"enforce_permission_check_on_identical_checksum_deploy"`
}

// Environments holds the environment settings.
type Environments struct {
	// GlobalLimit caps the global environments, DEV and PROD included, as
	// Access's environments.global-limit does; creating one more answers
	// 400.
	GlobalLimit int `yaml:"global_limit"`
}

// Token holds the access token settings (decision 0005).
type Token struct {
	// AllowBasicAuth lets HTTP Basic credentials create tokens through POST
	// /access/api/v1/tokens, the one Access route that can take them. Off by
	// default, as Artifactory 7.x ships token.allow-basic-auth ("Enable
	// Token Generation via API"): a token outlives a change of the password
	// that minted it, so a leaked password would otherwise leave
	// credentials behind.
	AllowBasicAuth bool `yaml:"allow_basic_auth"`
}

// MFA holds the multi-factor authentication switch (research 44, XR-18).
type MFA struct {
	// Enabled requires a TOTP code at every browser sign-in by a password
	// user (internal, LDAP, Crowd) and refuses those users' passwords on
	// the API, as 7.x's security.multi-factor-authentication does. Off by
	// default. Turning it off deletes every enrolment at the next start, as
	// 7.x deletes them when MFA is turned off (XR-17).
	Enabled bool `yaml:"enabled"`
}

// Build holds the build-info settings (decision 0014).
type Build struct {
	// BlockDuplicateEntries refuses a build-info publish whose module lists
	// one file twice, as Artifactory 7.x's
	// artifactory.build.block.duplicate.entries does. It is off by default:
	// JFrog documents the check as on, but JFrog 7.184.0 accepts the publish.
	BlockDuplicateEntries bool `yaml:"block_duplicate_entries"`
}

// NPM holds the npm registry's options (decision 0034).
type NPM struct {
	NPMLogin `yaml:",inline"`
	NPMTag   `yaml:",inline"`
	NPMPath  `yaml:",inline"`
	// MaxPublishSize is the largest npm publish request accepted; a larger
	// one answers 413.
	MaxPublishSize ByteSize `yaml:"max_publish_size"`
}

// NPMLogin holds npm's legacy login options (decision 0034).
type NPMLogin struct {
	// LoginTokenExpiry is how long a token from npm login lasts. 7.x sets it
	// only with the global artifactory.artifactory.tokens.expiration.timeSecs.
	LoginTokenExpiry time.Duration `yaml:"login_token_expiry"`
}

// Work sizes the persistent work queue (decision 0033), which runs
// derived work such as package metadata after the change that needs it.
type Work struct {
	// Workers is how many work items run at once on this node.
	Workers int `yaml:"workers"`
	// Lease is how long a run holds its item before another node may take
	// it over; a running item's lease is renewed every half lease.
	Lease time.Duration `yaml:"lease"`
	// MaxAttempts is how many runs an item gets before it is parked.
	MaxAttempts int `yaml:"max_attempts"`
}

// Search holds the search limits.
type Search struct {
	AQL AQL `yaml:"aql"`
	// UserQueryLimit caps the results of a GET search for anonymous
	// callers, and for every non-admin unless LimitAnonymousUsersOnly; zero
	// means no cap. search.aql.max_results caps every caller's.
	UserQueryLimit int `yaml:"user_query_limit"`
	// LimitAnonymousUsersOnly spares signed-in users UserQueryLimit, as
	// Artifactory's artifactory.search.limitAnonymousUsersOnly does by
	// default.
	LimitAnonymousUsersOnly bool `yaml:"limit_anonymous_users_only"`
}

// AQL limits POST /api/search/aql (decision 0012).
type AQL struct {
	// MaxResults caps the rows of every query, its own limit included; zero
	// means no cap.
	MaxResults int `yaml:"max_results"`
	// NonAdminScanFactor multiplies a non-admin query's limit to read
	// enough rows that the limit is still met once unreadable rows are
	// filtered out. A request's scan-factor header overrides it.
	NonAdminScanFactor int `yaml:"non_admin_scan_factor"`
}

// Download holds how downloads are served.
type Download struct {
	Redirect Redirect       `yaml:"redirect"`
	Folder   FolderDownload `yaml:"folder"`
}

// FolderDownload bounds folder archive downloads. Whether they are on,
// and how large they may be, is the folder download setting in the store.
type FolderDownload struct {
	// MaxConcurrentRequests is how many folder downloads may run at once on
	// this node; one more answers 400 until one finishes.
	MaxConcurrentRequests int `yaml:"max_concurrent_requests"`
}

// Redirect tunes downloadRedirect and cdnRedirect (decision 0029).
type Redirect struct {
	// MinSize is the smallest file that redirects; smaller files stream.
	MinSize ByteSize `yaml:"min_size"`
	// TTL is the least time a signed URL stays valid once handed out.
	TTL time.Duration `yaml:"ttl"`
}

// GC tunes garbage collection (decision 0010). A zero value means the
// default, an hour's grace. When passes run is the tenant descriptor's
// gcConfig.cronExp, not application configuration, so that one schedule is
// in force and the XML export reports it.
type GC struct {
	// GracePeriod is how long unreferenced content is kept before it is
	// deleted. It must outlast the slowest upload: content is written before
	// the reference that keeps it.
	GracePeriod time.Duration `yaml:"grace_period"`
}

// Compat holds the Artifactory version string reported to clients.
// Clients gate features on it (decision record 0005), so it is configurable
// rather than derived from the build.
type Compat struct {
	ArtifactoryVersion string `yaml:"artifactory_version"`
}

// Bootstrap seeds the first start.
type Bootstrap struct {
	AdminPassword string `yaml:"admin_password"`
	Descriptor    string `yaml:"descriptor"`
}

// Docker holds the Docker access-method options.
type Docker struct {
	// SubdomainMatch adds the subdomain method to repository-path routing:
	// <repo>.<base_url host>/v2/<image> addresses an image in repo. It needs
	// base_url, whose host the repository subdomains sit under.
	SubdomainMatch bool `yaml:"subdomain_match"`
}

// Log holds slog settings.
type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// LoadOptions are the inputs to Load. Env and Flags are injected so tests
// never read the process environment.
type LoadOptions struct {
	// File is the YAML path; empty means no file.
	File string
	// Env looks up an environment variable; nil means no environment.
	Env func(string) (string, bool)
	// Flags maps dotted keys (for example "database.dsn") to values given on
	// the command line. Only keys the caller actually set belong here.
	Flags map[string]string
}

// Sentinel errors for Validate; wrap them with context.
var (
	ErrUnknownKey    = errors.New("config: unknown configuration key")
	ErrInvalidValue  = errors.New("config: invalid configuration value")
	ErrUnknownDriver = errors.New("config: unknown database driver")
	ErrMissingDSN    = errors.New("config: database.dsn is required for postgres")
	ErrUnknownBlob   = errors.New("config: unknown blob backend")
	ErrMissingBucket = errors.New("config: a bucket is required for this blob backend")
	ErrMissingValue  = errors.New("config: a required configuration value is missing")
	ErrBadListen     = errors.New("config: listen is not a host:port address")
	ErrBadBaseURL    = errors.New("config: base_url must be an absolute http or https url")
	ErrMissingKey    = errors.New("config: master_key is required (set ARTIFACTWEAVE_MASTER_KEY)")
)

// Default returns the configuration with every documented default applied.
func Default() Config {
	return Config{
		Listen:  DefaultListen,
		DataDir: DefaultDataDir,
		Compat:  Compat{ArtifactoryVersion: DefaultCompatVersion},
		Database: Database{
			Driver:          DefaultDriver,
			MaxOpenConns:    DefaultDatabaseMaxOpenConns,
			MaxIdleConns:    DefaultDatabaseMaxIdleConns,
			ConnMaxIdleTime: DefaultDatabaseConnMaxIdleTime,
		},
		Blob: Blob{Backend: DefaultBlobBackend},
		Log:  Log{Level: DefaultLogLevel, Format: DefaultLogFormat},
		API:  apilimit.Default(),
		Download: Download{
			Redirect: Redirect{MinSize: DefaultRedirectMinSize, TTL: DefaultRedirectTTL},
			Folder:   FolderDownload{MaxConcurrentRequests: DefaultFolderMaxConcurrent},
		},
		Search: Search{
			AQL: AQL{
				MaxResults: DefaultAQLMaxResults, NonAdminScanFactor: DefaultAQLScanFactor,
			},
			UserQueryLimit: DefaultUserQueryLimit, LimitAnonymousUsersOnly: true,
		},
		Work: Work{
			Workers:     DefaultWorkWorkers,
			Lease:       DefaultWorkLease,
			MaxAttempts: DefaultWorkMaxAttempts,
		},
		Build: Build{BlockDuplicateEntries: false},
		Federation: Federation{
			OutboxRetention: DefaultOutboxRetention, PeerProbeInterval: DefaultPeerProbeInterval,
			FutureEventAllowance: DefaultFutureEventAllowance,
		},
		NPM: NPM{
			MaxPublishSize: DefaultNPMMaxPublishSize,
			NPMLogin:       NPMLogin{LoginTokenExpiry: DefaultNPMLoginTokenExpiry},
		},
		NativeLogin:  NativeLogin{SessionIdle: DefaultNativeLoginSessionIdle, SessionLifetime: DefaultNativeLoginSessionLifetime},
		Environments: Environments{GlobalLimit: DefaultGlobalEnvironmentLimit},
		AQLTimeout: AQLTimeout{
			Query: DefaultAQLQueryTimeout, Streamed: DefaultAQLStreamedTimeout,
		},
		Maven: Maven{SnapshotCleanupInterval: DefaultMavenSnapshotCleanupInterval},
		Helm:  Helm{RelativeURLs: true},
		NuGet: NuGet{SnapshotCleanupInterval: DefaultNuGetSnapshotCleanupInterval},
		XZ:    XZ{DictionaryBudget: DefaultXZDictionaryBudget},
		Virtual: Virtual{MetadataCache: VirtualMetadataCache{
			MaxEntries: DefaultVirtualCacheEntries, MaxSize: DefaultVirtualCacheSize,
		}},

		// 7.x validates Debian metadata unless debian.metadata.validation
		// is set false (ConstantValues in 6.20 defaults it true).
		Debian:   Debian{MetadataValidation: true},
		Go:       Go{SumDB: GoSumDB{Enabled: true, URL: golang.DefaultSumDBURL}},
		Metrics:  defaultMetrics(),
		Workers:  defaultWorkers(),
		Webhooks: defaultWebhooks(),
		Server: Server{
			ReadHeaderTimeout:   DefaultServerReadHeaderTimeout,
			MaxHeaderBytes:      DefaultServerMaxHeaderBytes,
			ManagementBodyLimit: DefaultServerManagementBodyLimit,
			DrainTimeout:        DefaultServerDrainTimeout,
			BodyTimeout:         DefaultServerBodyTimeout,
		},
	}
}

// Load applies file, environment and flags over the defaults, in that order,
// and validates the result.
func Load(opts LoadOptions) (Config, error) {
	cfg := Default()
	if opts.File != "" {
		if err := loadFile(&cfg, opts.File); err != nil {
			return Config{}, err
		}
	}
	if opts.Env != nil {
		// Named stores exist only once the file declares them, so their keys
		// are generated after it has been read.
		dynamic := append(storeKeys("blob", cfg.Blob), storeKeys("cold_blob", cfg.ColdBlob)...)
		for _, k := range append(slices.Clone(keys), dynamic...) {
			if v, ok := opts.Env(envName(k)); ok {
				if err := set(&cfg, k, v); err != nil {
					return Config{}, err
				}
			}
		}
	}
	for k, v := range opts.Flags {
		if err := set(&cfg, k, v); err != nil {
			return Config{}, err
		}
	}
	cfg.Distribution.normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// OSEnv adapts os.LookupEnv for LoadOptions.Env.
func OSEnv(name string) (string, bool) { return os.LookupEnv(name) }

func loadFile(cfg *Config, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open config: %w", err)
	}
	defer func() { _ = f.Close() }()
	dec := yaml.NewDecoder(f)
	// Strict decoding: the whole point of a typed file is that a typo is an
	// error, not a default silently taking effect.
	dec.KnownFields(true)
	// An empty file, or one holding only comments, is a document with no
	// keys: every default stands. The decoder reports it as io.EOF.
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %s: %w", ErrUnknownKey, path, err)
	}
	return nil
}

// keys lists every settable dotted key. Order matters only for determinism.
var keys = append(append(append(append(append([]string{
	"native_login.enabled",
	"native_login.origin",
	"native_login.session_idle",
	"native_login.session_lifetime",
	"scim.sign_in_provider",
	"evidence.trusted_root_file",
	"evidence.trusted_signers",
	"listen",
	"base_url",
	"data_dir",
	"compat.artifactory_version",
	"database.driver",
	"database.dsn",
	"database.max_open_conns",
	"database.max_idle_conns",
	"database.conn_max_lifetime",
	"database.conn_max_idle_time",
	"master_key",
	"master_key_previous",
	"bootstrap.admin_password",
	"bootstrap.descriptor",
	"docker.subdomain_match",
	"log.level",
	"log.format",
	"gc.grace_period",
	"download.redirect.min_size",
	"download.redirect.ttl",
	"download.folder.max_concurrent_requests",
	"api.enabled",
	"api.authentication_per_minute",
	"api.global_per_minute",
	"api.principal_per_minute",
	"api.project_per_minute",
	"api.repository_per_minute",
	"api.expensive_per_minute",
	"api.expensive_principal_per_minute",
	"api.max_concurrent",
	"api.expensive_concurrent",
	"api.expensive_principal_concurrent",
	"api.max_keys",
	"api.budget_timeout",
	"api.expensive_timeout",
	"search.aql.max_results",
	"search.aql.non_admin_scan_factor",
	"search.user_query_limit",
	"search.limit_anonymous_users_only",
	"work.workers",
	"work.lease",
	"work.max_attempts",
	"federation.outbox_retention",
	"federation.future_event_allowance",
	"federation.peer_probe_interval",
	"build.block_duplicate_entries",
	"npm.max_publish_size",
	"token.allow_basic_auth",
	"mfa.enabled",
	"deploy.enforce_permission_check_on_identical_checksum_deploy",
	"environments.global_limit",
	"aql_timeout.query",
	"aql_timeout.streamed",
	"maven.snapshot_cleanup_interval",
	"maven.metadata_version3_enabled",
	"npm.login_token_expiry",
	"npm.tag_latest_by_publish",
	"npm.enforce_path",
	"npm.merge_dist_tags_by_version",
	"npm.external_dependencies_versioning",
	"nuget.snapshot_cleanup_interval",
	"helm.relative_urls",
	"cran.archive_mover_enabled",
	"pypi.enforce_layout",
	"pypi.enforce_naming_normalization",
	"pypi.simple_json",
	"pypi.core_metadata",
	"conda.shards_enabled",
	"debian.metadata_validation",
	"go.sumdb.enabled",
	"go.sumdb.url",
	"huggingface.xet_enabled",
	"remote.allowed_private_origins",
	"xz.dictionary_budget",
	"virtual.metadata_cache.max_entries",
	"virtual.metadata_cache.max_size",
	"distribution.edge_role",
	"distribution.site_name",
	"distribution.city_name",
	"distribution.country_code",
	"distribution.import_dir",
	"metrics.enabled",
	"metrics.collect_interval",
	"outbound_tls.crl_files", "outbound_tls.crl_issuer_files",
	"http_sso.trusted_proxies",
}, workerKeys...), webhookKeys...), blobKeys("blob")...), blobKeys("cold_blob")...), serverKeys...)

func envName(key string) string {
	return EnvPrefix + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// set assigns one dotted key. Booleans parse strictly so "yes" in an
// environment variable fails loudly instead of being read as false.
func set(cfg *Config, key, value string) error {
	if sub, ok := strings.CutPrefix(key, "blob."); ok {
		return setBlob(&cfg.Blob, sub, key, value)
	}
	if sub, ok := strings.CutPrefix(key, "cold_blob."); ok {
		return setBlob(&cfg.ColdBlob, sub, key, value)
	}
	if dst, ok := boolKeys(cfg)[key]; ok {
		return setBool(dst, key, value)
	}
	if sub, ok := strings.CutPrefix(key, "download."); ok {
		return setDownload(&cfg.Download, sub, key, value)
	}
	if sub, ok := strings.CutPrefix(key, "aql_timeout."); ok {
		return setAQLTimeout(&cfg.AQLTimeout, sub, key, value)
	}
	if setSection, sub, ok := sectionOf(cfg, key); ok {
		return setSection(sub, key, value)
	}
	switch key {
	case "listen":
		cfg.Listen = value
	case "base_url":
		cfg.BaseURL = value
	case "data_dir":
		cfg.DataDir = value
	case "compat.artifactory_version":
		cfg.Compat.ArtifactoryVersion = value
	case "master_key":
		cfg.MasterKey = value
	case "master_key_previous":
		cfg.MasterKeyPrevious = value
	case "bootstrap.admin_password":
		cfg.Bootstrap.AdminPassword = value
	case "bootstrap.descriptor":
		cfg.Bootstrap.Descriptor = value
	case "log.level":
		cfg.Log.Level = value
	case "log.format":
		cfg.Log.Format = value
	case "gc.grace_period":
		return setDuration(&cfg.GC.GracePeriod, key, value)
	case "search.aql.max_results":
		return setInt(&cfg.Search.AQL.MaxResults, key, value)
	case "search.aql.non_admin_scan_factor":
		return setInt(&cfg.Search.AQL.NonAdminScanFactor, key, value)
	case "search.user_query_limit":
		return setInt(&cfg.Search.UserQueryLimit, key, value)
	case "work.workers":
		return setInt(&cfg.Work.Workers, key, value)
	case "work.lease":
		return setDuration(&cfg.Work.Lease, key, value)
	case "work.max_attempts":
		return setInt(&cfg.Work.MaxAttempts, key, value)
	case "federation.outbox_retention", "federation.peer_probe_interval", "federation.future_event_allowance":
		return cfg.Federation.set(key, value)
	case "npm.max_publish_size":
		return setByteSize(&cfg.NPM.MaxPublishSize, key, value)
	case "environments.global_limit":
		return setInt(&cfg.Environments.GlobalLimit, key, value)
	case "npm.login_token_expiry":
		return setDuration(&cfg.NPM.LoginTokenExpiry, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	return nil
}

// boolKeys are the boolean keys and the fields they set. They are kept out
// of set's switch, where every case adds to a complexity gocyclo caps.
func boolKeys(cfg *Config) map[string]*bool {
	return map[string]*bool{
		"native_login.enabled":                                         &cfg.NativeLogin.Enabled,
		"cran.archive_mover_enabled":                                   &cfg.Cran.ArchiveMoverEnabled,
		"docker.subdomain_match":                                       &cfg.Docker.SubdomainMatch,
		"search.limit_anonymous_users_only":                            &cfg.Search.LimitAnonymousUsersOnly,
		"build.block_duplicate_entries":                                &cfg.Build.BlockDuplicateEntries,
		"token.allow_basic_auth":                                       &cfg.Token.AllowBasicAuth,
		"deploy.enforce_permission_check_on_identical_checksum_deploy": &cfg.Deploy.EnforceIdenticalChecksumDeploy,
		"helm.relative_urls":                                           &cfg.Helm.RelativeURLs,
		"npm.tag_latest_by_publish":                                    &cfg.NPM.TagLatestByPublish,
		"npm.merge_dist_tags_by_version":                               &cfg.NPM.MergeDistTagsByVersion,
		"npm.external_dependencies_versioning":                         &cfg.NPM.ExternalDependenciesVersioning,
		"npm.enforce_path":                                             &cfg.NPM.EnforcePath,
		"pypi.enforce_layout":                                          &cfg.PyPI.EnforceLayout,
		"pypi.enforce_naming_normalization":                            &cfg.PyPI.EnforceNamingNormalization,
		"pypi.simple_json":                                             &cfg.PyPI.SimpleJSON,
		"huggingface.xet_enabled":                                      &cfg.HuggingFace.XetEnabled,
		"conda.shards_enabled":                                         &cfg.Conda.ShardsEnabled,
		"debian.metadata_validation":                                   &cfg.Debian.MetadataValidation,
		"go.sumdb.enabled":                                             &cfg.Go.SumDB.Enabled,
		"pypi.core_metadata":                                           &cfg.PyPI.CoreMetadata,
		"distribution.edge_role":                                       &cfg.Distribution.EdgeRole,
		"mfa.enabled":                                                  &cfg.MFA.Enabled,
	}
}

// sections are the package types' sections, each assigned by the setter in
// its own file. They are kept out of set, where every branch adds to a
// complexity gocyclo caps, as boolKeys are, so a format's section adds one
// line here.
func sections(cfg *Config) map[string]func(sub, key, value string) error {
	return map[string]func(sub, key, value string) error{
		"metrics.":      cfg.Metrics.set,
		"native_login.": func(sub, key, value string) error { return setNativeLogin(&cfg.NativeLogin, sub, key, value) },
		"scim.":         func(sub, key, value string) error { return setSCIM(&cfg.SCIM, sub, key, value) },
		"evidence.":     func(sub, key, value string) error { return setEvidence(&cfg.Evidence, sub, key, value) },
		"api.":          func(sub, key, value string) error { return setAPI(&cfg.API, sub, key, value) },
		"database.":     func(sub, key, value string) error { return setDatabase(&cfg.Database, sub, key, value) },
		"go.":           func(sub, key, value string) error { return setGo(&cfg.Go, sub, key, value) },
		"maven.":        func(sub, key, value string) error { return setMaven(&cfg.Maven, sub, key, value) },
		"nuget.":        func(sub, key, value string) error { return setNuGet(&cfg.NuGet, sub, key, value) },
		"remote.":       func(sub, key, value string) error { return setRemote(&cfg.Remote, sub, key, value) },
		"xz.":           func(sub, key, value string) error { return setXZ(&cfg.XZ, sub, key, value) },
		"distribution.": func(sub, key, value string) error { return setDistribution(&cfg.Distribution, sub, key, value) },
		"outbound_tls.": cfg.OutboundTLS.set,
		"http_sso.":     cfg.HTTPSSO.set,
		"workers.":      func(sub, key, value string) error { return setWorkers(&cfg.Workers, sub, key, value) },
		"webhooks.":     func(sub, key, value string) error { return setWebhooks(&cfg.Webhooks, sub, key, value) },
		"server.":       func(sub, key, value string) error { return setServer(&cfg.Server, sub, key, value) },
		"virtual.": func(sub, key, value string) error {
			return setVirtual(&cfg.Virtual, sub, key, value)
		},
	}
}

// sectionOf is the setter of key's section, with key less the section's
// prefix; ok is false for a key in no section.
func sectionOf(cfg *Config, key string) (func(sub, key, value string) error, string, bool) {
	for prefix, setSection := range sections(cfg) {
		if sub, ok := strings.CutPrefix(key, prefix); ok {
			return setSection, sub, true
		}
	}
	return nil, "", false
}

// setDownload assigns one key under download; sub is the key without that
// prefix.
func setDownload(d *Download, sub, key, value string) error {
	switch sub {
	case "redirect.min_size":
		return setByteSize(&d.Redirect.MinSize, key, value)
	case "redirect.ttl":
		return setDuration(&d.Redirect.TTL, key, value)
	case "folder.max_concurrent_requests":
		return setInt(&d.Folder.MaxConcurrentRequests, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
}

func setRemote(r *Remote, sub, key, value string) error {
	if sub != "allowed_private_origins" {
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	r.AllowedPrivateOrigins = nil
	for _, origin := range strings.Split(value, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			r.AllowedPrivateOrigins = append(r.AllowedPrivateOrigins, origin)
		}
	}
	return nil
}

// setAQLTimeout assigns one key under aql_timeout; sub is the key without
// that prefix.
func setAQLTimeout(t *AQLTimeout, sub, key, value string) error {
	switch sub {
	case "query":
		return setDuration(&t.Query, key, value)
	case "streamed":
		return setDuration(&t.Streamed, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
}

func setDuration(dst *time.Duration, key, value string) error {
	d, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("%w: %s=%q is not a duration", ErrInvalidValue, key, value)
	}
	*dst = d
	return nil
}

func setInt(dst *int, key, value string) error {
	n, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("%w: %s=%q is not an integer", ErrInvalidValue, key, value)
	}
	*dst = n
	return nil
}

func setByteSize(dst *ByteSize, key, value string) error {
	n, err := ParseByteSize(value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*dst = n
	return nil
}

func setBool(dst *bool, key, value string) error {
	b, err := strconv.ParseBool(value)
	if err != nil {
		return fmt.Errorf("%w: %s=%q is not a boolean", ErrInvalidValue, key, value)
	}
	*dst = b
	return nil
}

// Validate checks the values that would otherwise fail at first use.
func (c Config) Validate() error {
	var errs []error
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("%w: %q", ErrBadListen, c.Listen))
	}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%w: %q", ErrBadBaseURL, c.BaseURL))
		}
	} else if c.Docker.SubdomainMatch {
		// Without a configured parent every host would be a candidate
		// subdomain, and a repository named after the first label of the
		// registry's own host would capture all of its /v2 traffic.
		errs = append(errs, fmt.Errorf(
			"%w: docker.subdomain_match needs base_url, whose host repository subdomains sit under",
			ErrMissingValue))
	}
	errs = append(errs, c.Remote.validate()...)
	if err := c.API.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("%w: api: %w", ErrInvalidValue, err))
	}
	errs = append(errs, c.Database.validate()...)
	errs = append(errs, c.Blob.validate("blob", true)...)
	errs = append(errs, c.ColdBlob.validate("cold_blob", false)...)
	errs = append(errs, c.ValidateBlobIsolation())
	errs = append(errs, c.validateCDN()...)
	errs = append(errs, c.Go.validate()...)
	errs = append(errs, c.Maven.validate()...)
	errs = append(errs, c.NuGet.validate()...)
	errs = append(errs, c.Virtual.validate()...)
	errs = append(errs, c.Distribution.validate()...)
	if len(c.OutboundTLS.CRLIssuerFiles) > 0 && len(c.OutboundTLS.CRLFiles) == 0 {
		errs = append(errs, fmt.Errorf("%w: outbound_tls.crl_issuer_files requires outbound_tls.crl_files", ErrInvalidValue))
	}
	errs = append(errs, c.Workers.validate()...)
	errs = append(errs, c.Webhooks.validate()...)
	errs = append(errs, c.Server.validate()...)

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("%w: log.level %q", ErrInvalidValue, c.Log.Level))
	}
	switch c.Log.Format {
	case "json", "text":
	default:
		errs = append(errs, fmt.Errorf("%w: log.format %q", ErrInvalidValue, c.Log.Format))
	}
	if c.GC.GracePeriod < 0 {
		errs = append(errs, fmt.Errorf("%w: gc.grace_period must not be negative",
			ErrInvalidValue))
	}
	if ttl := c.Download.Redirect.TTL; ttl <= 0 || ttl > maxRedirectTTL {
		errs = append(errs, fmt.Errorf(
			"%w: download.redirect.ttl %s must be more than zero and at most 7 days",
			ErrInvalidValue, ttl))
	}
	if n := c.Download.Folder.MaxConcurrentRequests; n < 1 {
		errs = append(errs, fmt.Errorf(
			"%w: download.folder.max_concurrent_requests %d must be at least 1",
			ErrInvalidValue, n))
	}
	if c.Search.AQL.MaxResults < 0 {
		errs = append(errs, fmt.Errorf("%w: search.aql.max_results %d must not be negative",
			ErrInvalidValue, c.Search.AQL.MaxResults))
	}
	if c.Search.AQL.NonAdminScanFactor < 1 {
		errs = append(errs, fmt.Errorf("%w: search.aql.non_admin_scan_factor %d must be at least 1",
			ErrInvalidValue, c.Search.AQL.NonAdminScanFactor))
	}
	if c.AQLTimeout.Query < 0 || c.AQLTimeout.Streamed < 0 {
		errs = append(errs, fmt.Errorf(
			"%w: aql_timeout.query and aql_timeout.streamed must not be negative", ErrInvalidValue))
	}
	if c.Environments.GlobalLimit < 1 {
		errs = append(errs, fmt.Errorf("%w: environments.global_limit %d must be at least 1",
			ErrInvalidValue, c.Environments.GlobalLimit))
	}
	if c.Search.UserQueryLimit < 0 {
		errs = append(errs, fmt.Errorf("%w: search.user_query_limit %d must not be negative",
			ErrInvalidValue, c.Search.UserQueryLimit))
	}
	if c.Work.Workers < 1 || c.Work.MaxAttempts < 1 {
		errs = append(
			errs,
			fmt.Errorf("%w: work.workers %d and work.max_attempts %d must be at least 1",
				ErrInvalidValue, c.Work.Workers, c.Work.MaxAttempts),
		)
	}
	// Renewing every half lease must leave a heartbeat time to land.
	if c.Work.Lease < time.Second {
		errs = append(errs, fmt.Errorf("%w: work.lease %s must be at least 1s",
			ErrInvalidValue, c.Work.Lease))
	}
	errs = append(errs, c.Metrics.validate())
	errs = append(errs, c.Federation.validate()...)
	if c.NPM.MaxPublishSize <= 0 {
		errs = append(errs, fmt.Errorf("%w: npm.max_publish_size %s must be more than zero",
			ErrInvalidValue, c.NPM.MaxPublishSize))
	}
	if c.NPM.LoginTokenExpiry <= 0 {
		errs = append(errs, fmt.Errorf("%w: npm.login_token_expiry %s must be more than zero",
			ErrInvalidValue, c.NPM.LoginTokenExpiry))
	}
	errs = append(errs, c.NativeLogin.validate()...)
	errs = append(errs, c.SCIM.validate()...)
	errs = append(errs, c.Evidence.validate()...)
	errs = append(errs, c.HTTPSSO.validate()...)
	return errors.Join(errs...)
}

// validateCDN refuses a CDN on the archive tier, whose content is not
// served from an edge, and a CDN on the registry's own host or a subdomain
// of it: Go clients, the JFrog CLI among them, keep sending their
// Authorization header across a redirect to those hosts, so the
// credentials would reach the CDN (decision 0029).
func (c Config) validateCDN() []error {
	var errs []error
	cold := c.ColdBlob.cdnDomains("cold_blob")
	for _, key := range slices.Sorted(maps.Keys(cold)) {
		errs = append(errs, fmt.Errorf("%w: %s: the archive tier has no cdn", ErrInvalidValue, key))
	}
	base, err := url.Parse(c.BaseURL)
	if c.BaseURL == "" || err != nil {
		return errs
	}
	registry := strings.ToLower(base.Hostname())
	hot := c.Blob.cdnDomains("blob")
	for _, key := range slices.Sorted(maps.Keys(hot)) {
		u, err := cdn.ParseDomain(hot[key])
		if err != nil {
			continue // reported by the backend's own validation
		}
		host := strings.ToLower(u.Hostname())
		if host == registry || strings.HasSuffix(host, "."+registry) {
			errs = append(errs, fmt.Errorf(
				"%w: %s %q is base_url's host or a subdomain of it, so clients would send it "+
					"their credentials; use a sibling host", ErrInvalidValue, key, hot[key]))
		}
	}
	return errs
}

// cdnHosts are the lower-cased hosts of the hot tier's CDN domains, which
// validateCDN keeps base_url from sitting above. The configuration module
// applies the same rule to a urlBase stored at run time. A domain that does
// not parse is left out: validation has already refused it.
func (c Config) cdnHosts() []string {
	hot := c.Blob.cdnDomains("blob")
	var hosts []string
	for _, key := range slices.Sorted(maps.Keys(hot)) {
		if u, err := cdn.ParseDomain(hot[key]); err == nil {
			hosts = append(hosts, strings.ToLower(u.Hostname()))
		}
	}
	return hosts
}

// RequireMasterKey is the extra check `serve` makes; `config validate` and
// `migrate` run without the key so operators can check a file before the
// secret exists.
func (c Config) RequireMasterKey() error {
	if c.MasterKey == "" {
		return ErrMissingKey
	}
	return nil
}

// SQLitePath is the SQLite database file: the explicit DSN without a
// "file:" prefix, or artifactweave.db under DataDir.
func (c Config) SQLitePath() string {
	if c.Database.DSN != "" {
		return strings.TrimPrefix(c.Database.DSN, "file:")
	}
	return filepath.Join(c.DataDir, "artifactweave.db")
}

// DatabaseDSN is the explicit DSN or, for sqlite, the file under DataDir.
func (c Config) DatabaseDSN() string {
	if c.Database.DSN != "" {
		return c.Database.DSN
	}
	return "file:" + filepath.Join(c.DataDir, "artifactweave.db")
}

// BlobRoot is the explicit fs root or the blobs directory under DataDir.
func (c Config) BlobRoot() string {
	return c.Blob.FS.RootOr(filepath.Join(c.DataDir, "blobs"))
}

// BlobDirectories returns the direct filesystem root and the default parent
// directory of named filesystem stores for the requested tier.
func (c Config) BlobDirectories(cold bool) (root, stores string) {
	if cold {
		return c.ColdBlob.FS.RootOr(filepath.Join(c.DataDir, "cold-blobs")), filepath.Join(c.DataDir, "cold-blob-stores")
	}
	return c.BlobRoot(), filepath.Join(c.DataDir, "blob-stores")
}

// String renders the configuration for logs and `config validate` with every
// secret replaced, so a pasted summary can never leak a key or password.
func (c Config) String() string {
	r := c
	r.MasterKey = redact(c.MasterKey)
	r.MasterKeyPrevious = redact(c.MasterKeyPrevious)
	r.Bootstrap.AdminPassword = redact(c.Bootstrap.AdminPassword)
	r.Database.DSN = redactDSN(c.Database.DSN)
	r.Blob = c.Blob.redacted()
	r.ColdBlob = c.ColdBlob.redacted()
	out, err := yaml.Marshal(r)
	if err != nil {
		// yaml.Marshal of a plain struct cannot fail; keep the signature honest.
		return "config: " + err.Error()
	}
	return string(out)
}

func redact(s string) string {
	if s == "" {
		return ""
	}
	return "<redacted>"
}

// redactDSN hides any password in a URL-style DSN while keeping the host so
// a summary still says where the server connects.
func redactDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.User == nil {
		return dsn
	}
	if _, has := u.User.Password(); has {
		u.User = url.UserPassword(u.User.Username(), "redacted")
	}
	return u.String()
}
