package config

import (
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/conda"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/helm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
)

// Access returns the access module's settings: token.allow_basic_auth and
// environments.global_limit.
func (c Config) Access() accessapi.Settings {
	return accessapi.Settings{
		NativeLoginEnabled: c.NativeLogin.Enabled, NativeLoginOrigin: c.NativeLogin.Origin,
		NativeLoginTokenExpiry: c.NPM.LoginTokenExpiry,
		NativeLoginSessionIdle: c.NativeLogin.SessionIdle, NativeLoginSessionLifetime: c.NativeLogin.SessionLifetime,
		AllowBasicAuthTokens:   c.Token.AllowBasicAuth,
		GlobalEnvironmentLimit: c.Environments.GlobalLimit,
		SCIMSignInProvider:     c.SCIM.SignInProvider,
	}
}

// Artifacts returns the artifacts module's settings from the download,
// search, aql_timeout, build, deploy, npm, cran, huggingface, maven, nuget,
// remote, gc, virtual, conda, debian, go, helm and pypi sections.
// Formats.TerraformBackend.Keys stays nil: the keyring is not
// configuration, and app sets it.
func (c Config) Artifacts() artifacts.Settings {
	// The pointer is never nil: helm.Settings reads nil as its default,
	// relative URLs, which would silently ignore relative_urls: false.
	relativeURLs := c.Helm.RelativeURLs
	return artifacts.Settings{
		RedirectMinSize:                int64(c.Download.Redirect.MinSize),
		RedirectTTL:                    c.Download.Redirect.TTL,
		FolderDownloadMaxConcurrent:    c.Download.Folder.MaxConcurrentRequests,
		AQLMaxResults:                  c.Search.AQL.MaxResults,
		AQLScanFactor:                  c.Search.AQL.NonAdminScanFactor,
		AQLTimeout:                     c.AQLTimeout.Query,
		AQLStreamTimeout:               c.AQLTimeout.Streamed,
		UserQueryLimit:                 c.Search.UserQueryLimit,
		LimitInternalUsers:             !c.Search.LimitAnonymousUsersOnly,
		AllowDuplicateBuildEntries:     !c.Build.BlockDuplicateEntries,
		EnforceIdenticalChecksumDeploy: c.Deploy.EnforceIdenticalChecksumDeploy,
		NPMLoginTokenExpiry:            c.NPM.LoginTokenExpiry,
		NPMMaxPublishSize:              int64(c.NPM.MaxPublishSize),
		CranArchiveMoverEnabled:        c.Cran.ArchiveMoverEnabled,
		HuggingFaceXetEnabled:          c.HuggingFace.XetEnabled,
		MavenSnapshotCleanupInterval:   c.Maven.SnapshotCleanupInterval,
		NuGetSnapshotCleanupInterval:   c.NuGet.SnapshotCleanupInterval,
		AllowedPrivateOrigins:          c.Remote.AllowedPrivateOrigins,
		GCGrace:                        c.GC.GracePeriod,
		VirtualCacheEntries:            c.Virtual.MetadataCache.MaxEntries,
		VirtualCacheBytes:              int64(c.Virtual.MetadataCache.MaxSize),
		Formats: ecosystem.Settings{
			Conda: conda.Settings{ShardsEnabled: c.Conda.ShardsEnabled},
			// Negated so that the zero debian.Settings is 7.x's default
			// for callers built without configuration.
			Debian: debian.Settings{DisableMetadataValidation: !c.Debian.MetadataValidation},
			// Negated for the same reason.
			Go:    golang.Settings{SumDB: golang.SumDB{Disabled: !c.Go.SumDB.Enabled, URL: c.Go.SumDB.URL}},
			Maven: maven.Settings{MetadataVersion3Enabled: c.Maven.MetadataVersion3Enabled},
			Helm:  helm.Settings{RelativeURLs: &relativeURLs},
			NPM: npm.Settings{
				TagLatestByPublish:             c.NPM.TagLatestByPublish,
				MergeDistTagsByVersion:         c.NPM.MergeDistTagsByVersion,
				ExternalDependenciesVersioning: c.NPM.ExternalDependenciesVersioning,
				EnforcePath:                    c.NPM.EnforcePath,
			},
			PyPI: pypi.Settings{
				EnforceLayout:              c.PyPI.EnforceLayout,
				EnforceNamingNormalization: c.PyPI.EnforceNamingNormalization,
				SimpleJSON:                 c.PyPI.SimpleJSON,
				CoreMetadata:               c.PyPI.CoreMetadata,
			},
		},
	}
}

// Configuration returns the configuration module's settings:
// docker.subdomain_match, base_url and the hot tier's CDN hosts.
func (c Config) Configuration() configapi.Settings {
	return configapi.Settings{
		DockerSubdomainMatch: c.Docker.SubdomainMatch,
		BaseURL:              c.BaseURL,
		CDNHosts:             c.cdnHosts(),
		EdgeRole:             c.Distribution.EdgeRole,
	}
}
