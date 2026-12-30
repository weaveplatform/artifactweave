// Package config loads the application configuration described in
// docs/operations/configuration-reference.md and decision record 0009.
//
// # Role
//
// app: application configuration. The composition root and the commands in
// cmd/artifactweave take the Config this package loads; no module imports
// it. The YAML types stay here, beside the composition root, because
// ByteSize decodes itself from the file (it implements yaml.Unmarshaler).
// It turns the sections a module owns into that module's settings type
// (access/api, configuration/api, and the artifacts module root, which only
// app may import).
//
// # Inputs
//
//   - The YAML file that LoadOptions.File names, if any.
//   - The environment, through LoadOptions.Env (OSEnv in the command): each
//     dotted key upper-cased behind EnvPrefix, so database.dsn is
//     ARTIFACTWEAVE_DATABASE_DSN.
//   - The flags the command line set, through LoadOptions.Flags, by dotted
//     key.
//
// # Outputs
//
//   - Config, with one section type per area (Database, Blob, Work, the
//     package formats' sections and the others), and its methods: Validate,
//     String (the redacted summary that config validate prints),
//     RequireMasterKey and the derived paths and DSN.
//   - Load, which applies file, environment and flags over the defaults and
//     validates the result, and LoadOptions and OSEnv for it.
//   - Default, the configuration with no file, environment or flag, built
//     from the Default constants.
//   - ByteSize and ParseByteSize, EnvPrefix, and the errors Validate and
//     Load wrap (ErrUnknownKey and the others).
//   - The module settings, which app reads module-owned keys through:
//     Access (token.allow_basic_auth, environments.global_limit,
//     scim.sign_in_provider),
//     Artifacts (the download, search, aql_timeout, build, deploy, npm,
//     cran, huggingface, maven, nuget, remote, gc, virtual, conda, debian,
//     go, helm and pypi sections), Configuration (docker.subdomain_match) and
//     DistributionSite, federation's report of the distribution section,
//     and WorkerLimits, the workers section as workersapi.Limits.
//     The platform's keys (listen, base_url, data_dir, compat, database,
//     blob, cold_blob, the master keys, bootstrap, log, work, api, xz and server)
//     stay fields that app reads directly.
//
// # Invariants
//
//   - The precedence is flag, then environment, then file, then default.
//   - The file is strict YAML: an unknown key is an error rather than a
//     silently ignored typo, because a misspelt storage key would otherwise
//     start the server on the wrong backend without any warning.
//   - String replaces every secret, so a pasted summary can never leak a
//     key or a password.
//   - Module settings are derived by the accessors, never stored as fields
//     of Config: a field would be a key of the file and a line of the
//     config validate output, which String marshals in field order.
//     TestUnitConfigStringGolden pins that output.
//   - scim.sign_in_provider is empty, ldap or kind:name with a kind of
//     accessapi.ExternalKinds and a name that is not empty; anything else
//     refuses the start, because a misspelt value would otherwise read as
//     "no provider" and silently refuse every provisioned user. Whether
//     the named provider exists is not checked: providers are stored
//     settings that change while the server runs.
//
// # References
//
//   - Decision 0009: docs/research/decisions/0009-configuration-as-code.md
//     ("Decision", layer 1: the application configuration).
//   - docs/operations/configuration-reference.md: every key, its
//     environment variable and its default.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP" (per-module settings are accessor methods on
//     Config).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Composition root" (config/ under the composition root).
//   - https://github.com/weaveplatform/artifactweave/issues/1092 and
//     https://github.com/weaveplatform/artifactweave/issues/1093
//
// # Status
//
// P23 SIG-03 (#2766) adds the evidence section and its key
// evidence.trusted_root_file (evidence.go; research 46, "Sigstore bundles").
// The path is not opened here: app reads the file at start.
// TestUnitEvidenceConfig covers it.
//
// P23 SIG-04 (#2768) adds evidence.trusted_signers, the one key that is a
// list of rules: YAML in the file and a JSON array in the environment and
// the flag, each refusing unknown and repeated members. The rules are
// checked by the evidence module's own verify.NewSigners, and rules without
// a trust root file are refused. TestUnitEvidenceTrustedSigners covers it.
//
// P22 LIFE-01a (#2689) adds the scim section and its one key,
// scim.sign_in_provider (scim.go; research 45, "First sign-in of a
// provisioned user"). TestUnitSCIMSignInProviderValidation covers it.
//
// RUN-05 (#2365) server.body_timeout defaults to five minutes. Zero disables it.
//
// RUN-02 (#2363) adds the management body limit to the server section.
// P18 SEC-07 validates federation.future_event_allowance from YAML,
// the environment and dotted overrides. The default is five minutes.
//
// Implemented in P18 (SEC-06). Strict YAML, environment values and dotted overrides configure outbound CRL and issuer files.
//
// P18 adds metrics.enabled and metrics.collect_interval.
//
// Implemented P0 to P9c: each phase added the keys of what it built. Moved
// here in P9d (WEB-18) unchanged; WEB-19 added the module settings accessors.
// P15 DIST-01 (#2084) added the distribution section, and P17 API-02
// (#2247) the workers section. P18 RUN-01 (#2362) added the server section
// for request-header and keep-alive limits. RUN-03 (#2364) adds the
// optional shutdown delay and the timeout for each drain.
package config
